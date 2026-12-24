// Package eventweb serves concord's live event feed: a hub that keeps a bounded
// ring of the most recent domain events and fans new ones out to connected
// browsers over Server-Sent Events, plus the static page that renders them. It
// is a consumer-side artifact — a small backend/platform piece, not a front-end
// project.
package eventweb

import (
	"sync"

	"github.com/Kminhas21/concord/internal/event"
)

// entry is an event with its place in the durable stream (see stream.Consume).
type entry struct {
	epoch int64
	seq   uint64
	event event.Event
}

// Hub keeps the most recent N events and wakes subscribers when one is added.
// Subscribers read from the ring, so a browser that falls behind by more than N
// events skips the oldest rather than back-pressuring the hub (the feed is a
// live view, not a durable log — durability lives in JetStream). It is safe for
// concurrent use: the NATS consumer calls Add while browsers come and go.
type Hub struct {
	mu   sync.Mutex
	n    int
	ring []entry
	subs map[chan struct{}]struct{}
}

// NewHub returns a Hub retaining the most recent n events for replay on connect.
func NewHub(n int) *Hub {
	if n < 1 {
		n = 1
	}
	return &Hub{n: n, subs: make(map[chan struct{}]struct{})}
}

// Add records e in the ring (evicting the oldest past capacity) and wakes every
// subscriber. It never blocks on a slow browser. epoch and seq identify e as
// described at stream.Consume.
func (h *Hub) Add(epoch int64, seq uint64, e event.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.ring) == h.n {
		h.ring = h.ring[1:]
	}
	h.ring = append(h.ring, entry{epoch, seq, e})
	for wake := range h.subs {
		select {
		case wake <- struct{}{}:
		default: // a wake-up is already pending
		}
	}
}

// subscribe returns a channel that signals new events. The caller must call
// cancel when done.
func (h *Hub) subscribe() (wake <-chan struct{}, cancel func()) {
	c := make(chan struct{}, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.subs[c] = struct{}{}
	return c, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.subs, c)
	}
}

// after returns the retained entries that follow (epoch, seq), oldest first. An
// entry of another epoch always counts as following.
func (h *Hub) after(epoch int64, seq uint64) []entry {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []entry
	for _, en := range h.ring {
		if en.epoch != epoch || en.seq > seq {
			out = append(out, en)
		}
	}
	return out
}

// Recent returns a snapshot of the retained events, oldest first.
func (h *Hub) Recent() []event.Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]event.Event, len(h.ring))
	for i, en := range h.ring {
		out[i] = en.event
	}
	return out
}
