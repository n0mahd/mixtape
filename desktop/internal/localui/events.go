//go:build unix

package localui

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxLocalSSEStreams = 16
	sseKeepalive       = 30 * time.Second
)

type sseSubscriber struct {
	id uint64
	ch chan uint64
}

type eventHub struct {
	gen      atomic.Uint64
	subCount atomic.Int64
	stopCh   chan struct{}

	mu          sync.Mutex
	closed      bool
	nextID      uint64
	subs        map[uint64]*sseSubscriber
	keepOpen    time.Duration
	onSubChange func(count int)
}

func newEventHub() *eventHub {
	h := &eventHub{
		stopCh:   make(chan struct{}),
		subs:     make(map[uint64]*sseSubscriber),
		keepOpen: sseKeepalive,
	}
	h.gen.Store(1)
	return h
}

func (h *eventHub) Count() int {
	if h == nil {
		return 0
	}
	return int(h.subCount.Load())
}

func (h *eventHub) Current() uint64 {
	return h.gen.Load()
}

func (h *eventHub) Bump() uint64 {
	next := h.gen.Add(1)
	h.mu.Lock()
	if !h.closed {
		for _, sub := range h.subs {
			select {
			case sub.ch <- next:
			default:
				// Coalesce: drain stale pending gen and enqueue the latest one.
				select {
				case <-sub.ch:
				default:
				}
				select {
				case sub.ch <- next:
				default:
				}
			}
		}
	}
	h.mu.Unlock()
	return next
}

func (h *eventHub) Subscribe() (*sseSubscriber, uint64, bool) {
	h.mu.Lock()
	if h.closed || len(h.subs) >= maxLocalSSEStreams {
		h.mu.Unlock()
		return nil, 0, false
	}
	h.nextID++
	sub := &sseSubscriber{
		id: h.nextID,
		ch: make(chan uint64, 1),
	}
	h.subs[sub.id] = sub
	count := len(h.subs)
	h.subCount.Store(int64(count))
	cb := h.onSubChange
	gen := h.gen.Load()
	h.mu.Unlock()
	if cb != nil {
		cb(count)
	}
	return sub, gen, true
}

func (h *eventHub) Unsubscribe(sub *sseSubscriber) {
	if sub == nil {
		return
	}
	h.mu.Lock()
	delete(h.subs, sub.id)
	count := len(h.subs)
	h.subCount.Store(int64(count))
	cb := h.onSubChange
	h.mu.Unlock()
	if cb != nil {
		cb(count)
	}
}

func (h *eventHub) Close() {
	h.mu.Lock()
	if !h.closed {
		h.closed = true
		close(h.stopCh)
	}
	h.mu.Unlock()
}

func formatStateEvent(gen uint64) []byte {
	return fmt.Appendf(nil, "event: state\ndata: {\"gen\": %d}\n\n", gen)
}

func (h *eventHub) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writePlain(w, r, http.StatusInternalServerError, "Streaming unsupported.\n")
		return
	}
	sub, initial, subscribed := h.Subscribe()
	if !subscribed {
		writePlain(w, r, http.StatusServiceUnavailable, "Event stream unavailable.\n")
		return
	}
	defer h.Unsubscribe(sub)

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	lastSent := initial
	if _, err := w.Write(formatStateEvent(initial)); err != nil {
		return
	}
	flusher.Flush()

	ticker := time.NewTicker(h.keepOpen)
	defer ticker.Stop()

	reqDone := r.Context().Done()
	for {
		select {
		case <-reqDone:
			return
		case <-h.stopCh:
			return
		case next := <-sub.ch:
			if next <= lastSent {
				continue
			}
			lastSent = next
			if _, err := w.Write(formatStateEvent(next)); err != nil {
				return
			}
			flusher.Flush()
		case <-ticker.C:
			if _, err := w.Write([]byte(": keepalive\n\n")); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
