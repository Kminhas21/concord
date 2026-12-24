package coordination_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Kminhas21/concord/gen/concord/v1/concordv1connect"
	"github.com/Kminhas21/concord/internal/coordination"
	"github.com/Kminhas21/concord/internal/event"
	"github.com/Kminhas21/concord/internal/store"
	"github.com/Kminhas21/concord/test"
)

// TestIntentWrittenDuringEvictionIsReturnedByNextQuery lands a write at the one
// moment that matters: after a query has read an actor's expired record and
// before the query's next command (the eviction) reaches Dragonfly.
func TestIntentWrittenDuringEvictionIsReturnedByNextQuery(t *testing.T) {
	writes := map[string]func(*testing.T, concordv1connect.CoordinationServiceClient, string){
		"register": func(t *testing.T, c concordv1connect.CoordinationServiceClient, actor string) {
			registerPredicted(t, c, actor, "fresh", "evict/x.go")
		},
		"append": func(t *testing.T, c concordv1connect.CoordinationServiceClient, actor string) {
			appendActual(t, c, actor, "evict/x.go")
		},
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			actor := "agent-evict-race-" + name
			direct := newTestClient(t)

			var (
				mu          sync.Mutex
				armed, read bool
				written     bool
			)
			proxy := test.StartProxy(t, dragonflyAddr, func(chunk []byte) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case !armed || written:
				case read:
					written = true
					write(t, direct, actor)
				case bytes.Contains(chunk, []byte(actor)):
					read = true
				}
			})
			rs := store.NewRedisStore(proxy.Addr, time.Second)
			t.Cleanup(func() { _ = rs.Close() })
			events := &captureEmitter{}
			mux := http.NewServeMux()
			mux.Handle(concordv1connect.NewCoordinationServiceHandler(
				coordination.NewService(rs, rs, coordination.WithEmitter(events))))
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)
			querying := concordv1connect.NewCoordinationServiceClient(srv.Client(), srv.URL)

			registerPredicted(t, querying, actor, "old", "evict/x.go")
			time.Sleep(1300 * time.Millisecond) // exceed the silence window

			mu.Lock()
			armed = true
			mu.Unlock()
			queryIntent(t, querying, "q", "evict/x.go")
			mu.Lock()
			ok := written
			mu.Unlock()
			if !ok {
				t.Fatal("precondition: the query never tried to evict the expired record")
			}

			if findMatch(queryIntent(t, direct, "q", "evict/x.go"), actor) == nil {
				t.Fatal("intent written during eviction is missing from the next query")
			}
			for _, e := range events.ofType(event.TypeIntentExpired) {
				if e.ActorID == actor {
					t.Fatal("intent_expired reported for a record that was not evicted")
				}
			}
		})
	}
}

func TestReRegisteringStartsACleanFootprint(t *testing.T) {
	c := newTestClient(t)
	registerPredicted(t, c, "agent-rereg", "first task", "rereg/auth/login.go")
	appendActual(t, c, "agent-rereg", "rereg/db/schema.go")

	registerPredicted(t, c, "agent-rereg", "second task", "rereg/ui/page.go")

	m := findMatch(queryIntent(t, c, "q", "rereg/ui/page.go"), "agent-rereg")
	if m == nil {
		t.Fatal("agent-rereg not returned")
	}
	if got := m.GetDivergentPaths(); len(got) != 0 {
		t.Fatalf("the replaced footprint's paths show up as divergence: %v", got)
	}
}

// A registration naming no text and no paths is still a live record; only the
// silence window may expire it.
func TestEmptyRegistrationIsNotReportedAsExpired(t *testing.T) {
	c, events := eventsFixture(t)
	registerPredicted(t, c, "agent-empty", "")

	if findMatch(queryIntent(t, c, "q", "empty/x.go"), "agent-empty") == nil {
		t.Fatal("live record missing from the query")
	}
	for _, e := range events.ofType(event.TypeIntentExpired) {
		if e.ActorID == "agent-empty" {
			t.Fatal("intent_expired reported for a live record")
		}
	}
}
