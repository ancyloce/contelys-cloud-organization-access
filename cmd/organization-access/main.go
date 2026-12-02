// Command organization-access is Organization Access's composition root (Organization Access ADR
// 0003). Run with -config, it serves the external routes, the internal operations and the shared
// service library's liveness and readiness endpoints over TLS, and runs the outbox relay and the
// periodic jobs in the same process. Its subcommand health checks readiness for Docker and Compose
// without a shell.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the image FROM scratch has no time-zone database

	"github.com/riverqueue/river"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/ancyloce/contelys-cloud-libs-service/config"
	"github.com/ancyloce/contelys-cloud-libs-service/health"
	"github.com/ancyloce/contelys-cloud-libs-service/idempotency"
	"github.com/ancyloce/contelys-cloud-libs-service/jobqueue"
	"github.com/ancyloce/contelys-cloud-libs-service/outbox"
	"github.com/ancyloce/contelys-cloud-libs-service/telemetry"
	"github.com/ancyloce/contelys-cloud-libs-service/tokens"

	"github.com/ancyloce/contelys-cloud-organization-access/internal/application/answers"
	"github.com/ancyloce/contelys-cloud-organization-access/internal/application/organizations"
	"github.com/ancyloce/contelys-cloud-organization-access/internal/infrastructure/clients/identity"
	"github.com/ancyloce/contelys-cloud-organization-access/internal/infrastructure/kafka"
	"github.com/ancyloce/contelys-cloud-organization-access/internal/infrastructure/postgres"
	"github.com/ancyloce/contelys-cloud-organization-access/internal/interfaces/httpapi"
)

// slug is the deployable's slug, which names it in its telemetry, its tokens and to Edge.
const slug = "organization-access"

const (
	// migrationWait is how long an instance waits before it tries its migrations again.
	migrationWait = 2 * time.Second
	// callTimeout is the deadline of every call that Organization Access makes through Edge's
	// internal listener (architecture document, section 04).
	callTimeout = 5 * time.Second
	// stopTimeout is how long the server and the jobs get to finish when the instance stops.
	stopTimeout = 5 * time.Second
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout))
}

// run runs the server, or the subcommand health, and returns the process's exit code. It writes
// its logs and its answer to out.
func run(ctx context.Context, args []string, out io.Writer) int {
	if len(args) > 0 && args[0] == "health" {
		return checkHealth(ctx, args[1:], out)
	}
	return serve(ctx, args, out)
}

// configPath reads the -config flag.
func configPath(name string, args []string, out io.Writer) (string, bool) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(out)
	path := flags.String("config", "", "the configuration file that Ansible renders")
	if err := flags.Parse(args); err != nil || *path == "" || flags.NArg() != 0 {
		fmt.Fprintln(out, "usage: "+slug+" [health] -config <file>")
		return "", false
	}
	return *path, true
}

