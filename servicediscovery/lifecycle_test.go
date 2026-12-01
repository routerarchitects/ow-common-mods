package servicediscovery

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/IBM/sarama"
	"github.com/routerarchitects/ra-common-mods/kafka"
)

func testKafkaConfig() KafkaConfig {
	cfg := KafkaConfig{
		Broker:   kafka.DefaultBrokerConfig(),
		Producer: DefaultProducerConfig(),
		Consumer: kafka.DefaultConsumerConfig(),
	}
	cfg.Broker.Brokers = []string{"127.0.0.1:1"}
	cfg.Consumer.GroupID = "test-discovery-12345"
	return cfg
}

func testLifecycle() *Discovery {
	d, _ := createTestDiscovery()
	d.dcfg.ExpiryMultiplier = 2
	d.dcfg.Ordering = OrderingLastSeen
	d.kcfg = testKafkaConfig()
	d.producer = nil
	d.status = Health{State: StateNew}
	return d
}

type lifecycleConsumer struct {
	exit   chan error
	ready  atomic.Bool
	closed atomic.Int32
}

func (c *lifecycleConsumer) Subscribe(kafka.Subscription) error { return nil }

func (c *lifecycleConsumer) Run(ctx context.Context) error {
	c.ready.Store(true)
	defer c.ready.Store(false)
	select {
	case err := <-c.exit:
		return err
	case <-ctx.Done():
		return nil
	}
}

func (c *lifecycleConsumer) Health() kafka.ConsumerHealth {
	if c.ready.Load() {
		return kafka.ConsumerHealth{Ready: true, State: kafka.ConsumerStateRunning, AssignedClaims: 3}
	}
	return kafka.ConsumerHealth{State: kafka.ConsumerStateStopped}
}

func (c *lifecycleConsumer) Close() error {
	c.closed.Add(1)
	return nil
}

type lifecycleProducer struct {
	MockProducer
	send   func(context.Context, EventType) error
	events []EventType
	closed int
}

func (p *lifecycleProducer) PublishJSON(ctx context.Context, _ string, _ string, payload interface{}) error {
	event := payload.(WireMessage).Event
	p.events = append(p.events, event)
	if p.send != nil {
		return p.send(ctx, event)
	}
	return nil
}

func (p *lifecycleProducer) Close() error {
	p.closed++
	return nil
}

func startWithClients(d *Discovery, ctx context.Context, consumer *lifecycleConsumer, producer *lifecycleProducer) error {
	return d.start(ctx,
		func(kafka.BrokerConfig, kafka.ConsumerConfig, *slog.Logger, ...kafka.ConsumerOption) (kafka.Consumer, error) {
			return consumer, nil
		},
		func(kafka.BrokerConfig, kafka.ProducerConfig, ...kafka.ProducerOption) (kafka.Producer, error) {
			return producer, nil
		},
		func(context.Context) { d.recordPartitionMetadata(3, nil) },
	)
}

func eventually(t *testing.T, condition func() bool) {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for !condition() {
		select {
		case <-ticker.C:
		case <-timeout.C:
			t.Fatal("condition not met before deadline")
		}
	}
}

func waitDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("discovery did not shut down before deadline")
	}
}

func stopTestDiscovery(t *testing.T, d *Discovery) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := d.Stop(ctx); err != nil {
			t.Errorf("discovery Stop: %v", err)
		}
	})
}

func TestTerminalConsumerExitWithdrawsRegistration(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code string
	}{
		{"fatal error", errors.New("private-secret-from-broker"), "kafka_operation_failed"},
		{"unexpected clean exit", nil, "unexpected_exit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var log bytes.Buffer
			d := testLifecycle()
			d.log = slog.New(slog.NewJSONHandler(&log, nil)).With("service_type", "svc", "instance_id", 42, "topic", "service_events", "consumer_group", "svc-discovery-42")
			d.store.upsert(Instance{ID: 2, Type: "peer", PrivateEndPoint: "peer:80", LastSeenUTC: time.Now()})
			c := &lifecycleConsumer{exit: make(chan error, 1)}
			p := &lifecycleProducer{}
			stopTestDiscovery(t, d)
			if err := startWithClients(d, nil, c, p); err != nil {
				t.Fatal(err)
			}
			eventually(t, func() bool { return d.Health().Ready })
			c.exit <- tc.err
			waitDone(t, d.Done())
			health := d.Health()
			if health.Ready || health.State != StateFailed || health.Failure == nil ||
				health.Failure.Code != tc.code || health.Failure.Operation != "consumer_run" {
				t.Fatalf("unexpected health after terminal exit: %+v", health)
			}
			if err := d.PublishNow(nil, EventKeepAlive); !errors.Is(err, ErrNotStarted) {
				t.Fatalf("publish after failure: %v", err)
			}
			if !slices.Equal(p.events, []EventType{EventJoin, EventLeave}) || p.closed != 1 || c.closed.Load() != 1 {
				t.Fatalf("cleanup events %v, producer closes %d, consumer closes %d", p.events, p.closed, c.closed.Load())
			}
			if peers := d.Store().GetAllServiceInstances("peer"); len(peers) != 0 {
				t.Fatal("registry retained peers after terminal exit")
			}
			if strings.Contains(log.String(), "private-secret") || strings.Contains(log.String(), d.self.Key) {
				t.Fatal("a raw broker error or instance key was logged")
			}
			for _, field := range []string{"service_type", "instance_id", "topic", "consumer_group", "consumer_run", tc.code} {
				if !strings.Contains(log.String(), field) {
					t.Errorf("missing failure log field %q", field)
				}
			}
		})
	}
}

