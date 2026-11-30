package servicediscovery

import (
	"context"
	"errors"
	"time"

	"github.com/routerarchitects/ra-common-mods/kafka"
)

func (d *Discovery) publisherLoop(ctx context.Context) {
	ticker := time.NewTicker(d.dcfg.KeepAliveInterval)
	defer ticker.Stop()

	event := EventJoin
	for ctx.Err() == nil {
		if err := d.publishActive(ctx, event); err == nil {
			event = EventKeepAlive
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (d *Discovery) sweeperLoop(ctx context.Context) {
	ticker := time.NewTicker(d.dcfg.SweepInterval)
	defer ticker.Stop()

	expiry := d.dcfg.expiry()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if count := d.store.sweepExpired(time.Now().UTC(), expiry); count > 0 {
				d.log.DebugContext(ctx, "expired discovery peers", "count", count, "expires_after", expiry)
			}
		}
	}
}

// PublishNow publishes a discovery event immediately.
func (d *Discovery) PublishNow(ctx context.Context, event EventType) error {
	switch event {
	case EventJoin, EventKeepAlive, EventLeave:
		return d.publishActive(ctx, event)
	default:
		return errors.New("unknown discovery event")
	}
}

func (d *Discovery) publishActive(ctx context.Context, event EventType) error {
	if ctx == nil {
		ctx = context.Background()
	}
	d.mu.Lock()
	producer := d.producer
	runCtx := d.runCtx
	running := d.status.State == StateRunning
	d.mu.Unlock()
	if !running || runCtx.Err() != nil {
		return ErrNotStarted
	}

	d.publishMu.Lock()
	defer d.publishMu.Unlock()
	if runCtx.Err() != nil {
		return ErrNotStarted
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return d.publish(ctx, producer, event)
}

// publish is serialized by publishMu so the final leave follows in-flight announcements.
func (d *Discovery) publish(ctx context.Context, producer kafka.Producer, event EventType) error {
	if event != EventLeave {
		// A timeout can occur after Kafka accepted a record.
		d.mayBeRegistered = true
	}
	msg := WireMessage{
		Event:           event,
		ID:              d.self.ID,
		Key:             d.self.Key,
		PrivateEndPoint: d.self.PrivateEndPoint,
		PublicEndPoint:  d.self.PublicEndPoint,
		Type:            d.self.Type,
		Version:         d.self.Version,
	}
	err := producer.PublishJSON(ctx, d.dcfg.Topic, d.self.PrivateEndPoint, msg)
	if event != EventLeave && ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return err
	}

	d.mu.Lock()
	previous := d.status.LastPublishError
	if err == nil {
		d.status.LastPublishError = ""
		if event == EventLeave {
			d.mayBeRegistered = false
			d.status.LastAnnouncementAt = time.Time{}
		} else {
			d.status.LastAnnouncementAt = time.Now()
		}
	} else {
		d.status.LastPublishError = kafkaErrorCode(err)
	}
	code := d.status.LastPublishError
	d.mu.Unlock()

	switch {
	case err != nil && (event == EventLeave || code != previous):
		d.log.WarnContext(ctx, "discovery event publish failed", "event", event, "error_code", code)
	case err != nil:
		d.log.DebugContext(ctx, "discovery event publish failed", "event", event, "error_code", code)
	case event == EventJoin || event == EventLeave:
		d.log.InfoContext(ctx, "published discovery event", "event", event)
	case previous != "":
		d.log.InfoContext(ctx, "discovery publishing recovered", "event", event)
	default:
		d.log.DebugContext(ctx, "published discovery event", "event", event)
	}
	return err
}