// serve runs until ctx ends or the process receives SIGTERM or SIGINT.
func serve(ctx context.Context, args []string, out io.Writer) int {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, os.Interrupt)
	defer stop()
	path, ok := configPath(slug, args, out)
	if !ok {
		return 2
	}
	store, err := config.Open(path, config.Options[settings]{Validate: validate})
	if err != nil {
		fmt.Fprintln(out, slug+": the configuration was refused:", err)
		return 2
	}
	s := store.Current().Values
	authority, err := readAuthority(s.TLS.Authority)
	if err != nil {
		fmt.Fprintln(out, slug+": the authority cannot be read:", err)
		return 1
	}
	var exporter sdktrace.SpanExporter
	if s.Telemetry.CollectorURL != "" {
		if exporter, err = collector(ctx, s.Telemetry.CollectorURL, authority); err != nil {
			fmt.Fprintln(out, slug+": the telemetry collector cannot be configured:", err)
			return 1
		}
	}
	logger, shutdown := telemetry.Setup(slug, exporter, out)
	defer func() { _ = shutdown(context.WithoutCancel(ctx)) }()
	go store.Watch(ctx, time.Second, func(err error) {
		logger.Warn("a changed configuration was refused, and the one in force stays", "error", err)
	})

	pool, err := postgres.Open(ctx, s.Database.URL, s.Database.PasswordFile)
	if err != nil {
		logger.Error("the database cannot be used", "error", err)
		return 1
	}
	defer pool.Close()
	database, err := postgres.New(pool)
	if err != nil {
		logger.Error("the migrations cannot be read", "error", err)
		return 1
	}
	workers := river.NewWorkers()
	jobs, err := jobqueue.New(pool, jobqueue.Options{
		Workers: workers,
		// The purge of idempotency keys is the only job, once a day.
		Queues:   map[string]jobqueue.Queue{river.QueueDefault: {Concurrency: 1}},
		Periodic: []jobqueue.Periodic{idempotency.Purging(workers, pool)},
		Logger:   logger,
	})
	if err != nil {
		logger.Error("the jobs cannot be configured", "error", err)
		return 1
	}
	relay, err := outbox.NewRelay(pool, outbox.RelayOptions{Source: slug, Brokers: s.Kafka.Brokers, Every: time.Second})
	if err != nil {
		logger.Error("the outbox relay cannot be configured", "error", err)
		return 1
	}
	brokers, err := kafka.Open(s.Kafka.Brokers)
	if err != nil {
		logger.Error("Kafka cannot be configured", "error", err)
		return 1
	}
	context.AfterFunc(ctx, brokers.Close)

	client := internalClient(authority, s.Internal.URL)
	keys := strings.TrimRight(s.Internal.URL, "/") + "/identity/internal/v1/keys"
	verifier := tokens.New(tokens.Options{KeySet: keys, Client: client, Deployable: slug})
	identityClient, err := identity.New(s.Internal.URL, client)
	if err != nil {
		logger.Error("the client of Identity cannot be configured", "error", err)
		return 1
	}
	started := newOutcome(errNotStarted)
	router, err := httpapi.New(httpapi.Options{
		Applied: func() (string, string) {
			snapshot := store.Current()
			return snapshot.Revision, snapshot.Digest
		},
		Checks: []health.Check{
			{Name: "database", Required: true, Run: database.Readable},
			{Name: "migrations", Required: true, Run: database.Migrated},
			{Name: "key_set", Required: true, Run: verifier.Check},
			{Name: "identity", Run: watch(ctx, identityClient.Reachable)},
			{Name: "kafka", Run: watch(ctx, brokers.Reachable)},
			{Name: "relay", Run: relay.Check},
			{Name: "jobs", Run: started.check},
		},
		Verifier: verifier,
		Idempotent: func(operation string, next http.Handler) http.Handler {
			return idempotency.Require(pool, operation, next)
		},
		Organizations: organizations.New(database),
		Answers:       answers.New(database),
	})
	if err != nil {
		logger.Error("the routes cannot be served", "error", err)
		return 1
	}

	// The relay and the jobs start once Organization Access's and the library's migrations have
	// applied, and stop before serve returns.
	working, stopWork := context.WithCancel(ctx)
	worked := make(chan struct{})
	go func() {
		defer close(worked)
		if !database.Migrate(working, migrationWait, func(err error) {
			logger.Warn("the migrations wait", "error", err)
		}) {
			return
		}
		go relay.Run(working)
		err := jobs.Start(working)
		if err != nil {
			logger.Error("the jobs cannot start", "error", err)
		}
		started.set(err)
	}()
	code := listen(ctx, logger, s, authority, router)
	stopWork()
	<-worked
	stopping, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	_ = jobs.Stop(stopping)
	return code
}

// listen serves handler on the instance's TLS listener until ctx ends.
func listen(ctx context.Context, logger *slog.Logger, s settings, authority *x509.CertPool, handler http.Handler) int {
	server := &http.Server{Addr: s.Listen, Handler: handler, ReadHeaderTimeout: 5 * time.Second,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13}}
	served := make(chan error, 1)
	go func() { served <- server.ListenAndServeTLS(s.TLS.Certificate, s.TLS.Key) }()
	logger.Info("serving", "listen", s.Listen)
	select {
	case err := <-served:
		logger.Error("the server stopped", "error", err)
		return 1
	case <-ctx.Done():
	}
	stopping, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	if err := server.Shutdown(stopping); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("the server did not stop cleanly", "error", err)
		return 1
	}
	return 0
}

// internalClient makes Organization Access's calls through Edge's internal listener at endpoint, an
// https URL that validate accepted, whose certificate it verifies against the installation's
// authority (ADR 0039), each within callTimeout.
func internalClient(authority *x509.CertPool, endpoint string) *http.Client {
	u, _ := url.Parse(endpoint)
	return &http.Client{Timeout: callTimeout, Transport: telemetry.Transport(&http.Transport{TLSClientConfig: &tls.Config{
		RootCAs: authority, MinVersion: tls.VersionTLS13, ServerName: u.Hostname(),
	}})}
}
