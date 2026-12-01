package servicediscovery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/routerarchitects/ra-common-mods/kafka"
)

var (
	ErrNotStarted     = errors.New("discovery not started")
	ErrAlreadyStarted = errors.New("discovery already started or stopped")
)

type consumerFactory func(kafka.BrokerConfig, kafka.ConsumerConfig, *slog.Logger, ...kafka.ConsumerOption) (kafka.Consumer, error)
type producerFactory func(kafka.BrokerConfig, kafka.ProducerConfig, ...kafka.ProducerOption) (kafka.Producer, error)

// Start initializes Kafka clients and starts discovery. Use Health to check readiness
// and Done to observe terminal failure or shutdown.
func (d *Discovery) Start(parent context.Context) error {
	return d.start(parent, kafka.NewConsumer, kafka.NewProducer, d.monitorPartitions)
}

func (d *Discovery) start(parent context.Context, newConsumer consumerFactory, newProducer producerFactory, monitorPartitions func(context.Context)) error {
	if parent == nil {
		parent = context.Background()
	}
	d.mu.Lock()
	if d.status.State != StateNew {
		state := d.status.State
		d.mu.Unlock()
		d.log.WarnContext(parent, "discovery start rejected", "state", state)
		return ErrAlreadyStarted
	}
	ctx, cancel := context.WithCancelCause(parent)
	d.runCtx = ctx
	d.cancel = cancel
	d.status.State = StateStarting
	d.mu.Unlock()

	d.log.InfoContext(ctx, "discovery starting")
	if err := ctx.Err(); err != nil {
		return d.failStart(ctx, cancel, "startup", err, nil)
	}
	consumer, err := newConsumer(d.kcfg.Broker, d.kcfg.Consumer, d.log)
	if err != nil {
		return d.failStart(ctx, cancel, "consumer_initialization", err, nil)
	}
	err = consumer.Subscribe(kafka.Subscription{
		Topic:       d.dcfg.Topic,
		Handler:     d.handleMessage,
		RetryPolicy: kafka.DefaultRetryPolicy(),
	})
	if err != nil {
		return d.failStart(ctx, cancel, "consumer_subscription", err, consumer)
	}
	if err := ctx.Err(); err != nil {
		return d.failStart(ctx, cancel, "startup", err, consumer)
	}
	producer, err := newProducer(d.kcfg.Broker, kafka.ProducerConfig(d.kcfg.Producer))
	if err != nil {
		return d.failStart(ctx, cancel, "producer_initialization", err, consumer)
	}

	d.mu.Lock()
	d.consumer = consumer
	d.producer = producer
	if ctx.Err() == nil {
		d.status.State = StateRunning
	}
	d.mu.Unlock()

	go d.run(ctx, cancel, consumer, producer, monitorPartitions)
	return ctx.Err()
}

func (d *Discovery) failStart(ctx context.Context, cancel context.CancelCauseFunc, operation string, err error, consumer kafka.Consumer) error {
	state := StateFailed
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		state = StateStopped
		d.log.Info("discovery startup canceled")
	} else {
		d.recordFailure(operation, kafkaErrorCode(err), kafka.ConsumerHealth{})
	}
	cancel(nil)
	var closeErr error
	if consumer != nil {
		closeErr = consumer.Close()
		d.logCloseError("consumer_close", closeErr)
	}
	d.finish(state, closeErr)
	return fmt.Errorf("discovery %s: %w", operation, errors.Join(err, closeErr))
}

func (d *Discovery) run(ctx context.Context, cancel context.CancelCauseFunc, consumer kafka.Consumer, producer kafka.Producer, monitorPartitions func(context.Context)) {
	var workers sync.WaitGroup
	workers.Go(func() { d.publisherLoop(ctx) })
	workers.Go(func() { d.sweeperLoop(ctx) })
	workers.Go(func() { monitorPartitions(ctx) })
	if ctx.Err() == nil {
		d.log.InfoContext(ctx, "discovery loops started")
	}

	runErr := consumer.Run(ctx)
	consumerHealth := consumer.Health()
	finalState := StateStopped
	ctxErr := ctx.Err()
	cancel(nil)
	var publishErr publishFailure
	switch {
	case errors.As(context.Cause(ctx), &publishErr):
		d.recordFailure("producer_publish", string(publishErr), consumerHealth)
		finalState = StateFailed
	case ctxErr == nil || (runErr != nil && !errors.Is(runErr, ctxErr) && !errors.Is(runErr, kafka.ErrConsumerClosed)):
		code := kafkaErrorCode(runErr)
		if runErr == nil {
			code = "unexpected_exit"
		}
		d.recordFailure("consumer_run", code, consumerHealth)
		finalState = StateFailed
	default:
		d.mu.Lock()
		d.status.State = StateStopping
		d.mu.Unlock()
	}
	d.log.Info("discovery shutting down", "terminal_failure", finalState == StateFailed)
	consumerErr := consumer.Close()
	d.logCloseError("consumer_close", consumerErr)
	workers.Wait()
	d.store.clear()

	// Serialize leave with manual publishes that were admitted before shutdown.
	d.publishMu.Lock()
	var leaveErr error
	if d.mayBeRegistered {
		leaveCtx, cancelLeave := context.WithTimeout(context.Background(), 3*time.Second)
		leaveErr = d.publish(leaveCtx, producer, EventLeave)
		cancelLeave()
	}
	producerErr := producer.Close()
	d.publishMu.Unlock()
	d.logCloseError("producer_close", producerErr)

	stopErr := errors.Join(consumerErr, leaveErr, producerErr)
	if stopErr == nil {
		d.log.Info("discovery shutdown complete", "state", finalState)
	} else {
		d.log.Warn("discovery shutdown completed with errors", "state", finalState)
	}
	d.mu.Lock()
	d.status.Consumer = consumer.Health()
	d.mu.Unlock()
	d.finish(finalState, stopErr)
}

func (d *Discovery) logCloseError(operation string, err error) {
	if err != nil {
		d.log.Warn("discovery cleanup failed", "operation", operation, "error_code", kafkaErrorCode(err))
	}
}

// Stop initiates shutdown and waits for best-effort leave and client cleanup.
// The caller's context bounds the wait. Cleanup continues if the wait expires.
func (d *Discovery) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	d.mu.Lock()
	switch d.status.State {
	case StateNew:
		d.status.State = StateStopping
		d.mu.Unlock()
		d.log.Debug("discovery stopped before startup")
		d.finish(StateStopped, nil)
	case StateStarting, StateRunning:
		d.status.State = StateStopping
		d.cancel(nil)
		d.mu.Unlock()
	default:
		d.mu.Unlock()
	}

	select {
	case <-d.done:
		return d.stopErr
	default:
	}
	select {
	case <-d.done:
		return d.stopErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *Discovery) finish(state State, err error) {
	d.mu.Lock()
	d.status.State = state
	d.stopErr = err
	d.consumer = nil
	d.producer = nil
	d.cancel = nil
	d.runCtx = nil
	d.mu.Unlock()
	d.releaseSingleton()
	close(d.done)
}
