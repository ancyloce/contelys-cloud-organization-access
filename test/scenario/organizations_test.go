//go:build scenario

package scenario

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	organizationEvents "github.com/ancyloce/contelys-cloud-organization-access/internal/infrastructure/events/gen"
)

const organizationsPath = "/api/organization-access/v1/organizations"

// membershipID is the pattern of the shared operation's PrincipalOrMembershipId (ADR 0068), which a
// membership identifier must fit.
var membershipID = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// organization is an organization as the contract answers it.
type organization struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

// roleAnswer is the answer of the role question.
type roleAnswer struct {
	Role             string    `json:"role"`
	Membership       *string   `json:"membership"`
	AuthorityVersion *int64    `json:"authorityVersion"`
	ValidUntil       time.Time `json:"validUntil"`
}

// creation asks the instance to create an organization named name for the principal of token.
func creation(token, key, name string) request {
	return request{method: http.MethodPost, path: organizationsPath, token: token, key: key, body: `{"name":"` + name + `"}`}
}

// create creates an organization for the principal of token and returns it.
func (n *instance) create(t *testing.T, token, name string) organization {
	t.Helper()
	var created organization
	n.call(t, creation(token, uuid.NewString(), name)).decode(t, http.StatusCreated, &created)
	return created
}

// list lists the organizations of the principal of token.
func (n *instance) list(t *testing.T, token string) []organization {
	t.Helper()
	var listed struct {
		Organizations []organization `json:"organizations"`
	}
	n.call(t, request{method: http.MethodGet, path: organizationsPath, token: token}).decode(t, http.StatusOK, &listed)
	return listed.Organizations
}

// role asks the role question about the principal of token on the organization.
func (n *instance) role(t *testing.T, token, organization string) answer {
	t.Helper()
	return n.call(t, request{method: http.MethodGet, path: "/internal/v1/role?kind=organization&scope=" + organization, token: token})
}

// O01: a signed-in principal creates an organization, and becomes its Owner, as the list and the
// role answer show. The audit record is written in the transaction of the change, and
// OrganizationCreated and MemberJoined reach the topic, keyed by the organization's identifier,
// each with a ce_id.
func TestASignedInPrincipalCreatesAnOrganization(t *testing.T) {
	edge := startInternalListener(t)
	s := defaults(t, edge)
	n := start(t, s)
	n.ready(t)

	token := edge.identity.Internal("principal-o01", 1)
	created := n.create(t, token, "Acme")

	if created.ID == "" || created.Name != "Acme" || created.Role != "owner" {
		t.Fatalf("created %+v, want Acme with the role owner", created)
	}
	if listed := n.list(t, token); len(listed) != 1 || listed[0] != created {
		t.Errorf("the creator's organizations are %+v, want %+v alone", listed, created)
	}
	var role roleAnswer
	n.role(t, token, created.ID).decode(t, http.StatusOK, &role)
	if role.Role != "owner" || role.Membership == nil {
		t.Errorf("the creator's role answer is %+v, want owner with a membership", role)
	}
	query := "SELECT count(*) FROM audit WHERE organization_id = $1 AND actor_principal = 'principal-o01' AND action = 'organization_created'"
	if got := count(t, s.database(), query, created.ID); got != 1 {
		t.Errorf("%d audit records of the creation, want 1", got)
	}

	events := readEvents(t, created.ID)
	organizationCreated, ok := events["contelys.organization_access.v1.OrganizationCreated"]
	if !ok {
		t.Fatalf("no OrganizationCreated for %s: %+v", created.ID, events)
	}
	if got := organizationCreated.message.(*organizationEvents.OrganizationCreated).GetOrganizationId(); got != created.ID {
		t.Errorf("OrganizationCreated names %q, want %q", got, created.ID)
	}
	memberJoined, ok := events["contelys.organization_access.v1.MemberJoined"]
	if !ok {
		t.Fatalf("no MemberJoined for %s: %+v", created.ID, events)
	}
	joined := memberJoined.message.(*organizationEvents.MemberJoined)
	if joined.GetPrincipalId() != "principal-o01" || joined.GetAuthorityVersion() != 1 || joined.GetRevision() != 1 {
		t.Errorf("MemberJoined is %v, want principal-o01 at authority version 1 and revision 1", joined)
	}
	for kind, event := range events {
		if event.id == "" || event.source != serverName {
			t.Errorf("%s carries ce_id %q and ce_source %q", kind, event.id, event.source)
		}
	}
}

