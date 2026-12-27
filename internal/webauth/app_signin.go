package webauth

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	// HandoffTTL is how long a desktop/iOS browser hand-off stays live.
	HandoffTTL = 5 * time.Minute
	// MaxWaitingHandoffs bounds the number of concurrent pending hand-offs.
	MaxWaitingHandoffs = 16
)

// ConfirmActionForSignIn returns the confirmation action name bound to a
// desktop/iOS sign-in hand-off approval ID.
func ConfirmActionForSignIn(id string) string {
	return "app_signin:" + id
}

// ConfirmActionForHandoff returns the confirmation action name bound to a
// desktop/iOS sensitive-action confirmation hand-off approval ID.
func ConfirmActionForHandoff(id string) string {
	return "app_confirm:" + id
}

// ActionRequiresFreshTap reports whether action always requires a fresh
// passkey tap, even when the owner's session verification window is unlocked.
func ActionRequiresFreshTap(action string) bool {
	return strings.HasPrefix(action, "app_signin:") ||
		action == ConfirmHubUpdate ||
		action == ConfirmTunnelConfig ||
		action == ConfirmRecoveryGenerate ||
		action == ConfirmRecoveryRevoke
}

// PollStatus describes the outcome of polling a HandoffStore.
type PollStatus int

const (
	// PollWaiting reports the hand-off is live and awaiting owner approval.
	PollWaiting PollStatus = iota
	// PollApproved reports the hand-off was approved and consumed once.
	PollApproved
	// PollGone reports the hand-off is unknown, expired, already consumed, or
	// rejected by the caller's session check.
	PollGone
)

// HandoffStartResult holds the credentials returned when starting a browser
// hand-off. PollSecret and ApprovalID are SecretString values so they never
// leak through logs or JSON serialization unless explicitly exposed.
type HandoffStartResult struct {
	PollSecret SecretString
	ApprovalID SecretString
	Code       string
}

// String redacts HandoffStartResult.
func (r HandoffStartResult) String() string { return "<redacted>" }

// GoString redacts HandoffStartResult.
func (r HandoffStartResult) GoString() string { return "webauth.HandoffStartResult(<redacted>)" }

// MarshalJSON refuses to serialize HandoffStartResult directly.
func (r HandoffStartResult) MarshalJSON() ([]byte, error) { return nil, ErrSecretSerialization }

// MarshalText refuses to serialize HandoffStartResult directly.
func (r HandoffStartResult) MarshalText() ([]byte, error) { return nil, ErrSecretSerialization }

type handoffEntry[P any, A any] struct {
	id         string
	code       string
	payload    P
	expires    time.Time
	isApproved bool
	approval   A
}

// HandoffStore is a generic single-use, TTL- and capacity-bounded browser
// hand-off store keyed by the SHA-256 of each hand-off's poll secret.
type HandoffStore[P any, A any] struct {
	mu      sync.Mutex
	entries map[string]*handoffEntry[P, A]
	ttl     time.Duration
	maxWait int
	now     func() time.Time
}

// NewHandoffStore constructs a HandoffStore with HandoffTTL and
// MaxWaitingHandoffs.
func NewHandoffStore[P any, A any]() *HandoffStore[P, A] {
	return &HandoffStore[P, A]{
		entries: make(map[string]*handoffEntry[P, A]),
		ttl:     HandoffTTL,
		maxWait: MaxWaitingHandoffs,
		now:     Now,
	}
}

// newHandoffCode returns 6 digits from CSPRNG formatted as "123 456".
func newHandoffCode() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		panic("webauth: rand failed: " + err.Error())
	}
	n := binary.BigEndian.Uint64(buf[:]) % 1_000_000
	return fmt.Sprintf("%03d %03d", n/1000, n%1000)
}

// Start creates a new bounded hand-off entry, evicting expired entries and
// then the oldest entry if the store is full.
func (s *HandoffStore[P, A]) Start(payload P) HandoffStartResult {
	poll := Token()
	id := Token()
	code := newHandoffCode()

	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	for k, e := range s.entries {
		if !e.expires.After(now) {
			delete(s.entries, k)
		}
	}
	for len(s.entries) >= s.maxWait {
		var oldestKey string
		var oldestExp time.Time
		first := true
		for k, e := range s.entries {
			if first || e.expires.Before(oldestExp) {
				oldestKey = k
				oldestExp = e.expires
				first = false
			}
		}
		if first {
			break
		}
		delete(s.entries, oldestKey)
	}
	s.entries[SHA256Hex(poll)] = &handoffEntry[P, A]{
		id:      id,
		code:    code,
		payload: payload,
		expires: now.Add(s.ttl),
	}
	return HandoffStartResult{
		PollSecret: NewSecretString(poll),
		ApprovalID: NewSecretString(id),
		Code:       code,
	}
}