func TestDiscoveryRetriesJoinAndReportsPublishDegradation(t *testing.T) {
	d := testLifecycle()
	d.dcfg.KeepAliveInterval = 25 * time.Millisecond
	d.dcfg.ExpiryMultiplier = 100
	c := &lifecycleConsumer{exit: make(chan error)}
	var publishAllowed atomic.Bool
	p := &lifecycleProducer{send: func(_ context.Context, event EventType) error {
		if event != EventLeave && !publishAllowed.Load() {
			return context.DeadlineExceeded
		}
		return nil
	}}
	stopTestDiscovery(t, d)
	if err := startWithClients(d, nil, c, p); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		h := d.Health()
		return !h.Ready && h.Consumer.Ready && h.LastPublishError == "timeout"
	})
	publishAllowed.Store(true)
	eventually(t, func() bool { return d.Health().Ready })
	publishAllowed.Store(false)
	eventually(t, func() bool {
		h := d.Health()
		return !h.Ready && h.LastPublishError == "timeout" && !h.LastAnnouncementAt.IsZero()
	})
	publishAllowed.Store(true)
	eventually(t, func() bool { return d.Health().Ready })
	if err := d.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(p.events) < 4 || p.events[0] != EventJoin || p.events[1] != EventJoin || p.events[len(p.events)-1] != EventLeave {
		t.Fatalf("expected join retry, heartbeats and final leave, got %v", p.events)
	}
}

func TestDiscoveryRequiresCompletePartitionCoverage(t *testing.T) {
	d := testLifecycle()
	stopTestDiscovery(t, d)
	if err := startWithClients(d, nil, &lifecycleConsumer{exit: make(chan error)}, &lifecycleProducer{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return d.Health().Ready })

	d.recordPartitionMetadata(4, nil)
	if h := d.Health(); h.Ready || h.PartitionError != "partition_assignment_mismatch" || h.TopicPartitions != 4 {
		t.Fatalf("partial coverage should make discovery unready: %+v", h)
	}
	d.recordPartitionMetadata(3, nil)
	if h := d.Health(); !h.Ready || h.PartitionError != "" {
		t.Fatalf("full coverage should restore readiness: %+v", h)
	}
	d.recordPartitionMetadata(0, sarama.ErrOutOfBrokers)
	if h := d.Health(); h.Ready || h.PartitionError != "metadata_no_brokers" || h.TopicPartitions != 3 {
		t.Fatalf("unavailable metadata should make discovery unready: %+v", h)
	}
	d.recordPartitionMetadata(3, nil)
	if h := d.Health(); !h.Ready {
		t.Fatalf("metadata recovery should restore readiness: %+v", h)
	}
}

func TestPermanentPublishFailureStopsDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code string
	}{
		{"automatic heartbeat authorization failure", &sarama.ProducerError{Err: sarama.ErrTopicAuthorizationFailed}, "authorization_failed"},
		{"manual publish with closed producer", kafka.ErrProducerClosed, "producer_closed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := testLifecycle()
			d.dcfg.KeepAliveInterval = time.Hour
			if tc.err != kafka.ErrProducerClosed {
				d.dcfg.KeepAliveInterval = 25 * time.Millisecond
			}
			var fail atomic.Bool
			c := &lifecycleConsumer{exit: make(chan error)}
			p := &lifecycleProducer{send: func(_ context.Context, event EventType) error {
				if event == EventKeepAlive && fail.Load() {
					return tc.err
				}
				return nil
			}}
			stopTestDiscovery(t, d)
			if err := startWithClients(d, nil, c, p); err != nil {
				t.Fatal(err)
			}
			eventually(t, func() bool { return d.Health().Ready })
			fail.Store(true)
			if tc.err == kafka.ErrProducerClosed {
				if err := d.PublishNow(t.Context(), EventKeepAlive); !errors.Is(err, tc.err) {
					t.Fatalf("publish error = %v, want %v", err, tc.err)
				}
			}
			waitDone(t, d.Done())
			h := d.Health()
			if h.Ready || h.State != StateFailed || h.Failure == nil || h.Failure.Operation != "producer_publish" || h.Failure.Code != tc.code {
				t.Fatalf("unexpected health after permanent publish failure: %+v", h)
			}
			if p.events[len(p.events)-1] != EventLeave || p.closed != 1 || c.closed.Load() != 1 {
				t.Fatalf("cleanup events %v, producer closes %d, consumer closes %d", p.events, p.closed, c.closed.Load())
			}
		})
	}
}

