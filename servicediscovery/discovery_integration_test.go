//go:build integration

package servicediscovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/IBM/sarama"
	"github.com/routerarchitects/ra-common-mods/kafka"
)

const replicaSnapshotEnv = "SERVICEDISCOVERY_TEST_REPLICA_SNAPSHOT"

type replicaSnapshot struct {
	Ready           bool
	Claims          int
	TopicPartitions int
	PartitionError  string
	Replicas        []int64
	Peers           []int64
}

func TestDiscoveryDuplicateInstanceIDIsUnready(t *testing.T) {
	const partitions = 3
	_, _, topic := kafkaTestTopic(t, partitions, nil)
	dir := t.TempDir()
	firstPath := filepath.Join(dir, "first.json")
	secondPath := filepath.Join(dir, "duplicate.json")
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	t.Cleanup(cancel)
	startKafkaReplica(t, ctx, topic, firstPath, 1)
	eventually(t, func() bool {
		h := readReplica(firstPath)
		return h.Ready && h.Claims == partitions && h.TopicPartitions == partitions
	})

	duplicate := startKafkaReplica(t, ctx, topic, secondPath, 1)
	eventually(t, func() bool {
		first, second := readReplica(firstPath), readReplica(secondPath)
		return !first.Ready && !second.Ready && first.Claims+second.Claims == partitions &&
			first.PartitionError == "partition_assignment_mismatch" && second.PartitionError == "partition_assignment_mismatch"
	})
	if err := stopKafkaReplica(duplicate); err != nil {
		t.Fatal(err)
	}
	secondPath = filepath.Join(dir, "distinct.json")
	startKafkaReplica(t, ctx, topic, secondPath, 2)
	eventually(t, func() bool {
		first, second := readReplica(firstPath), readReplica(secondPath)
		return first.Ready && second.Ready && first.Claims == partitions && second.Claims == partitions
	})
}

func kafkaTestTopic(t *testing.T, partitions int32, config map[string]*string) (KafkaConfig, sarama.ClusterAdmin, string) {
	t.Helper()
	brokers := os.Getenv("KAFKA_TEST_BROKERS")
	if brokers == "" {
		t.Skip("set KAFKA_TEST_BROKERS to run the Kafka integration test")
	}
	cfg := testKafkaConfig()
	cfg.Broker.Brokers = strings.Split(brokers, ",")
	admin, err := sarama.NewClusterAdmin(cfg.Broker.Brokers, sarama.NewConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })

	topic := fmt.Sprintf("service_events_test_%d", time.Now().UnixNano())
	if err := admin.CreateTopic(topic, &sarama.TopicDetail{
		NumPartitions: partitions, ReplicationFactor: 1, ConfigEntries: config,
	}, false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.DeleteTopic(topic) })
	return cfg, admin, topic
}

