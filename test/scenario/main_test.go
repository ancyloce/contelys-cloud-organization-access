//go:build scenario

// Package scenario holds Organization Access's scenarios at the deployable contract seam
// (Organization Access ADR 0003, "Test seams"). Each run starts PostgreSQL and Kafka at the test
// baseline on one Docker network, and each scenario starts the image that the image target built,
// with a database of its own. The test acts as Edge and as each calling deployable. Edge's internal
// listener, with the fake Identity behind it, runs in this process as a Go TLS server that the
// container reaches through Docker's host gateway. testcontainers-go removes the containers, also
// when a run crashes, and the keys of the throwaway certificate authority live only in memory and
// inside the containers.
package scenario

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"

	"github.com/ancyloce/contelys-cloud-organization-access/test/fixture"
)

// The test baseline, pinned by digest: the shared service library's PostgreSQL, and the Kafka of
// Identity's and Notifications' scenarios.
const (
	postgresImage = "postgres:18-alpine@sha256:0115267ab5a509022df9319c77be365cef335adb71556c75f60f5360ee247e71"
	kafkaImage    = "apache/kafka:4.4.0@sha256:833b867a9585a141da455dc2b57431c65cbccb27f11c91f694444cca9f777e0f"
)

// The names under which the containers reach each other on the run's network.
const (
	postgresHost = "postgres"
	kafkaHost    = "kafka"
	// databaseUser owns every scenario's database. Its password reaches Organization Access as a file.
	databaseUser     = "organization_access"
	databasePassword = "scenario-database-password"
	// topic is Organization Access's one topic, which an installation creates before it starts.
	topic = "organization-access.organization"
)

// env is the run's environment, which every scenario shares.
var env *environment

type environment struct {
	ca       *fixture.Authority
	network  *testcontainers.DockerNetwork
	postgres *testcontainers.DockerContainer
	kafka    *testcontainers.DockerContainer
	// admin is the address, from this process, of the database from which each scenario creates
	// its own, and kafkaBrokers that of Kafka.
	admin        string
	kafkaBrokers string
}

func TestMain(m *testing.M) {
	ctx := context.Background()
	e, err := startEnvironment(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "start the scenario environment:", err)
		e.stop(ctx)
		os.Exit(1)
	}
	env = e
	code := m.Run()
	e.stop(ctx)
	os.Exit(code)
}

func startEnvironment(ctx context.Context) (*environment, error) {
	e := &environment{}
	var err error
	if e.ca, err = fixture.NewAuthority(); err != nil {
		return e, err
	}
	if e.network, err = network.New(ctx); err != nil {
		return e, fmt.Errorf("network: %w", err)
	}
	if err = e.startPostgres(ctx); err != nil {
		return e, fmt.Errorf("PostgreSQL: %w", err)
	}
	if err = e.startKafka(ctx); err != nil {
		return e, fmt.Errorf("Kafka: %w", err)
	}
	return e, nil
}

func (e *environment) startPostgres(ctx context.Context) error {
	var err error
	e.postgres, err = testcontainers.Run(ctx, postgresImage,
		network.WithNetwork([]string{postgresHost}, e.network),
		testcontainers.WithExposedPorts("5432/tcp"),
		testcontainers.WithEnv(map[string]string{
			"POSTGRES_DB": databaseUser, "POSTGRES_USER": databaseUser, "POSTGRES_PASSWORD": databasePassword,
		}),
		// The image's entrypoint starts the server twice: once to initialise, then for good.
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(time.Minute),
			wait.ForListeningPort("5432/tcp"),
		),
	)
	if err != nil {
		return err
	}
	endpoint, err := e.postgres.PortEndpoint(ctx, "5432/tcp", "")
	if err != nil {
		return err
	}
	e.admin = "postgres://" + databaseUser + ":" + databasePassword + "@" + endpoint + "/" + databaseUser + "?sslmode=disable"
	return nil
}

// kafkaAdvertised is where the broker reads the listeners that it advertises, which the test writes
// once it knows the port that Docker mapped for this process.
const kafkaAdvertised = "/tmp/advertised-listeners"

