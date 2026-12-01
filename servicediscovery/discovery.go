package servicediscovery

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"slices"
	"sync"
	"time"

	"github.com/routerarchitects/ra-common-mods/buildinfo"
	"github.com/routerarchitects/ra-common-mods/kafka"
)

var ErrSingletonAlreadyCreated = errors.New("discovery instance already created")

// Discovery manages consuming and publishing discovery events.
type Discovery struct {
	dcfg Config
	kcfg KafkaConfig
	log  *slog.Logger

	self Instance

	store *store

	mu              sync.Mutex
	status          Health
	runCtx          context.Context
	cancel          context.CancelCauseFunc
	done            chan struct{}
	stopErr         error
	consumer        kafka.Consumer
	producer        kafka.Producer
	publishMu       sync.Mutex
	mayBeRegistered bool
}

var (
	singletonMu sync.Mutex
	singleton   *Discovery
)

func New(dcfg Config, kcfg KafkaConfig, logger *slog.Logger) (*Discovery, error) {
	return newDiscovery(dcfg, kcfg, logger, GetServiceVersion())
}

func newDiscovery(dcfg Config, kcfg KafkaConfig, logger *slog.Logger, version string) (*Discovery, error) {
	singletonMu.Lock()
	defer singletonMu.Unlock()

	if logger == nil {
		logger = slog.Default()
	}
	if singleton != nil {
		logger.Warn("discovery initialization rejected", "error_code", "already_initialized")
		return nil, ErrSingletonAlreadyCreated
	}

	if err := errors.Join(validateConfig(dcfg, version), validateKafkaConfig(kcfg)); err != nil {
		logger.Error("invalid discovery configuration", "error", err)
		return nil, err
	}

	id := dcfg.InstanceID
	key := dcfg.InstanceKey
	if id == 0 {
		generatedID, err := randomInstanceID()
		if err != nil {
			logger.Error("discovery initialization failed", "error_code", "instance_id_generation_failed")
			return nil, fmt.Errorf("generate discovery instance ID: %w", err)
		}
		id = generatedID
	}
	if key == "" {
		key = sha256Hex(dcfg.PublicEndpoint)
	}

	self := Instance{
		ID:              id,
		Key:             key,
		Type:            dcfg.ServiceType,
		Version:         version,
		PrivateEndPoint: dcfg.PrivateEndpoint,
		PublicEndPoint:  dcfg.PublicEndpoint,
		LastSeenUTC:     time.Now().UTC(),
	}

	kcfg.Broker.Brokers = slices.Clone(kcfg.Broker.Brokers)
	kcfg.Producer.Partitioner = "hash"
	kcfg.Consumer.GroupID = fmt.Sprintf("%s-discovery-%d", dcfg.ServiceType, id)
	kcfg.Consumer.InitialOffset = dcfg.InitialOffset
	if kcfg.Consumer.InitialOffset == "" {
		kcfg.Consumer.InitialOffset = "newest"
	}

	singleton = &Discovery{
		dcfg: dcfg,
		kcfg: kcfg,
		log: logger.With("service_type", self.Type, "instance_id", self.ID,
			"topic", dcfg.Topic, "consumer_group", kcfg.Consumer.GroupID),
		self:   self,
		store:  newStore(self.PrivateEndPoint, self.ID, dcfg.Ordering),
		status: Health{State: StateNew},
		done:   make(chan struct{}),
	}
	singleton.log.Info("discovery configured",
		"initial_offset", kcfg.Consumer.InitialOffset, "partitioner", kcfg.Producer.Partitioner,
		"required_acks", kcfg.Producer.RequiredAcks, "producer_idempotent", kcfg.Producer.Idempotent,
		"keep_alive_interval", dcfg.KeepAliveInterval, "expires_after", dcfg.expiry(),
		"sweep_interval", dcfg.SweepInterval, "ordering", dcfg.Ordering)

	return singleton, nil
}

func GetServiceVersion() string {
	version := buildinfo.GetVersion()
	commitHash := buildinfo.GetCommitHash()
	if version == "" {
		version = commitHash
	} else {
		version = fmt.Sprintf("%s-%s", version, commitHash)
	}

	return version
}

// Store returns the local discovery store.
func (d *Discovery) Store() Store { return d.store }

// Self returns this instance's advertised identity.
func (d *Discovery) Self() Instance { return d.self }

func (d *Discovery) GetInstances() *Discovery {
	singletonMu.Lock()
	defer singletonMu.Unlock()
	return singleton
}

const announcementClockSkew = 2 * time.Second

func (d *Discovery) handleMessage(ctx context.Context, m *kafka.Message) error {
	if m == nil {
		return nil
	}
	var wm WireMessage
	if err := json.Unmarshal(m.Value, &wm); err != nil {
		d.log.DebugContext(ctx, "ignoring malformed discovery record", "partition", m.Partition, "offset", m.Offset)
		return nil
	}
	if wm.Type == "" || wm.PrivateEndPoint == "" || wm.ID == 0 {
		d.log.DebugContext(ctx, "ignoring discovery record with missing fields", "partition", m.Partition, "offset", m.Offset)
		return nil
	}
	// Never store self.
	if wm.PrivateEndPoint == d.self.PrivateEndPoint || wm.ID == d.self.ID {
		return nil
	}

	switch wm.Event {
	case EventJoin, EventKeepAlive:
		now := time.Now().UTC()
		seenAt := m.Timestamp.UTC()
		var reason string
		switch {
		case seenAt.IsZero():
			reason = "missing_timestamp"
		case seenAt.After(now.Add(announcementClockSkew)):
			reason = "future_timestamp"
		case now.Sub(seenAt) > d.dcfg.expiry():
			reason = "expired_announcement"
		}
		if reason != "" {
			d.log.DebugContext(ctx, "ignoring discovery announcement", "reason", reason,
				"partition", m.Partition, "offset", m.Offset)
			return nil
		}
		if seenAt.After(now) {
			seenAt = now
		}
		d.store.upsert(Instance{
			ID:              wm.ID,
			Key:             wm.Key,
			Type:            wm.Type,
			Version:         wm.Version,
			PrivateEndPoint: wm.PrivateEndPoint,
			PublicEndPoint:  wm.PublicEndPoint,
			LastSeenUTC:     seenAt,
		})
	case EventLeave:
		d.store.removeByTypeID(wm.Type, wm.ID)
	default:
		return nil
	}
	return nil
}

func randomInstanceID() (int64, error) {
	max := new(big.Int).SetUint64(^uint64(0) >> 1) // MaxInt64

	n, err := rand.Int(rand.Reader, max)
	if err != nil {
		return 0, err
	}
	return n.Int64() + 1, nil
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// MarshalWireMessage is exposed for tests/diagnostics.
func MarshalWireMessage(m WireMessage) ([]byte, error) {
	return json.Marshal(m)
}

// UnmarshalWireMessage is exposed for tests/diagnostics.
func UnmarshalWireMessage(b []byte) (WireMessage, error) {
	var m WireMessage
	err := json.Unmarshal(b, &m)
	return m, err
}

// SetOrdering updates the store ordering strategy.
func (d *Discovery) SetOrdering(ordering OrderingStrategy) {
	d.store.setOrdering(ordering)
}

func (d *Discovery) releaseSingleton() {
	singletonMu.Lock()
	defer singletonMu.Unlock()
	if singleton == d {
		singleton = nil
	}
}
