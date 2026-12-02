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
	edge.identity.Stall(true)
	edge.identity.Rotate()
	call := request{method: http.MethodGet, path: organizationsPath, token: edge.identity.Internal("principal-deadline", 1)}
	type timed struct {
		answer answer
		took   time.Duration
	}

	// Organization Access fetched the key set to become ready. For a second after a fetch ends, the
	// shared service library refuses a token with an unknown key as token_invalid without fetching
	// again, so that invented keys cannot flood Identity. The first call after that second makes it
	// fetch, and waits on Identity, which never answers.
	refetching := poll(t, 10*time.Second, 100*time.Millisecond, func() (timed, bool) {
		began := time.Now()
		c := timed{answer: n.callWithin(t, call, time.Minute)}
		c.took = time.Since(began)
		if c.answer.status == http.StatusUnauthorized {
			c.answer.refused(t, http.StatusUnauthorized, "token_invalid")
			return c, false
		}
		return c, true
	}, func(last timed) string {
		return fmt.Sprintf("Organization Access never fetched the key set again: the last answer was %s", last.answer)
	})

	// The call waited on Identity, unlike the 503 that the library gives at once for a second after
	// a failed fetch, and was refused once the fetch's deadline had passed.
	refetching.answer.refused(t, http.StatusServiceUnavailable, "unavailable")
	if refetching.took < time.Second || refetching.took > 6*time.Second {
		t.Errorf("the call that fetched the key set was refused after %s, want after it waited on Identity until its deadline", refetching.took)
	}

	// Once Identity answers again, the library fetches the key set with the rotated key, and the
	// token that it signs is accepted.
	edge.identity.Stall(false)
	poll(t, 10*time.Second, 100*time.Millisecond, func() (answer, bool) {
		a := n.callWithin(t, call, time.Minute)
		return a, a.status == http.StatusOK
	}, func(last answer) string {
		return fmt.Sprintf("the token signed with the rotated key was never accepted: the last answer was %s", last)
	})
}