// startKafka starts one broker in KRaft mode with two listeners: INTERNAL, which the containers
// reach as kafka:9092, and EXTERNAL, which this process reaches through its mapped port. It then
// creates Organization Access's topic, since the broker creates none by itself.
func (e *environment) startKafka(ctx context.Context) error {
	var err error
	e.kafka, err = testcontainers.Run(ctx, kafkaImage,
		network.WithNetwork([]string{kafkaHost}, e.network),
		testcontainers.WithExposedPorts("9093/tcp"),
		testcontainers.WithEnv(map[string]string{
			"KAFKA_NODE_ID":                                  "1",
			"KAFKA_PROCESS_ROLES":                            "broker,controller",
			"KAFKA_LISTENERS":                                "INTERNAL://0.0.0.0:9092,EXTERNAL://0.0.0.0:9093,CONTROLLER://0.0.0.0:9094",
			"KAFKA_LISTENER_SECURITY_PROTOCOL_MAP":           "INTERNAL:PLAINTEXT,EXTERNAL:PLAINTEXT,CONTROLLER:PLAINTEXT",
			"KAFKA_INTER_BROKER_LISTENER_NAME":               "INTERNAL",
			"KAFKA_CONTROLLER_LISTENER_NAMES":                "CONTROLLER",
			"KAFKA_CONTROLLER_QUORUM_VOTERS":                 "1@localhost:9094",
			"KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR":         "1",
			"KAFKA_TRANSACTION_STATE_LOG_REPLICATION_FACTOR": "1",
			"KAFKA_TRANSACTION_STATE_LOG_MIN_ISR":            "1",
			"KAFKA_GROUP_INITIAL_REBALANCE_DELAY_MS":         "0",
			"KAFKA_AUTO_CREATE_TOPICS_ENABLE":                "false",
		}),
		testcontainers.WithEntrypoint("sh", "-c",
			"while [ ! -f "+kafkaAdvertised+" ]; do sleep 0.1; done; "+
				"export KAFKA_ADVERTISED_LISTENERS=\"$(cat "+kafkaAdvertised+")\"; exec /etc/kafka/docker/run"),
		testcontainers.WithLifecycleHooks(testcontainers.ContainerLifecycleHooks{
			PostStarts: []testcontainers.ContainerHook{func(ctx context.Context, c testcontainers.Container) error {
				if err := wait.ForMappedPort("9093/tcp").WaitUntilReady(ctx, c); err != nil {
					return err
				}
				endpoint, err := c.PortEndpoint(ctx, "9093/tcp", "")
				if err != nil {
					return err
				}
				advertised := "INTERNAL://" + kafkaHost + ":9092,EXTERNAL://" + endpoint
				if err := c.CopyToContainer(ctx, []byte(advertised), kafkaAdvertised, 0o644); err != nil {
					return err
				}
				return wait.ForLog("Kafka Server started").WithStartupTimeout(2*time.Minute).WaitUntilReady(ctx, c)
			}},
		}),
	)
	if err != nil {
		return err
	}
	if e.kafkaBrokers, err = e.kafka.PortEndpoint(ctx, "9093/tcp", ""); err != nil {
		return err
	}
	return createTopic(ctx, e.kafkaBrokers)
}

// createTopic creates Organization Access's topic with one partition.
func createTopic(ctx context.Context, brokers string) error {
	client, err := kgo.NewClient(kgo.SeedBrokers(brokers))
	if err != nil {
		return err
	}
	defer client.Close()
	request := kmsg.NewPtrCreateTopicsRequest()
	request.TimeoutMillis = 10_000
	request.Topics = []kmsg.CreateTopicsRequestTopic{{Topic: topic, NumPartitions: 1, ReplicationFactor: 1}}
	creating, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	response, err := request.RequestWith(creating, client)
	if err != nil {
		return err
	}
	if len(response.Topics) != 1 {
		return fmt.Errorf("create %s: %d topics answered", topic, len(response.Topics))
	}
	if err := kerr(response.Topics[0].ErrorCode); err != nil {
		return fmt.Errorf("create %s: %w", topic, err)
	}
	return nil
}

// kerr is the error of a Kafka error code, or nil for none.
func kerr(code int16) error {
	if code == 0 {
		return nil
	}
	return fmt.Errorf("Kafka error code %d", code)
}

func (e *environment) stop(ctx context.Context) {
	var errs []error
	for _, c := range []*testcontainers.DockerContainer{e.kafka, e.postgres} {
		if c != nil {
			errs = append(errs, testcontainers.TerminateContainer(c))
		}
	}
	if e.network != nil {
		errs = append(errs, e.network.Remove(ctx))
	}
	if err := errors.Join(errs...); err != nil {
		fmt.Fprintln(os.Stderr, "stop the scenario environment:", err)
	}
}
