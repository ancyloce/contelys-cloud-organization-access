package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"
)

const (
	// probeEvery is how often an instance probes each neighbour for its readiness signal, and
	// probeTimeout how long one probe may take.
	probeEvery   = 5 * time.Second
	probeTimeout = 10 * time.Second
)

var (
	// errNotProbed is a signal's state before its first probe has answered.
	errNotProbed = errors.New("not probed yet")
	// errNotStarted is the jobs' state until River has started.
	errNotStarted = errors.New("the jobs have not started yet")
)

// outcome holds the last outcome of work that runs apart from the readiness requests, as the
// check of its signal.
type outcome struct {
	mu  sync.Mutex
	err error
}

func newOutcome(initial error) *outcome { return &outcome{err: initial} }

func (o *outcome) set(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.err = err
}

func (o *outcome) check(context.Context) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.err
}

// watch probes a neighbour every probeEvery until ctx ends, and returns the check of a readiness
// signal that answers with the outcome of the last probe. Probing apart from the readiness requests
// keeps a slow neighbour from delaying them.
func watch(ctx context.Context, probe func(context.Context) error) func(context.Context) error {
	last := newOutcome(errNotProbed)
	go func() {
		for {
			probing, cancel := context.WithTimeout(ctx, probeTimeout)
			err := probe(probing)
			cancel()
			last.set(err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(probeEvery):
			}
		}
	}()
	return last.check
}

// fetchKeySet asks Identity for its key set through Edge's internal listener and checks that it
// holds a key: the probe of the signal identity, which never takes the instance out of routing.
// The required check key_set is the verifier's own, which holds the keys that verify tokens.
func fetchKeySet(ctx context.Context, client *http.Client, keys string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, keys, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("the key set answered %d", response.StatusCode)
	}
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.NewDecoder(response.Body).Decode(&set); err != nil {
		return fmt.Errorf("the key set: %w", err)
	}
	if len(set.Keys) == 0 {
		return errors.New("the key set holds no key")
	}
	return nil
}
