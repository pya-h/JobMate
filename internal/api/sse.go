package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pya-h/JobMate/internal/app"
)

const (
	sseBufferSize          = 256
	sseDeltaDropWaterMark  = 192
	sseHeartbeatSeconds    = 15
	sseHistoryPerUserLimit = 120
)

type sseEnvelope struct {
	id uint64
	ev app.Event
}

type subscriber struct {
	userSlug string
	ch       chan sseEnvelope
}

// EventHub fans out app.Event values to connected Server-Sent Event clients
// without blocking pipeline execution when a browser tab falls behind.
type EventHub struct {
	mu            sync.RWMutex
	subs          map[*subscriber]struct{}
	historyByUser map[string][]sseEnvelope
	seq           uint64
	closed        bool
}

func NewEventHub() *EventHub {
	return &EventHub{
		subs:          make(map[*subscriber]struct{}),
		historyByUser: make(map[string][]sseEnvelope),
	}
}

func isStreamingChunkEvent(kind app.EventKind) bool {
	return kind == app.EventAgentDelta || kind == app.EventAgentThinking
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
	h.seq++
	env := sseEnvelope{id: h.seq, ev: ev}
	// Keep per-user replay buffers focused on lifecycle/config events rather than raw token chunks.
	if !isStreamingChunkEvent(ev.Kind) {
		hist := h.historyByUser[ev.UserSlug]
		if len(hist) >= sseHistoryPerUserLimit {
			copy(hist, hist[1:])
			hist[len(hist)-1] = env
		} else {
			hist = append(hist, env)
		}
		h.historyByUser[ev.UserSlug] = hist
	}
	isDelta := isStreamingChunkEvent(ev.Kind)
	for sub := range h.subs {
		if sub.userSlug != "" && sub.userSlug != ev.UserSlug {
			continue
		}
		// Under backpressure, drop high-frequency streaming deltas first so
		// lifecycle events (done/error/summary/approval) keep reserved headroom.
		if isDelta && len(sub.ch) >= sseDeltaDropWaterMark {
			continue
		}
		select {
		case sub.ch <- env:
		default:
			if !isDelta {
				select {
				case <-sub.ch:
				default:
				}
				select {
				case sub.ch <- env:
				default:
				}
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

func (h *EventHub) subscribe(userSlug string, afterID uint64) (*subscriber, []sseEnvelope, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, nil, false
	}
	sub := &subscriber{
		userSlug: userSlug,
		ch:       make(chan sseEnvelope, sseBufferSize),
	}
	h.subs[sub] = struct{}{}
	var hist []sseEnvelope
	if userSlug != "" {
		src := h.historyByUser[userSlug]
		hist = make([]sseEnvelope, 0, len(src))
		for _, env := range src {
			if env.id > afterID {
				hist = append(hist, env)
			}
		}
	} else {
		for _, src := range h.historyByUser {
			for _, env := range src {
				if env.id > afterID {
					hist = append(hist, env)
				}
			}
		}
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
	var afterID uint64
	if rawID := strings.TrimSpace(r.Header.Get("Last-Event-ID")); rawID != "" {
		if parsed, err := strconv.ParseUint(rawID, 10, 64); err == nil {
			afterID = parsed
		}
	} else if rawID := strings.TrimSpace(r.URL.Query().Get("last_event_id")); rawID != "" {
		if parsed, err := strconv.ParseUint(rawID, 10, 64); err == nil {
			afterID = parsed
		}
	}

	sub, hist, open := h.subscribe(userSlug, afterID)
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
		for _, env := range hist {
			if err := writeSSEEvent(w, env); err != nil {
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
		case env, ok := <-sub.ch:
			if !ok {
				return
			}
			if err := writeSSEEvent(w, env); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func writeSSEEvent(w http.ResponseWriter, env sseEnvelope) error {
	payload, err := json.Marshal(env.ev)
	if err != nil {
		return fmt.Errorf("marshal sse event: %w", err)
	}
	if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", env.id, env.ev.Kind, payload); err != nil {
		return fmt.Errorf("write sse event: %w", err)
	}
	return nil
}

var _ app.EventSink = (*EventHub)(nil)
