// Package events maps the events of Organization Access's model to their Protobuf messages for the
// outbox, on the topic of the organization family, keyed by the organization's identifier (ADR
// 0061).
package events

import (
	"fmt"

	"github.com/ancyloce/contelys-cloud-libs-service/outbox"

	"github.com/ancyloce/contelys-cloud-organization-access/internal/domain/organizations"
	"github.com/ancyloce/contelys-cloud-organization-access/internal/infrastructure/events/gen"
)

// Topic is the topic of the organization family.
const Topic = "organization-access.organization"

// Outbox maps each event to the event that the outbox relays.
func Outbox(events []organizations.Event) ([]outbox.Event, error) {
	out := make([]outbox.Event, 0, len(events))
	for _, e := range events {
		switch e := e.(type) {
		case organizations.OrganizationCreated:
			out = append(out, outbox.Event{Topic: Topic, Key: e.Organization,
				Message: &gen.OrganizationCreated{OrganizationId: e.Organization}})
		case organizations.MemberJoined:
			out = append(out, outbox.Event{Topic: Topic, Key: e.Member.Organization, Message: &gen.MemberJoined{
				OrganizationId: e.Member.Organization, PrincipalId: e.Member.Principal,
				AuthorityVersion: e.Member.AuthorityVersion, Revision: e.Member.Revision,
			}})
		default:
			return nil, fmt.Errorf("events: no message for %T", e)
		}
	}
	return out, nil
}
