// Package httpapi is Organization Access's HTTP interface: the external routes and the internal
// operations of its contract, on the server stubs generated into gen/, and the shared service
// library's liveness and readiness endpoints.
package httpapi

import (
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/ancyloce/contelys-cloud-libs-service/health"
	"github.com/ancyloce/contelys-cloud-libs-service/telemetry"
	"github.com/ancyloce/contelys-cloud-libs-service/tokens"

	"github.com/ancyloce/contelys-cloud-organization-access/internal/application/answers"
	"github.com/ancyloce/contelys-cloud-organization-access/internal/application/organizations"
	"github.com/ancyloce/contelys-cloud-organization-access/internal/interfaces/httpapi/gen"
)

// Options are what the interface needs from the composition root.
type Options struct {
	// Applied returns the revision and the digest of the configuration in force, and Checks are
	// the checks and signals of readiness.
	Applied func() (revision, digest string)
	Checks  []health.Check
	// Verifier admits each call by its internal token or workload token.
	Verifier *tokens.Verifier
	// Idempotent guards an operation that takes an Idempotency-Key with the shared service
	// library's idempotency store (ADR 0062).
	Idempotent    func(operation string, next http.Handler) http.Handler
	Organizations *organizations.Service
	Answers       *answers.Service
}

// workload lists, by route, the operations that a deployable calls with no user, with the
// operationId that its workload token must permit. Every other operation takes an internal token,
// as the contract's security gives it. New refuses a route here or in keyed that no generated
// route has, so that a path changed in the contract cannot drop an admission silently.
var workload = map[string]string{
	"PUT /internal/v1/scopes/{kind}/{scope}":    "registerScope",
	"GET /internal/v1/invitations/{invitation}": "lookUpInvitation",
}

// keyed lists, by route, the built operations that take an Idempotency-Key. The key is checked
// before the generated stubs bind the request, which would answer a missing key as invalid_request.
var keyed = map[string]string{
	"POST /api/organization-access/v1/organizations": "createOrganization",
}

// router registers each generated route behind its admission. Edge forwards every method and path
// under Organization Access's routes, so any pair that no operation answers gets the problem body.
type router struct {
	mux        *http.ServeMux
	verifier   *tokens.Verifier
	idempotent func(string, http.Handler) http.Handler
	// generated holds the pattern of each route that the generated stubs registered.
	generated map[string]bool
}

// New returns the interface's handler, or an error naming each route of workload or keyed that the
// generated stubs do not have.
func New(o Options) (http.Handler, error) {
	r := &router{mux: http.NewServeMux(), verifier: o.Verifier, idempotent: o.Idempotent, generated: map[string]bool{}}
	probes := health.Handler(o.Applied, o.Checks...)
	for _, path := range []string{"/livez", "/readyz", "/revision"} {
		r.mux.Handle("GET "+path, probes)
	}
	gen.HandlerWithOptions(&operations{organizations: o.Organizations, answers: o.Answers},
		gen.StdHTTPServerOptions{BaseRouter: r, ErrorHandlerFunc: invalidParameter})
	r.mux.HandleFunc("/", notFound)
	var missing []string
	for _, admitted := range []map[string]string{workload, keyed} {
		for _, pattern := range slices.Sorted(maps.Keys(admitted)) {
			if !r.generated[pattern] {
				missing = append(missing, pattern)
			}
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("httpapi: the generated stubs have no route %q", missing)
	}
	return r, nil
}

func (r *router) ServeHTTP(w http.ResponseWriter, req *http.Request) { r.mux.ServeHTTP(w, req) }

// HandleFunc registers one generated route behind its admission: the idempotency key first when it
// takes one, inside the verification of its token.
func (r *router) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	r.generated[pattern] = true
	var h http.Handler = http.HandlerFunc(handler)
	if operation, ok := keyed[pattern]; ok {
		h = r.idempotent(operation, h)
	}
	if operation, ok := workload[pattern]; ok {
		h = r.verifier.RequireWorkload(operation, h)
	} else {
		h = r.verifier.RequireInternal(h)
	}
	r.mux.Handle(pattern, telemetry.Handler(h, pattern))
}
