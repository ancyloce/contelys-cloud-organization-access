// Package organizations holds the use cases of creating an organization and listing a principal's
// organizations (stories 1 to 6 of the spec).
package organizations

import (
	"context"

	domain "github.com/ancyloce/contelys-cloud-organization-access/internal/domain/organizations"
)

// Response is the answer to a creation as the contract gives it. The use case keeps it under the
// request's idempotency key in the transaction of the creation, so that a repeat gets the same
// answer (ADR 0062).
type Response struct {
	Status      int
	ContentType string
	Body        []byte
}

// Respond renders the Response to the creation of the organization that its creator sees.
type Respond func(domain.OrganizationRole) (Response, error)

// Store is Organization Access's database as these use cases need it. Atomically runs work in one
// transaction, which commits when work returns nil and is rolled back otherwise.
type Store interface {
	Atomically(ctx context.Context, work func(Tx) error) error
	// List returns each organization of which principal is an active member, with its role on it.
	List(ctx context.Context, principal string) ([]domain.OrganizationRole, error)
}

// Tx is Organization Access's database inside one transaction.
type Tx interface {
	// Claim holds the request's idempotency key. It comes first in the transaction, so that a
	// repeat during the request is refused before anything is written (ADR 0062).
	Claim(ctx context.Context) (Claimed, error)
	AddOrganization(ctx context.Context, organization domain.Organization) error
	AddMember(ctx context.Context, member domain.Member) error
	AddRole(ctx context.Context, role domain.MemberRole) error
	Record(ctx context.Context, audit domain.Audit) error
	// Publish writes the events to the outbox, which relays them once the transaction commits.
	Publish(ctx context.Context, events ...domain.Event) error
}

// Claimed is a claimed idempotency key. Save keeps the response under it, so that a repeat gets
// the response once the transaction commits.
type Claimed interface {
	Save(ctx context.Context, response Response) error
}

// Service creates and lists organizations.
type Service struct {
	store Store
}

// New returns the use cases over store.
func New(store Store) *Service { return &Service{store: store} }

// Create creates an organization named name with principal as its Owner, and returns the response
// that respond renders for it. It answers organizations.ErrInvalidName of the model for a name that
// the model refuses.
func (s *Service) Create(ctx context.Context, principal, name string, respond Respond) (Response, error) {
	creation, err := domain.Create(principal, name)
	if err != nil {
		return Response{}, err
	}
	response, err := respond(creation.Created())
	if err != nil {
		return Response{}, err
	}
	err = s.store.Atomically(ctx, func(tx Tx) error {
		claimed, err := tx.Claim(ctx)
		if err != nil {
			return err
		}
		if err := tx.AddOrganization(ctx, creation.Organization); err != nil {
			return err
		}
		if err := tx.AddMember(ctx, creation.Creator); err != nil {
			return err
		}
		if err := tx.AddRole(ctx, creation.CreatorRole); err != nil {
			return err
		}
		if err := tx.Record(ctx, creation.Audit); err != nil {
			return err
		}
		if err := tx.Publish(ctx, creation.Events...); err != nil {
			return err
		}
		return claimed.Save(ctx, response)
	})
	if err != nil {
		return Response{}, err
	}
	return response, nil
}

// List returns each organization of the principal, with its role on it, and no other.
func (s *Service) List(ctx context.Context, principal string) ([]domain.OrganizationRole, error) {
	return s.store.List(ctx, principal)
}
