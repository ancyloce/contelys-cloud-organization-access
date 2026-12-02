//go:build scenario

package scenario

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go/wait"
)

// Readiness means that the database can be read, the migrations are at the expected version and
// the key set is established (spec, "Deployment and operations"). Each takes the instance out of
// routing. Identity, Kafka, the outbox relay and the running jobs are reported, each as its own
// signal, and never do.
func TestAnInstanceWithItsDatabaseReportsReady(t *testing.T) {
	n := start(t, defaults(t, startInternalListener(t)))

	answer := n.ready(t)

	for _, name := range []string{"database", "migrations", "key_set"} {
		if ok, required := answer.check(t, name); !ok || !required {
			t.Errorf("check %s: ok %v, required %v; want a required check that passes", name, ok, required)
		}
	}
	for _, name := range []string{"identity", "kafka", "relay", "jobs"} {
		if _, required := answer.check(t, name); required {
			t.Errorf("signal %s is required; want a signal that leaves the instance in routing", name)
		}
	}
}

// An instance whose database cannot be reached is live and not ready.
func TestAnInstanceWithoutItsDatabaseIsNotReady(t *testing.T) {
	n := start(t, defaults(t, startInternalListener(t)).set("database.url", "postgres://"+databaseUser+"@absent:5432/organization_access?sslmode=disable"))

	answer := n.stays(t, 5*time.Second)

	if answer.Ready {
		t.Fatalf("ready without its database: %+v", answer)
	}
	if ok, _ := answer.check(t, "database"); ok {
		t.Errorf("the database check passed without a database")
	}
}

// An instance whose database is behind the migrations it embeds is not ready, and becomes ready once
// it could apply them. Here its role may not create tables until the test grants it.
func TestAnInstanceIsNotReadyWhileItsMigrationsAreBehind(t *testing.T) {
	s := defaults(t, startInternalListener(t))
	database := s.database()
	role := database + "_role"
	admin(t, database, "CREATE ROLE "+role+" LOGIN PASSWORD '"+databasePassword+"'")
	n := start(t, s.set("database.url", "postgres://"+role+"@"+postgresHost+":5432/"+database+"?sslmode=disable"))

	answer := n.stays(t, 5*time.Second)
	if answer.Ready {
		t.Fatalf("ready although its migrations cannot apply: %+v", answer)
	}
	if ok, _ := answer.check(t, "migrations"); ok {
		t.Fatalf("the migrations check passed before the migrations applied")
	}

	admin(t, database, "GRANT CREATE ON SCHEMA public TO "+role)

	if ok, _ := n.ready(t).check(t, "migrations"); !ok {
		t.Errorf("ready, but the migrations check fails")
	}
}

// An instance that has never established Identity's key set cannot verify a token, so it is not
// ready, and it becomes ready once Identity answers.
func TestAnInstanceWithoutTheKeySetIsNotReady(t *testing.T) {
	edge := startInternalListener(t)
	edge.identity.Stall(true)
	n := start(t, defaults(t, edge))

	answer := n.stays(t, 5*time.Second)
	if answer.Ready {
		t.Fatalf("ready without a key set: %+v", answer)
	}
	if ok, _ := answer.check(t, "key_set"); ok {
		t.Errorf("the key set check passed without a key set")
	}

	edge.identity.Stall(false)

	if ok, _ := n.ready(t).check(t, "key_set"); !ok {
		t.Errorf("ready, but the key set check fails")
	}
}

// A configuration that Organization Access refuses is never applied. At start, the instance exits
// with the reason in its log and never reports ready.
func TestAnInvalidConfigurationIsRefusedAtStart(t *testing.T) {
	edge := startInternalListener(t)
	for _, c := range []struct {
		name, path string
		value      any
		reason     string
	}{
		{"a database URL with a password", "database.url", "postgres://" + databaseUser + ":secret@" + postgresHost + ":5432/organization_access", "database.url"},
		{"an internal listener outside https", "internal.url", "http://" + hostGateway + ":1", "internal.url"},
		{"no Kafka", "kafka.brokers", nil, "kafka.brokers"},
		{"no listener", "listen", nil, "listen"},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := run(t, defaults(t, edge).set(c.path, c.value), wait.ForExit().WithExitTimeout(30*time.Second))
			state, err := n.container.State(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			log := logsOf(n.container)
			if state.ExitCode == 0 {
				t.Fatalf("exit code 0, want a refusal:\n%s", log)
			}
			if !strings.Contains(log, c.reason) {
				t.Errorf("the log does not name %s:\n%s", c.reason, log)
			}
			if strings.Contains(log, "secret") {
				t.Errorf("the log carries the password of the refused URL:\n%s", log)
			}
		})
	}
}
