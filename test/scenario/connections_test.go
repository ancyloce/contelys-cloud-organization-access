//go:build scenario

package scenario

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// An instance opens at most 10 connections to its database, the provisional budget of ADR 0036,
// whatever its database URL asks for and however many requests arrive together. A transaction
// that holds the table of organizations keeps each creation waiting on its connection, so more
// creations at once than the budget fill the pool, and each is answered once the table is free.
func TestAnInstanceKeepsToTenDatabaseConnections(t *testing.T) {
	const budget, together = 10, 16
	ctx := context.Background()
	edge := startInternalListener(t)
	s := defaults(t, edge)
	database := s.database()
	// The instance connects as a role of its own, so that its connections can be counted apart
	// from this process's.
	role := database + "_role"
	admin(t, database, "CREATE ROLE "+role+" LOGIN PASSWORD '"+databasePassword+"'")
	admin(t, database, "ALTER DATABASE "+database+" OWNER TO "+role)
	n := start(t, s.set("database.url", "postgres://"+role+"@"+postgresHost+":5432/"+database+"?sslmode=disable&pool_max_conns=50"))
	n.ready(t)
	token := edge.identity.Internal("principal-connections", 1)
	n.create(t, token, "First")

	holder := connect(t, database)
	hold, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold.Exec(ctx, "LOCK TABLE organization IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	var waiting sync.WaitGroup
	// The creations end before the scenario does, also when it fails.
	defer waiting.Wait()
	defer func() { _ = hold.Rollback(ctx) }()
	watcher := connect(t, database)
	held := func() int {
		var connections int
		if err := watcher.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname = $1 AND usename = $2",
			database, role).Scan(&connections); err != nil {
			t.Fatal(err)
		}
		return connections
	}

	answers := make([]answer, together)
	for i := range together {
		waiting.Go(func() {
			answers[i] = n.callWithin(t, creation(token, uuid.NewString(), fmt.Sprintf("Organization %d", i)), time.Minute)
		})
	}
	most := 0
	deadline := time.Now().Add(5 * time.Second)
	for most < budget && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		most = max(most, held())
	}
	// The creations that found no connection keep asking for one: for half a second more, none is
	// opened beyond the budget.
	for range 10 {
		time.Sleep(50 * time.Millisecond)
		most = max(most, held())
	}
	if most != budget {
		t.Errorf("the instance held %d connections under %d creations at once, want its budget of %d", most, together, budget)
	}

	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	waiting.Wait()
	for i, a := range answers {
		if a.status != http.StatusCreated {
			t.Errorf("creation %d, which waited for a connection, answered %s, want 201", i+1, a)
		}
	}
}

// A call that Organization Access makes through Edge's internal listener has a deadline. After
// Identity rotated its key, a token signed with the new key makes Organization Access fetch the key
// set; while Identity never answers, the request is refused once the fetch's deadline has passed,
// instead of waiting. The shared service library bounds that fetch at 2 seconds, within the
// 5 seconds that bound every call of Organization Access's.
func TestACallPastItsDeadlineFailsAtOnce(t *testing.T) {
	edge := startInternalListener(t)
	n := start(t, defaults(t, edge))
	n.ready(t)
	// Identity rotates its key well after Organization Access fetched the key set to become ready:
	// within a second of a fetch, the shared service library refuses a token with an unknown key
	// without fetching again, so that invented keys cannot flood Identity.
	time.Sleep(1500 * time.Millisecond)
	edge.identity.Stall(true)
	edge.identity.Rotate()

	began := time.Now()
	n.callWithin(t, request{method: http.MethodGet, path: organizationsPath, token: edge.identity.Internal("principal-deadline", 1)}, time.Minute).
		refused(t, http.StatusServiceUnavailable, "unavailable")

	if took := time.Since(began); took > 6*time.Second {
		t.Errorf("the request was refused after %s, want once the call's deadline has passed", took)
	}
}