// Pending inspects a live, unapproved hand-off by its approval ID under a
// single lock using constant-time comparison, invoking fn with (code, payload).
func (s *HandoffStore[P, A]) Pending(id string, fn func(code string, payload P)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	var matched *handoffEntry[P, A]
	for _, e := range s.entries {
		if SameSecret(e.id, id) && e.expires.After(now) && !e.isApproved {
			matched = e
		}
	}
	if matched == nil {
		return false
	}
	if fn != nil {
		fn(matched.code, matched.payload)
	}
	return true
}

// Waiting reports whether hand-off id is live and waiting for approval.
func (s *HandoffStore[P, A]) Waiting(id string) bool {
	return s.Pending(id, nil)
}

// Approve transitions a live, unapproved hand-off to approved exactly once
// under a single lock, returning its payload and true on success.
func (s *HandoffStore[P, A]) Approve(id string, approval A) (P, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	var matched *handoffEntry[P, A]
	for _, e := range s.entries {
		if SameSecret(e.id, id) && e.expires.After(now) && !e.isApproved {
			matched = e
		}
	}
	if matched == nil {
		var zero P
		return zero, false
	}
	matched.isApproved = true
	matched.approval = approval
	return matched.payload, true
}

// Poll checks and atomically redeems a hand-off by its poll secret. If allowed
// returns false (for example, mismatched desktop session), PollGone is
// returned without removing the entry.
func (s *HandoffStore[P, A]) Poll(pollSecret string, allowed func(P) bool) (PollStatus, P, A) {
	var zeroP P
	var zeroA A

	s.mu.Lock()
	defer s.mu.Unlock()

	key := SHA256Hex(pollSecret)
	e, ok := s.entries[key]
	if !ok {
		return PollGone, zeroP, zeroA
	}
	if !e.expires.After(s.now()) {
		delete(s.entries, key)
		return PollGone, zeroP, zeroA
	}
	if allowed != nil && !allowed(e.payload) {
		return PollGone, zeroP, zeroA
	}
	if !e.isApproved {
		return PollWaiting, zeroP, zeroA
	}
	delete(s.entries, key)
	return PollApproved, e.payload, e.approval
}

// Clear drops all pending and approved hand-offs (e.g. on Lock now or Sign out all).
func (s *HandoffStore[P, A]) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.entries)
}

// Len returns the current number of entries in the store.
func (s *HandoffStore[P, A]) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}

// SignInHandoffs stores desktop/iOS browser sign-in hand-offs (payload: safe
// next path; approval: approving passkey credential ID).
type SignInHandoffs struct {
	*HandoffStore[string, string]
}

// NewSignInHandoffs creates a new SignInHandoffs store.
func NewSignInHandoffs() *SignInHandoffs {
	return &SignInHandoffs{HandoffStore: NewHandoffStore[string, string]()}
}

// ConfirmPayload binds a desktop/iOS sensitive-action confirmation hand-off to
// its action, human-readable summary, and originating session key.
// Value receivers redact the bound session key in all formatted/serialized output.
type ConfirmPayload struct {
	Action  string
	Summary string
	session SecretString
}

// NewConfirmPayload constructs a ConfirmPayload bound to sessionKey.
func NewConfirmPayload(action, summary, sessionKey string) ConfirmPayload {
	return ConfirmPayload{
		Action:  action,
		Summary: summary,
		session: NewSecretString(sessionKey),
	}
}

// MatchesSession reports whether sessionKey matches this payload's originating
// session in constant time.
func (p ConfirmPayload) MatchesSession(sessionKey string) bool {
	return SameSecret(p.session.Expose(), sessionKey)
}

// String redacts the bound session key.
func (p ConfirmPayload) String() string {
	return fmt.Sprintf("ConfirmPayload{Action:%q, Session:<redacted>}", p.Action)
}

