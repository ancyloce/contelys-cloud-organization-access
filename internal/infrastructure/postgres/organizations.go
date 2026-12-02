package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ancyloce/contelys-cloud-libs-service/idempotency"
	"github.com/ancyloce/contelys-cloud-libs-service/outbox"

	"github.com/ancyloce/contelys-cloud-organization-access/internal/application/answers"
	"github.com/ancyloce/contelys-cloud-organization-access/internal/application/organizations"
	domain "github.com/ancyloce/contelys-cloud-organization-access/internal/domain/organizations"
	"github.com/ancyloce/contelys-cloud-organization-access/internal/infrastructure/events"
	"github.com/ancyloce/contelys-cloud-organization-access/internal/infrastructure/postgres/gen"
)

var (
	_ organizations.Store = (*Database)(nil)
	_ answers.Store       = (*Database)(nil)
)

// Atomically runs work in one transaction, which commits when work returns nil and is rolled back
// otherwise.
func (d *Database) Atomically(ctx context.Context, work func(organizations.Tx) error) error {
	t, err := d.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = t.Rollback(context.WithoutCancel(ctx)) }()
	if err := work(tx{tx: t, queries: d.queries.WithTx(t)}); err != nil {
		return err
	}
	return t.Commit(ctx)
}

// tx is the database inside one transaction, as the use cases of organizations write it.
type tx struct {
	tx      pgx.Tx
	queries *gen.Queries
}

// Claim holds the request's idempotency key in the transaction, through the shared service
// library's store. A repeat during the request is idempotency.ErrInProgress.
func (t tx) Claim(ctx context.Context) (organizations.Claimed, error) {
	claimed, err := idempotency.Claim(ctx, t.tx)
	if err != nil {
		return nil, err
	}
	return claim{claimed}, nil
}

// claim keeps a response under a claimed key in the library's store.
type claim struct{ claimed *idempotency.Claimed }

func (c claim) Save(ctx context.Context, r organizations.Response) error {
	return c.claimed.Save(ctx, idempotency.Response{Status: r.Status, ContentType: r.ContentType, Body: r.Body})
}

func (t tx) AddOrganization(ctx context.Context, o domain.Organization) error {
	return t.queries.InsertOrganization(ctx, gen.InsertOrganizationParams{ID: o.ID, Name: o.Name, Revision: o.Revision})
}

func (t tx) AddMember(ctx context.Context, m domain.Member) error {
	return t.queries.InsertMember(ctx, gen.InsertMemberParams{
		OrganizationID: m.Organization, PrincipalID: m.Principal, MembershipID: m.Membership,
		State: string(m.State), AuthorityVersion: m.AuthorityVersion, Revision: m.Revision,
	})
}

func (t tx) AddRole(ctx context.Context, r domain.MemberRole) error {
	return t.queries.InsertRole(ctx, gen.InsertRoleParams{
		OrganizationID: r.Organization, PrincipalID: r.Principal, Kind: string(r.Scope.Kind), ScopeID: r.Scope.ID, Role: string(r.Role),
	})
}

func (t tx) Record(ctx context.Context, a domain.Audit) error {
	return t.queries.InsertAudit(ctx, gen.InsertAuditParams{
		OrganizationID: a.Organization, ActorPrincipal: a.Actor, Action: a.Action,
		TargetPrincipal: optional(a.Target), OperationID: optional(a.Operation),
	})
}

func (t tx) Publish(ctx context.Context, e ...domain.Event) error {
	outgoing, err := events.Outbox(e)
	if err != nil {
		return err
	}
	return outbox.Write(ctx, t.tx, outgoing...)
}

// List returns each organization of which principal is an active member, with its role on it.
func (d *Database) List(ctx context.Context, principal string) ([]domain.OrganizationRole, error) {
	rows, err := d.queries.ListOrganizations(ctx, principal)
	if err != nil {
		return nil, err
	}
	listed := make([]domain.OrganizationRole, 0, len(rows))
	for _, row := range rows {
		listed = append(listed, domain.OrganizationRole{
			Organization: domain.Organization{ID: row.ID, Name: row.Name, Revision: row.Revision}, Role: roleOf(row.Role),
		})
	}
	return listed, nil
}

// MemberOf returns the principal's membership of the organization and its role on the organization
// itself, or answers.ErrNoMember.
func (d *Database) MemberOf(ctx context.Context, organization, principal string) (domain.Member, domain.Role, error) {
	row, err := d.queries.MemberOf(ctx, gen.MemberOfParams{OrganizationID: organization, PrincipalID: principal})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Member{}, "", answers.ErrNoMember
	}
	if err != nil {
		return domain.Member{}, "", err
	}
	return domain.Member{
		Organization: organization, Principal: principal, Membership: row.MembershipID, State: domain.State(row.State),
		AuthorityVersion: row.AuthorityVersion, Revision: row.Revision,
	}, roleOf(row.Role), nil
}

// roleOf is the role that a member's row of the table role holds on its organization, or None
// where it has none and the query's outer join gives NULL.
func roleOf(role pgtype.Text) domain.Role {
	if !role.Valid {
		return domain.None
	}
	return domain.Role(role.String)
}

// optional is s as a nullable column, NULL when it is empty.
func optional(s string) pgtype.Text {
	return pgtype.Text{String: s, Valid: s != ""}
}
