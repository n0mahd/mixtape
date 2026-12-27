package webauth

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// CookieName is the session cookie name on HTTPS / Tailscale hubs.
	CookieName = "__Host-mixtape"
	// LocalCookieName is used ONLY on exact http://localhost[:port] hubs where
	// WebKit refuses Secure / __Host- cookies over plain HTTP.
	LocalCookieName = "mixtape"

	// SessionTTL is the wall-clock lifetime of a passkey session (24 hours).
	SessionTTL = 24 * time.Hour
	// VerifyTTL is the default sensitive-action verification window (24 hours).
	VerifyTTL = 24 * time.Hour
	// DefaultVerifyTTLSecs is VerifyTTL in seconds.
	DefaultVerifyTTLSecs uint64 = 86_400

	// FlowTTL is how long an in-flight WebAuthn ceremony stays valid.
	FlowTTL = 5 * time.Minute
	// GrantTTL is how long a single-use fresh-tap confirmation grant stays valid.
	GrantTTL = 2 * time.Minute
	// MaxPending caps concurrent flows per bucket and concurrent grants.
	MaxPending = 64

	// RateWindow is the sliding window for unauthenticated auth & setup rate limits.
	RateWindow = 60 * time.Second
	// LimitSignInStart caps /auth/signin/start per minute.
	LimitSignInStart = 30
	// LimitSignInFinish caps /auth/signin/finish per minute.
	LimitSignInFinish = 30
	// LimitEnrolStart caps /auth/enrol/start per minute.
	LimitEnrolStart = 20
	// LimitEnrolFinish caps /auth/enrol/finish per minute.
	LimitEnrolFinish = 20
	// LimitSetupLink caps /setup/* per minute.
	LimitSetupLink = 20
	// LimitAppStart caps /auth/app/start per minute.
	LimitAppStart = 20
	// LimitAppPoll caps /auth/app/poll per minute.
	LimitAppPoll = 120
	// MaxRateBuckets bounds distinct bucket keys in RateLimits.
	MaxRateBuckets = 128

	// RecoveryRateWindow is the sliding window for unauthenticated recovery-code attempts (15 minutes).
	RecoveryRateWindow = 15 * time.Minute
	// LimitRecoveryRedeemPerIP caps /auth/recovery/redeem per client IP per 15 minutes.
	LimitRecoveryRedeemPerIP = 5
	// LimitRecoveryRedeemGlobal caps total /auth/recovery/redeem attempts across all IPs per 15 minutes.
	LimitRecoveryRedeemGlobal = 20
	// LimitRecoveryPage caps unauthenticated GET /auth/recovery per minute.
	LimitRecoveryPage = 30

	// ConfirmEnrol confirms enrolling an additional passkey.
	ConfirmEnrol = "enrol"
	// ConfirmCreateToken confirms creating a CLI admin token.
	ConfirmCreateToken = "create_token"
	// ConfirmPasskeyWindow confirms lengthening the passkey verification window.
	ConfirmPasskeyWindow = "settings:passkey-window"
	// ConfirmImportRemoteHook confirms importing a remote hook.
	ConfirmImportRemoteHook = "import_remote_hook"
	// ConfirmImportToolSkill confirms importing an outside tool skill.
	ConfirmImportToolSkill = "import_tool_skill"
	// ConfirmImportAllSkills confirms importing all outside skills.
	ConfirmImportAllSkills = "import_all_skills"
	// ConfirmHubUpdate confirms applying a Mixtape Hub binary self-update.
	ConfirmHubUpdate = "hub_update"
	// ConfirmTunnelConfig confirms configuring or changing the outbound tunnel.
	ConfirmTunnelConfig = "tunnel_config"
	// ConfirmRecoveryGenerate confirms generating a new set of one-time passkey recovery codes.
	ConfirmRecoveryGenerate = "recovery_generate"
	// ConfirmRecoveryRevoke confirms revoking all one-time passkey recovery codes.
	ConfirmRecoveryRevoke = "recovery_revoke"
	// ConfirmUnlockEdit confirms unlocking editing for the session's passkey verification window.
	ConfirmUnlockEdit = "unlock_edit"
)

// ConfirmRemoveKey returns the confirmation action for removing passkey id.
func ConfirmRemoveKey(id string) string {
	return "remove_key:" + id
}

// VerifyTTLOption describes an allowlisted sensitive-action verification window.
type VerifyTTLOption struct {
	Seconds uint64
	Label   string
}

// VerifyTTLOptions lists the allowlisted sensitive-action verification windows.
var VerifyTTLOptions = []VerifyTTLOption{
	{Seconds: 0, Label: "Always ask"},
	{Seconds: 3_600, Label: "1 hour"},
	{Seconds: 28_800, Label: "8 hours"},
	{Seconds: 86_400, Label: "24 hours"},
	{Seconds: 604_800, Label: "7 days"},
}

// IsAllowedVerifyTTL reports whether secs is in VerifyTTLOptions.
func IsAllowedVerifyTTL(secs uint64) bool {
	for _, opt := range VerifyTTLOptions {
		if opt.Seconds == secs {
			return true
		}
	}
	return false
}

