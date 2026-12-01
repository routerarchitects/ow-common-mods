package servicediscovery

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/routerarchitects/ra-common-mods/kafka"
)

const testServiceVersion = "1.0.0-test"

// MockProducer satisfies the kafka.Producer interface (subset used by Discovery).
type MockProducer struct {
	Published []WireMessage
}

func (m *MockProducer) PublishJSON(ctx context.Context, topic string, key string, msg interface{}) error {
	wm, ok := msg.(WireMessage)
	if ok {
		m.Published = append(m.Published, wm)
	}
	return nil
}

func (m *MockProducer) Publish(ctx context.Context, topic string, key []byte, value []byte) error {
	return nil
}

func (m *MockProducer) PublishWithHeaders(ctx context.Context, topic string, key []byte, value []byte, headers []kafka.RecordHeader) error {
	return nil
}

func (m *MockProducer) Close() error {
	return nil
}

// helper to create a testable Discovery instance without connecting to real Kafka
func createTestDiscovery() (*Discovery, *MockProducer) {
	dcfg := Config{
		Topic:             "test-topic",
		ServiceType:       "my-service",
		PrivateEndpoint:   "127.0.0.1:9090",
		PublicEndpoint:    "public:9090",
		KeepAliveInterval: 10 * time.Second,
		ExpiryMultiplier:  2,
		SweepInterval:     5 * time.Second,
		InstanceID:        12345,
		InstanceKey:       "secret",
	}

	d := &Discovery{
		dcfg:   dcfg,
		log:    slog.Default(),
		status: Health{State: StateRunning},
		runCtx: context.Background(),
		done:   make(chan struct{}),
		self: Instance{
			ID:              dcfg.InstanceID,
			Key:             dcfg.InstanceKey,
			Type:            dcfg.ServiceType,
			Version:         testServiceVersion,
			PrivateEndPoint: dcfg.PrivateEndpoint,
			PublicEndPoint:  dcfg.PublicEndpoint,
			LastSeenUTC:     time.Now().UTC(),
		},
		store: newStore(dcfg.PrivateEndpoint, dcfg.InstanceID, OrderingLastSeen),
	}

	mockProd := &MockProducer{}
	d.producer = mockProd

	return d, mockProd
}

// TestDiscovery_HandleMessage_Join verifies that a 'join' event updates the store.
func TestDiscovery_HandleMessage_Join(t *testing.T) {
	d, _ := createTestDiscovery()

	// Simulate incoming message from another service
	otherID := int64(999)
	wm := WireMessage{
		Event:           EventJoin,
		ID:              otherID,
		Key:             "other-key",
		Type:            "other-service",
		Version:         "1.0.0",
		PrivateEndPoint: "10.0.0.9:8080",
	}
	payload, _ := json.Marshal(wm)
	kMsg := &kafka.Message{
		Value:     payload,
		Timestamp: time.Now(),
	}

	// Action
	d.handleMessage(context.Background(), kMsg)

	// Assert
	instances := d.Store().GetAllServiceInstances("other-service")
	if len(instances) != 1 {
		t.Fatalf("Expected 1 instance, got %d", len(instances))
	}
	if instances[0].ID != otherID {
		t.Errorf("Expected ID %d, got %d", otherID, instances[0].ID)
	}
}

