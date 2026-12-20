package webauth

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

const (
	// UIEventsKeepalive is the keepalive cadence on GET /ui/events.
	UIEventsKeepalive = 30 * time.Second
	// MaxUIStreams caps concurrent owner UI event streams on the hub.
	MaxUIStreams = 16
	uiBufCap     = 32

	// AllowLiveRefreshHeader is the internal header set only on safe GET HTML
	// pages eligible for push-driven live refresh (stripped from untrusted
	// incoming requests first).
	AllowLiveRefreshHeader = "X-Mixtape-Live-Refresh"
)

// UITopic identifies the hub subsystem that triggered a live UI event.
type UITopic string

const (
	// UITopicState is a generic hub state generation tick.
	UITopicState UITopic = "state"
	// UITopicUpdateStatus notifies open pages that Hub self-updater state changed.
	UITopicUpdateStatus UITopic = "update_status"
	// UITopicBoard notifies open pages that Live Work Board state changed.
	UITopicBoard UITopic = "board"
	// UITopicReview notifies open pages that To Review / outside items changed.
	UITopicReview UITopic = "review"
	// UITopicProposals notifies open pages that machine proposals changed.
	UITopicProposals UITopic = "proposals"
)

// UIEvent is an in-memory generation tick broadcast to open owner UI streams.
type UIEvent struct {
	Gen   uint64
	Topic UITopic
}

// UIEvents is the owner-only monotonic generation counter and bounded SSE
// broadcaster for GET/HEAD /ui/events.
type UIEvents struct {
	gen       atomic.Uint64
	hub       *SSEHub[UIEvent]
	keepalive time.Duration
}

// NewUIEvents creates a new UIEvents broadcaster with Mixtape's production caps.
func NewUIEvents() *UIEvents {
	return &UIEvents{
		hub:       NewSSEHub[UIEvent](uiBufCap, MaxUIStreams, MaxUIStreams),
		keepalive: UIEventsKeepalive,
	}
}

// Current returns the current monotonic UI state generation.
func (u *UIEvents) Current() uint64 {
	return u.gen.Load()
}

// Bump advances the monotonic generation counter by 1 and notifies open UI
// streams with UITopicState (matching Rust's UiEvents::bump).
func (u *UIEvents) Bump() uint64 {
	return u.BumpTopic(UITopicState)
}

// BumpTopic advances the monotonic generation counter by 1 and tags the tick
// with topic (e.g. update_status, board, review, proposals).
func (u *UIEvents) BumpTopic(topic UITopic) uint64 {
	if topic == "" {
		topic = UITopicState
	}
	next := u.gen.Add(1)
	u.hub.Send(UIEvent{Gen: next, Topic: topic})
	return next
}

// Stop ends every open UI stream and refuses new connections.
func (u *UIEvents) Stop() {
	u.hub.Stop()
}

// IsStopping reports whether Stop has been called.
func (u *UIEvents) IsStopping() bool {
	return u.hub.IsStopping()
}

// OpenStreams returns the number of currently held UI stream slots.
func (u *UIEvents) OpenStreams() int {
	return u.hub.OpenStreams()
}

// SubscriberCount returns the number of currently active UI subscribers.
func (u *UIEvents) SubscriberCount() int {
	return u.hub.SubscriberCount()
}

// SetOnFirstSubscriber registers a callback invoked when active UI subscriber
// count transitions from 0 to 1.
func (u *UIEvents) SetOnFirstSubscriber(fn func()) {
	u.hub.SetOnFirstSubscriber(fn)
}

// StateFrame formats the wire SSE frame for /ui/events.
// For generic state ticks, emits exact Rust-compatible:
//
//	event: state
//	data: {"gen":N}
//
// For named topic ticks (update_status, board, review, proposals), includes
// the topic while keeping `event: state` and `gen` monotonic so existing
// clients continue working unchanged.
func StateFrame(gen uint64, topic UITopic) []byte {
	if topic == "" || topic == UITopicState {
		return FormatSSEFrame("state", fmt.Sprintf(`{"gen":%d}`, gen))
	}
	return FormatSSEFrame("state", fmt.Sprintf(`{"gen":%d,"topic":%q}`, gen, string(topic)))
}

