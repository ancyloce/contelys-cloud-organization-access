//go:build scenario

// Package identity is the scenarios' fake of Identity, on the server interface generated from
// Identity's contract into gen/ (Organization Access ADR 0003, "Test seams"). It signs internal
// tokens and workload tokens with one Ed25519 key, which its key set publishes, issues workload
// tokens to the callers that a scenario grants them, and answers the principal lookup from the
// principals that a scenario gives it.
package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/ancyloce/contelys-cloud-organization-access/test/scenario/identity/gen"
)

const (
	issuer = "urn:contelys:identity"
	// internalAudience is the audience of every internal token.
	internalAudience = "urn:contelys:domain-services"
	// workloadLifetime is the provisional lifetime of a workload token in Identity's contract.
	workloadLifetime = 5 * time.Minute
)

// Fake is a fake Identity.
type Fake struct {
	mu sync.Mutex
	// key signs every token, and its key set publishes it under kid.
	key        ed25519.PrivateKey
	kid        string
	rotations  int
	grants     map[string]grant
	principals map[string]gen.FoundPrincipal
	stalled    bool
}

// grant is what one calling deployable may have workload tokens for: its secret, and for each
// target the operations that the target's access file permits it.
type grant struct {
	secret     string
	operations map[string][]string
}

// New returns a fake with a key of its own, which knows no principal and grants no caller.
func New() *Fake {
	f := &Fake{grants: map[string]grant{}, principals: map[string]gen.FoundPrincipal{}}
	f.Rotate()
	return f
}

// Rotate replaces the fake's key with a new one under a new kid, as Identity's rotation does. A
// verifier that holds only the old key must fetch the key set again for a token signed after it.
func (f *Fake) Rotate() {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rotations++
	f.key, f.kid = key, fmt.Sprintf("scenario-key-%d", f.rotations)
}

// Handler serves the fake's operations at the paths of Identity's contract.
func (f *Fake) Handler() http.Handler {
	return gen.Handler(f)
}

// Internal returns the internal token that Identity signs for Edge about principal, which lives a
// minute.
func (f *Fake) Internal(principal string, authorityVersion int64) string {
	now := time.Now()
	return f.sign("internal+jwt", map[string]any{
		"iss": issuer, "aud": internalAudience, "sub": principal, "sid": "scenario-session",
		"authority_version": authorityVersion, "iat": now.Unix(), "exp": now.Add(time.Minute).Unix(),
	})
}

// Grant lets caller, presenting secret, have workload tokens for target that permit operations,
// as target's access file would.
func (f *Fake) Grant(caller, secret, target string, operations ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	g, ok := f.grants[caller]
	if !ok {
		g = grant{secret: secret, operations: map[string][]string{}}
	}
	g.operations[target] = operations
	f.grants[caller] = g
}

// Know makes the fake answer a lookup of the principal's identifier with it.
func (f *Fake) Know(principal gen.FoundPrincipal) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.principals[principal.Id] = principal
}

// Stall makes the key set answer nothing until the caller gives the request up, so that only the
// caller's deadline ends the call.
func (f *Fake) Stall(stalled bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stalled = stalled
}

// GetKeys serves the key set, which holds the fake's one key.
func (f *Fake) GetKeys(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	stalled, key, kid := f.stalled, f.key, f.kid
	f.mu.Unlock()
	if stalled {
		<-r.Context().Done()
		return
	}
	public := key.Public().(ed25519.PublicKey)
	answer(w, http.StatusOK, gen.JsonWebKeySet{Keys: []gen.Ed25519Key{{
		Alg: gen.EdDSA, Crv: gen.Ed25519, Kty: gen.OKP, Use: gen.Sig, Kid: kid,
		X: base64.RawURLEncoding.EncodeToString(public),
	}}})
}

// IssueWorkloadToken issues a workload token for the target to a caller that presents its secret
// and has a grant for the target.
func (f *Fake) IssueWorkloadToken(w http.ResponseWriter, r *http.Request) {
	var request gen.IssueWorkloadTokenJSONRequestBody
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Target == "" {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	caller, secret, _ := r.BasicAuth()
	f.mu.Lock()
	g, known := f.grants[caller]
	operations, granted := g.operations[request.Target]
	f.mu.Unlock()
	switch {
	case !known || g.secret != secret:
		http.Error(w, "credentials invalid", http.StatusUnauthorized)
		return
	case !granted:
		http.Error(w, "target not permitted", http.StatusForbidden)
		return
	}
	now := time.Now()
	expiry := now.Add(workloadLifetime)
	answer(w, http.StatusOK, gen.WorkloadToken{ExpiresAt: expiry.UTC(), Token: f.sign("workload+jwt", map[string]any{
		"iss": issuer, "sub": "urn:contelys:" + caller, "aud": "urn:contelys:" + request.Target,
		"operations": operations, "iat": now.Unix(), "exp": expiry.Unix(),
	})})
}

// LookUpPrincipals answers each known principal, and lists the others as unknown.
func (f *Fake) LookUpPrincipals(w http.ResponseWriter, r *http.Request) {
	var request gen.LookUpPrincipalsJSONRequestBody
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Principals) == 0 {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	result := gen.PrincipalLookupResult{Principals: []gen.FoundPrincipal{}, Unknown: []gen.PrincipalId{}}
	f.mu.Lock()
	for _, id := range request.Principals {
		if principal, ok := f.principals[id]; ok {
			result.Principals = append(result.Principals, principal)
		} else {
			result.Unknown = append(result.Unknown, id)
		}
	}
	f.mu.Unlock()
	answer(w, http.StatusOK, result)
}

// sign signs claims as a JWT of the type typ with the fake's key.
func (f *Fake) sign(typ string, claims map[string]any) string {
	f.mu.Lock()
	key, kid := f.key, f.kid
	f.mu.Unlock()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.EdDSA, Key: jose.JSONWebKey{Key: key, KeyID: kid}},
		(&jose.SignerOptions{}).WithType(jose.ContentType(typ)))
	if err != nil {
		panic(err)
	}
	token, err := jwt.Signed(signer).Claims(claims).Serialize()
	if err != nil {
		panic(err)
	}
	return token
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
