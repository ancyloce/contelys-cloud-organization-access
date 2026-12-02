package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/ancyloce/contelys-cloud-libs-service/idempotency"
	"github.com/ancyloce/contelys-cloud-libs-service/tokens"

	"github.com/ancyloce/contelys-cloud-organization-access/internal/application/answers"
	"github.com/ancyloce/contelys-cloud-organization-access/internal/application/organizations"
	domain "github.com/ancyloce/contelys-cloud-organization-access/internal/domain/organizations"
	"github.com/ancyloce/contelys-cloud-organization-access/internal/interfaces/httpapi/gen"
)

// bodyLimit is the most bytes of a request body that Organization Access reads.
const bodyLimit = 4 << 10

// operations are the handlers of the contract's operations. Each runs behind the admission that
// router gives its route, so the caller that its token names is in the request's context.
type operations struct {
	organizations *organizations.Service
	answers       *answers.Service
}

var _ gen.ServerInterface = (*operations)(nil)

// CreateOrganization creates an organization with the caller as its Owner (O01).
func (o *operations) CreateOrganization(w http.ResponseWriter, r *http.Request, _ gen.CreateOrganizationParams) {
	caller, _ := tokens.InternalFrom(r.Context())
	var body gen.OrganizationCreation
	if !decodeJSON(w, r, &body) {
		invalid(w, r)
		return
	}
	response, err := o.organizations.Create(r.Context(), caller.Principal, body.Name, created)
	switch {
	case errors.Is(err, domain.ErrInvalidName):
		invalid(w, r)
	case errors.Is(err, idempotency.ErrInProgress):
		idempotency.InProgress(w, r)
	case err != nil:
		unavailable(w, r)
	default:
		w.Header().Set("Content-Type", response.ContentType)
		w.WriteHeader(response.Status)
		_, _ = w.Write(response.Body)
	}
}

// created is the answer to a creation, which a repeat with the same Idempotency-Key gets again.
func created(o domain.OrganizationRole) (organizations.Response, error) {
	body, err := json.Marshal(organization(o))
	if err != nil {
		return organizations.Response{}, err
	}
	return organizations.Response{Status: http.StatusCreated, ContentType: "application/json", Body: append(body, '\n')}, nil
}

// ListOrganizations lists each of the caller's organizations with its role on it, and no other.
func (o *operations) ListOrganizations(w http.ResponseWriter, r *http.Request) {
	caller, _ := tokens.InternalFrom(r.Context())
	listed, err := o.organizations.List(r.Context(), caller.Principal)
	if err != nil {
		unavailable(w, r)
		return
	}
	answer := gen.OrganizationList{Organizations: make([]gen.Organization, 0, len(listed))}
	for _, held := range listed {
		answer.Organizations = append(answer.Organizations, organization(held))
	}
	writeJSON(w, http.StatusOK, answer)
}

func organization(held domain.OrganizationRole) gen.Organization {
	return gen.Organization{Id: held.Organization.ID, Name: held.Organization.Name, Role: gen.RoleOrNone(held.Role)}
}

// GetRole answers the role question about the caller of an internal token. The question about a
// principal named by a deployable with a workload token arrives with ticket T10.
func (o *operations) GetRole(w http.ResponseWriter, r *http.Request, params gen.GetRoleParams) {
	// The generated binding checks neither the kind's enumeration nor the identifier's pattern.
	scope, err := domain.ParseScope(string(params.Kind), params.Scope)
	if err != nil || params.Principal != nil {
		invalid(w, r)
		return
	}
	caller, _ := tokens.InternalFrom(r.Context())
	answer, err := o.answers.Role(r.Context(), caller.Principal, scope)
	if err != nil {
		unavailable(w, r)
		return
	}
	response := gen.RoleAnswer{Role: gen.RoleOrNone(answer.Role), ValidUntil: answer.ValidUntil}
	if answer.Membership != "" {
		response.Membership, response.AuthorityVersion = &answer.Membership, &answer.AuthorityVersion
	}
	writeJSON(w, http.StatusOK, response)
}

// decodeJSON reads one JSON value of the contract into value: a body of the media type
// application/json, within bodyLimit, with no member that the contract does not name.
func decodeJSON(w http.ResponseWriter, r *http.Request, value any) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, bodyLimit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return false
	}
	var extra any
	return errors.Is(decoder.Decode(&extra), io.EOF)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// The operations that later tickets build answer as a method and path that no operation answers.

func (o *operations) ListMyInvitations(w http.ResponseWriter, r *http.Request) { notFound(w, r) }
func (o *operations) AcceptInvitation(w http.ResponseWriter, r *http.Request, _ gen.InvitationInPath) {
	notFound(w, r)
}
func (o *operations) ListInvitations(w http.ResponseWriter, r *http.Request, _ gen.OrganizationInPath) {
	notFound(w, r)
}
func (o *operations) CreateInvitation(w http.ResponseWriter, r *http.Request, _ gen.OrganizationInPath, _ gen.CreateInvitationParams) {
	notFound(w, r)
}
func (o *operations) RevokeInvitation(w http.ResponseWriter, r *http.Request, _ gen.OrganizationInPath, _ gen.InvitationInPath) {
	notFound(w, r)
}
func (o *operations) ResendInvitation(w http.ResponseWriter, r *http.Request, _ gen.OrganizationInPath, _ gen.InvitationInPath) {
	notFound(w, r)
}
func (o *operations) ListMembers(w http.ResponseWriter, r *http.Request, _ gen.OrganizationInPath, _ gen.ListMembersParams) {
	notFound(w, r)
}
func (o *operations) RemoveMember(w http.ResponseWriter, r *http.Request, _ gen.OrganizationInPath, _ gen.PrincipalInPath) {
	notFound(w, r)
}
func (o *operations) TakeRole(w http.ResponseWriter, r *http.Request, _ gen.OrganizationInPath, _ gen.PrincipalInPath, _ gen.KindInPath, _ gen.ScopeInPath) {
	notFound(w, r)
}
func (o *operations) GiveRole(w http.ResponseWriter, r *http.Request, _ gen.OrganizationInPath, _ gen.PrincipalInPath, _ gen.KindInPath, _ gen.ScopeInPath) {
	notFound(w, r)
}
func (o *operations) GetOperation(w http.ResponseWriter, r *http.Request, _ gen.OrganizationInPath, _ gen.OperationInPath) {
	notFound(w, r)
}
func (o *operations) LookUpInvitation(w http.ResponseWriter, r *http.Request, _ gen.InvitationInPath) {
	notFound(w, r)
}
func (o *operations) ListScopes(w http.ResponseWriter, r *http.Request) { notFound(w, r) }
func (o *operations) RegisterScope(w http.ResponseWriter, r *http.Request, _ gen.RegisteredScopeKind, _ gen.ScopeId) {
	notFound(w, r)
}