func TestDiscoveryAcrossKafkaPartitions(t *testing.T) {
	const partitions = 3
	cfg, _, topic := kafkaTestTopic(t, partitions, nil)
	producer, err := kafka.NewProducer(cfg.Broker, kafka.ProducerConfig(cfg.Producer))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = producer.Close() })

	// Find a distinct endpoint key for each Kafka partition.
	endpoints := make(map[int32]string)
	partitioner := sarama.NewHashPartitioner(topic)
	for i := 0; len(endpoints) < partitions; i++ {
		key := fmt.Sprintf("https://fixture-%d:17004", i)
		partition, err := partitioner.Partition(&sarama.ProducerMessage{Key: sarama.StringEncoder(key)}, partitions)
		if err != nil {
			t.Fatal(err)
		}
		endpoints[partition] = key
	}
	publish := func(event EventType, id int64, partition int32) {
		endpoint := endpoints[partition]
		if err := producer.PublishJSON(t.Context(), topic, endpoint, WireMessage{
			Event: event, ID: id, Type: "fixture", Version: "1.0",
			PrivateEndPoint: endpoint, PublicEndPoint: endpoint,
		}); err != nil {
			t.Fatal(err)
		}
	}

	publish(EventJoin, 99, 0)
	dir := t.TempDir()
	firstPath, secondPath := filepath.Join(dir, "first.json"), filepath.Join(dir, "second.json")
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	t.Cleanup(cancel)
	startKafkaReplica(t, ctx, topic, firstPath, 1)
	second := startKafkaReplica(t, ctx, topic, secondPath, 2)
	eventually(t, func() bool {
		first, second := readReplica(firstPath), readReplica(secondPath)
		return first.Ready && second.Ready && first.Claims == partitions && second.Claims == partitions &&
			slices.Equal(first.Replicas, []int64{2}) && slices.Equal(second.Replicas, []int64{1})
	})
	for _, path := range []string{firstPath, secondPath} {
		if slices.Contains(readReplica(path).Peers, 99) {
			t.Fatal("fresh discovery group replayed a retained join")
		}
	}

	publish(EventJoin, 100, 0)
	publish(EventJoin, 101, 1)
	publish(EventKeepAlive, 102, 2)
	eventually(t, func() bool {
		for _, path := range []string{firstPath, secondPath} {
			peers := readReplica(path).Peers
			if len(peers) != partitions || !slices.Contains(peers, 100) || !slices.Contains(peers, 101) || !slices.Contains(peers, 102) {
				return false
			}
		}
		return true
	})
	publish(EventLeave, 100, 0)
	eventually(t, func() bool {
		for _, path := range []string{firstPath, secondPath} {
			peers := readReplica(path).Peers
			if len(peers) != 2 || slices.Contains(peers, 100) {
				return false
			}
		}
		return true
	})
	eventually(t, func() bool {
		return len(readReplica(firstPath).Peers) == 0 && len(readReplica(secondPath).Peers) == 0
	})

	beforeStop := time.Now()
	if err := stopKafkaReplica(second); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return len(readReplica(firstPath).Replicas) == 0 })
	if time.Since(beforeStop) >= 3*time.Second {
		t.Fatal("replica disappeared too late to establish that leave arrived before expiry")
	}
}

