package main

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	concordv1 "github.com/Kminhas21/concord/gen/concord/v1"
	"github.com/Kminhas21/concord/gen/concord/v1/concordv1connect"
	"github.com/Kminhas21/concord/test"
)

// TestShutdownIsBoundedWithEventsQueuedForHungNATS queues events behind a NATS
// that stopped answering, then stops the daemon.
func TestShutdownIsBoundedWithEventsQueuedForHungNATS(t *testing.T) {
	if os.Getenv("CONCORD_TEST_SKIP_DOCKER") != "" {
		t.Skip("CONCORD_TEST_SKIP_DOCKER set: skipping Docker-backed test")
	}
	proxy := test.StartProxy(t, strings.TrimPrefix(test.StartNATS(t), "nats://"), nil)
	dfAddr := test.StartDragonfly(t)
	ln, metricsLn := freeTCP(t), freeTCP(t)
	base := "http://" + ln.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, ln, metricsLn, config{
			addr: ln.Addr().String(), dragonflyAddr: dfAddr,
			intentTTL: time.Minute, natsURL: "nats://" + proxy.Addr,
		})
	}()
	getStatus(t, base+"/healthz")

	proxy.Silence()
	c := concordv1connect.NewCoordinationServiceClient(http.DefaultClient, base)
	for range 20 {
		if _, err := c.RecordRead(context.Background(), connect.NewRequest(&concordv1.RecordReadRequest{ActorId: "a", Path: "x.go", Hash: "h"})); err != nil {
			t.Fatalf("RecordRead: %v", err)
		}
	}

	start := time.Now()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		t.Logf("shutdown took %s", time.Since(start))
	case <-time.After(20 * time.Second): // Kubernetes kills the pod at 30s
		t.Fatal("daemon still shutting down after 20s")
	}
}