// VerifyTTLLabel returns the human-readable label for secs, or ("", false) for
// 0 ("Always ask") or unknown values.
func VerifyTTLLabel(secs uint64) (string, bool) {
	if secs == 0 {
		return "", false
	}
	for _, opt := range VerifyTTLOptions {
		if opt.Seconds == secs {
			return opt.Label, true
		}
	}
	return "", false
}

// Window update errors returned by Auth.UpdateVerifyTTL.
var (
	ErrWindowInvalid      = errors.New("webauth: verification window duration is not allowlisted")
	ErrWindowNeedsConfirm = errors.New("webauth: lengthening verification window requires a fresh passkey grant")
)

// IsLocalHTTPOrigin reports whether origin is strictly "http://localhost" or
// "http://localhost:<port>" (no userinfo, path, query, fragment, leading zero
// port, or non-HTTPS schemes). Matches crates/mixtape-web/src/auth.rs.
func IsLocalHTTPOrigin(origin string) bool {
	rest, ok := strings.CutPrefix(origin, "http://localhost")
	if !ok {
		return false
	}
	if rest == "" {
		return true
	}
	port, hasColon := strings.CutPrefix(rest, ":")
	if !hasColon || port == "" || port[0] == '0' {
		return false
	}
	for i := range len(port) {
		if port[i] < '0' || port[i] > '9' {
			return false
		}
	}
	n, err := strconv.ParseUint(port, 10, 16)
	return err == nil && n > 0
}

// Session represents a signed-in passkey session. Its CSRF secret is wrapped
// in SecretString and all formatting/marshaling methods use value receivers to
// prevent accidental credential leakage.
type Session struct {
	CSRF          SecretString
	Expires       uint64
	Credential    string
	Notice        string
	VerifiedUntil *uint64
}

// String redacts Session.
func (s Session) String() string {
	return fmt.Sprintf("Session{Credential:%q, Expires:%d, CSRF:<redacted>}", s.Credential, s.Expires)
}

// GoString redacts Session.
func (s Session) GoString() string {
	return fmt.Sprintf("webauth.Session{Credential:%q, Expires:%d, CSRF:<redacted>}", s.Credential, s.Expires)
}

// MarshalJSON refuses direct serialization of Session to prevent CSRF leakage.
func (s Session) MarshalJSON() ([]byte, error) { return nil, ErrSecretSerialization }

// MarshalText refuses direct serialization of Session to prevent CSRF leakage.
func (s Session) MarshalText() ([]byte, error) { return nil, ErrSecretSerialization }

// Unexported disk DTOs for sessions.json (matching Rust v2 + legacy flat map).

type diskSession struct {
	CSRF          string  `json:"csrf"`
	Expires       uint64  `json:"expires"`
	Credential    string  `json:"credential"`
	Notice        *string `json:"notice,omitempty"`
	VerifiedUntil *uint64 `json:"verified_until,omitempty"`
}

type diskSessionStore struct {
	Sessions           map[string]diskSession `json:"sessions"`
	VerifyTTLSecs      uint64                 `json:"verify_ttl_secs"`
	OwnerVerifiedUntil *uint64                `json:"owner_verified_until,omitempty"`
}

func (d diskSession) toSession() Session {
	var notice string
	if d.Notice != nil {
		notice = *d.Notice
	}
	var vu *uint64
	if d.VerifiedUntil != nil {
		v := *d.VerifiedUntil
		vu = &v
	}
	return Session{
		CSRF:          NewSecretString(d.CSRF),
		Expires:       d.Expires,
		Credential:    d.Credential,
		Notice:        notice,
		VerifiedUntil: vu,
	}
}

// AuthorityKind identifies what authorized a passkey enrolment to begin.
type AuthorityKind int

const (
	// AuthorityFirstRun allows enrolling the first passkey when none exist.
	AuthorityFirstRun AuthorityKind = iota
	// AuthoritySetupLink allows enrolling via a one-time setup link token.
	AuthoritySetupLink
	// AuthoritySession allows enrolling from a signed-in session with a fresh tap.
	AuthoritySession
)

// Authority records what allowed a passkey enrolment ceremony to start.
type Authority struct {
	Kind  AuthorityKind
	Token SecretString
}

// String redacts Authority.
func (a Authority) String() string {
	return fmt.Sprintf("Authority{Kind:%d, Token:<redacted>}", a.Kind)
}

// GoString redacts Authority.
func (a Authority) GoString() string {
	return fmt.Sprintf("webauth.Authority{Kind:%d, Token:<redacted>}", a.Kind)
}

// MarshalJSON refuses to serialize Authority.
func (a Authority) MarshalJSON() ([]byte, error) { return nil, ErrSecretSerialization }

// MarshalText refuses to serialize Authority.
func (a Authority) MarshalText() ([]byte, error) { return nil, ErrSecretSerialization }

// FlowKind distinguishes passkey ceremonies in flight.
type FlowKind int

