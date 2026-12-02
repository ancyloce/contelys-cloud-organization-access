//go:build scenario

package scenario

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

// registerScope is built by ticket T07. A call that its workload token admits reaches it, and is
// answered as an operation that this version does not answer yet.
const registerScope = "/internal/v1/scopes/project/project-tokens"

// The fake Identity's internal tokens and workload tokens pass the shared service library's
// verification in Organization Access, and an altered one fails it. A deployable that presents an
// internal token where a workload token is due, or a workload token that does not permit the
// operation, is refused (O19).
func TestTheFakeIdentitysTokensPassVerificationAndAnAlteredOneFails(t *testing.T) {
	edge := startInternalListener(t)
	n := start(t, defaults(t, edge))
	n.ready(t)
	internal := edge.identity.Internal("principal-tokens", 1)

	if a := n.call(t, request{method: http.MethodGet, path: organizationsPath, token: internal}); a.status != http.StatusOK {
		t.Errorf("an internal token was answered %s, want 200", a)
	}
	n.call(t, request{method: http.MethodGet, path: organizationsPath, token: altered(internal)}).
		refused(t, http.StatusUnauthorized, "token_invalid")

	edge.identity.Grant("projects", "projects-secret", serverName, "registerScope")
	edge.identity.Grant("sites", "sites-secret", serverName, "lookUpInvitation")
	workload := edge.workloadToken(t, "projects", "projects-secret", serverName)

	n.call(t, request{method: http.MethodPut, path: registerScope, token: workload}).refused(t, http.StatusNotFound, "not_found")
	n.call(t, request{method: http.MethodPut, path: registerScope, token: altered(workload)}).
		refused(t, http.StatusUnauthorized, "token_invalid")
	n.call(t, request{method: http.MethodPut, path: registerScope, token: internal}).
		refused(t, http.StatusUnauthorized, "token_invalid")
	n.call(t, request{method: http.MethodPut, path: registerScope, token: edge.workloadToken(t, "sites", "sites-secret", serverName)}).
		refused(t, http.StatusForbidden, "operation_not_permitted")
}

// altered is token with one character of its signature changed.
func altered(token string) string {
	last := token[len(token)-2]
	replacement := byte('A')
	if last == 'A' {
		replacement = 'B'
	}
	return token[:len(token)-2] + string(replacement) + token[len(token)-1:]
}

// workloadToken asks the fake Identity, through Edge's internal listener, for the workload token
// that caller presents to target, as the shared service library's holder does.
func (l *internalListener) workloadToken(t *testing.T, caller, secret, target string) string {
	t.Helper()
	body, err := json.Marshal(map[string]string{"target": target})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, l.local()+"/identity/internal/v1/workload-tokens", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(caller, secret)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: env.ca.Pool(), ServerName: hostGateway},
	}}
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var issued struct {
		Token string `json:"token"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&issued) != nil || issued.Token == "" {
		t.Fatalf("the fake Identity answered %d for %s's workload token", response.StatusCode, caller)
	}
	return issued.Token
}
