// Package stream is concord's NATS JetStream transport for domain events. It
// provides the production event.Sink (a Publisher) that the daemon's async
// emitter drains to, publishing each event to a durable stream so a
// late-connecting viewer can replay the recent window. The daemon is a producer
// only; consumption (event-web) lives elsewhere.
package stream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/Kminhas21/concord/internal/event"
)

const (
	// StreamName is the durable JetStream stream concord events live in.
	StreamName = "CONCORD_EVENTS"
	// Subject is the subject all concord domain events are published to.
	Subject = "concord.events"
	// MaxMsgs bounds the stream so replay for late viewers stays a recent window
	// rather than growing without limit (LimitsPolicy retention).
	MaxMsgs = 10000

	// closeTimeout bounds Publisher.Close when the NATS client is stuck.
	closeTimeout = time.Second
)

// Publisher publishes domain events to the durable JetStream stream. It
// satisfies event.Sink, so an event.AsyncEmitter drains to it off the
// coordination path.
type Publisher struct {
	nc *nats.Conn
	js jetstream.JetStream
}

var _ event.Sink = (*Publisher)(nil)

// Connect dials NATS at url, ensures the durable stream exists, and returns a
// Publisher. It retries the initial connection and reconnects indefinitely, so a
// daemon that starts before NATS is ready (e.g. compose start-order) still wires
// up events once NATS accepts, and survives a NATS restart at runtime. The
// stream-ensure is bounded by ctx: the caller passes a startup deadline so a
// permanently-absent NATS degrades to emission-disabled rather than hanging.
// The stream is created-or-updated idempotently, so repeated starts converge.
func Connect(ctx context.Context, url string) (*Publisher, error) {
	nc, js, err := connect(ctx, url)
	if err != nil {
		return nil, err
	}
	return &Publisher{nc: nc, js: js}, nil
}

// connectNATS dials NATS with concord's retry/reconnect policy so a client that
// starts before NATS is ready still wires up once it accepts, and survives a
// NATS restart. It is shared by the producer (Connect) and the consumer.
func connectNATS(url string) (*nats.Conn, error) {
	nc, err := nats.Connect(url,
		nats.RetryOnFailedConnect(true),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(2*time.Second),
	)
	if err != nil {
		return nil, fmt.Errorf("connect nats: %w", err)
	}
	return nc, nil
}

// connect dials NATS and ensures the durable stream exists, returning the
// connection and a JetStream handle. The stream-ensure is bounded by ctx.
func connect(ctx context.Context, url string) (*nats.Conn, jetstream.JetStream, error) {
	nc, err := connectNATS(url)
	if err != nil {
		return nil, nil, err
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, nil, fmt.Errorf("jetstream: %w", err)
	}
	if _, err := js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:      StreamName,
		Subjects:  []string{Subject},
		Retention: jetstream.LimitsPolicy,
		MaxMsgs:   MaxMsgs,
		Storage:   jetstream.FileStorage,
	}); err != nil {
		nc.Close()
		return nil, nil, fmt.Errorf("ensure stream: %w", err)
	}
	return nc, js, nil
}

// Publish marshals e to JSON and publishes it to the stream subject. It returns
// an error when NATS is unreachable or the publish is not acknowledged; the
// caller (the async emitter) treats that as a dropped event (ADR-0009).
func (p *Publisher) Publish(ctx context.Context, e event.Event) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if _, err := p.js.Publish(ctx, Subject, b); err != nil {
		return fmt.Errorf("publish event: %w", err)
	}
	return nil
}

// Close drains in-flight publishes and closes the NATS connection. It waits at
// most closeTimeout: the client holds its lock while it dials or awaits a hung
// server, and Drain needs that lock.
func (p *Publisher) Close() error {
	drained := make(chan error, 1)
	go func() { drained <- p.nc.Drain() }()
	select {
	case err := <-drained:
		return err
	case <-time.After(closeTimeout):
		return errors.New("close nats: client did not respond")
	}
}
