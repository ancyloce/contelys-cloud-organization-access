// Package postgres holds Organization Access's stores over its PostgreSQL database (ADR 0036): the
// pool, the migrations that the binary embeds, and the queries that sqlc generates into gen/.
package postgres

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/ancyloce/contelys-cloud-libs-service/idempotency"
	"github.com/ancyloce/contelys-cloud-libs-service/jobqueue"
	"github.com/ancyloce/contelys-cloud-libs-service/outbox"

	"github.com/ancyloce/contelys-cloud-organization-access/internal/infrastructure/postgres/gen"
)

//go:embed migrations/*.sql
var migrations embed.FS

// budget is the most connections that one instance opens (ADR 0036), whatever the database URL
// asks for. River takes listener of them out of the pool for its LISTEN, which it hijacks from the
// pool, so the pool holds the rest.
const (
	budget   = 10
	listener = 1
)

// Open returns a pool of the database at url, which CheckURL has accepted. Every new connection
// reads the password from passwordFile (ADR 0020), so the instance starts without its database or
// its password, and reports not ready until it can connect. The pool connects lazily.
func Open(ctx context.Context, url, passwordFile string) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, errors.New("database.url is not a PostgreSQL URL")
	}
	config.MaxConns = budget - listener
	config.BeforeConnect = func(_ context.Context, conn *pgx.ConnConfig) error {
		password, err := os.ReadFile(passwordFile)
		if err != nil {
			return fmt.Errorf("postgres: the database password: %w", err)
		}
		conn.Password = strings.TrimSpace(string(password))
		return nil
	}
	return pgxpool.NewWithConfig(ctx, config)
}

// CheckURL refuses a database URL that is not one, or that holds a password, which reaches the
// instance as a file instead. Its error never repeats the URL.
func CheckURL(url string) error {
	config, err := pgxpool.ParseConfig(url)
	if err != nil {
		return errors.New("database.url is not a PostgreSQL URL")
	}
	if config.ConnConfig.Password != "" {
		return errors.New("database.url holds a password, which belongs in database.password_file")
	}
	return nil
}

// Database is Organization Access's database: its migrations and its stores.
type Database struct {
	pool    *pgxpool.Pool
	queries *gen.Queries
	// versions answers the readiness check on Organization Access's migrations, and migrated holds
	// once they and the shared service library's migrations applied in this process.
	versions *goose.Provider
	migrated atomic.Bool
}

// library are the migrations of the shared service library's tables in the database: the outbox,
// the idempotency store and River's tables.
var library = []func(context.Context, *pgxpool.Pool) error{outbox.Migrate, idempotency.Migrate, jobqueue.Migrate}

// New returns the database in pool. Its migrations run under goose's own version table and
// advisory lock, apart from the tables that the shared service library migrates.
func New(pool *pgxpool.Pool) (*Database, error) {
	d := &Database{pool: pool, queries: gen.New(pool)}
	var err error
	d.versions, err = d.provider()
	return d, err
}

// provider is a goose provider of the embedded migrations. A provider tries to create its version
// table only once, so each attempt to migrate needs a new one.
func (d *Database) provider() (*goose.Provider, error) {
	files, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return nil, err
	}
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return nil, err
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, stdlib.OpenDBFromPool(d.pool), files, goose.WithSessionLocker(locker))
	if err != nil {
		return nil, fmt.Errorf("postgres: %w", err)
	}
	return provider, nil
}

// Migrate applies the migrations that the database lacks, then the library's migrations, and
// tries all of them again after each wait until they apply or ctx ends. Instances that start
// together migrate one at a time, under goose's advisory locks. It hands each failure to report,
// and reports whether every migration applied.
func (d *Database) Migrate(ctx context.Context, wait time.Duration, report func(error)) bool {
	for {
		err := d.migrate(ctx)
		if err == nil {
			d.migrated.Store(true)
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		report(fmt.Errorf("postgres: migrations: %w", err))
		select {
		case <-ctx.Done():
			return false
		case <-time.After(wait):
		}
	}
}

// migrate applies Organization Access's migrations once, and then each of the library's.
func (d *Database) migrate(ctx context.Context) error {
	provider, err := d.provider()
	if err != nil {
		return err
	}
	_, err = provider.Up(ctx)
	_ = provider.Close()
	if err != nil {
		return err
	}
	for _, m := range library {
		if err := m(ctx, d.pool); err != nil {
			return err
		}
	}
	return nil
}

// Readable reports whether the database can be read.
func (d *Database) Readable(ctx context.Context) error {
	_, err := d.queries.ReadinessProbe(ctx)
	return err
}

// Migrated reports whether the library's migrations applied in this process, and whether the
// database holds every migration of Organization Access's that this binary embeds. A newer
// instance's migrations, which only expand the schema, leave an older instance ready.
func (d *Database) Migrated(ctx context.Context) error {
	if !d.migrated.Load() {
		return errors.New("postgres: the migrations have not applied yet")
	}
	current, target, err := d.versions.GetVersions(ctx)
	if err != nil {
		return fmt.Errorf("postgres: migrations: %w", err)
	}
	if current < target {
		return fmt.Errorf("postgres: the database is at migration %d of %d", current, target)
	}
	return nil
}
