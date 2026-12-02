package httpapi

import (
	"encoding/json"
	"net/http"

	"go.opentelemetry.io/otel/trace"

	"github.com/ancyloce/contelys-cloud-organization-access/internal/interfaces/httpapi/gen"
)

// The one title of each code that Organization Access answers itself. A code keeps its title (ADR
// 0054), and a code that the shared service library also answers keeps the library's.
const (
	unavailableTitle    = "The service cannot complete the request now."
	invalidRequestTitle = "The request does not match the contract."
	notFoundTitle       = "The resource does not exist."
)

// idLimit is the most characters that the problem body gives requestId and correlationId.
const idLimit = 128

// writeProblem answers r with status and the problem body of Organization Access's contract with
// code and title (ADR 0054). requestId is the request ID that Edge set in X-Request-Id, and
// correlationId the request's trace ID, or the request ID when the request carries no trace. The
// body names no token and no personal data.
func writeProblem(w http.ResponseWriter, r *http.Request, status int, code gen.OrganizationAccessErrorCode, title string) {
	body := gen.OrganizationAccessProblem{
		Type:      "about:blank",
		Title:     title,
		Status:    status,
		Code:      code,
		RequestId: limited(r.Header.Get("X-Request-Id")),
	}
	body.CorrelationId = body.RequestId
	if span := trace.SpanContextFromContext(r.Context()); span.HasTraceID() {
		body.CorrelationId = span.TraceID().String()
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// limited cuts s to idLimit bytes.
func limited(s string) string {
	if len(s) > idLimit {
		return s[:idLimit]
	}
	return s
}

// notFound answers a method and path that no operation of this version answers.
func notFound(w http.ResponseWriter, r *http.Request) {
	writeProblem(w, r, http.StatusNotFound, gen.OrganizationAccessErrorCodeNotFound, notFoundTitle)
}

// invalid answers a request that does not match the contract.
func invalid(w http.ResponseWriter, r *http.Request) {
	writeProblem(w, r, http.StatusBadRequest, gen.OrganizationAccessErrorCodeInvalidRequest, invalidRequestTitle)
}

// invalidParameter answers a parameter that the generated stubs cannot bind. The body leaves the
// binding error out, because it can repeat the parameter's value.
func invalidParameter(w http.ResponseWriter, r *http.Request, _ error) {
	invalid(w, r)
}

// unavailable answers a request that the database cannot serve now.
func unavailable(w http.ResponseWriter, r *http.Request) {
	writeProblem(w, r, http.StatusServiceUnavailable, gen.OrganizationAccessErrorCodeUnavailable, unavailableTitle)
}
