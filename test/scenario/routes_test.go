//go:build scenario

package scenario

import (
	"net/http"
	"testing"
)

// Edge forwards every method and path under Organization Access's routes, also pairs that no
// operation answers, and operations that later tickets build. Organization Access answers each of
// them itself, with the one problem body of ADR 0054, whose code keeps one title.
func TestAMethodAndPathThatNoOperationAnswersGetTheProblemBody(t *testing.T) {
	edge := startInternalListener(t)
	n := start(t, defaults(t, edge))
	n.ready(t)
	token := edge.identity.Internal("principal-routes", 1)

	titles := map[string]bool{}
	for _, r := range []request{
		{method: http.MethodGet, path: organizationsPath + "/an-organization", token: token},
		{method: http.MethodDelete, path: organizationsPath, token: token},
		{method: http.MethodGet, path: "/api/organization-access/v1/elsewhere"},
		{method: http.MethodGet, path: organizationsPath + "/an-organization/members", token: token},
	} {
		titles[n.call(t, r).refused(t, http.StatusNotFound, "not_found").Title] = true
	}
	if len(titles) != 1 {
		t.Errorf("the code not_found has the titles %v, want one", titles)
	}
}
