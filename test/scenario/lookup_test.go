//go:build scenario

package scenario

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/ancyloce/contelys-cloud-organization-access/test/scenario/identity/gen"
)

// The fake Identity answers lookUpPrincipals through Edge's internal listener: each principal that
// a scenario gave it, with its name, and each other identifier as unknown, each exactly once, as
// Identity's contract gives the lookup's answer. Ticket T11 lists members with their names through
// it.
func TestTheFakeIdentityLooksUpThePrincipalsThatItKnows(t *testing.T) {
	edge := startInternalListener(t)
	name := "Ada"
	edge.identity.Know(gen.FoundPrincipal{Id: "principal-known", Name: &name, State: gen.Active})

	body, err := json.Marshal(gen.PrincipalLookup{Principals: []gen.PrincipalId{"principal-known", "principal-unknown"}})
	if err != nil {
		t.Fatal(err)
	}
	response, err := edge.client().Post(edge.local()+"/identity/internal/v1/principal-lookups", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var result gen.PrincipalLookupResult
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&result) != nil {
		t.Fatalf("the lookup was answered %d, want 200 with a lookup result", response.StatusCode)
	}

	found := result.Principals
	if len(found) != 1 || found[0].Id != "principal-known" || found[0].State != gen.Active || found[0].Name == nil || *found[0].Name != name {
		t.Errorf("the principals found are %+v, want principal-known, active and named %s", found, name)
	}
	if !slices.Equal(result.Unknown, []gen.PrincipalId{"principal-unknown"}) {
		t.Errorf("the unknown identifiers are %v, want [principal-unknown]", result.Unknown)
	}
}