// Listing organizations shows each of the caller's organizations with the caller's role, and no
// other.
func TestListingShowsEachOfTheCallersOrganizationsAndNoOther(t *testing.T) {
	edge := startInternalListener(t)
	n := start(t, defaults(t, edge))
	n.ready(t)
	alice, bob := edge.identity.Internal("principal-alice", 1), edge.identity.Internal("principal-bob", 1)
	first, second := n.create(t, alice, "First"), n.create(t, alice, "Second")
	other := n.create(t, bob, "Other")

	listed := n.list(t, alice)

	want := map[string]organization{first.ID: first, second.ID: second}
	if len(listed) != len(want) {
		t.Fatalf("alice's organizations are %+v, want %+v", listed, want)
	}
	for _, o := range listed {
		if o != want[o.ID] {
			t.Errorf("alice's list holds %+v, want one of %+v", o, want)
		}
	}
	if bobs := n.list(t, bob); len(bobs) != 1 || bobs[0] != other {
		t.Errorf("bob's organizations are %+v, want %+v alone", bobs, other)
	}
}

// The role answer about the creator on the organization is Owner, with a membership identifier
// that fits the shared operation's PrincipalOrMembershipId, the authority version and a validity
// of 60 seconds. The answer about any other principal is none, as an answer and not as an error.
func TestTheRoleQuestionAnswersTheCreatorAndAnyOtherPrincipal(t *testing.T) {
	edge := startInternalListener(t)
	n := start(t, defaults(t, edge))
	n.ready(t)
	creator := edge.identity.Internal("principal-creator", 1)
	created := n.create(t, creator, "Acme")

	var owner roleAnswer
	asked := time.Now()
	n.role(t, creator, created.ID).decode(t, http.StatusOK, &owner)

	if owner.Role != "owner" {
		t.Errorf("the creator's role is %q, want owner", owner.Role)
	}
	if owner.Membership == nil || !membershipID.MatchString(*owner.Membership) {
		t.Errorf("the creator's membership is %v, want an identifier that fits %s", owner.Membership, membershipID)
	}
	if owner.AuthorityVersion == nil || *owner.AuthorityVersion != 1 {
		t.Errorf("the creator's authority version is %v, want 1", owner.AuthorityVersion)
	}
	if validity := owner.ValidUntil.Sub(asked); validity < 55*time.Second || validity > 65*time.Second {
		t.Errorf("the answer is valid for %s, want 60 seconds", validity)
	}

	var stranger roleAnswer
	n.role(t, edge.identity.Internal("principal-stranger", 1), created.ID).decode(t, http.StatusOK, &stranger)

	if stranger.Role != "none" || stranger.Membership != nil || stranger.AuthorityVersion != nil {
		t.Errorf("the stranger's answer is %+v, want none without a membership", stranger)
	}
}

// The role question refuses what its contract does not allow: a kind of scope that does not exist,
// a scope identifier outside the pattern of ScopeId, 1 to 64 letters, digits and hyphens, and a
// principal named by a caller with an internal token, who can ask only about itself.
func TestTheRoleQuestionRefusesWhatItsContractDoesNotAllow(t *testing.T) {
	edge := startInternalListener(t)
	n := start(t, defaults(t, edge))
	n.ready(t)
	token := edge.identity.Internal("principal-asker", 1)
	created := n.create(t, token, "Acme")

	n.call(t, request{method: http.MethodGet, path: "/internal/v1/role?kind=galaxy&scope=" + created.ID, token: token}).
		refused(t, http.StatusBadRequest, "invalid_request")
	for _, scope := range []string{"", strings.Repeat("a", 65), "acme_1"} {
		n.call(t, request{method: http.MethodGet, path: "/internal/v1/role?kind=organization&scope=" + scope, token: token}).
			refused(t, http.StatusBadRequest, "invalid_request")
	}
	var longest roleAnswer
	n.role(t, token, strings.Repeat("a", 64)).decode(t, http.StatusOK, &longest)
	if longest.Role != "none" {
		t.Errorf("the answer about a scope of 64 characters is %q, want none", longest.Role)
	}
	n.call(t, request{method: http.MethodGet, path: "/internal/v1/role?kind=organization&scope=" + created.ID + "&principal=principal-asker", token: token}).
		refused(t, http.StatusBadRequest, "invalid_request")
}

