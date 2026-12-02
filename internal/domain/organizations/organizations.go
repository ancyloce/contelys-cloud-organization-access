// Package organizations is Organization Access's model: organizations, their members, the roles
// that members hold on scopes, and the rules that must always hold between them, in the terms of
// the glossary's section "Organizations".
package organizations

import (
	"crypto/rand"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"
)

var (
	// ErrInvalidName is a name that is empty, longer than nameLimit characters, or holds a
	// control character.
	ErrInvalidName = errors.New("organizations: the name is empty, too long, or holds a control character")
	// ErrInvalidScope is a scope whose kind is not organization, project or site, or whose
	// identifier is not 1 to scopeIDLimit letters, digits and hyphens.
	ErrInvalidScope = errors.New("organizations: the scope's kind is not organization, project or site, or its identifier is malformed")
)

const (
	// nameLimit is the most characters that an organization's name holds.
	nameLimit = 255
	// scopeIDLimit is the most characters that a scope's identifier holds.
	scopeIDLimit = 64
)

// AnswerValidity is how long a role answer may be used for reads (ADR 0031).
const AnswerValidity = 60 * time.Second

// Organization is the body that owns projects and sites and that people belong to as members.
type Organization struct {
	ID, Name string
	// Revision rises at each change of the organization.
	Revision int64
}

// Role is what a member may do on a scope and on the scopes inside it. Viewer, Editor, Publisher
// and Admin form one ladder, each including the one before, and Owner is held on an organization
// alone (ADR 0055).
type Role string

const (
	// None is the answer about a principal that holds no role that counts.
	None  Role = "none"
	Owner Role = "owner"
)

// ScopeKind is the kind of a scope. A project lies in one organization, and a site in one project.
type ScopeKind string

const (
	OrganizationScope ScopeKind = "organization"
	ProjectScope      ScopeKind = "project"
	SiteScope         ScopeKind = "site"
)

// Scope is an organization, a project or a site, as the thing a role is held on.
type Scope struct {
	Kind ScopeKind
	// ID is the organization's identifier, or the one that Projects or Sites gave the project or
	// the site: opaque, and compared as a string.
	ID string
}

// ParseScope is the scope of the kind that kind names with the identifier id, or ErrInvalidScope.
func ParseScope(kind, id string) (Scope, error) {
	switch k := ScopeKind(kind); k {
	case OrganizationScope, ProjectScope, SiteScope:
		if validScopeID(id) {
			return Scope{Kind: k, ID: id}, nil
		}
	}
	return Scope{}, ErrInvalidScope
}

// validScopeID holds 1 to scopeIDLimit ASCII letters, digits and hyphens, as the contract's
// ScopeId gives an identifier.
func validScopeID(id string) bool {
	if id == "" || len(id) > scopeIDLimit {
		return false
	}
	for _, r := range id {
		if !(r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}

// State is the state of a membership. A member that is no longer active holds no role that counts,
// and its row stays, with its identifier.
type State string

const Active State = "active"

// Member is a principal that belongs to an organization.
type Member struct {
	Organization, Principal string
	// Membership is the membership's identifier, which never changes.
	Membership string
	State      State
	// AuthorityVersion only rises, at each removal (ADR 0050), and Revision at each change.
	AuthorityVersion, Revision int64
}

// MemberRole is the role that a member holds on a scope of its organization.
type MemberRole struct {
	Organization, Principal string
	Scope                   Scope
	Role                    Role
}

// OrganizationRole is an organization with the role that one of its members holds on it, as that
// member sees it.
type OrganizationRole struct {
	Organization Organization
	Role         Role
}

// Audit is the record of a change: who did what, to whom, and under which operation.
type Audit struct {
	Organization, Actor, Action, Target, Operation string
}

// Event is an event of the organization family, which its neighbours learn the change from.
type Event interface{ organization() string }

// OrganizationCreated tells that an organization was created.
type OrganizationCreated struct{ Organization string }

// MemberJoined tells that a principal became a member, with its authority version and revision.
type MemberJoined struct{ Member Member }

func (e OrganizationCreated) organization() string { return e.Organization }
func (e MemberJoined) organization() string        { return e.Member.Organization }

// Creation is the creation of an organization: the organization, its creator as its first member,
// who holds Owner on it, the audit record, and the events that tell its neighbours.
type Creation struct {
	Organization Organization
	Creator      Member
	CreatorRole  MemberRole
	Audit        Audit
	Events       []Event
}

// Create creates an organization named name with principal as its first member and Owner.
func Create(principal, name string) (Creation, error) {
	if !validName(name) {
		return Creation{}, ErrInvalidName
	}
	organization := Organization{ID: NewID(), Name: name, Revision: 1}
	creator := Member{Organization: organization.ID, Principal: principal, Membership: NewID(), State: Active, AuthorityVersion: 1, Revision: 1}
	return Creation{
		Organization: organization,
		Creator:      creator,
		CreatorRole: MemberRole{Organization: organization.ID, Principal: principal,
			Scope: Scope{Kind: OrganizationScope, ID: organization.ID}, Role: Owner},
		Audit:  Audit{Organization: organization.ID, Actor: principal, Action: "organization_created", Target: principal},
		Events: []Event{OrganizationCreated{Organization: organization.ID}, MemberJoined{Member: creator}},
	}, nil
}

// Created is the created organization as its creator sees it.
func (c Creation) Created() OrganizationRole {
	return OrganizationRole{Organization: c.Organization, Role: c.CreatorRole.Role}
}

// validName holds no control character, U+0000 to U+001F and U+007F to U+009F, so that a name
// cannot carry a line feed into a one-line display such as an email subject.
func validName(name string) bool {
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > nameLimit {
		return false
	}
	for _, r := range name {
		if r <= 0x1f || (r >= 0x7f && r <= 0x9f) {
			return false
		}
	}
	return true
}

// Answer is the answer of the role question about a principal on a scope.
type Answer struct {
	Role Role
	// Membership and AuthorityVersion are present when the principal is or was a member of the
	// scope's organization, also with the role None.
	Membership       string
	AuthorityVersion int64
	ValidUntil       time.Time
}

// NoAnswer is the answer about a principal that never was a member of the scope's organization.
func NoAnswer(now time.Time) Answer {
	return Answer{Role: None, ValidUntil: now.Add(AnswerValidity)}
}

// Answer is the answer about the member, who holds role on the scope asked about. A member that is
// no longer active holds no role that counts.
func (m Member) Answer(role Role, now time.Time) Answer {
	if m.State != Active {
		role = None
	}
	return Answer{Role: role, Membership: m.Membership, AuthorityVersion: m.AuthorityVersion, ValidUntil: now.Add(AnswerValidity)}
}

// NewID returns a random identifier, a version 4 UUID, which is never reused.
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
