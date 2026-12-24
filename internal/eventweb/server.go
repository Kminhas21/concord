package eventweb

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// heartbeatInterval is how often an idle SSE stream emits a comment ping, to
// keep intermediaries (e.g. an L7 proxy in team mode) from reaping the
// connection. Comments (lines starting ":") are ignored by EventSource.
const heartbeatInterval = 20 * time.Second

//go:embed page.html
var pageHTML []byte

// Handler returns the event-web HTTP handler: the static page at /, the SSE
// stream at /events, and a /healthz probe.
func Handler(h *Hub) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(pageHTML)
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok")
	})
	mux.HandleFunc("/events", h.serveSSE)
	return mux
}

// serveSSE streams events to one browser: the buffered recent events, then new
// ones until the client disconnects. A reconnecting EventSource names the last
// event it received in Last-Event-ID and gets only what follows it.
func (h *Hub) serveSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// A missing or malformed id leaves the zero position, which precedes everything.
	var epoch int64
	var seq uint64
	if _, err := fmt.Sscanf(r.Header.Get("Last-Event-ID"), "%d-%d", &epoch, &seq); err != nil {
		epoch, seq = 0, 0
	}

	wake, cancel := h.subscribe()
	defer cancel()

	send := func() {
		for _, en := range h.after(epoch, seq) {
			writeSSE(w, en)
			epoch, seq = en.epoch, en.seq
		}
		flusher.Flush()
	}
	send()

	ping := time.NewTicker(heartbeatInterval)
	defer ping.Stop()

	for {
		select {
		case <-r.Context().Done():
			// Fires on client disconnect and on server shutdown (the daemon
			// cancels the base context), so the handler never lingers.
			return
		case <-wake:
			send()
		case <-ping.C:
			_, _ = io.WriteString(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

// writeSSE writes one event as an SSE message with an id and a JSON data line.
func writeSSE(w io.Writer, en entry) {
	b, err := json.Marshal(en.event)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(w, "id: %d-%d\ndata: %s\n\n", en.epoch, en.seq, b)
}
