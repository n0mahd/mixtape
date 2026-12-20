package webauth

import (
	"fmt"
	"net/http"
	"time"
)

const (
	// WakeKeepalive is the keepalive cadence on GET /api/events.
	WakeKeepalive = 25 * time.Second
	// WakeMaxPerClient caps simultaneous wake streams per paired machine.
	WakeMaxPerClient = 4
	// WakeMaxOpen caps total simultaneous wake streams across all machines.
	WakeMaxOpen = 64
	wakeBufCap  = 16
)

// WakeEventKind identifies the type of internal wake broadcast event.
type WakeEventKind int

const (
	// WakeEventRelease notifies machines of a newly stored release number.
	WakeEventRelease WakeEventKind = iota
	// WakeEventUnpaired terminates all open streams for a specific client ID.
	WakeEventUnpaired
)

// WakeEvent is an event carried on the internal Wake bus. Only release numbers
// ever cross the wire to paired machines.
type WakeEvent struct {
	Kind     WakeEventKind
	Number   uint64
	ClientID string
}

// Wake is the hub's bounded SSE broadcaster for GET /api/events (machine wake
// streams).
type Wake struct {
	hub       *SSEHub[WakeEvent]
	keepalive time.Duration
}

// NewWake creates a new Wake broadcaster with Mixtape's production caps
// (16-event subscriber buffer, 64 global streams, 4 per client).
func NewWake() *Wake {
	return &Wake{
		hub:       NewSSEHub[WakeEvent](wakeBufCap, WakeMaxOpen, WakeMaxPerClient),
		keepalive: WakeKeepalive,
	}
}

// Release broadcasts that update number was stored.
func (w *Wake) Release(number uint64) {
	w.hub.Send(WakeEvent{Kind: WakeEventRelease, Number: number})
}

// Unpaired immediately terminates all open streams belonging to clientID.
func (w *Wake) Unpaired(clientID string) {
	w.hub.Send(WakeEvent{Kind: WakeEventUnpaired, ClientID: clientID})
}

// Stop ends every open wake stream and refuses new connections.
func (w *Wake) Stop() {
	w.hub.Stop()
}

// IsStopping reports whether Stop has been called.
func (w *Wake) IsStopping() bool {
	return w.hub.IsStopping()
}

// OpenStreams returns the number of currently open wake streams.
func (w *Wake) OpenStreams() int {
	return w.hub.OpenStreams()
}

// SubscriberCount returns the number of currently active wake subscribers.
func (w *Wake) SubscriberCount() int {
	return w.hub.SubscriberCount()
}

// ReleaseFrame formats the sole message ever sent to machines on /api/events:
// event: release / data: {"latest":N}.
func ReleaseFrame(number uint64) []byte {
	return FormatSSEFrame("release", fmt.Sprintf(`{"latest":%d}`, number))
}

// WakeStreamDeps supplies the auth/release callbacks needed by ServeWakeStream.
type WakeStreamDeps struct {
	// Authenticate validates the machine's Authorization: Bearer token and
	// returns its client ID.
	Authenticate func(h http.Header) (clientID string, ok bool)
	// Knows reports whether clientID is still paired (checked on keepalive).
	Knows func(clientID string) bool
	// LatestRelease returns the newest stored release number, if any.
	LatestRelease func() (uint64, bool)
}

// ServeHTTPStream handles GET /api/events for a paired machine.
func (w *Wake) ServeHTTPStream(rw http.ResponseWriter, r *http.Request, deps WakeStreamDeps) {
	if deps.Authenticate == nil {
		http.Error(rw, "Unknown client token.", http.StatusUnauthorized)
		return
	}
	clientID, ok := deps.Authenticate(r.Header)
	if !ok || clientID == "" {
		http.Error(rw, "Unknown client token.", http.StatusUnauthorized)
		return
	}
	if w.hub.IsStopping() {
		http.Error(rw, "The hub is stopping.", http.StatusServiceUnavailable)
		return
	}
	slot, acquired := w.hub.TakeSlot(clientID)
	if !acquired {
		WriteRetryAfter(rw, http.StatusTooManyRequests, "60", "Too many open event streams for this machine.\n")
		return
	}
	// Subscribe BEFORE reading the latest release number so an update stored in
	// between is never missed.
	sub, ok := w.hub.Subscribe()
	if !ok {
		slot.Release()
		http.Error(rw, "The hub is stopping.", http.StatusServiceUnavailable)
		return
	}

	var initial []byte
	if deps.LatestRelease != nil {
		if latest, has := deps.LatestRelease(); has {
			initial = ReleaseFrame(latest)
		}
	}

	ServeSSE(
		r.Context(),
		rw,
		slot,
		sub,
		initial,
		w.keepalive,
		func(ev WakeEvent) (StreamAction, []byte) {
			switch ev.Kind {
			case WakeEventRelease:
				return StreamActionSend, ReleaseFrame(ev.Number)
			case WakeEventUnpaired:
				if ev.ClientID == clientID {
					return StreamActionClose, nil
				}
				return StreamActionSkip, nil
			default:
				return StreamActionSkip, nil
			}
		},
		func() (StreamAction, []byte) {
			if deps.LatestRelease == nil {
				return StreamActionSkip, nil
			}
			if latest, has := deps.LatestRelease(); has {
				return StreamActionSend, ReleaseFrame(latest)
			}
			return StreamActionSkip, nil
		},
		func() bool {
			if deps.Knows == nil {
				return true
			}
			return deps.Knows(clientID)
		},
	)
}
