package event_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Kminhas21/concord/internal/event"
)

// captureSink records every event it is asked to publish.
type captureSink struct {
	mu   sync.Mutex
	got  []event.Event
	err  error         // returned from Publish when non-nil
	gate chan struct{} // when non-nil, Publish blocks until it is closed
}

func (s *captureSink) Publish(_ context.Context, e event.Event) error {
	if s.gate != nil {
		<-s.gate
	}
	s.mu.Lock()
	s.got = append(s.got, e)
	s.mu.Unlock()
	return s.err
}

func (s *captureSink) events() []event.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]event.Event(nil), s.got...)
}

func TestAsyncEmitterDeliversToSink(t *testing.T) {
	sink := &captureSink{}
	em := event.NewAsyncEmitter(sink, 8, nil)

	em.Emit(event.Event{Type: event.TypeEditAllowed, ActorID: "a"})
	em.Emit(event.Event{Type: event.TypeEditBlocked, ActorID: "b"})
	if err := em.Close(); err != nil { // Close flushes the buffer
		t.Fatalf("Close: %v", err)
	}

	got := sink.events()
	if len(got) != 2 || got[0].ActorID != "a" || got[1].ActorID != "b" {
		t.Fatalf("sink received %+v, want the two emitted events in order", got)
	}
}

func TestAsyncEmitterDropsWhenBufferFull(t *testing.T) {
	var drops int64
	var mu sync.Mutex
	onDrop := func() { mu.Lock(); drops++; mu.Unlock() }

	gate := make(chan struct{})
	started := make(chan struct{}, 1)
	sink := &blockingSink{gate: gate, started: started}

	const buf = 2
	em := event.NewAsyncEmitter(sink, buf, onDrop)

	// First event is consumed by the drainer, which then blocks in Publish.
	em.Emit(event.Event{ActorID: "e1"})
	<-started // the drainer is now wedged on Publish; the buffer is empty

	// Fill the buffer, then overflow it: the overflow event must be dropped.
	em.Emit(event.Event{ActorID: "e2"})
	em.Emit(event.Event{ActorID: "e3"})
	em.Emit(event.Event{ActorID: "e4-dropped"})

	mu.Lock()
	d := drops
	mu.Unlock()
	if d != 1 {
		t.Fatalf("drops = %d, want 1 (only the overflow event)", d)
	}

	close(gate) // let the drainer finish
	_ = em.Close()
}

func TestAsyncEmitterDropsOnSinkError(t *testing.T) {
	var drops int64
	var mu sync.Mutex
	sink := &captureSink{err: context.DeadlineExceeded}
	em := event.NewAsyncEmitter(sink, 8, func() { mu.Lock(); drops++; mu.Unlock() })

	const n = 5
	for i := 0; i < n; i++ {
		em.Emit(event.Event{ActorID: "x"})
	}
	_ = em.Close() // drains all n; each Publish errors → n drops

	mu.Lock()
	d := drops
	mu.Unlock()
	if d != n {
		t.Fatalf("drops = %d, want %d (one per failed publish)", d, n)
	}
}

func TestAsyncEmitterEmitNeverBlocks(t *testing.T) {
	gate := make(chan struct{})
	started := make(chan struct{}, 1)
	em := event.NewAsyncEmitter(&blockingSink{gate: gate, started: started}, 1, nil)

	em.Emit(event.Event{ActorID: "wedge"})
	<-started // drainer blocked; buffer depth 1

	done := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ { // far more than the buffer can hold
			em.Emit(event.Event{ActorID: "flood"})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Emit blocked when the buffer was full and the sink wedged")
	}

	close(gate)
	_ = em.Close()
}

func TestAsyncEmitterEmitAfterCloseDropsWithoutPanic(t *testing.T) {
	var drops int64
	var mu sync.Mutex
	em := event.NewAsyncEmitter(&captureSink{}, 4, func() { mu.Lock(); drops++; mu.Unlock() })
	if err := em.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	em.Emit(event.Event{ActorID: "late"}) // must not panic on the closed channel

	mu.Lock()
	d := drops
	mu.Unlock()
	if d != 1 {
		t.Fatalf("drops after close = %d, want 1 (the late event dropped)", d)
	}
}