func TestDiscovery_AnnouncementFreshness(t *testing.T) {
	for _, tc := range []struct {
		name      string
		event     EventType
		offset    time.Duration
		missing   bool
		wantValid bool
	}{
		{name: "expired join", event: EventJoin, offset: -time.Minute},
		{name: "expired keep-alive", event: EventKeepAlive, offset: -time.Minute},
		{name: "fresh keep-alive", event: EventKeepAlive, offset: -5 * time.Second, wantValid: true},
		{name: "missing timestamp", event: EventJoin, missing: true},
		{name: "far future", event: EventJoin, offset: time.Minute},
		{name: "small clock skew", event: EventKeepAlive, offset: time.Second, wantValid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := createTestDiscovery()
			now := time.Now().UTC()
			recordTime := now.Add(tc.offset)
			if tc.missing {
				recordTime = time.Time{}
			}
			payload, err := MarshalWireMessage(WireMessage{
				Event: tc.event, ID: 1, Type: "other-service", PrivateEndPoint: "peer:8080",
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := d.handleMessage(t.Context(), &kafka.Message{Value: payload, Timestamp: recordTime}); err != nil {
				t.Fatal(err)
			}
			peer := d.Store().GetServiceInstances("other-service")
			if !tc.wantValid {
				if peer != nil {
					t.Fatal("invalid announcement registered a peer")
				}
				return
			}
			if peer == nil {
				t.Fatal("valid announcement did not register a peer")
			}
			if tc.offset <= 0 && !peer.LastSeenUTC.Equal(recordTime) {
				t.Errorf("last seen %s, want record time %s", peer.LastSeenUTC, recordTime)
			}
			if tc.offset > 0 && (peer.LastSeenUTC.Before(now) || peer.LastSeenUTC.After(time.Now())) {
				t.Errorf("last seen %s, want local time for future timestamp", peer.LastSeenUTC)
			}
		})
	}
}

// TestDiscovery_HandleMessage_Leave verifies that a 'leave' event removes the instance.
func TestDiscovery_HandleMessage_Leave(t *testing.T) {
	d, _ := createTestDiscovery()

	// 1. Add instance via Join
	otherID := int64(888)
	wmJoin := WireMessage{
		Event:           EventJoin,
		ID:              otherID,
		Type:            "temp-service",
		PrivateEndPoint: "10.0.0.8:8080",
	}
	joinPayload, _ := json.Marshal(wmJoin)
	d.handleMessage(context.Background(), &kafka.Message{Value: joinPayload, Timestamp: time.Now()})

	// Verify added
	if len(d.Store().GetAllServiceInstances("temp-service")) != 1 {
		t.Fatal("Setup failed: instance not added")
	}

	// 2. Simulate Leave
	wmLeave := wmJoin
	wmLeave.Event = EventLeave
	leavePayload, _ := json.Marshal(wmLeave)

	// Action
	d.handleMessage(context.Background(), &kafka.Message{Value: leavePayload})

	// Assert
	instances := d.Store().GetAllServiceInstances("temp-service")
	if len(instances) != 0 {
		t.Errorf("Expected 0 instances after leave, got %d", len(instances))
	}
}

// TestDiscovery_HandleMessage_Self verifies that messages from itself are ignored.
func TestDiscovery_HandleMessage_Self(t *testing.T) {
	d, _ := createTestDiscovery()

	// Msg with SAME ID and Endpoint as the 'd' instance
	wm := WireMessage{
		Event:           EventJoin,
		ID:              d.Self().ID,
		Type:            d.Self().Type,
		PrivateEndPoint: d.Self().PrivateEndPoint,
	}
	payload, _ := json.Marshal(wm)

	// Action
	d.handleMessage(context.Background(), &kafka.Message{Value: payload, Timestamp: time.Now()})

	// Assert internal state to ensure self was never inserted.
	d.store.mu.RLock()
	defer d.store.mu.RUnlock()
	typeMap := d.store.byTypeID[d.Self().Type]
	if typeMap != nil {
		if _, ok := typeMap[d.Self().ID]; ok {
			t.Errorf("self instance should not be inserted into store")
		}
	}
}

// TestDiscovery_PublishNow_Integration verifies that we can manually trigger a publish using the mock.
func TestDiscovery_PublishNow_Integration(t *testing.T) {
	d, mockProd := createTestDiscovery()

	// Action
	err := d.PublishNow(context.Background(), EventKeepAlive)
	if err != nil {
		t.Fatalf("PublishNow failed: %v", err)
	}

	// Assert
	if len(mockProd.Published) != 1 {
		t.Fatalf("Expected 1 published message, got %d", len(mockProd.Published))
	}
	msg := mockProd.Published[0]
	if msg.Event != EventKeepAlive {
		t.Errorf("Expected EventKeepAlive, got %s", msg.Event)
	}
	if msg.ID != d.Self().ID {
		t.Errorf("Expected ID %d in message, got %d", d.Self().ID, msg.ID)
	}
}

func TestNew_Validation(t *testing.T) {
	valid := Config{
		Topic:             "discovery",
		ServiceType:       "svc-a",
		PrivateEndpoint:   "10.0.0.1:8080",
		PublicEndpoint:    "svc-a.example.com:443",
		KeepAliveInterval: 10 * time.Second,
		ExpiryMultiplier:  2,
		SweepInterval:     5 * time.Second,
		Ordering:          OrderingLastSeen,
	}

	// Direct validation assertions avoid singleton side effects.
	if err := validateConfig(valid, testServiceVersion); err != nil {
		t.Fatalf("valid configuration: %v", err)
	}
	if err := validateConfig(valid, ""); err == nil || !strings.Contains(err.Error(), "service version is required") {
		t.Fatalf("expected missing-version validation error, got: %v", err)
	}

	invalid := valid
	invalid.Topic = ""
	invalid.InitialOffset = "invalid"
	invalid.KeepAliveInterval = 0
	invalid.ExpiryMultiplier = 0
	invalid.SweepInterval = 0
	invalid.Ordering = OrderingStrategy("bad-ordering")

	err := validateConfig(invalid, testServiceVersion)
	if err == nil {
		t.Fatal("expected validation error, got nil")
	}

	msg := err.Error()
	for _, expected := range []string{
		"topic is required",
		"invalid discovery initial offset",
		"keep-alive interval must be greater than zero",
		"expiry multiplier must be at least 1",
		"sweep interval must be greater than zero",
		"invalid ordering strategy",
	} {
		if !strings.Contains(msg, expected) {
			t.Fatalf("expected error to contain %q, got: %s", expected, msg)
		}
	}
}

func TestNew_ValidConfig(t *testing.T) {
	cfg := Config{
		Topic:             "discovery",
		ServiceType:       "svc-a",
		PrivateEndpoint:   "10.0.0.1:8080",
		PublicEndpoint:    "svc-a.example.com:443",
		InstanceID:        42,
		KeepAliveInterval: 10 * time.Second,
		ExpiryMultiplier:  2,
		SweepInterval:     5 * time.Second,
		Ordering:          OrderingLastSeen,
	}

	kcfg := testKafkaConfig()
	kcfg.Consumer.GroupID = "shared-inventory-group"
	kcfg.Producer.Partitioner = ""
	d, err := newDiscovery(cfg, kcfg, nil, testServiceVersion)
	if err != nil {
		t.Fatalf("expected New to succeed, got: %v", err)
	}
	t.Cleanup(func() {
		_ = d.Stop(context.Background())
	})
	if got := d.kcfg.Consumer.GroupID; got != "svc-a-discovery-42" {
		t.Errorf("discovery group = %q, want svc-a-discovery-42", got)
	}
	if got := d.kcfg.Consumer.InitialOffset; got != "newest" {
		t.Errorf("discovery initial offset = %q, want newest", got)
	}
	if got := d.kcfg.Producer.Partitioner; got != "hash" {
		t.Errorf("discovery producer partitioner = %q, want hash", got)
	}
	if got := d.Self().Version; got != testServiceVersion {
		t.Errorf("discovery version = %q, want %q", got, testServiceVersion)
	}
}

func TestNew_Singleton(t *testing.T) {
	cfg := Config{
		Topic:             "discovery",
		ServiceType:       "svc-a",
		PrivateEndpoint:   "10.0.0.1:8080",
		PublicEndpoint:    "svc-a.example.com:443",
		KeepAliveInterval: 10 * time.Second,
		ExpiryMultiplier:  2,
		SweepInterval:     5 * time.Second,
		Ordering:          OrderingLastSeen,
	}

	first, err := newDiscovery(cfg, testKafkaConfig(), nil, testServiceVersion)
	if err != nil {
		t.Fatalf("expected first New call to succeed, got: %v", err)
	}
	defer func() { _ = first.Stop(context.Background()) }()

	_, err = newDiscovery(cfg, testKafkaConfig(), nil, testServiceVersion)
	if !errors.Is(err, ErrSingletonAlreadyCreated) {
		t.Fatalf("expected ErrSingletonAlreadyCreated, got: %v", err)
	}

	if err := first.Stop(context.Background()); err != nil {
		t.Fatalf("expected first instance to stop cleanly, got: %v", err)
	}

	cfg.InitialOffset = "oldest"
	second, err := newDiscovery(cfg, testKafkaConfig(), nil, testServiceVersion)
	if err != nil {
		t.Fatalf("expected New to succeed after Stop, got: %v", err)
	}
	t.Cleanup(func() { _ = second.Stop(context.Background()) })
	if got := second.kcfg.Consumer.InitialOffset; got != "oldest" {
		t.Errorf("discovery initial offset = %q, want oldest", got)
	}
	consumer := &lifecycleConsumer{exit: make(chan error, 1)}
	if err := startWithClients(second, nil, consumer, &lifecycleProducer{}); err != nil {
		t.Fatal(err)
	}
	consumer.exit <- errors.New("terminal consumer failure")
	waitDone(t, second.Done())
	third, err := newDiscovery(cfg, testKafkaConfig(), nil, testServiceVersion)
	if err != nil {
		t.Fatalf("expected New to succeed after terminal cleanup, got: %v", err)
	}
	stopTestDiscovery(t, third)
}

func TestDiscovery_StartRejectsInvalidSubscription(t *testing.T) {
	d := testLifecycle()
	d.dcfg.Topic = "invalid topic"

	err := d.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "invalid topic") {
		t.Fatalf("Start error = %v, want invalid topic error", err)
	}
	if err := d.Stop(context.Background()); err != nil {
		t.Fatalf("Stop after failed Start: %v", err)
	}
	if health := d.Health(); health.Ready || health.State != StateFailed || health.Failure == nil || health.Failure.Operation != "consumer_subscription" {
		t.Fatalf("unexpected health after failed subscription: %+v", health)
	}
}
