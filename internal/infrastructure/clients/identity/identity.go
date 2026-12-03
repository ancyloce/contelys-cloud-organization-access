// Package identity is Organization Access's client of Identity, generated from Identity's contract
// into gen/ (Organization Access ADR 0003). Edge's internal listener addresses Identity by its
// slug, so the client's base address is the listener's followed by /identity.
package identity

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/ancyloce/contelys-cloud-organization-access/internal/infrastructure/clients/identity/gen"
)

// Client calls Identity through Edge's internal listener.
type Client struct {
	api *gen.ClientWithResponses
}

// New returns a client of Identity behind the internal listener at internalURL, which calls through
// client, whose deadline bounds each call.
func New(internalURL string, client *http.Client) (*Client, error) {
	api, err := gen.NewClientWithResponses(strings.TrimRight(internalURL, "/")+"/identity", gen.WithHTTPClient(client))
	if err != nil {
		return nil, fmt.Errorf("identity: %w", err)
	}
	return &Client{api: api}, nil
}

// Reachable reports whether Identity answers through the internal listener with a key set that
// holds a key: the probe of the readiness signal identity, which never takes the instance out of
// routing. The required check key_set is the token verifier's own, which holds the keys that verify
// tokens.
func (c *Client) Reachable(ctx context.Context) error {
	answer, err := c.api.GetKeysWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("identity: %w", err)
	}
	if answer.JSON200 == nil {
		return fmt.Errorf("identity: the key set answered %d", answer.StatusCode())
	}
	if len(answer.JSON200.Keys) == 0 {
		return errors.New("identity: the key set holds no key")
	}
	return nil
}