// TestAsyncEmitterConcurrentEmitAndClose exercises the Emit/Close race directly.
// Under `go test -race` this is the regression guard for the send-on-closed-
// channel panic: many goroutines Emit while one goroutine Closes.
func TestAsyncEmitterConcurrentEmitAndClose(t *testing.T) {
	em := event.NewAsyncEmitter(&captureSink{}, 1, nil)

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			em.Emit(event.Event{ActorID: "race"})
		}()
	}
	// Close concurrently with the in-flight Emits.
	_ = em.Close()
	wg.Wait()
}

// blockingSink blocks in Publish until gate is closed, signalling started once
// when it first enters Publish.
type blockingSink struct {
	gate    chan struct{}
	started chan struct{}
	once    sync.Once
}

func (s *blockingSink) Publish(_ context.Context, _ event.Event) error {
	s.once.Do(func() { s.started <- struct{}{} })
	<-s.gate
	return nil
}

// wedgedSink never completes a publish. It returns only when its context ends,
// or, with ignoreCtx, only when released.
type wedgedSink struct {
	ignoreCtx bool
	release   chan struct{}
}

func (s *wedgedSink) Publish(ctx context.Context, _ event.Event) error {
	if s.ignoreCtx {
		<-s.release
		return nil
	}
	<-ctx.Done()
	return ctx.Err()
}

// TestAsyncEmitterCloseIsBoundedWithUnresponsiveSink fills the daemon-sized
// buffer behind a wedged sink. Close must return within its fixed bound and
// count every abandoned event, including the one in flight, exactly once.
func TestAsyncEmitterCloseIsBoundedWithUnresponsiveSink(t *testing.T) {
	for name, ignoreCtx := range map[string]bool{"honours context": false, "ignores context": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const n = 1025 // one in flight plus a full buffer
				var drops atomic.Int64
				sink := &wedgedSink{ignoreCtx: ignoreCtx, release: make(chan struct{})}
				defer close(sink.release)
				em := event.NewAsyncEmitter(sink, n-1, func() { drops.Add(1) })
				em.Emit(event.Event{ActorID: "in flight"})
				synctest.Wait()
				for range n - 1 {
					em.Emit(event.Event{ActorID: "buffered"})
				}

				start := time.Now()
				closed := make(chan struct{})
				go func() { _ = em.Close(); close(closed) }()
				select {
				case <-closed:
				case <-time.After(time.Minute):
					t.Fatal("Close still waiting after a minute")
				}
				if took := time.Since(start); took > 5*time.Second {
					t.Fatalf("Close took %s, want at most 5s", took)
				}
				if got := drops.Load(); got != n {
					t.Fatalf("drops = %d, want %d", got, n)
				}
				if err := em.Close(); err != nil {
					t.Fatalf("second Close: %v", err)
				}
			})
		})
	}
}

// slowSink takes a fixed time per publish, like a healthy but distant broker.
type slowSink struct {
	captureSink
	delay time.Duration
}

func (s *slowSink) Publish(ctx context.Context, e event.Event) error {
	time.Sleep(s.delay)
	return s.captureSink.Publish(ctx, e)
}

func TestAsyncEmitterCloseFlushesFullBufferToHealthySink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const n = 1024
		var drops atomic.Int64
		sink := &slowSink{delay: 2 * time.Millisecond}
		em := event.NewAsyncEmitter(sink, n, func() { drops.Add(1) })
		for range n {
			em.Emit(event.Event{ActorID: "x"})
		}
		_ = em.Close()
		if got := len(sink.events()); got != n || drops.Load() != 0 {
			t.Fatalf("delivered %d, dropped %d; want all %d delivered", got, drops.Load(), n)
		}
	})
}
