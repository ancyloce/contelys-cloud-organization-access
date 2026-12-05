//go:build scenario

package scenario

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
	"go.yaml.in/yaml/v3"
)

// image is the image under test: the one that the image target built, or the tag of it that
// SCENARIO_IMAGE_TAG names. A run that tests a build of its own tags the build and sets the
// variable, so that a parallel run's build under the same name does not replace it.
var image = tagged("contelys/organization-access", os.Getenv("SCENARIO_IMAGE_TAG"))

// tagged is repository with tag, or repository alone when tag is empty.
func tagged(repository, tag string) string {
	if tag == "" {
		return repository
	}
	return repository + ":" + tag
}

const (
	// hostGateway is how the container reaches Edge's internal listener, which runs in this process.
	hostGateway = "host.docker.internal"
	// listener is the container port of Organization Access's routes and health endpoints, served
	// over TLS with a certificate for serverName.
	listener   = "8443/tcp"
	serverName = "organization-access"
	// configDir is where the image reads its configuration, and secretsDir its secrets as files.
	configDir  = "/etc/organization-access"
	secretsDir = configDir + "/secrets"
	revision   = "0123456789abcdef0123456789abcdef01234567"
)

// databases numbers the scenarios' databases.
var databases atomic.Int64

// newDatabase creates an empty database of the scenario's own and returns its name.
func newDatabase(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, env.admin)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	name := fmt.Sprintf("organization_access_%d", databases.Add(1))
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	return name
}