const (
	// FlowEnrol is an enrolment ceremony (privileged bucket).
	FlowEnrol FlowKind = iota
	// FlowSignIn is a standard sign-in ceremony (signin bucket).
	FlowSignIn
	// FlowSignInSync is a sign-in + full-scope delegation ceremony (signin bucket).
	FlowSignInSync
	// FlowConfirm is a fresh-tap confirmation ceremony (privileged bucket).
	FlowConfirm
)

// Flow holds in-flight WebAuthn ceremony state between start and finish.
// Value receivers redact challenges, session keys, and authority tokens.
type Flow struct {
	Kind       FlowKind
	RegState   *RegistrationState
	AuthState  *AuthenticationState
	Name       string
	AddedBy    string
	Authority  Authority
	Next       string
	Pending    SecretString
	Bind       SecretString
	Action     string
	SessionKey SecretString
}

// String redacts Flow.
func (f Flow) String() string { return fmt.Sprintf("Flow{Kind:%d, <redacted>}", f.Kind) }

// GoString redacts Flow.
func (f Flow) GoString() string { return fmt.Sprintf("webauth.Flow{Kind:%d, <redacted>}", f.Kind) }

// MarshalJSON refuses to serialize Flow.
func (f Flow) MarshalJSON() ([]byte, error) { return nil, ErrSecretSerialization }

// MarshalText refuses to serialize Flow.
func (f Flow) MarshalText() ([]byte, error) { return nil, ErrSecretSerialization }

type pendingFlow struct {
	flow    Flow
	expires time.Time
}

type confirmGrant struct {
	session string
	action  string
	expires time.Time
}

// RateLimits is a bounded per-bucket in-memory sliding-window rate limiter.
type RateLimits struct {
	mu      sync.Mutex
	buckets map[string][]time.Time
	now     func() time.Time
}

// NewRateLimits creates an empty RateLimits instance.
func NewRateLimits() *RateLimits {
	return &RateLimits{
		buckets: make(map[string][]time.Time),
		now:     Now,
	}
}