// O22 and the four answers of ADR 0062: a creation without a key, or with a key that is not a UUID,
// is refused; a repeat with the same key and body gets the first answer and creates nothing more;
// the same key with another body is refused; and a repeat while the first request runs is refused.
func TestCreatingAnOrganizationGivesTheFourAnswersOfIdempotency(t *testing.T) {
	edge := startInternalListener(t)
	s := defaults(t, edge)
	n := start(t, s)
	n.ready(t)
	token := edge.identity.Internal("principal-o22", 1)
	database := s.database()

	n.call(t, creation(token, "", "Acme")).refused(t, http.StatusBadRequest, "idempotency_key_missing")
	n.call(t, creation(token, "not-a-uuid", "Acme")).refused(t, http.StatusBadRequest, "invalid_request")

	key := uuid.NewString()
	first := n.call(t, creation(token, key, "Acme"))
	repeat := n.call(t, creation(token, key, "Acme"))
	if first.status != http.StatusCreated || repeat.status != first.status || string(repeat.body) != string(first.body) {
		t.Fatalf("the repeat answered %s, want the first answer %s", repeat, first)
	}
	if listed := n.list(t, token); len(listed) != 1 {
		t.Errorf("the caller has the organizations %+v after a repeat, want one", listed)
	}
	n.call(t, creation(token, key, "Other")).refused(t, http.StatusUnprocessableEntity, "idempotency_key_reused")

	// A transaction that holds the table of organizations keeps a creation waiting inside its own
	// transaction, which holds its key, until the scenario lets it go.
	ctx := context.Background()
	holder := connect(t, database)
	hold, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold.Exec(ctx, "LOCK TABLE organization IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	waiting := connect(t, database)
	held := uuid.NewString()
	var running sync.WaitGroup
	var firstOfHeld answer
	running.Go(func() { firstOfHeld = n.callWithin(t, creation(token, held, "Held"), 30*time.Second) })
	poll(t, 10*time.Second, 50*time.Millisecond, func() (int, bool) {
		var blocked int
		_ = waiting.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname = $1 AND wait_event_type = 'Lock'", database).Scan(&blocked)
		return blocked, blocked > 0
	}, func(int) string { return "the first creation never waited for the table" })

	n.call(t, creation(token, held, "Held")).refused(t, http.StatusConflict, "idempotency_key_in_progress")

	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	running.Wait()
	if firstOfHeld.status != http.StatusCreated {
		t.Errorf("the creation that waited answered %s, want 201", firstOfHeld)
	}
}

// O20: with its database unreadable, Organization Access is not ready, and the role question and
// the routes are answered 503 unavailable, so that callers refuse protected writes.
func TestWithItsDatabaseUnreadableOrganizationAccessAnswersUnavailable(t *testing.T) {
	edge := startInternalListener(t)
	s := defaults(t, edge)
	n := start(t, s)
	n.ready(t)
	token := edge.identity.Internal("principal-o20", 1)
	created := n.create(t, token, "Acme")

	database := s.database()
	admin(t, databaseUser, "ALTER DATABASE "+database+" ALLOW_CONNECTIONS false")
	admin(t, databaseUser, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1", database)

	n.eventually(t, "the instance stayed ready without its database", func(r readiness) bool {
		ok, _ := r.check(t, "database")
		return !r.Ready && !ok
	})
	for name, r := range map[string]request{
		"the list":          {method: http.MethodGet, path: organizationsPath, token: token},
		"a creation":        creation(token, uuid.NewString(), "Other"),
		"the role question": {method: http.MethodGet, path: "/internal/v1/role?kind=organization&scope=" + created.ID, token: token},
	} {
		t.Run(name, func(t *testing.T) {
			n.call(t, r).refused(t, http.StatusServiceUnavailable, "unavailable")
		})
	}
}

// event is one event on Organization Access's topic.
type event struct {
	id, source string
	message    proto.Message
}

// readEvents reads the topic from its start until it has found one OrganizationCreated and one
// MemberJoined keyed by organization, and returns the events of that key by their ce_type.
func readEvents(t *testing.T, organization string) map[string]event {
	t.Helper()
	consumer, err := kgo.NewClient(kgo.SeedBrokers(env.kafkaBrokers), kgo.ConsumeTopics(topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer consumer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	found := map[string]event{}
	for len(found) < 2 {
		fetches := consumer.PollFetches(ctx)
		if ctx.Err() != nil {
			t.Fatalf("the events of %s did not arrive; found %+v", organization, found)
		}
		if err := fetches.Err0(); err != nil {
			t.Fatal(err)
		}
		fetches.EachRecord(func(record *kgo.Record) {
			if string(record.Key) != organization {
				return
			}
			headers := map[string]string{}
			for _, h := range record.Headers {
				headers[h.Key] = string(h.Value)
			}
			var message proto.Message
			switch headers["ce_type"] {
			case "contelys.organization_access.v1.OrganizationCreated":
				message = &organizationEvents.OrganizationCreated{}
			case "contelys.organization_access.v1.MemberJoined":
				message = &organizationEvents.MemberJoined{}
			default:
				t.Errorf("an event of an unknown type %q for %s", headers["ce_type"], organization)
				return
			}
			if err := proto.Unmarshal(record.Value, message); err != nil {
				t.Errorf("decode %s: %v", headers["ce_type"], err)
				return
			}
			if _, twice := found[headers["ce_type"]]; twice {
				t.Errorf("a second %s for %s", headers["ce_type"], organization)
			}
			found[headers["ce_type"]] = event{id: headers["ce_id"], source: headers["ce_source"], message: message}
		})
	}
	return found
}
