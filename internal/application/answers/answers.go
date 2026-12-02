// Package answers holds the role question: which role a principal holds on a scope, as every
// domain service asks it before a read or a protected write (ADR 0031).
package answers

import (
	"context"
	"errors"
	"time"

	"github.com/ancyloce/contelys-cloud-organization-access/internal/domain/organizations"
)

// ErrNoMember is the store's answer about a principal that never was a member of the organization.
var ErrNoMember = errors.New("answers: the principal never was a member of the organization")

// Store is Organization Access's database as the role question needs it.
type Store interface {
	// MemberOf returns the principal's membership of the organization and the role it holds on
	// the organization itself, or ErrNoMember.
	MemberOf(ctx context.Context, organization, principal string) (organizations.Member, organizations.Role, error)
}

// Service answers the role question.
type Service struct {
	store Store
}

// New returns the role question over store.
func New(store Store) *Service { return &Service{store: store} }

// Role answers which role principal holds on the scope of kind. It answers
// organizations.ErrInvalidKind for a kind that does not exist. A project or a site has no answer
// until Projects and Sites register their scopes (ticket T07), so the answer about one is None.
func (s *Service) Role(ctx context.Context, principal, kind, scope string) (organizations.Answer, error) {
	k, err := organizations.ParseScopeKind(kind)
	if err != nil {
		return organizations.Answer{}, err
	}
	if k != organizations.OrganizationScope {
		return organizations.NoAnswer(time.Now()), nil
	}
	member, role, err := s.store.MemberOf(ctx, scope, principal)
	if errors.Is(err, ErrNoMember) {
		return organizations.NoAnswer(time.Now()), nil
	}
	if err != nil {
		return organizations.Answer{}, err
	}
	return member.Answer(role, time.Now()), nil
}