// connect connects this process to the scenario's database as its administrator.
func connect(t *testing.T, database string) *pgx.Conn {
	t.Helper()
	config, err := pgx.ParseConfig(env.admin)
	if err != nil {
		t.Fatal(err)
	}
	config.Database = database
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

// admin runs statement in the scenario's database as its administrator.
func admin(t *testing.T, database, statement string, args ...any) {
	t.Helper()
	if _, err := connect(t, database).Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// count answers a query of one number in the scenario's database. A scenario reads a table only to
// prove what a change wrote where nothing else can show it, as the audit (ADR 0003, "Test seams").
func count(t *testing.T, database, query string, args ...any) int {
	t.Helper()
	var n int
	if err := connect(t, database).QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// settings is the configuration file that Ansible would render for one instance.
type settings map[string]any

// defaults is a valid configuration that reaches the run's PostgreSQL and Kafka and the scenario's
// internal listener, with a database of the scenario's own.
func defaults(t *testing.T, edge *internalListener) settings {
	t.Helper()
	return settings{
		"revision": revision,
		"listen":   ":8443",
		"tls": map[string]any{
			"certificate": configDir + "/tls.crt",
			"key":         secretsDir + "/tls.key",
			"authority":   configDir + "/ca.crt",
		},
		"database": map[string]any{
			"url":           "postgres://" + databaseUser + "@" + postgresHost + ":5432/" + newDatabase(t) + "?sslmode=disable",
			"password_file": secretsDir + "/database-password",
		},
		"kafka":    map[string]any{"brokers": []string{kafkaHost + ":9092"}},
		"internal": map[string]any{"url": edge.url()},
	}
}

// set replaces the setting at a dotted path, such as "database.url". A nil value removes it.
func (s settings) set(path string, value any) settings {
	keys := strings.Split(path, ".")
	tree := map[string]any(s)
	for _, key := range keys[:len(keys)-1] {
		tree = tree[key].(map[string]any)
	}
	if value == nil {
		delete(tree, keys[len(keys)-1])
	} else {
		tree[keys[len(keys)-1]] = value
	}
	return s
}

// database is the name of the scenario's database, which the defaults created.
func (s settings) database() string {
	url := s["database"].(map[string]any)["url"].(string)
	name := url[strings.LastIndex(url, "/")+1:]
	return name[:strings.Index(name, "?")]
}

// instance is one running Organization Access container.
type instance struct {
	container *testcontainers.DockerContainer
}

// files are what the instance reads: its configuration, the certificates and its secrets.
func files(t *testing.T, s settings, omit ...string) []testcontainers.ContainerFile {
	t.Helper()
	config, err := yaml.Marshal(map[string]any(s))
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := env.ca.Issue(serverName, "localhost")
	if err != nil {
		t.Fatal(err)
	}
	all := map[string][]byte{
		configDir + "/config.yaml":        config,
		configDir + "/tls.crt":            certificate.PEM,
		secretsDir + "/tls.key":           certificate.KeyPEM,
		configDir + "/ca.crt":             env.ca.PEM,
		secretsDir + "/database-password": []byte(databasePassword + "\n"),
	}
	var out []testcontainers.ContainerFile
	for path, content := range all {
		if !slices.Contains(omit, path) {
			out = append(out, testcontainers.ContainerFile{Reader: bytes.NewReader(content), ContainerFilePath: path, FileMode: 0o644})
		}
	}
	return out
}

// start starts an instance with the settings, and waits until it is live.
func start(t *testing.T, s settings, omit ...string) *instance {
	t.Helper()
	return run(t, s, wait.ForHTTP("/livez").WithPort(listener).WithTLS(true, clientTLS()).
		WithStartupTimeout(30*time.Second), omit...)
}

// run starts an instance with the settings and waits as ready says.
func run(t *testing.T, s settings, ready wait.Strategy, omit ...string) *instance {
	t.Helper()
	c, err := testcontainers.Run(context.Background(), image,
		network.WithNetwork(nil, env.network),
		testcontainers.WithExposedPorts(listener),
		testcontainers.WithHostConfigModifier(func(hc *container.HostConfig) {
			hc.ExtraHosts = append(hc.ExtraHosts, hostGateway+":host-gateway")
		}),
		testcontainers.WithFiles(files(t, s, omit...)...),
		testcontainers.WithWaitStrategy(ready),
	)
	testcontainers.CleanupContainer(t, c)
	if err != nil {
		t.Fatalf("start Organization Access: %v\n%s", err, logsOf(c))
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Organization Access's log:\n%s", logsOf(c))
		}
	})
	return &instance{container: c}
}

func logsOf(c *testcontainers.DockerContainer) string {
	if c == nil {
		return ""
	}
	r, err := c.Logs(context.Background())
	if err != nil {
		return err.Error()
	}
	defer r.Close()
	out, _ := io.ReadAll(r)
	return string(out)
}

// clientTLS verifies the instance's certificate against the run's authority.
func clientTLS() *tls.Config {
	return &tls.Config{RootCAs: env.ca.Pool(), ServerName: serverName}
}

// endpoint is where this process reaches the instance.
func (n *instance) endpoint(t *testing.T) string {
	t.Helper()
	endpoint, err := n.container.PortEndpoint(context.Background(), listener, "https")
	if err != nil {
		t.Fatal(err)
	}
	return endpoint
}

// readiness is the body of GET /readyz, as the shared service library writes it.
type readiness struct {
	Ready  bool `json:"ready"`
	Checks []struct {
		Name     string `json:"name"`
		Required bool   `json:"required"`
		OK       bool   `json:"ok"`
	} `json:"checks"`
}

// check reports whether the named check passed, and fails the scenario if the answer lacks it.
func (r readiness) check(t *testing.T, name string) (ok, required bool) {
	t.Helper()
	for _, c := range r.Checks {
		if c.Name == name {
			return c.OK, c.Required
		}
	}
	t.Fatalf("the readiness answer has no check %q: %+v", name, r)
	return false, false
}

// readiness asks the instance once.
func (n *instance) readiness(t *testing.T) readiness {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: clientTLS()}}
	response, err := client.Get(n.endpoint(t) + "/readyz")
	if err != nil {
		t.Fatalf("GET /readyz: %v", err)
	}
	defer response.Body.Close()
	var answer readiness
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		t.Fatalf("GET /readyz: %v", err)
	}
	if (response.StatusCode == http.StatusOK) != answer.Ready {
		t.Fatalf("GET /readyz answered %d with ready %v", response.StatusCode, answer.Ready)
	}
	return answer
}

