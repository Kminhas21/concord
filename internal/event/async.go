package event

import (
	"context"
	"sync"
	"time"
)

// defaultPublishTimeout bounds a single Sink.Publish so a wedged transport
// cannot stall the drain goroutine forever.
const defaultPublishTimeout = 5 * time.Second

// closeTimeout bounds the whole flush in Close. It is one part of the daemon's
// shutdown, which must fit Kubernetes' default 30s grace period.
const closeTimeout = 5 * time.Second

// Sink is the blocking backend an AsyncEmitter drains events to (NATS JetStream
// in production, a fake in tests). Unlike Emitter, Publish may block and return
// an error — the AsyncEmitter absorbs both off the coordination path.
type Sink interface {
	Publish(ctx context.Context, e Event) error
}

// AsyncEmitter is the best-effort Emitter (ADR-0009). Emit hands the event to a
// bounded buffer and returns immediately; a background goroutine drains the
// buffer to a Sink. When the buffer is full, or a Publish errors, the event is
// dropped and onDrop is called — Emit never blocks and never fails. Emit is safe
// for concurrent use and remains panic-free after Close (a late event drops).
type AsyncEmitter struct {
	ch             chan Event
	onDrop         func()
	done           chan struct{}
	publishTimeout time.Duration
	ctx            context.Context // ends when Close gives up on the flush
	abandon        context.CancelFunc

	mu     sync.Mutex // guards closed and the send on ch, so Emit never races Close
	closed bool
}

// NewAsyncEmitter starts a drain goroutine publishing to sink. buf is the buffer
// depth; onDrop (may be nil) is invoked once per dropped event and must be safe
// for concurrent use — it is called from both the calling goroutine (full
// buffer) and the drain goroutine (publish error). Call Close to stop the
// goroutine and flush the buffer.
func NewAsyncEmitter(sink Sink, buf int, onDrop func()) *AsyncEmitter {
	if onDrop == nil {
		onDrop = func() {}
	}
	ctx, abandon := context.WithCancel(context.Background())
	a := &AsyncEmitter{
		ch:             make(chan Event, buf),
		onDrop:         onDrop,
		done:           make(chan struct{}),
		publishTimeout: defaultPublishTimeout,
		ctx:            ctx,
		abandon:        abandon,
	}
	go a.drain(sink)
	return a
}

var _ Emitter = (*AsyncEmitter)(nil)

// Emit enqueues e without blocking. If the buffer is full, or the emitter is
// closed, the event is dropped (onDrop is called) — never a panic, never a block.
func (a *AsyncEmitter) Emit(e Event) {
	a.mu.Lock()
	if !a.closed {
		select {
		case a.ch <- e: // non-blocking: buffered channel with a default case
			a.mu.Unlock()
			return
		default:
		}
	}
	a.mu.Unlock()
	a.onDrop() // buffer full, or already closed
}

// drain publishes buffered events to sink until the channel is closed.
func (a *AsyncEmitter) drain(sink Sink) {
	defer close(a.done)
	for e := range a.ch {
		if err := a.publish(sink, e); err != nil {
			a.onDrop()
		}
	}
}

// publish sends one event. Once the flush is abandoned it returns at once, even
// if the sink ignores its context (a NATS client can block on its own lock).
func (a *AsyncEmitter) publish(sink Sink, e Event) error {
	if err := a.ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(a.ctx, a.publishTimeout)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- sink.Publish(ctx, e) }()
	select {
	case err := <-result:
		return err
	case <-a.ctx.Done():
		return a.ctx.Err()
	}
}

// Close stops accepting events and flushes the buffer for at most closeTimeout;
// events still unpublished then are dropped (onDrop is called for each). It is
// idempotent and safe to call concurrently with Emit.
func (a *AsyncEmitter) Close() error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil
	}
	a.closed = true
	close(a.ch) // safe: Emit only sends under mu, and never after closed is set
	a.mu.Unlock()
	timer := time.AfterFunc(closeTimeout, a.abandon)
	defer timer.Stop()
	<-a.done
	a.abandon()
	return nil
}
