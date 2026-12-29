package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/pya-h/JobMate/internal/app"
)

const (
	sseBufferSize       = 256
	sseHeartbeatSeconds = 15
	sseHistorySize      = 120
)

type subscriber struct {
	userSlug string
	ch       chan app.Event
}

// EventHub fans out app.Event values to connected Server-Sent Event clients
// without blocking pipeline execution when a browser tab falls behind.
type EventHub struct {
	mu      sync.RWMutex
	subs    map[*subscriber]struct{}
	history []app.Event
	closed  bool
}

func NewEventHub() *EventHub {
	return &EventHub{
		subs:    make(map[*subscriber]struct{}),
		history: make([]app.Event, 0, sseHistorySize),
	}
}

func (h *EventHub) Emit(ev app.Event) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	// Keep replay buffer focused on lifecycle/config events rather than raw token chunks.
	if ev.Kind != app.EventAgentDelta && ev.Kind != app.EventAgentThinking {
		if len(h.history) >= sseHistorySize {
			copy(h.history, h.history[1:])
			h.history[len(h.history)-1] = ev
		} else {
			h.history = append(h.history, ev)
		}
	}
	for sub := range h.subs {
		if sub.userSlug != "" && sub.userSlug != ev.UserSlug {
			continue
		}
		select {
		case sub.ch <- ev:
		default:
			// Drop oldest queued event so slow SSE consumers never block producers.
			select {
			case <-sub.ch:
			default:
			}
			select {
			case sub.ch <- ev:
			default:
			}
		}
	}
	h.mu.Unlock()
}

func (h *EventHub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	for sub := range h.subs {
		close(sub.ch)
		delete(h.subs, sub)
	}
}

func (h *EventHub) subscribe(userSlug string) (*subscriber, []app.Event, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, nil, false
	}
	sub := &subscriber{
		userSlug: userSlug,
		ch:       make(chan app.Event, sseBufferSize),
	}
	h.subs[sub] = struct{}{}
	hist := make([]app.Event, 0, len(h.history))
	for _, ev := range h.history {
		if userSlug != "" && ev.UserSlug != userSlug {
			continue
		}
		hist = append(hist, ev)
	}
	return sub, hist, true
}

func (h *EventHub) unsubscribe(sub *subscriber) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.subs[sub]; ok {
		delete(h.subs, sub)
		close(sub.ch)
	}
}

func (h *EventHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.ServeHTTPForUser(w, r, r.URL.Query().Get("user"))
}

// ServeHTTPForUser streams events scoped strictly to userSlug so multi-user
// callers passing X-JobMate-User or relying on the server default stay isolated.
func (h *EventHub) ServeHTTPForUser(w http.ResponseWriter, r *http.Request, userSlug string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming_unsupported", "response writer does not support SSE flushing")
		return
	}
	sub, hist, open := h.subscribe(userSlug)
	if !open {
		writeError(w, http.StatusServiceUnavailable, "hub_closed", "event stream is shutting down")
		return
	}
	defer h.unsubscribe(sub)

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	if _, err := fmt.Fprint(w, ": connected\n\n"); err != nil {
		return
	}
	flusher.Flush()

	if r.URL.Query().Get("replay") != "0" {
		for _, ev := range hist {
			if err := writeSSEEvent(w, ev); err != nil {
				return
			}
		}
		flusher.Flush()
	}

	ticker := time.NewTicker(sseHeartbeatSeconds * time.Second)
	defer ticker.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case ev, ok := <-sub.ch:
			if !ok {
				return
			}
			if err := writeSSEEvent(w, ev); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func writeSSEEvent(w http.ResponseWriter, ev app.Event) error {
	payload, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("marshal sse event: %w", err)
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Kind, payload); err != nil {
		return fmt.Errorf("write sse event: %w", err)
	}
	return nil
}

var _ app.EventSink = (*EventHub)(nil)