func TestConcurrentStopDrainsPublishBeforeLeave(t *testing.T) {
	d := testLifecycle()
	c := &lifecycleConsumer{exit: make(chan error)}
	inFlight := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	p := &lifecycleProducer{send: func(ctx context.Context, event EventType) error {
		if event == EventKeepAlive {
			close(inFlight)
			<-release
		}
		if event == EventLeave {
			return ctx.Err()
		}
		return nil
	}}
	stopTestDiscovery(t, d)
	defer releaseOnce.Do(func() { close(release) })
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	if err := startWithClients(d, parent, c, p); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return d.Health().Ready })

	published := make(chan error, 1)
	go func() { published <- d.PublishNow(context.Background(), EventKeepAlive) }()
	waitDone(t, inFlight)
	cancelParent()

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if err := d.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timed Stop returned %v", err)
	}
	if health := d.Health(); health.Ready || health.State != StateStopping {
		t.Fatalf("expected unavailable discovery during drain, got %+v", health)
	}
	if err := startWithClients(d, nil, c, p); !errors.Is(err, ErrAlreadyStarted) {
		t.Fatalf("concurrent Start returned %v", err)
	}
	stops := make(chan error, 4)
	for range cap(stops) {
		go func() { stops <- d.Stop(context.Background()) }()
	}
	releaseOnce.Do(func() { close(release) })
	waitDone(t, d.Done())
	for range cap(stops) {
		if err := <-stops; err != nil {
			t.Fatalf("concurrent Stop returned %v", err)
		}
	}
	if err := <-published; err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.events, []EventType{EventJoin, EventKeepAlive, EventLeave}) || p.closed != 1 || c.closed.Load() != 1 {
		t.Fatalf("cleanup events %v, producer closes %d, consumer closes %d", p.events, p.closed, c.closed.Load())
	}
}

func TestStopDuringStartup(t *testing.T) {
	d := testLifecycle()
	c := &lifecycleConsumer{exit: make(chan error)}
	p := &lifecycleProducer{}
	creating := make(chan struct{})
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	started := make(chan error, 1)
	go func() {
		started <- d.start(nil,
			func(kafka.BrokerConfig, kafka.ConsumerConfig, *slog.Logger, ...kafka.ConsumerOption) (kafka.Consumer, error) {
				return c, nil
			},
			func(kafka.BrokerConfig, kafka.ProducerConfig, ...kafka.ProducerOption) (kafka.Producer, error) {
				close(creating)
				<-release
				return p, nil
			},
			func(context.Context) {},
		)
	}()
	waitDone(t, creating)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if err := d.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop while startup was blocked returned %v", err)
	}
	close(release)
	waitDone(t, d.Done())
	if err := <-started; !errors.Is(err, context.Canceled) {
		t.Fatalf("Start when stopped returned %v", err)
	}
	if h := d.Health(); h.State != StateStopped || h.Failure != nil || h.Ready {
		t.Fatalf("unexpected health after canceled startup: %+v", h)
	}
	if c.closed.Load() != 1 || p.closed != 1 || len(p.events) != 0 {
		t.Fatalf("canceled startup leaked resources or advertised: %v", p.events)
	}
}

func TestDiscoveryValidationRejectsUnsafeConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Config)
		want string
	}{
		{"reserved topic", func(c *Config) { c.Topic = ".." }, "invalid topic"},
		{"negative ID", func(c *Config) { c.InstanceID = -1 }, "instance ID"},
		{"credentials in URI", func(c *Config) { c.PrivateEndpoint = "https://user:secret@host:443" }, "private endpoint"},
		{"invalid port", func(c *Config) { c.PublicEndpoint = "https://host:65536" }, "public endpoint"},
		{"expiry overflow", func(c *Config) { c.KeepAliveInterval = math.MaxInt64 }, "registry expiry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testLifecycle().dcfg
			tc.edit(&cfg)
			err := validateConfig(cfg, testServiceVersion)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "secret") {
				t.Fatalf("unexpected validation error: %v", err)
			}
		})
	}

	cfg := testKafkaConfig()
	cfg.Producer.Partitioner = "roundrobin"
	cfg.Producer.RequiredAcks = 0
	if err := validateKafkaConfig(cfg); err == nil || !strings.Contains(err.Error(), "hash") || !strings.Contains(err.Error(), "acknowledgments") {
		t.Fatalf("unexpected Kafka validation error: %v", err)
	}
}

func TestDiscoveryProducerAcknowledgementModes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		acks       int16
		idempotent bool
		wantError  bool
	}{
		{name: "leader acknowledgement", acks: 1},
		{name: "all in-sync replicas", acks: -1},
		{name: "all in-sync replicas and idempotency", acks: -1, idempotent: true},
		{name: "leader acknowledgement with idempotency", acks: 1, idempotent: true, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testKafkaConfig()
			cfg.Producer.RequiredAcks = tc.acks
			cfg.Producer.Idempotent = tc.idempotent
			err := validateKafkaConfig(cfg)
			if (err != nil) != tc.wantError {
				t.Fatalf("validateKafkaConfig returned %v, expected error = %t", err, tc.wantError)
			}
		})
	}
}
