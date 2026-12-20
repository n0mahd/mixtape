package webauth

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// KeepaliveFrame is the SSE comment line emitted periodically on idle streams.
var KeepaliveFrame = []byte(": keepalive\n\n")

// FormatSSEFrame formats one SSE event frame: "event: <name>\ndata: <data>\n\n".
func FormatSSEFrame(event, data string) []byte {
	out := make([]byte, 0, len(event)+len(data)+18)
	out = append(out, "event: "...)
	out = append(out, event...)
	out = append(out, "\ndata: "...)
	out = append(out, data...)
	out = append(out, "\n\n"...)
	return out
}

// StreamAction tells ServeSSE how to handle one broadcast notification.
type StreamAction int

const (
	// StreamActionSend writes the returned frame bytes to the client.
	StreamActionSend StreamAction = iota
	// StreamActionSkip ignores this notification and continues waiting.
	StreamActionSkip
	// StreamActionClose terminates the SSE stream cleanly.
	StreamActionClose
)

// SSESlotPool enforces global and per-key concurrent stream limits.
type SSESlotPool struct {
	maxOpen   int
	maxPerKey int

	mu   sync.Mutex
	open map[string]int
}

// NewSSESlotPool creates a bounded slot pool.
func NewSSESlotPool(maxOpen, maxPerKey int) *SSESlotPool {
	return &SSESlotPool{
		maxOpen:   maxOpen,
		maxPerKey: maxPerKey,
		open:      make(map[string]int),
	}
}

// SSESlot is an acquired stream slot that must be released via Release.
type SSESlot struct {
	pool *SSESlotPool
	key  string
	once sync.Once
}

// Release returns the slot to its pool. Safe to call multiple times.
func (s *SSESlot) Release() {
	if s == nil || s.pool == nil {
		return
	}
	s.once.Do(func() {
		s.pool.mu.Lock()
		defer s.pool.mu.Unlock()
		if n := s.pool.open[s.key]; n <= 1 {
			delete(s.pool.open, s.key)
		} else {
			s.pool.open[s.key] = n - 1
		}
	})
}

// Take acquires a slot for key if both global and per-key limits have room.
func (p *SSESlotPool) Take(key string) (*SSESlot, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	total := 0
	for _, n := range p.open {
		total += n
	}
	mine := p.open[key]
	if total >= p.maxOpen || mine >= p.maxPerKey {
		return nil, false
	}
	p.open[key] = mine + 1
	return &SSESlot{pool: p, key: key}, true
}

// OpenStreams returns the total number of currently held stream slots.
func (p *SSESlotPool) OpenStreams() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	total := 0
	for _, n := range p.open {
		total += n
	}
	return total
}

// SSESub is a single bounded subscriber to an SSEHub.
type SSESub[E any] struct {
	hub     *SSEHub[E]
	id      uint64
	ch      chan E
	lagged  chan struct{}
	stopped <-chan struct{}
	once    sync.Once
}

// Events returns the bounded event channel for this subscriber.
func (s *SSESub[E]) Events() <-chan E { return s.ch }

// Lagged is signaled when one or more events were dropped due to backpressure,
// instructing the stream loop to resync from authoritative state.
func (s *SSESub[E]) Lagged() <-chan struct{} { return s.lagged }

// Stopped is closed when the owning SSEHub stops.
func (s *SSESub[E]) Stopped() <-chan struct{} { return s.stopped }

// Drain removes any stale queued events from ch after a lag notification.
func (s *SSESub[E]) Drain() {
	for {
		select {
		case <-s.ch:
		default:
			return
		}
	}
}

// Close unsubscribes s from its hub cleanly. Safe to call multiple times.
func (s *SSESub[E]) Close() {
	if s == nil || s.hub == nil {
		return
	}
	s.once.Do(func() {
		s.hub.unsubscribe(s.id)
	})
}

// SSEHub provides bounded non-blocking fan-out pub-sub, RAII connection slot
// accounting, backpressure drop/resync signaling, and graceful shutdown.
type SSEHub[E any] struct {
	bufCap   int
	pool     *SSESlotPool
	stopping atomic.Bool

	mu         sync.RWMutex
	nextID     uint64
	subs       map[uint64]*SSESub[E]
	onFirstSub func()
	stopped    chan struct{}
	stopMu     sync.Once
}

// NewSSEHub creates an SSEHub with per-subscriber buffer capacity bufCap and
// global/per-key slot caps.
func NewSSEHub[E any](bufCap, maxOpen, maxPerKey int) *SSEHub[E] {
	if bufCap <= 0 {
		bufCap = 16
	}
	return &SSEHub[E]{
		bufCap:  bufCap,
		pool:    NewSSESlotPool(maxOpen, maxPerKey),
		subs:    make(map[uint64]*SSESub[E]),
		stopped: make(chan struct{}),
	}
}

