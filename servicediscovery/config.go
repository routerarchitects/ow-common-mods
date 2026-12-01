package servicediscovery

import (
	"errors"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/routerarchitects/ra-common-mods/kafka"
)

// OrderingStrategy controls how instances are ordered in GetServiceInstances.
type OrderingStrategy string

const (
	OrderingRoundRobin    OrderingStrategy = "round-robin"
	OrderingLastSeen      OrderingStrategy = "last-seen"
	OrderingLatestVersion OrderingStrategy = "latest-version"
	OrderingNone          OrderingStrategy = "none"
)

// Config holds environment-based configuration for service discovery.
type Config struct {
	// Topic is the Kafka topic name used for broadcasting and consuming service discovery messages.
	Topic string `env:"DISCOVERY_TOPIC,required"`
	// InitialOffset selects where a new discovery group starts. The default skips retained events.
	InitialOffset string `env:"DISCOVERY_INITIAL_OFFSET" envDefault:"newest"`

	// ServiceType is the name of the service (e.g., "auth-service", "payment-service").
	ServiceType string `env:"SERVICE_TYPE,required"`
	// PrivateEndpoint is the internal network address (host:port) where the service listens.
	PrivateEndpoint string `env:"SYSTEM_URI_PRIVATE,required"`
	// PublicEndpoint is the external network address (host:port) accessible to clients, if applicable.
	PublicEndpoint string `env:"SYSTEM_URI_PUBLIC,required"`

	// InstanceID is an optional stable unique identifier for the instance.
	// If not provided, a random ID is generated at startup.
	InstanceID int64 `env:"SYSTEM_INSTANCE_ID"`
	// InstanceKey is an optional stable key string for the instance.
	// If not provided, the public endpoint's SHA-256 digest is used.
	InstanceKey string `env:"SYSTEM_INSTANCE_KEY"`

	// KeepAliveInterval is the duration between sending heartbeat messages to the discovery topic.
	KeepAliveInterval time.Duration `env:"DISCOVERY_KEEPALIVE_INTERVAL" envDefault:"10s"`
	// ExpiryMultiplier determines the timeout for considering an instance offline.
	// Timeout = KeepAliveInterval * ExpiryMultiplier.
	ExpiryMultiplier int `env:"DISCOVERY_EXPIRY_MULTIPLIER" envDefault:"2"`
	// SweepInterval is the frequency at which the local registry removes expired instances.
	SweepInterval time.Duration `env:"DISCOVERY_SWEEP_INTERVAL" envDefault:"5s"`

	// Ordering defines the strategy for sorting service instances when identifying the "best" instance.
	Ordering OrderingStrategy `env:"DISCOVERY_ORDERING" envDefault:"last-seen"`
}

// KafkaConfig holds the broker, producer, and consumer settings used by discovery.
// Discovery sets the consumer's group and initial offset and requires an acknowledged hash producer.
type KafkaConfig struct {
	Broker   kafka.BrokerConfig
	Producer ProducerConfig       `envPrefix:"KAFKA_PRODUCER_"`
	Consumer kafka.ConsumerConfig `envPrefix:"KAFKA_CONSUMER_"`
}

// ProducerConfig uses leader acknowledgement and disables idempotency by default.
// Its fields match kafka.ProducerConfig so Start can pass the settings to Kafka.
type ProducerConfig struct {
	MaxMessageBytes int           `json:"max_message_bytes" yaml:"max_message_bytes" env:"MAX_MESSAGE_BYTES" envDefault:"1000000"`
	RequiredAcks    int16         `json:"required_acks" yaml:"required_acks" env:"REQUIRED_ACKS" envDefault:"1"`
	Timeout         time.Duration `json:"timeout" yaml:"timeout" env:"TIMEOUT" envDefault:"10s"`
	Compression     string        `json:"compression" yaml:"compression" env:"COMPRESSION" envDefault:"snappy"`
	Partitioner     string        `json:"partitioner" yaml:"partitioner" env:"PARTITIONER" envDefault:"hash"`
	Idempotent      bool          `json:"idempotent" yaml:"idempotent" env:"IDEMPOTENT" envDefault:"false"`
	MaxRetries      int           `json:"max_retries" yaml:"max_retries" env:"MAX_RETRIES" envDefault:"3"`
	RetryBackoff    time.Duration `json:"retry_backoff" yaml:"retry_backoff" env:"RETRY_BACKOFF" envDefault:"100ms"`
}