// eventually asks the instance until done holds for its readiness, for at most 30 seconds, and
// returns the last answer.
func (n *instance) eventually(t *testing.T, what string, done func(readiness) bool) readiness {
	t.Helper()
	return poll(t, 30*time.Second, 200*time.Millisecond, func() (readiness, bool) {
		answer := n.readiness(t)
		return answer, done(answer)
	}, func(last readiness) string {
		return fmt.Sprintf("%s: the last readiness answer was %+v", what, last)
	})
}

// stays asks the instance until d has passed, and returns the first answer that is ready, or the
// last one, so that an instance that becomes ready for a moment is caught.
func (n *instance) stays(t *testing.T, d time.Duration) readiness {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		answer := n.readiness(t)
		if answer.Ready || time.Now().After(deadline) {
			return answer
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// ready waits until the instance reports ready.
func (n *instance) ready(t *testing.T) readiness {
	t.Helper()
	return n.eventually(t, "the instance never became ready", func(r readiness) bool { return r.Ready })
}

// request is a call to Organization Access as Edge or a calling deployable makes it.
type request struct {
	method, path string
	// token is the bearer token, key the Idempotency-Key and body the JSON body, each when not empty.
	token, key, body string
}

// answer is Organization Access's answer to a request.
type answer struct {
	status      int
	contentType string
	body        []byte
}

// String describes the answer for the reader of a failure.
func (a answer) String() string {
	return fmt.Sprintf("%d %s %s", a.status, a.contentType, a.body)
}

// requestID is the X-Request-Id that every request carries, as Edge sets one.
const requestID = "scenario-request"

// call sends the request and reads the answer, within timeout.
func (n *instance) call(t *testing.T, r request) answer {
	t.Helper()
	return n.callWithin(t, r, 10*time.Second)
}

func (n *instance) callWithin(t *testing.T, r request, timeout time.Duration) answer {
	t.Helper()
	var body io.Reader
	if r.body != "" {
		body = strings.NewReader(r.body)
	}
	req, err := http.NewRequest(r.method, n.endpoint(t)+r.path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Request-Id", requestID)
	if r.body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if r.token != "" {
		req.Header.Set("Authorization", "Bearer "+r.token)
	}
	if r.key != "" {
		req.Header.Set("Idempotency-Key", r.key)
	}
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{TLSClientConfig: clientTLS()}}
	response, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", r.method, r.path, err)
	}
	defer response.Body.Close()
	content, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return answer{status: response.StatusCode, contentType: response.Header.Get("Content-Type"), body: content}
}

// problem is the one error body of ADR 0054.
type problem struct {
	Type          string `json:"type"`
	Title         string `json:"title"`
	Status        int    `json:"status"`
	Code          string `json:"code"`
	RequestID     string `json:"requestId"`
	CorrelationID string `json:"correlationId"`
}

// refused checks that the answer is the problem body with status and code, and returns it.
func (a answer) refused(t *testing.T, status int, code string) problem {
	t.Helper()
	var p problem
	if a.contentType != "application/problem+json" || json.Unmarshal(a.body, &p) != nil {
		t.Fatalf("the answer is not a problem body: %s", a)
	}
	if a.status != status || p.Status != status || p.Code != code {
		t.Fatalf("the answer is %s, want %d %s", a, status, code)
	}
	if p.Title == "" || p.RequestID != requestID || p.CorrelationID == "" {
		t.Errorf("the problem body lacks its title, its request ID or its correlation ID: %s", a)
	}
	return p
}

// decode reads the answer's JSON body into value, and fails the scenario unless status is the
// answer's.
func (a answer) decode(t *testing.T, status int, value any) {
	t.Helper()
	if a.status != status {
		t.Fatalf("the answer is %s, want %d", a, status)
	}
	if err := json.Unmarshal(a.body, value); err != nil {
		t.Fatalf("decode %s: %v", a, err)
	}
}