func TestDiscoveryRejectsExpiredBacklogAfterResume(t *testing.T) {
	timestampType := "CreateTime"
	cfg, admin, topic := kafkaTestTopic(t, 1, map[string]*string{"message.timestamp.type": &timestampType})
	d, err := newDiscovery(Config{
		Topic: topic, ServiceType: topic, InstanceID: 1, InitialOffset: "newest",
		PrivateEndpoint: "localhost:17004", PublicEndpoint: "localhost:16004",
		KeepAliveInterval: time.Second, ExpiryMultiplier: 20, SweepInterval: 100 * time.Millisecond,
		Ordering: OrderingNone,
	}, cfg, nil, testServiceVersion)
	if err != nil {
		t.Fatal(err)
	}
	stopTestDiscovery(t, d)

	producerConfig := sarama.NewConfig()
	producerConfig.Producer.Return.Successes = true
	producer, err := sarama.NewSyncProducer(cfg.Broker.Brokers, producerConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = producer.Close() })
	publish := func(event EventType, id int64, timestamp time.Time) int64 {
		t.Helper()
		endpoint := fmt.Sprintf("fixture-%d:17004", id)
		payload, err := MarshalWireMessage(WireMessage{
			Event: event, ID: id, Type: "fixture", PrivateEndPoint: endpoint,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, offset, err := producer.SendMessage(&sarama.ProducerMessage{
			Topic: topic, Key: sarama.StringEncoder(endpoint), Value: sarama.ByteEncoder(payload), Timestamp: timestamp,
		})
		if err != nil {
			t.Fatal(err)
		}
		return offset
	}
	stale := time.Now().Add(-time.Minute)
	firstOffset := publish(EventJoin, 10, stale)
	publish(EventKeepAlive, 11, stale)
	fresh := time.Now().UTC().Truncate(time.Millisecond)
	publish(EventKeepAlive, 12, fresh)
	commit, err := admin.AlterConsumerGroupOffsets(d.kcfg.Consumer.GroupID,
		map[string]map[int32]sarama.OffsetAndMetadata{topic: {0: {Offset: firstOffset, LeaderEpoch: -1}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if partitionErr, ok := commit.Errors[topic][0]; !ok || partitionErr != sarama.ErrNoError {
		t.Fatalf("commit starting offset: %v", commit.Errors)
	}
	if err := d.Start(t.Context()); err != nil {
		t.Fatal(err)
	}

	// This heartbeat is already in Kafka, so seeing it proves the consumer resumed from the saved offset.
	eventually(t, func() bool {
		return slices.ContainsFunc(d.Store().GetAllServiceInstances("fixture"), func(peer Instance) bool {
			return peer.ID == 12
		})
	})
	peers := d.Store().GetAllServiceInstances("fixture")
	if len(peers) != 1 || peers[0].ID != 12 || !peers[0].LastSeenUTC.Equal(fresh) {
		t.Fatalf("expected only the fresh peer with its original record timestamp, got %+v", peers)
	}
}

func startKafkaReplica(t *testing.T, ctx context.Context, topic, path string, id int64) *exec.Cmd {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestDiscoveryKafkaReplicaProcess$")
	cmd.Env = append(os.Environ(), replicaSnapshotEnv+"="+path,
		"SERVICEDISCOVERY_TEST_TOPIC="+topic, "SERVICEDISCOVERY_TEST_INSTANCE="+strconv.FormatInt(id, 10))
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := stopKafkaReplica(cmd); err != nil {
			t.Errorf("stop Kafka replica: %v", err)
		}
	})
	return cmd
}

func stopKafkaReplica(cmd *exec.Cmd) error {
	if cmd.ProcessState != nil {
		return nil
	}
	signalErr := cmd.Process.Signal(syscall.SIGTERM)
	if errors.Is(signalErr, os.ErrProcessDone) {
		signalErr = nil
	}
	return errors.Join(signalErr, cmd.Wait())
}

func readReplica(path string) replicaSnapshot {
	data, err := os.ReadFile(path)
	if err != nil {
		return replicaSnapshot{}
	}
	var snapshot replicaSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return replicaSnapshot{}
	}
	return snapshot
}

func TestDiscoveryKafkaReplicaProcess(t *testing.T) {
	path := os.Getenv(replicaSnapshotEnv)
	if path == "" {
		t.Skip("started by TestDiscoveryAcrossKafkaPartitions")
	}
	topic := os.Getenv("SERVICEDISCOVERY_TEST_TOPIC")
	suffix := os.Getenv("SERVICEDISCOVERY_TEST_INSTANCE")
	id, err := strconv.ParseInt(suffix, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	cfg := testKafkaConfig()
	cfg.Broker.Brokers = strings.Split(os.Getenv("KAFKA_TEST_BROKERS"), ",")
	cfg.Consumer.GroupID = "intentionally-shared"
	endpointSuffix := strings.TrimSuffix(filepath.Base(path), ".json")
	d, err := newDiscovery(Config{
		Topic: topic, ServiceType: topic, InstanceID: id,
		PrivateEndpoint:   "https://replica-" + endpointSuffix + ":17004",
		PublicEndpoint:    "https://replica-" + endpointSuffix + ":16004",
		KeepAliveInterval: 400 * time.Millisecond, ExpiryMultiplier: 10, SweepInterval: 75 * time.Millisecond,
		Ordering: OrderingNone,
	}, cfg, slog.Default(), testServiceVersion)
	if err != nil {
		t.Fatal(err)
	}
	stopTestDiscovery(t, d)
	ctx, cancel := signal.NotifyContext(t.Context(), syscall.SIGTERM)
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}

	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.Done():
			if ctx.Err() == nil {
				t.Fatalf("replica exited unexpectedly: %+v", d.Health())
			}
			return
		case <-ticker.C:
			h := d.Health()
			snapshot := replicaSnapshot{
				Ready: h.Ready, Claims: h.Consumer.AssignedClaims,
				TopicPartitions: h.TopicPartitions, PartitionError: h.PartitionError,
			}
			for _, instance := range d.Store().GetAllServiceInstances(topic) {
				snapshot.Replicas = append(snapshot.Replicas, instance.ID)
			}
			for _, instance := range d.Store().GetAllServiceInstances("fixture") {
				snapshot.Peers = append(snapshot.Peers, instance.ID)
			}
			data, err := json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path+".next", data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(path+".next", path); err != nil {
				t.Fatal(err)
			}
		}
	}
}