// GoString redacts the bound session key.
func (p ConfirmPayload) GoString() string {
	return fmt.Sprintf("webauth.ConfirmPayload{Action:%q, Session:<redacted>}", p.Action)
}

// MarshalJSON refuses to serialize ConfirmPayload directly.
func (p ConfirmPayload) MarshalJSON() ([]byte, error) { return nil, ErrSecretSerialization }

// MarshalText refuses to serialize ConfirmPayload directly.
func (p ConfirmPayload) MarshalText() ([]byte, error) { return nil, ErrSecretSerialization }

// ConfirmHandoffs stores desktop/iOS sensitive-action confirmation hand-offs.
type ConfirmHandoffs struct {
	*HandoffStore[ConfirmPayload, struct{}]
}

// NewConfirmHandoffs creates a new ConfirmHandoffs store.
func NewConfirmHandoffs() *ConfirmHandoffs {
	return &ConfirmHandoffs{HandoffStore: NewHandoffStore[ConfirmPayload, struct{}]()}
}

// PendingAction returns the inner sensitive action for a live, unapproved
// confirmation hand-off under a single lock.
func (h *ConfirmHandoffs) PendingAction(id string) (string, bool) {
	var action string
	ok := h.Pending(id, func(_ string, p ConfirmPayload) {
		action = p.Action
	})
	return action, ok
}

// ResolveFreshTap checks existence AND whether the inner action requires a
// fresh passkey tap under a SINGLE lock (eliminating double-lock TOCTOU per
// REV-160b/REV-160c). Missing, expired, or already-approved hand-offs ALWAYS
// fail closed with (exists=false, freshTap=true).
func (h *ConfirmHandoffs) ResolveFreshTap(id string) (exists bool, freshTap bool) {
	action, ok := h.PendingAction(id)
	if !ok {
		return false, true
	}
	return true, ActionRequiresFreshTap(action)
}

// DescribeAction returns the human-readable description shown on the browser
// confirmation page for action, matching crates/mixtape-web/src/app_signin.rs.
func DescribeAction(action string, keyName func(id string) (string, bool)) string {
	switch action {
	case "cookies_blocklist":
		return "Switch browser sign-ins to All except blocked mode (every site syncs except those you block)."
	case "cookies_revoke_all":
		return "Revoke all synced browser cookies and empty the hub vault."
	case "cookies_on":
		return "Turn on browser sign-in sync."
	case "dream", "dream_config":
		return "Change Memory Dreaming settings in Mixtape."
	case ConfirmPasskeyWindow:
		return "Change the sensitive-action passkey verification window."
	case ConfirmHubUpdate:
		return "Confirm updating Mixtape Hub."
	case ConfirmTunnelConfig:
		return "Change outbound tunnel settings for Mixtape Hub."
	case ConfirmRecoveryGenerate:
		return "Generate new one-time passkey recovery codes (replaces any existing codes)."
	case ConfirmRecoveryRevoke:
		return "Revoke all passkey recovery codes for this hub."
	case ConfirmUnlockEdit:
		return "Unlock editing in Mixtape for your passkey verification window."
	case ConfirmCreateToken:
		return "Create a new CLI token."
	case ConfirmEnrol:
		return "Add a new passkey to this hub."
	case "set_key":
		return "Save an MCP secret key in the hub keystore."
	case "bring_in_key":
		return "Bring an MCP secret key into the hub keystore."
	default:
		if name, ok := strings.CutPrefix(action, "drop_key:"); ok {
			return fmt.Sprintf("Remove MCP key %q from the hub keystore.", name)
		}
		if id, ok := strings.CutPrefix(action, "remove_key:"); ok {
			if keyName != nil {
				if label, found := keyName(id); found && label != "" {
					return fmt.Sprintf("Remove passkey %q from this hub.", label)
				}
			}
			return "Remove a passkey from this hub."
		}
		if strings.HasPrefix(action, "revoke_gateway:") {
			return "Revoke a machine's MCP gateway token."
		}
		if slug, ok := strings.CutPrefix(action, "agent_two_way:"); ok && slug != "" {
			return fmt.Sprintf("Enable two-way sync for agent workspace %q.", slug)
		}
		if strings.HasPrefix(action, "approve_proposal:") {
			return "Approve a proposal from another machine in Mixtape."
		}
		return "Confirm this sensitive action in Mixtape."
	}
}
