package servicediscovery

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/IBM/sarama"
	"github.com/routerarchitects/ra-common-mods/kafka"
)

// State identifies the discovery lifecycle phase.
type State string

const (
	StateNew      State = "new"
	StateStarting State = "starting"
	StateRunning  State = "running"
	StateStopping State = "stopping"
	StateStopped  State = "stopped"
	StateFailed   State = "failed"
)

// Health is a snapshot of discovery readiness and safe Kafka diagnostics.
type Health struct {
	State              State
	Ready              bool
	Consumer           kafka.ConsumerHealth
	TopicPartitions    int
	PartitionError     string
	LastAnnouncementAt time.Time
	LastPublishError   string
	Failure            *Failure
}

// Failure records a terminal discovery failure.
type Failure struct {
	Operation string
	Code      string
	At        time.Time
}

// Health reports readiness once Kafka has assigned the consumer every topic
// partition and the latest join or heartbeat was acknowledged recently.
func (d *Discovery) Health() Health {
	d.mu.Lock()
	defer d.mu.Unlock()
	h := d.status
	if h.Failure != nil {
		failure := *h.Failure
		h.Failure = &failure
	}
	if d.consumer != nil {
		h.Consumer = d.consumer.Health()
	}
	if h.State == StateRunning && h.Consumer.Ready && h.PartitionError == "" &&
		h.TopicPartitions > 0 && h.Consumer.AssignedClaims != h.TopicPartitions {
		h.PartitionError = "partition_assignment_mismatch"
	}
	h.Ready = h.State == StateRunning && d.runCtx.Err() == nil &&
		h.Consumer.Ready && h.TopicPartitions > 0 && h.PartitionError == "" &&
		h.LastPublishError == "" && !h.LastAnnouncementAt.IsZero() &&
		time.Since(h.LastAnnouncementAt) < d.dcfg.expiry()
	return h
}

// Done closes after shutdown or terminal failure and resource cleanup.
func (d *Discovery) Done() <-chan struct{} { return d.done }

func (d *Discovery) recordFailure(operation, code string, consumerHealth kafka.ConsumerHealth) {
	d.mu.Lock()
	d.status.State = StateFailed
	d.status.Consumer = consumerHealth
	d.status.Failure = &Failure{Operation: operation, Code: code, At: time.Now()}
	d.mu.Unlock()
	d.log.Error("discovery failed", "operation", operation, "error_code", code,
		"consumer_diagnostic", consumerHealth.LastError)
}

// Kafka errors may include record payloads, broker addresses and authentication
// details. Classify known errors without formatting the original error.
func kafkaErrorCode(err error) string {
	var kafkaErr sarama.KError
	var configErr sarama.ConfigurationError
	var networkErr net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, sarama.ErrOutOfBrokers):
		return "no_brokers"
	case errors.Is(err, kafka.ErrConsumerClosed):
		return "consumer_closed"
	case errors.As(err, &kafkaErr):
		return fmt.Sprintf("kafka_error_%d", int16(kafkaErr))
	case errors.As(err, &configErr):
		return "configuration_error"
	case errors.As(err, &networkErr):
		if networkErr.Timeout() {
			return "timeout"
		}
		return "network_error"
	default:
		return "kafka_operation_failed"
	}
}
