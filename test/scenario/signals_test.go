//go:build scenario

package scenario

import (
	"context"
	"testing"

	"github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"
)

// An instance stays ready while Identity cannot be reached behind Edge's internal listener: it
// keeps the key set it established, and only the signal identity fails.
func TestAnInstanceStaysReadyWhileIdentityCannotBeReached(t *testing.T) {
	edge := startInternalListener(t)
	n := start(t, defaults(t, edge))
	n.ready(t)

	edge.stop()

	answer := n.eventually(t, "the signal identity never failed", func(r readiness) bool {
		ok, _ := r.check(t, "identity")
		return !ok
	})
	if !answer.Ready {
		t.Errorf("not ready while Identity cannot be reached: %+v", answer)
	}
	for _, name := range []string{"key_set", "kafka"} {
		if ok, _ := answer.check(t, name); !ok {
			t.Errorf("the check %s fails because Identity cannot be reached", name)
		}
	}
}

// A ready instance stays ready while Kafka cannot be reached, and only the signals kafka and relay
// fail. The scenario pauses the run's Kafka, so that it waits for nothing else meanwhile.
func TestAnInstanceStaysReadyWhileKafkaCannotBeReached(t *testing.T) {
	n := start(t, defaults(t, startInternalListener(t)))
	n.ready(t)
	ctx := context.Background()
	docker, err := testcontainers.NewDockerClientWithOpts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer docker.Close()
	if _, err := docker.ContainerPause(ctx, env.kafka.GetContainerID(), client.ContainerPauseOptions{}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := docker.ContainerUnpause(ctx, env.kafka.GetContainerID(), client.ContainerUnpauseOptions{}); err != nil {
			t.Fatal(err)
		}
	}()

	answer := n.eventually(t, "the signal kafka never failed", func(r readiness) bool {
		ok, _ := r.check(t, "kafka")
		return !ok
	})
	if !answer.Ready {
		t.Errorf("not ready while Kafka cannot be reached: %+v", answer)
	}
	if ok, _ := answer.check(t, "identity"); !ok {
		t.Errorf("the signal identity fails because Kafka cannot be reached")
	}
}