// Send broadcasts event to all active subscribers without ever blocking.
// Slow subscribers whose buffer is full drop the event and receive a lag
// signal so they can resync cleanly.
func (h *SSEHub[E]) Send(event E) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, sub := range h.subs {
		select {
		case sub.ch <- event:
		default:
			select {
			case sub.lagged <- struct{}{}:
			default:
			}
		}
	}
}

// Stop marks the hub as stopping, closes the shared stopped signal so every
// active stream terminates immediately, and refuses future subscriptions.
func (h *SSEHub[E]) Stop() {
	h.stopping.Store(true)
	h.stopMu.Do(func() {
		close(h.stopped)
	})
}

// IsStopping reports whether Stop has been called.
func (h *SSEHub[E]) IsStopping() bool {
	return h.stopping.Load()
}

// TakeSlot acquires a connection slot for key.
func (h *SSEHub[E]) TakeSlot(key string) (*SSESlot, bool) {
	return h.pool.Take(key)
}

// OpenStreams returns the number of currently active stream slots.
func (h *SSEHub[E]) OpenStreams() int {
	return h.pool.OpenStreams()
}

// SubscriberCount returns the number of currently registered subscribers.
func (h *SSEHub[E]) SubscriberCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.subs)
}

// SetOnFirstSubscriber registers a callback invoked outside the hub lock
// whenever active subscriber count transitions from 0 to 1.
func (h *SSEHub[E]) SetOnFirstSubscriber(fn func()) {
	h.mu.Lock()
	h.onFirstSub = fn
	h.mu.Unlock()
}

// Subscribe registers a new bounded subscriber, returning (nil, false) if the
// hub is already stopping.
func (h *SSEHub[E]) Subscribe() (*SSESub[E], bool) {
	if h.stopping.Load() {
		return nil, false
	}
	h.mu.Lock()
	if h.stopping.Load() {
		h.mu.Unlock()
		return nil, false
	}
	wasEmpty := len(h.subs) == 0
	h.nextID++
	id := h.nextID
	sub := &SSESub[E]{
		hub:     h,
		id:      id,
		ch:      make(chan E, h.bufCap),
		lagged:  make(chan struct{}, 1),
		stopped: h.stopped,
	}
	h.subs[id] = sub
	onFirst := h.onFirstSub
	h.mu.Unlock()
	if wasEmpty && onFirst != nil {
		onFirst()
	}
	return sub, true
}

func (h *SSEHub[E]) unsubscribe(id uint64) {
	h.mu.Lock()
	delete(h.subs, id)
	h.mu.Unlock()
}

// WriteRetryAfter writes a capacity/rate-limit response with Retry-After.
func WriteRetryAfter(w http.ResponseWriter, status int, retryAfterSecs, body string) {
	w.Header().Set("Retry-After", retryAfterSecs)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	if _, err := w.Write([]byte(body)); err != nil {
		_ = err
	}
}

// ServeSSE runs an SSE stream on w until ctx is cancelled, the hub stops,
// onEvent/onLagged returns StreamActionClose, onKeepalive returns false, or a
// write fails. It always releases slot and closes sub on exit.
func ServeSSE[E any](
	ctx context.Context,
	w http.ResponseWriter,
	slot *SSESlot,
	sub *SSESub[E],
	initial []byte,
	keepalive time.Duration,
	onEvent func(E) (StreamAction, []byte),
	onLagged func() (StreamAction, []byte),
	onKeepalive func() bool,
) {
	defer slot.Release()
	defer sub.Close()

	MarkNoCompress(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, hasFlusher := w.(http.Flusher)
	flush := func() {
		if hasFlusher {
			flusher.Flush()
		}
	}

	if len(initial) > 0 {
		if _, err := w.Write(initial); err != nil {
			return
		}
	}
	flush()

	if keepalive <= 0 {
		keepalive = 25 * time.Second
	}
	ticker := time.NewTicker(keepalive)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.Stopped():
			return
		case ev := <-sub.Events():
			action, frame := onEvent(ev)
			switch action {
			case StreamActionClose:
				return
			case StreamActionSkip:
				continue
			case StreamActionSend:
				if len(frame) > 0 {
					if _, err := w.Write(frame); err != nil {
						return
					}
					flush()
				}
			}
		case <-sub.Lagged():
			sub.Drain()
			if onLagged == nil {
				continue
			}
			action, frame := onLagged()
			switch action {
			case StreamActionClose:
				return
			case StreamActionSkip:
				continue
			case StreamActionSend:
				if len(frame) > 0 {
					if _, err := w.Write(frame); err != nil {
						return
					}
					flush()
				}
			}
		case <-ticker.C:
			if onKeepalive != nil && !onKeepalive() {
				return
			}
			if _, err := w.Write(KeepaliveFrame); err != nil {
				return
			}
			flush()
		}
	}
}