// UIStreamDeps configures authorization checks for GET/HEAD /ui/events.
type UIStreamDeps struct {
	// PasskeyOnly requires an active passkey session cookie when true.
	PasskeyOnly bool
	// Auth is used to validate passkey sessions and keepalive re-checks.
	Auth *Auth
	// TailscaleAllowed optionally verifies a Tailscale login when !PasskeyOnly.
	TailscaleAllowed func(r *http.Request) bool
}

// ServeHTTPStream handles GET and HEAD /ui/events.
//
// HEAD serves as a lightweight auth probe (zero slots, zero streaming tasks)
// so browsers can distinguish 401/403 from transient network drops.
func (u *UIEvents) ServeHTTPStream(rw http.ResponseWriter, r *http.Request, deps UIStreamDeps) {
	var sessionKey string
	var hasSession bool
	if deps.Auth != nil {
		sessionKey, hasSession = deps.Auth.SessionKey(r.Header)
	}
	if deps.PasskeyOnly {
		if !hasSession {
			http.Error(rw, "Sign in with a passkey first.", http.StatusUnauthorized)
			return
		}
	} else if deps.TailscaleAllowed != nil && !deps.TailscaleAllowed(r) {
		http.Error(rw, "Mixtape is open only to its owner's Tailscale login.", http.StatusForbidden)
		return
	}

	if u.hub.IsStopping() {
		http.Error(rw, "The hub is stopping.", http.StatusServiceUnavailable)
		return
	}

	if r.Method == http.MethodHead {
		MarkNoCompress(rw)
		rw.WriteHeader(http.StatusOK)
		return
	}

	slot, acquired := u.hub.TakeSlot("ui")
	if !acquired {
		WriteRetryAfter(rw, http.StatusServiceUnavailable, "30", "Too many open UI event streams.\n")
		return
	}

	// Subscribe BEFORE reading Current() so a bump in between is never missed.
	sub, ok := u.hub.Subscribe()
	if !ok {
		slot.Release()
		http.Error(rw, "The hub is stopping.", http.StatusServiceUnavailable)
		return
	}

	initial := u.Current()
	lastSent := initial

	ServeSSE(
		r.Context(),
		rw,
		slot,
		sub,
		StateFrame(initial, UITopicState),
		u.keepalive,
		func(ev UIEvent) (StreamAction, []byte) {
			if ev.Gen > lastSent {
				lastSent = ev.Gen
				return StreamActionSend, StateFrame(ev.Gen, ev.Topic)
			}
			return StreamActionSkip, nil
		},
		func() (StreamAction, []byte) {
			cur := u.Current()
			if cur > lastSent {
				lastSent = cur
				return StreamActionSend, StateFrame(cur, UITopicState)
			}
			return StreamActionSkip, nil
		},
		func() bool {
			if !deps.PasskeyOnly || deps.Auth == nil {
				return true
			}
			return deps.Auth.HasSessionKey(sessionKey)
		},
	)
}

// AllowLiveRefresh reports whether a GET HTML page at path may opt into
// push-driven live refresh (data-ui-gen), excluding editors, ceremonies,
// wizards, and auth routes. Matches crates/mixtape-web/src/ui_events.rs.
func AllowLiveRefresh(path string) bool {
	switch path {
	case "/skills/add-github",
		"/skills/updates/all",
		"/skills/tidy",
		"/skills/confirm",
		"/memory/confirm",
		"/mcp/bring-in/key",
		"/send/check",
		"/signin":
		return false
	}
	for _, prefix := range []string{
		"/skills/add-github/",
		"/send/review/",
		"/mcp/approve/",
		"/mcp/connect/",
		"/auth/",
		"/oauth/",
		"/setup/",
	} {
		if strings.HasPrefix(path, prefix) {
			return false
		}
	}
	if strings.HasPrefix(path, "/instructions/") && strings.Count(path, "/") >= 4 {
		return false
	}
	for seg := range strings.SplitSeq(path, "/") {
		switch seg {
		case "edit", "new", "add", "rename", "delete", "confirm", "compare", "compare-copies", "update":
			return false
		}
	}
	return true
}
