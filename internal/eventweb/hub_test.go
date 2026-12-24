package eventweb_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Kminhas21/concord/internal/event"
	"github.com/Kminhas21/concord/internal/eventweb"
)

func TestRingBufferKeepsMostRecentN(t *testing.T) {
	h := eventweb.NewHub(3)
	for i := 0; i < 5; i++ {
		h.Add(1, uint64(i+1), event.Event{Type: event.TypeEditAllowed, ActorID: string(rune('a' + i))})
	}
	recent := h.Recent()
	if len(recent) != 3 {
		t.Fatalf("Recent len = %d, want 3 (bounded)", len(recent))
	}
	if recent[0].ActorID != "c" || recent[2].ActorID != "e" {
		t.Fatalf("Recent = %v, want the last three (c,d,e)", []string{recent[0].ActorID, recent[1].ActorID, recent[2].ActorID})
	}
}

func TestSSEReplaysRecentThenStreamsLive(t *testing.T) {
	h := eventweb.NewHub(10)
	h.Add(1, 1, event.Event{Type: event.TypeReadRecorded, ActorID: "r1"})
	h.Add(1, 2, event.Event{Type: event.TypeEditBlocked, ActorID: "r2", Reason: event.ReasonStale})

	srv := httptest.NewServer(eventweb.Handler(h))
	t.Cleanup(srv.Close)

	events, stop := sseClient(t, srv.URL)
	defer stop()

	// The two buffered events arrive first, in order.
	if got := recv(t, events); got.ActorID != "r1" {
		t.Fatalf("first buffered event actor = %q, want r1", got.ActorID)
	}
	if got := recv(t, events); got.ActorID != "r2" || got.Reason != event.ReasonStale {
		t.Fatalf("second buffered event = %+v, want r2/stale", got)
	}

	// A live event added after connect streams through.
	h.Add(1, 3, event.Event{Type: event.TypeOverlapReported, ActorID: "live1"})
	if got := recv(t, events); got.ActorID != "live1" || got.Type != event.TypeOverlapReported {
		t.Fatalf("live event = %+v, want live1/overlap_reported", got)
	}
}

func TestSSELateConnectGetsBufferedEvents(t *testing.T) {
	h := eventweb.NewHub(10)
	srv := httptest.NewServer(eventweb.Handler(h))
	t.Cleanup(srv.Close)

	// Events happen BEFORE any client connects.
	for i := 0; i < 3; i++ {
		h.Add(1, uint64(i+1), event.Event{Type: event.TypeActualAppended, ActorID: "pre" + string(rune('0'+i))})
	}

	events, stop := sseClient(t, srv.URL)
	defer stop()

	for i := 0; i < 3; i++ {
		got := recv(t, events)
		want := "pre" + string(rune('0'+i))
		if got.ActorID != want {
			t.Fatalf("buffered replay[%d] = %q, want %q — a late client must not miss what just happened", i, got.ActorID, want)
		}
	}
}

// actor builds an event told apart from others by its actor id.
func actor(id string) event.Event { return event.Event{Type: event.TypeEditAllowed, ActorID: id} }

func TestSSEReconnectShowsOnlyMissedEvents(t *testing.T) {
	h := eventweb.NewHub(10)
	srv := httptest.NewServer(eventweb.Handler(h))
	t.Cleanup(srv.Close)

	h.Add(1, 1, actor("seen1"))
	h.Add(1, 2, actor("seen2"))
	events, stop := sseClient(t, srv.URL)
	recv(t, events)
	last := recv(t, events)
	stop()

	h.Add(1, 3, actor("missed"))

	events, stop = sseClient(t, srv.URL, last.id)
	defer stop()
	if got := recv(t, events); got.ActorID != "missed" {
		t.Fatalf("first event after reconnect = %q, want missed", got.ActorID)
	}
	h.Add(1, 4, actor("live"))
	if got := recv(t, events); got.ActorID != "live" {
		t.Fatalf("next event = %q, want live", got.ActorID)
	}
}

// A restarted event-web refills its empty buffer from the durable stream. A
// browser that reconnects before the refill is done must not see old events.
func TestSSEReconnectDuringRefillAfterRestart(t *testing.T) {
	restarted := eventweb.NewHub(10)
	srv := httptest.NewServer(eventweb.Handler(restarted))
	t.Cleanup(srv.Close)
	restarted.Add(7, 1, actor("seen1"))

	events, stop := sseClient(t, srv.URL, "7-2")
	defer stop()
	restarted.Add(7, 2, actor("seen2"))
	restarted.Add(7, 3, actor("missed"))
	if got := recv(t, events); got.ActorID != "missed" {
		t.Fatalf("first event after restart = %q, want missed", got.ActorID)
	}
}

// Sequence numbers start again when the stream itself is recreated, so an id
// from the old stream says nothing about the new one.
func TestSSEReconnectAfterStreamRecreatedShowsEverything(t *testing.T) {
	h := eventweb.NewHub(10)
	srv := httptest.NewServer(eventweb.Handler(h))
	t.Cleanup(srv.Close)
	h.Add(8, 1, actor("new1"))

	for _, lastID := range []string{"7-50", "garbage"} {
		events, stop := sseClient(t, srv.URL, lastID)
		if got := recv(t, events); got.ActorID != "new1" {
			t.Fatalf("Last-Event-ID %q: first event = %q, want new1", lastID, got.ActorID)
		}
		stop()
	}
}

// frame is one SSE message: the event and its id line.
type frame struct {
	event.Event
	id string
}

// sseClient connects to the /events SSE endpoint and returns a channel of parsed
// events plus a stop func. An optional lastID is sent the way a reconnecting
// EventSource sends it.
func sseClient(t *testing.T, base string, lastID ...string) (<-chan frame, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/events", nil)
	if err != nil {
		cancel()
		t.Fatalf("new request: %v", err)
	}
	if len(lastID) > 0 {
		req.Header.Set("Last-Event-ID", lastID[0])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("connect SSE: %v", err)
	}
	out := make(chan frame, 128)
	go func() {
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		var id string
		for sc.Scan() {
			line := sc.Text()
			if v, ok := strings.CutPrefix(line, "id: "); ok {
				id = v
			}
			data, ok := strings.CutPrefix(line, "data: ")
			if !ok {
				continue
			}
			var e event.Event
			if err := json.Unmarshal([]byte(data), &e); err != nil {
				continue
			}
			select {
			case out <- frame{Event: e, id: id}:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, cancel
}

// recv reads one event or fails on timeout.
func recv(t *testing.T, ch <-chan frame) frame {
	t.Helper()
	select {
	case e := <-ch:
		return e
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for an SSE event")
		return frame{}
	}
}