// Allow records one attempt in bucket if fewer than limit occurred within
// window. Returns true when permitted, false when rate-limited (HTTP 429).
func (r *RateLimits) Allow(bucket string, limit int, window time.Duration) bool {
	if limit <= 0 {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	now := r.now()
	if _, exists := r.buckets[bucket]; !exists && len(r.buckets) >= MaxRateBuckets {
		// Evict any fully expired buckets before rejecting unknown buckets.
		for k, entries := range r.buckets {
			pruned := pruneTimestamps(entries, now, window)
			if len(pruned) == 0 {
				delete(r.buckets, k)
			} else {
				r.buckets[k] = pruned
			}
		}
		if len(r.buckets) >= MaxRateBuckets {
			return false
		}
	}

	entries := pruneTimestamps(r.buckets[bucket], now, window)
	if len(entries) >= limit {
		r.buckets[bucket] = entries
		return false
	}
	entries = append(entries, now)
	r.buckets[bucket] = entries
	return true
}

func pruneTimestamps(entries []time.Time, now time.Time, window time.Duration) []time.Time {
	if len(entries) == 0 {
		return nil
	}
	cut := 0
	for cut < len(entries) && now.Sub(entries[cut]) >= window {
		cut++
	}
	if cut == 0 {
		return entries
	}
	remaining := make([]time.Time, len(entries)-cut)
	copy(remaining, entries[cut:])
	return remaining
}

// Auth manages Hub passkey sessions, CSRF verification, WebAuthn ceremonies,
// single-use fresh-tap confirmation grants, rate limits, and desktop/iOS
// browser handoffs.
//
// Privileged ceremonies (FlowEnrol, FlowConfirm) live in a separate bounded
// map from unauthenticated sign-in ceremonies (FlowSignIn, FlowSignInSync) so
// flooding sign-in can never evict an active enrolment or confirmation.
type Auth struct {
	mu          sync.Mutex
	sessions    map[string]diskSession
	verifyTTL   uint64
	ownerVerTil *uint64
	file        *JSONFile

	privMu    sync.Mutex
	privFlows map[string]pendingFlow

	signInMu    sync.Mutex
	signInFlows map[string]pendingFlow

	grantMu sync.Mutex
	grants  map[string]confirmGrant

	// Limits enforces sliding-window rate limits for unauthenticated auth routes.
	Limits *RateLimits
	// Handoffs holds desktop/iOS sign-in browser hand-offs.
	Handoffs *SignInHandoffs
	// ConfirmHandoffs holds desktop/iOS sensitive-action confirmation hand-offs.
	ConfirmHandoffs *ConfirmHandoffs

	secureCookie bool
	sameSite     http.SameSite
	nowUnix      func() uint64
	nowMono      func() time.Time
}

// NewAuth creates an in-memory Auth manager (HTTPS secure cookies by default).
func NewAuth() *Auth {
	return &Auth{
		sessions:        make(map[string]diskSession),
		verifyTTL:       DefaultVerifyTTLSecs,
		privFlows:       make(map[string]pendingFlow),
		signInFlows:     make(map[string]pendingFlow),
		grants:          make(map[string]confirmGrant),
		Limits:          NewRateLimits(),
		Handoffs:        NewSignInHandoffs(),
		ConfirmHandoffs: NewConfirmHandoffs(),
		secureCookie:    true,
		sameSite:        http.SameSiteStrictMode,
		nowUnix:         NowUnix,
		nowMono:         Now,
	}
}

// OpenAuth opens (or initializes) sessions.json in stateDir, loading both v2
// and legacy flat session stores while dropping expired or credential-less
// entries. Fails closed if an existing sessions.json is symlinked or corrupt
// when strict is true; pass strict=false to match Rust's load_optional behavior.
func OpenAuth(stateDir string, strict bool) (*Auth, error) {
	a := NewAuth()
	file := NewJSONFile(filepath.Join(stateDir, "sessions.json")).Compact().PrivateDir()
	a.file = file

	var raw json.RawMessage
	found, err := file.LoadStrict(&raw)
	if err != nil {
		if strict {
			return nil, err
		}
		return a, nil
	}
	if !found {
		return a, nil
	}

	now := a.nowUnix()
	if err := a.loadSessionsJSON(raw, now); err != nil {
		if strict {
			return nil, fmt.Errorf("%w: %w", ErrCorruptJSON, err)
		}
		return a, nil
	}
	return a, nil
}

func (a *Auth) loadSessionsJSON(raw []byte, now uint64) error {
	// Try structured v2 first (strictly forbidding unknown fields so legacy
	// flat maps whose keys are 64-hex hashes never accidentally match v2).
	var v2 struct {
		Sessions           map[string]diskSession `json:"sessions"`
		VerifyTTLSecs      *uint64                `json:"verify_ttl_secs"`
		OwnerVerifiedUntil *uint64                `json:"owner_verified_until"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v2); err == nil && v2.Sessions != nil {
		a.sessions = v2.Sessions
		if v2.VerifyTTLSecs != nil && IsAllowedVerifyTTL(*v2.VerifyTTLSecs) {
			a.verifyTTL = *v2.VerifyTTLSecs
		} else {
			a.verifyTTL = DefaultVerifyTTLSecs
		}
		a.ownerVerTil = v2.OwnerVerifiedUntil
	} else {
		var legacy map[string]diskSession
		if legErr := json.Unmarshal(raw, &legacy); legErr != nil {
			return legErr
		}
		a.sessions = legacy
		a.verifyTTL = DefaultVerifyTTLSecs
		var maxUntil uint64
		for _, s := range legacy {
			if s.Expires > now && s.Credential != "" && s.VerifiedUntil != nil && *s.VerifiedUntil > now {
				if *s.VerifiedUntil > maxUntil {
					maxUntil = *s.VerifiedUntil
				}
			}
		}
		if maxUntil > 0 {
			a.ownerVerTil = &maxUntil
		}
	}

	for k, s := range a.sessions {
		if s.Expires <= now || s.Credential == "" {
			delete(a.sessions, k)
		}
	}
	if a.verifyTTL == 0 {
		a.ownerVerTil = nil
		for k, s := range a.sessions {
			s.VerifiedUntil = nil
			a.sessions[k] = s
		}
	} else if a.ownerVerTil != nil && *a.ownerVerTil <= now {
		a.ownerVerTil = nil
	}
	return nil
}

// WithSecureCookie configures whether session cookies use "__Host-mixtape" and
// the Secure attribute. Pass false ONLY for exact http://localhost origins.
func (a *Auth) WithSecureCookie(secure bool) *Auth {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.secureCookie = secure
	return a
}

// WithSameSite configures the SameSite cookie policy (Strict by default; Lax
// supported for handoff/redirect flows if requested).
func (a *Auth) WithSameSite(mode http.SameSite) *Auth {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch mode {
	case http.SameSiteLaxMode, http.SameSiteStrictMode:
		a.sameSite = mode
	case http.SameSiteDefaultMode, http.SameSiteNoneMode:
		a.sameSite = http.SameSiteStrictMode
	default:
		a.sameSite = http.SameSiteStrictMode
	}
	return a
}

// CookieName returns the session cookie name for this Auth configuration.
func (a *Auth) CookieName() string {
	a.mu.Lock()
	secure := a.secureCookie
	a.mu.Unlock()
	if secure {
		return CookieName
	}
	return LocalCookieName
}

// SetCookieHeader formats a Set-Cookie header value for session token tok.
func (a *Auth) SetCookieHeader(tok SecretString) string {
	a.mu.Lock()
	secure := a.secureCookie
	ss := a.sameSite
	a.mu.Unlock()

	ssLabel := "Strict"
	if ss == http.SameSiteLaxMode {
		ssLabel = "Lax"
	}
	maxAge := int(SessionTTL.Seconds())
	if secure {
		return fmt.Sprintf("%s=%s; Path=/; Secure; HttpOnly; SameSite=%s; Max-Age=%d",
			CookieName, tok.Expose(), ssLabel, maxAge)
	}
	return fmt.Sprintf("%s=%s; Path=/; HttpOnly; SameSite=%s; Max-Age=%d",
		LocalCookieName, tok.Expose(), ssLabel, maxAge)
}

// SetCookie builds a standard *http.Cookie for session token tok.
func (a *Auth) SetCookie(tok SecretString) *http.Cookie {
	a.mu.Lock()
	secure := a.secureCookie
	ss := a.sameSite
	a.mu.Unlock()

	name := LocalCookieName
	if secure {
		name = CookieName
	}
	return &http.Cookie{ // #nosec G124 -- Secure defaults to true and is false only when explicitly configured for http://localhost
		Name:     name,
		Value:    tok.Expose(),
		Path:     "/",
		MaxAge:   int(SessionTTL.Seconds()),
		Secure:   secure,
		HttpOnly: true,
		SameSite: ss,
	}
}

// ClearCookieHeader formats a Set-Cookie header value that clears the session cookie.
func (a *Auth) ClearCookieHeader() string {
	a.mu.Lock()
	secure := a.secureCookie
	ss := a.sameSite
	a.mu.Unlock()

	ssLabel := "Strict"
	if ss == http.SameSiteLaxMode {
		ssLabel = "Lax"
	}
	if secure {
		return fmt.Sprintf("%s=; Path=/; Secure; HttpOnly; SameSite=%s; Max-Age=0", CookieName, ssLabel)
	}
	return fmt.Sprintf("%s=; Path=/; HttpOnly; SameSite=%s; Max-Age=0", LocalCookieName, ssLabel)
}

func (a *Auth) saveLocked() error {
	if a.file == nil {
		return nil
	}
	return a.file.Save(diskSessionStore{
		Sessions:           a.sessions,
		VerifyTTLSecs:      a.verifyTTL,
		OwnerVerifiedUntil: a.ownerVerTil,
	})
}

// StartFlow records a passkey ceremony in either the privileged or sign-in
// bounded map and returns its single-use flow ID wrapped in SecretString.
func (a *Auth) StartFlow(flow Flow) SecretString {
	id := Token()
	var mu *sync.Mutex
	var m map[string]pendingFlow
	switch flow.Kind {
	case FlowEnrol, FlowConfirm:
		mu = &a.privMu
		m = a.privFlows
	case FlowSignIn, FlowSignInSync:
		mu = &a.signInMu
		m = a.signInFlows
	default:
		mu = &a.signInMu
		m = a.signInFlows
	}

	mu.Lock()
	defer mu.Unlock()
	now := a.nowMono()
	makeRoomFlow(m, now)
	m[id] = pendingFlow{
		flow:    flow,
		expires: now.Add(FlowTTL),
	}
	return NewSecretString(id)
}

// TakeFlow atomically consumes an unexpired ceremony by id. Each flow can be
// taken at most once.
func (a *Auth) TakeFlow(id string) (Flow, bool) {
	now := a.nowMono()
	a.privMu.Lock()
	if pf, ok := a.privFlows[id]; ok {
		delete(a.privFlows, id)
		a.privMu.Unlock()
		if pf.expires.After(now) {
			return pf.flow, true
		}
		return Flow{}, false
	}
	a.privMu.Unlock()

	a.signInMu.Lock()
	if pf, ok := a.signInFlows[id]; ok {
		delete(a.signInFlows, id)
		a.signInMu.Unlock()
		if pf.expires.After(now) {
			return pf.flow, true
		}
		return Flow{}, false
	}
	a.signInMu.Unlock()
	return Flow{}, false
}

// SignIn opens a new session authenticated by passkey credential and returns
// its raw cookie token wrapped in SecretString. Because sign-in is a verified
// passkey tap, it also refreshes the shared verification window when enabled.
func (a *Auth) SignIn(credential, notice string) SecretString {
	id := Token()
	a.mu.Lock()
	defer a.mu.Unlock()

	now := a.nowUnix()
	for k, s := range a.sessions {
		if s.Expires <= now {
			delete(a.sessions, k)
		}
	}
	var verifiedUntil *uint64
	if a.verifyTTL > 0 {
		until := now + a.verifyTTL
		verifiedUntil = &until
		a.ownerVerTil = &until
		for k, s := range a.sessions {
			v := until
			s.VerifiedUntil = &v
			a.sessions[k] = s
		}
	}
	var noticePtr *string
	if notice != "" {
		n := notice
		noticePtr = &n
	}
	a.sessions[SHA256Hex(id)] = diskSession{
		CSRF:          Token(),
		Expires:       now + uint64(SessionTTL.Seconds()),
		Credential:    credential,
		Notice:        noticePtr,
		VerifiedUntil: verifiedUntil,
	}
	if err := a.saveLocked(); err != nil {
		_ = err
	}
	return NewSecretString(id)
}

// RotateSession invalidates the session behind h and issues a fresh session
// cookie and CSRF token for the same credential, preventing session fixation.
func (a *Auth) RotateSession(h http.Header) (SecretString, bool) {
	rawID, ok := extractCookie(h, a.CookieName())
	if !ok {
		return SecretString{}, false
	}
	oldKey := SHA256Hex(rawID)

	a.mu.Lock()
	defer a.mu.Unlock()

	now := a.nowUnix()
	old, exists := a.sessions[oldKey]
	if !exists || old.Expires <= now {
		return SecretString{}, false
	}
	delete(a.sessions, oldKey)

	newID := Token()
	newKey := SHA256Hex(newID)
	a.sessions[newKey] = diskSession{
		CSRF:          Token(),
		Expires:       now + uint64(SessionTTL.Seconds()),
		Credential:    old.Credential,
		Notice:        old.Notice,
		VerifiedUntil: old.VerifiedUntil,
	}
	if err := a.saveLocked(); err != nil {
		_ = err
	}

	a.grantMu.Lock()
	for gk, g := range a.grants {
		if g.session == oldKey {
			delete(a.grants, gk)
		}
	}
	a.grantMu.Unlock()

	return NewSecretString(newID), true
}

// SignOut ends the session identified by the request's Cookie header.
func (a *Auth) SignOut(h http.Header) {
	rawID, ok := extractCookie(h, a.CookieName())
	if !ok {
		return
	}
	key := SHA256Hex(rawID)

	a.mu.Lock()
	if _, exists := a.sessions[key]; exists {
		delete(a.sessions, key)
		if err := a.saveLocked(); err != nil {
			_ = err
		}
	}
	a.mu.Unlock()

	a.grantMu.Lock()
	for gk, g := range a.grants {
		if g.session == key {
			delete(a.grants, gk)
		}
	}
	a.grantMu.Unlock()
}

// EndSessionsOf ends every session opened by passkey credential and returns
// how many were terminated.
func (a *Auth) EndSessionsOf(credential string) int {
	a.mu.Lock()
	ended := 0
	for k, s := range a.sessions {
		if s.Credential == credential {
			delete(a.sessions, k)
			ended++
		}
	}
	if ended > 0 {
		if err := a.saveLocked(); err != nil {
			_ = err
		}
	}
	live := make(map[string]struct{}, len(a.sessions))
	for k := range a.sessions {
		live[k] = struct{}{}
	}
	a.mu.Unlock()

	a.grantMu.Lock()
	for gk, g := range a.grants {
		if _, ok := live[g.session]; !ok {
			delete(a.grants, gk)
		}
	}
	a.grantMu.Unlock()
	return ended
}

// EndAll terminates every session, clears sensitive-action verification,
// invalidates all pending grants and desktop confirmation hand-offs, and
// returns the number of ended sessions.
func (a *Auth) EndAll() int {
	a.mu.Lock()
	ended := len(a.sessions)
	hadVerified := a.ownerVerTil != nil
	clear(a.sessions)
	a.ownerVerTil = nil
	if ended > 0 || hadVerified {
		if err := a.saveLocked(); err != nil {
			_ = err
		}
	}
	a.mu.Unlock()

	a.grantMu.Lock()
	clear(a.grants)
	a.grantMu.Unlock()

	a.ConfirmHandoffs.Clear()
	return ended
}

// SessionWithKey returns the hashed session key and live Session for h.
func (a *Auth) SessionWithKey(h http.Header) (string, Session, bool) {
	rawID, ok := extractCookie(h, a.CookieName())
	if !ok {
		return "", Session{}, false
	}
	key := SHA256Hex(rawID)

	a.mu.Lock()
	defer a.mu.Unlock()
	s, exists := a.sessions[key]
	if !exists || s.Expires <= a.nowUnix() {
		return "", Session{}, false
	}
	return key, s.toSession(), true
}

// Session returns the live Session behind h's cookie.
func (a *Auth) Session(h http.Header) (Session, bool) {
	_, s, ok := a.SessionWithKey(h)
	return s, ok
}

// SessionKey returns the hashed session key behind h's cookie if live.
func (a *Auth) SessionKey(h http.Header) (string, bool) {
	k, _, ok := a.SessionWithKey(h)
	return k, ok
}

// HasSessionKey reports whether a previously resolved session key is still live.
func (a *Auth) HasSessionKey(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.sessions[key]
	return ok && s.Expires > a.nowUnix()
}

// ValidateSessionAndCSRF verifies a live session cookie, matching origin, and
// constant-time (masked or plain) CSRF token, returning the session key.
func (a *Auth) ValidateSessionAndCSRF(h http.Header, origin, presentedCSRF string) (string, Session, bool) {
	if !SameOrigin(h, origin) {
		return "", Session{}, false
	}
	key, sess, ok := a.SessionWithKey(h)
	if !ok {
		return "", Session{}, false
	}
	if !CSRFMatches(sess.CSRF.Expose(), presentedCSRF) {
		return "", Session{}, false
	}
	return key, sess, true
}

// TakeNotice consumes and returns the one-time notice for the live session in h.
func (a *Auth) TakeNotice(h http.Header) (string, bool) {
	rawID, ok := extractCookie(h, a.CookieName())
	if !ok {
		return "", false
	}
	key := SHA256Hex(rawID)

	a.mu.Lock()
	defer a.mu.Unlock()
	s, exists := a.sessions[key]
	if !exists || s.Expires <= a.nowUnix() || s.Notice == nil {
		return "", false
	}
	notice := *s.Notice
	s.Notice = nil
	a.sessions[key] = s
	if err := a.saveLocked(); err != nil {
		_ = err
	}
	return notice, true
}

// VerifyTTLSecs returns the configured sensitive-action verification window.
func (a *Auth) VerifyTTLSecs() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.verifyTTL
}

// UpdateVerifyTTL atomically checks whether secs lengthens the current window
// and applies the update under the session store lock. Lengthening requires
// consuming a valid single-use passkey confirmation grant.
func (a *Auth) UpdateVerifyTTL(secs uint64, sessionKey, grant, action string) error {
	if !IsAllowedVerifyTTL(secs) {
		return ErrWindowInvalid
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	if secs > a.verifyTTL {
		if !a.UseGrant(grant, sessionKey, action) {
			return ErrWindowNeedsConfirm
		}
	} else if grant != "" {
		_ = a.UseGrant(grant, sessionKey, action)
	}
	a.applyVerifyTTLLocked(secs, a.nowUnix())
	return a.saveLocked()
}

func (a *Auth) applyVerifyTTLLocked(secs, now uint64) {
	a.verifyTTL = secs
	if secs == 0 {
		a.ownerVerTil = nil
		for k, s := range a.sessions {
			s.VerifiedUntil = nil
			a.sessions[k] = s
		}
		return
	}
	maxUntil := now + secs
	if a.ownerVerTil != nil {
		if *a.ownerVerTil <= now {
			a.ownerVerTil = nil
		} else if *a.ownerVerTil > maxUntil {
			v := maxUntil
			a.ownerVerTil = &v
		}
	}
	for k, s := range a.sessions {
		if s.VerifiedUntil != nil {
			if *s.VerifiedUntil <= now {
				s.VerifiedUntil = nil
			} else if *s.VerifiedUntil > maxUntil {
				v := maxUntil
				s.VerifiedUntil = &v
			}
			a.sessions[k] = s
		}
	}
}

// LockVerification immediately clears sensitive-action verification across all
// active sessions, invalidates all pending confirmation grants and desktop
// confirm hand-offs, and persists the locked state.
func (a *Auth) LockVerification() {
	a.mu.Lock()
	a.ownerVerTil = nil
	for k, s := range a.sessions {
		s.VerifiedUntil = nil
		a.sessions[k] = s
	}
	if err := a.saveLocked(); err != nil {
		_ = err
	}
	a.mu.Unlock()

	a.grantMu.Lock()
	clear(a.grants)
	a.grantMu.Unlock()

	a.ConfirmHandoffs.Clear()
}

// MarkVerified marks the owner (and all live sessions) as freshly passkey
// verified for the configured verification window when sessionKey is live.
func (a *Auth) MarkVerified(sessionKey string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	now := a.nowUnix()
	s, ok := a.sessions[sessionKey]
	if !ok || s.Expires <= now {
		return
	}
	if a.verifyTTL == 0 {
		a.ownerVerTil = nil
		for k, sess := range a.sessions {
			if sess.Expires > now {
				sess.VerifiedUntil = nil
				a.sessions[k] = sess
			}
		}
	} else {
		until := now + a.verifyTTL
		a.ownerVerTil = &until
		for k, sess := range a.sessions {
			if sess.Expires > now {
				v := until
				sess.VerifiedUntil = &v
				a.sessions[k] = sess
			}
		}
	}
	if err := a.saveLocked(); err != nil {
		_ = err
	}
}

// IsVerified reports whether sessionKey is live and covered by an active
// sensitive-action verification window.
func (a *Auth) IsVerified(sessionKey string) bool {
	_, ok := a.VerifiedRemainingSecs(sessionKey)
	return ok
}

// VerifiedRemainingSecs returns the remaining seconds in the active
// verification window for sessionKey, or (0, false) if locked/expired/0.
func (a *Auth) VerifiedRemainingSecs(sessionKey string) (uint64, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.verifyTTL == 0 {
		return 0, false
	}
	now := a.nowUnix()
	s, ok := a.sessions[sessionKey]
	if !ok || s.Expires <= now {
		return 0, false
	}
	var until uint64
	if s.VerifiedUntil != nil && *s.VerifiedUntil > until {
		until = *s.VerifiedUntil
	}
	if a.ownerVerTil != nil && *a.ownerVerTil > until {
		until = *a.ownerVerTil
	}
	if until <= now {
		return 0, false
	}
	return until - now, true
}

// Grant records a fresh passkey confirmation grant bound to sessionKey and
// action, returning its single-use grant token wrapped in SecretString.
func (a *Auth) Grant(sessionKey, action string) SecretString {
	id := Token()
	a.grantMu.Lock()
	defer a.grantMu.Unlock()

	now := a.nowMono()
	makeRoomGrant(a.grants, now)
	a.grants[id] = confirmGrant{
		session: sessionKey,
		action:  action,
		expires: now.Add(GrantTTL),
	}
	return NewSecretString(id)
}

// UseGrant atomically consumes grant id. Returns true only once, before
// expiry, and only when both sessionKey and action match in constant time.
func (a *Auth) UseGrant(id, sessionKey, action string) bool {
	if id == "" {
		return false
	}
	a.grantMu.Lock()
	defer a.grantMu.Unlock()

	g, ok := a.grants[id]
	if !ok {
		return false
	}
	delete(a.grants, id)
	return g.expires.After(a.nowMono()) && SameSecret(g.session, sessionKey) && SameSecret(g.action, action)
}

// RequiresFreshTap reports whether confirming action requires a fresh passkey
// tap (cannot reuse the session verification window).
//
// Preserves the REV-160b/REV-160c fail-closed invariant: unknown, missing,
// expired, or already-approved "app_confirm:<id>" hand-offs ALWAYS fail closed
// as true under a single lock!
func (a *Auth) RequiresFreshTap(action string) bool {
	if ActionRequiresFreshTap(action) {
		return true
	}
	if id, ok := strings.CutPrefix(action, "app_confirm:"); ok {
		_, freshTap := a.ConfirmHandoffs.ResolveFreshTap(id)
		return freshTap
	}
	return false
}

// ResolveConfirmAction atomically determines both whether action is a known
// confirmable action and whether it requires a fresh passkey tap.
//
// For "app_confirm:<id>", both existence and fresh-tap are resolved under a
// SINGLE lock on ConfirmHandoffs (no double-lock TOCTOU), failing closed with
// (known=false, freshTap=true) when missing/expired/approved.
func (a *Auth) ResolveConfirmAction(action string, isKnown func(string) bool) (known bool, freshTap bool) {
	if id, ok := strings.CutPrefix(action, "app_confirm:"); ok {
		return a.ConfirmHandoffs.ResolveFreshTap(id)
	}
	if id, ok := strings.CutPrefix(action, "app_signin:"); ok {
		return a.Handoffs.Waiting(id), true
	}
	if isKnown != nil {
		known = isKnown(action)
	}
	return known, a.RequiresFreshTap(action)
}

// SameOrigin reports whether the HTTP headers indicate a same-origin request
// matching origin (exact Origin header, or Sec-Fetch-Site: same-origin when
// Origin is absent).
func SameOrigin(h http.Header, origin string) bool {
	if origin == "" {
		return false
	}
	if got := h.Get("Origin"); got != "" {
		return got == origin
	}
	return h.Get("Sec-Fetch-Site") == "same-origin"
}

// SafeNext returns next if it is a safe local hub path, else "/".
func SafeNext(next string) string {
	if isLocalPath(next) {
		return next
	}
	return "/"
}

// SignInHref returns "/signin?next=..." with next validated as a local path
// and percent-encoded so its query string survives the redirect.
func SignInHref(next string) string {
	safe := SafeNext(next)
	var b strings.Builder
	b.WriteString("/signin?next=")
	for i := range len(safe) {
		c := safe[i]
		if isUnreservedOrSlash(c) {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func isUnreservedOrSlash(c byte) bool {
	return (c >= 'a' && c <= 'z') ||
		(c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9') ||
		c == '/' || c == '-' || c == '_' || c == '.' || c == '~'
}

func isLocalPath(next string) bool {
	if len(next) == 0 || next[0] != '/' {
		return false
	}
	const allowed = "-._~/?=&%+#,:@!$*()"
	for i := range len(next) {
		c := next[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !alnum && strings.IndexByte(allowed, c) < 0 {
			return false
		}
	}
	decoded := make([]byte, 0, len(next))
	for i := 0; i < len(next); {
		if next[i] == '%' {
			if i+2 >= len(next) {
				return false
			}
			v, err := strconv.ParseUint(next[i+1:i+3], 16, 8)
			if err != nil {
				return false
			}
			b := byte(v)
			if b < 0x20 || b >= 0x7f || b == '\\' {
				return false
			}
			decoded = append(decoded, b)
			i += 3
		} else {
			decoded = append(decoded, next[i])
			i++
		}
	}
	return len(decoded) < 2 || decoded[0] != '/' || decoded[1] != '/'
}

func extractCookie(h http.Header, name string) (string, bool) {
	for _, headerVal := range h.Values("Cookie") {
		for pair := range strings.SplitSeq(headerVal, ";") {
			trimmed := strings.TrimSpace(pair)
			k, v, ok := strings.Cut(trimmed, "=")
			if ok && k == name && IsHex64(v) {
				return v, true
			}
		}
	}
	return "", false
}

func makeRoomFlow(m map[string]pendingFlow, now time.Time) {
	for k, v := range m {
		if !v.expires.After(now) {
			delete(m, k)
		}
	}
	for len(m) >= MaxPending {
		var oldestKey string
		var oldestExp time.Time
		first := true
		for k, v := range m {
			if first || v.expires.Before(oldestExp) {
				oldestKey = k
				oldestExp = v.expires
				first = false
			}
		}
		if first {
			break
		}
		delete(m, oldestKey)
	}
}

func makeRoomGrant(m map[string]confirmGrant, now time.Time) {
	for k, v := range m {
		if !v.expires.After(now) {
			delete(m, k)
		}
	}
	for len(m) >= MaxPending {
		var oldestKey string
		var oldestExp time.Time
		first := true
		for k, v := range m {
			if first || v.expires.Before(oldestExp) {
				oldestKey = k
				oldestExp = v.expires
				first = false
			}
		}
		if first {
			break
		}
		delete(m, oldestKey)
	}
}