// DefaultProducerConfig returns discovery's defaults for programmatic configuration.
func DefaultProducerConfig() ProducerConfig {
	cfg := kafka.DefaultProducerConfig()
	cfg.RequiredAcks = 1
	cfg.Idempotent = false
	return ProducerConfig(cfg)
}

var kafkaTopicName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,249}$`)

func validateConfig(cfg Config, version string) error {
	var errs []error
	if cfg.Topic == "" {
		errs = append(errs, errors.New("topic is required"))
	} else if cfg.Topic == "." || cfg.Topic == ".." || !kafkaTopicName.MatchString(cfg.Topic) {
		errs = append(errs, errors.New("invalid topic name"))
	}
	if cfg.InitialOffset != "" && cfg.InitialOffset != "newest" && cfg.InitialOffset != "oldest" {
		errs = append(errs, errors.New("invalid discovery initial offset, expected newest or oldest"))
	}
	if strings.TrimSpace(cfg.ServiceType) == "" || strings.TrimSpace(cfg.ServiceType) != cfg.ServiceType {
		errs = append(errs, errors.New("service type is required and must have no surrounding whitespace"))
	}
	if strings.TrimSpace(version) == "" {
		errs = append(errs, errors.New("service version is required"))
	}
	if !validEndpoint(cfg.PrivateEndpoint) {
		errs = append(errs, errors.New("private endpoint must be a host:port or HTTP(S) URL without credentials, query or fragment"))
	}
	if !validEndpoint(cfg.PublicEndpoint) {
		errs = append(errs, errors.New("public endpoint must be a host:port or HTTP(S) URL without credentials, query or fragment"))
	}
	if cfg.InstanceID < 0 {
		errs = append(errs, errors.New("instance ID must be positive when configured"))
	}
	if cfg.KeepAliveInterval <= 0 {
		errs = append(errs, errors.New("keep-alive interval must be greater than zero"))
	}
	if cfg.ExpiryMultiplier < 1 {
		errs = append(errs, errors.New("expiry multiplier must be at least 1"))
	} else if cfg.KeepAliveInterval > time.Duration(math.MaxInt64)/time.Duration(cfg.ExpiryMultiplier) {
		errs = append(errs, errors.New("registry expiry exceeds the maximum duration"))
	}
	if cfg.SweepInterval <= 0 {
		errs = append(errs, errors.New("sweep interval must be greater than zero"))
	}
	switch cfg.Ordering {
	case OrderingRoundRobin, OrderingLastSeen, OrderingLatestVersion, OrderingNone:
	default:
		errs = append(errs, errors.New("invalid ordering strategy"))
	}
	return errors.Join(errs...)
}

func validEndpoint(endpoint string) bool {
	if strings.ContainsAny(endpoint, "?#") {
		return false
	}
	if !strings.Contains(endpoint, "://") {
		endpoint = "//" + endpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "" && u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	if u.Scheme != "" && u.Port() == "" {
		return !strings.HasSuffix(u.Host, ":")
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	return err == nil && port != 0 && (u.Scheme != "" || u.Path == "")
}

func validateKafkaConfig(cfg KafkaConfig) error {
	var errs []error
	if len(cfg.Broker.Brokers) == 0 {
		errs = append(errs, errors.New("at least one Kafka broker is required"))
	}
	if cfg.Producer.Partitioner != "" && cfg.Producer.Partitioner != "hash" {
		errs = append(errs, errors.New("discovery requires the hash Kafka producer partitioner"))
	}
	if cfg.Producer.RequiredAcks != -1 && cfg.Producer.RequiredAcks != 1 {
		errs = append(errs, errors.New("discovery requires Kafka producer acknowledgments (-1 or 1)"))
	} else if cfg.Producer.RequiredAcks == 1 && cfg.Producer.Idempotent {
		errs = append(errs, errors.New("discovery requires producer idempotency disabled with leader acknowledgment"))
	}
	return errors.Join(errs...)
}

func (cfg Config) expiry() time.Duration {
	return cfg.KeepAliveInterval * time.Duration(cfg.ExpiryMultiplier)
}
