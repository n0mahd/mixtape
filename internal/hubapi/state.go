package hubapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/n0mahd/mixtape/internal/agents"
	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/relay"
	"github.com/n0mahd/mixtape/internal/routines"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/tailscale"
	"github.com/n0mahd/mixtape/internal/webauth"
)

// AccessMode selects how the hub authenticates incoming browser requests.
type AccessMode int

const (
	// AccessModeTailscale gates reads on Tailscale-User-Login verified against
	// tailscaled's SO_PEERCRED UID; writes still require a passkey session.
	AccessModeTailscale AccessMode = iota
	// AccessModePasskeyOnly fails closed for every browser page unless a valid
	// passkey session cookie is present; API/gateway/OAuth endpoints enforce
	// their own bearer/pairing/PKCE auth.
	AccessModePasskeyOnly
)

// Access configures the hub's authentication boundary.
type Access struct {
	Mode    AccessMode
	Allowed []string
	Serve   tailscale.Serve
}

// TailscaleAccess constructs a Tailscale-gated Access configuration.
func TailscaleAccess(allowed []string, serve tailscale.Serve) Access {
	cp := append([]string(nil), allowed...)
	return Access{
		Mode:    AccessModeTailscale,
		Allowed: cp,
		Serve:   serve,
	}
}

// PasskeyOnlyAccess constructs a standalone fail-closed passkey-only Access configuration.
func PasskeyOnlyAccess() Access {
	return Access{Mode: AccessModePasskeyOnly}
}

// IsPasskeyOnly reports whether the hub runs in standalone passkey-only mode.
func (a Access) IsPasskeyOnly() bool {
	return a.Mode == AccessModePasskeyOnly
}

// AllowsTailscale checks whether r carries an allowed Tailscale-User-Login from
// tailscaled's peer UID.
func (a Access) AllowsTailscale(r *http.Request) (bool, error) {
	if a.Mode != AccessModeTailscale {
		return false, nil
	}
	login, err := a.Serve.Login(r)
	if err != nil {
		return false, err
	}
	for _, allowed := range a.Allowed {
		if allowed == login {
			return true, nil
		}
	}
	return false, nil
}

// TunnelStatus is a read-only, secret-free telemetry snapshot of the Hub's
// outbound tunnel state.
type TunnelStatus = relay.TunnelStatus

// TunnelApplyRequest describes a live runtime outbound tunnel update.
// Tunnel tokens are passed separately in wiped []byte buffers and never stored here.
type TunnelApplyRequest struct {
	Provider  string
	PublicURL string
	RelayURL  string
	Subdomain string
}

// TunnelApplyResult summarizes the outcome of a live TunnelManager.Apply call.
type TunnelApplyResult struct {
	Status         TunnelStatus `json:"status"`
	Migrated       bool         `json:"migrated,omitempty"`
	SetupLink      string       `json:"setup_link,omitempty"`
	PreviousOrigin string       `json:"previous_origin,omitempty"`
	NewOrigin      string       `json:"new_origin,omitempty"`
}

// TunnelManager controls the Hub's live outbound tunnel lifecycle at runtime.
type TunnelManager interface {
	Status() TunnelStatus
	Apply(ctx context.Context, req TunnelApplyRequest, tokenBytes []byte) (TunnelApplyResult, error)
	Disconnect(ctx context.Context) error
}

// Settings holds the owner's hub settings persisted in `<stateDir>/settings.json`.
type Settings struct {
	PushAfterSave bool `json:"push_after_save"`
	Cookies       bool `json:"cookies"`
}

// Writer holds everything a writable hub needs (passkeys, sessions, CLI tokens,
// OAuth 2.1 store, paired machines, proposals, releases, delegation, background
// sync worker, and pack cache). A nil Writer keeps the hub read-only.
type Writer struct {
	Signer     *signer.Signer
	Auth       *webauth.Auth
	Origin     string
	StateDir   string
	originMu   sync.RWMutex
	settings   *webauth.JSONStore[Settings]
	GitLock    sync.Mutex
	started    time.Time
	firstRun   time.Duration
	Clients    *Clients
	Machines   *Machines
	Tokens     *webauth.CLITokens
	OAuth      *OAuthStore
	Proposals  *Proposals
	DreamRuns  *DreamRuns
	FlagAcks   *FlagAcks
	Releases   *ReleaseStore
	Wake       *webauth.Wake
	Delegation *signer.DelegationStore
	Sync       *SyncWorker
	Packs      *PackCache

	pendingMu sync.Mutex
	pending   map[string]*PendingRelease

	newTokensMu sync.Mutex
	newTokens   map[string]PendingNewToken

	reposMu sync.Mutex
	repos   map[string]*git.Repo
}

// PendingNewToken holds a newly created CLI token in memory for one page view
// on /settings (matching Rust's Writer::new_tokens, 5-minute TTL).
type PendingNewToken struct {
	Name    string
	Command string
	Token   string
	Made    time.Time
}

const newTokenTTL = 5 * time.Minute

// StoreNewToken saves a one-shot CLI token for sessKey to be shown once on
// the next GET /settings response.
func (w *Writer) StoreNewToken(sessKey, name, command, token string) {
	if w == nil {
		return
	}
	w.newTokensMu.Lock()
	defer w.newTokensMu.Unlock()
	now := webauth.Now()
	for k, v := range w.newTokens {
		if now.Sub(v.Made) >= newTokenTTL {
			delete(w.newTokens, k)
		}
	}
	w.newTokens[sessKey] = PendingNewToken{
		Name:    name,
		Command: command,
		Token:   token,
		Made:    now,
	}
}

// TakeNewToken removes and returns any fresh one-shot CLI token queued for
// sessKey.
func (w *Writer) TakeNewToken(sessKey string) (PendingNewToken, bool) {
	if w == nil || sessKey == "" {
		return PendingNewToken{}, false
	}
	w.newTokensMu.Lock()
	defer w.newTokensMu.Unlock()
	now := webauth.Now()
	for k, v := range w.newTokens {
		if now.Sub(v.Made) >= newTokenTTL {
			delete(w.newTokens, k)
		}
	}
	tok, ok := w.newTokens[sessKey]
	if ok {
		delete(w.newTokens, sessKey)
	}
	return tok, ok
}

// OpenWriter opens all persistent hub state under stateDir for a hub served at
// publicURL (`https://...` or `http://localhost:<port>`).
func OpenWriter(publicURL, stateDir string, firstRun time.Duration) (*Writer, error) {
	u, err := url.Parse(strings.TrimSpace(publicURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, errors.New("public_url must be a valid https URL (or http://localhost:<port> for local testing)")
	}
	hostOnly := u.Hostname()
	if net.ParseIP(hostOnly) != nil {
		return nil, errors.New("public_url must use a domain name, not an IP address (WebAuthn passkeys require a domain; use http://localhost:<port> for local testing)")
	}
	local := u.Scheme == "http" && strings.EqualFold(hostOnly, "localhost")
	if u.Scheme != "https" && !local {
		return nil, errors.New("public_url must be https (or http://localhost:<port> for local testing)")
	}
	origin := fmt.Sprintf("%s://%s", strings.ToLower(u.Scheme), u.Host)
	webauth.EnableTestClockForOrigin(origin)

	sig, err := signer.Open(origin, stateDir)
	if err != nil {
		return nil, err
	}
	authStore, err := webauth.OpenAuth(stateDir, false)
	if err != nil {
		return nil, err
	}
	authStore.WithSecureCookie(!webauth.IsLocalHTTPOrigin(origin))

	cliTokens, err := webauth.OpenCLITokens(stateDir)
	if err != nil {
		return nil, err
	}
	delegStore, err := signer.OpenDelegationStore(stateDir)
	if err != nil {
		return nil, err
	}
	settingsFile := webauth.NewJSONFile(filepath.Join(stateDir, "settings.json"))
	settingsStore := webauth.OpenJSONStoreOptional(settingsFile, Settings{}, nil)

	wake := webauth.NewWake()
	w := &Writer{
		Signer:     sig,
		Auth:       authStore,
		Origin:     origin,
		StateDir:   stateDir,
		settings:   settingsStore,
		started:    webauth.Now(),
		firstRun:   firstRun,
		Clients:    OpenClients(stateDir).WithWake(wake),
		Machines:   OpenMachines(stateDir),
		Tokens:     cliTokens,
		OAuth:      OpenOAuthStore(stateDir),
		Proposals:  OpenProposals(stateDir),
		DreamRuns:  OpenDreamRuns(stateDir),
		FlagAcks:   OpenFlagAcks(stateDir),
		Releases:   NewReleaseStore(stateDir).WithWake(wake),
		Wake:       wake,
		Delegation: delegStore,
		Sync:       NewSyncWorker(),
		Packs:      NewPackCache(),
		pending:    map[string]*PendingRelease{},
		newTokens:  map[string]PendingNewToken{},
		repos:      map[string]*git.Repo{},
	}
	return w, nil
}

// Close releases sensitive in-memory delegation material and cached git handles.
func (w *Writer) Close() {
	if w == nil {
		return
	}
	if w.Delegation != nil {
		w.Delegation.Close()
	}
	w.reposMu.Lock()
	for _, r := range w.repos {
		ignoreErr(r.Close())
	}
	w.repos = map[string]*git.Repo{}
	w.reposMu.Unlock()
}

// Repo opens and caches a *git.Repo for root.
func (w *Writer) Repo(root string) (*git.Repo, error) {
	w.reposMu.Lock()
	if existing, ok := w.repos[root]; ok {
		w.reposMu.Unlock()
		return existing, nil
	}
	w.reposMu.Unlock()

	repo, err := git.Open(root)
	if err != nil {
		return nil, err
	}
	w.reposMu.Lock()
	w.repos[root] = repo
	w.reposMu.Unlock()
	return repo, nil
}

// Settings returns the current hub settings snapshot.
func (w *Writer) Settings() Settings {
	if w == nil || w.settings == nil {
		return Settings{}
	}
	return w.settings.Get()
}

// SaveSettings persists updated hub settings atomically (mode 0600).
func (w *Writer) SaveSettings(next Settings) error {
	if w == nil || w.settings == nil {
		return errors.New("read-only hub")
	}
	return w.settings.Write(next)
}

// FirstRunOpen reports whether the first passkey can still be enrolled without
// a setup link.
func (w *Writer) FirstRunOpen() bool {
	if w == nil || w.firstRun <= 0 {
		return false
	}
	sig := w.CurrentSigner()
	if sig == nil || sig.HasKeys() {
		return false
	}
	elapsed := webauth.Now().Sub(w.started)
	return elapsed < w.firstRun
}

// FirstRunMinutesLeft returns whole minutes remaining in the first-run window,
// rounded up (matching Rust's Writer::first_run_minutes_left).
func (w *Writer) FirstRunMinutesLeft() uint64 {
	if w == nil || w.firstRun <= 0 {
		return 0
	}
	rem := w.firstRun - webauth.Now().Sub(w.started)
	if rem <= 0 {
		return 0
	}
	secs := uint64(rem / time.Second)
	if rem%time.Second != 0 {
		secs++
	}
	return (secs + 59) / 60
}

// HoursMinutes formats minutes as "N min", "H h", or "H h M min" (matching
// Rust's edit::hours_minutes).
func HoursMinutes(minutes uint64) string {
	h, m := minutes/60, minutes%60
	switch {
	case h == 0:
		return fmt.Sprintf("%d min", m)
	case m == 0:
		return fmt.Sprintf("%d h", h)
	default:
		return fmt.Sprintf("%d h %d min", h, m)
	}
}

// CurrentOrigin returns the Hub's active canonical origin URL safely.
func (w *Writer) CurrentOrigin() string {
	if w == nil {
		return ""
	}
	w.originMu.RLock()
	defer w.originMu.RUnlock()
	return w.Origin
}

// CurrentSigner returns the Hub's active WebAuthn Signer safely.
func (w *Writer) CurrentSigner() *signer.Signer {
	if w == nil {
		return nil
	}
	w.originMu.RLock()
	defer w.originMu.RUnlock()
	return w.Signer
}

// MigrateOrigin atomically switches the Writer's runtime Origin, WebAuthn
// Signer (RPID), and secure cookie policy to newOrigin (strict https://<host>)
// and invalidates all existing sessions, grants, and confirmation hand-offs.
func (w *Writer) MigrateOrigin(newOrigin string) (string, error) {
	if w == nil {
		return "", errors.New("read-only hub")
	}
	for i := range len(newOrigin) {
		if newOrigin[i] < 0x20 || newOrigin[i] == 0x7f {
			return "", errors.New("origin contains invalid control characters")
		}
	}
	trimmed := strings.TrimSpace(newOrigin)
	u, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("origin must be a strict https://<host> URL without credentials, path, or query")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || net.ParseIP(host) != nil || strings.EqualFold(host, "localhost") ||
		strings.HasSuffix(host, ".localhost") || relay.IsEphemeralTunnelHost(host) {
		return "", fmt.Errorf("origin host %q is not a valid stable domain", host)
	}
	canonical := "https://" + strings.ToLower(u.Host)

	nextSigner, err := signer.Open(canonical, w.StateDir)
	if err != nil {
		return "", fmt.Errorf("open signer for new origin: %w", err)
	}

	w.originMu.Lock()
	prevOrigin := w.Origin
	if w.Auth != nil {
		w.Auth.EndAll()
		w.Auth.WithSecureCookie(!webauth.IsLocalHTTPOrigin(canonical))
	}
	w.Origin = canonical
	w.Signer = nextSigner
	w.originMu.Unlock()
	return prevOrigin, nil
}

// Authorised reports whether h carries a live passkey session and a valid
// masked CSRF token from this hub's origin.
func (w *Writer) Authorised(h http.Header, csrf string) bool {
	if w == nil || w.Auth == nil {
		return false
	}
	_, _, ok := w.Auth.ValidateSessionAndCSRF(h, w.CurrentOrigin(), csrf)
	return ok
}

// SessionID returns the active session's CSRF secret (used to bind ceremonies).
func (w *Writer) SessionID(h http.Header) (string, bool) {
	if w == nil || w.Auth == nil {
		return "", false
	}
	sess, ok := w.Auth.Session(h)
	if !ok {
		return "", false
	}
	return sess.CSRF.Expose(), true
}

// RPID returns the WebAuthn Relying Party ID (hostname) for this hub's Origin.
func (w *Writer) RPID() string {
	if w == nil {
		return ""
	}
	if sig := w.CurrentSigner(); sig != nil && sig.RPID() != "" {
		return sig.RPID()
	}
	u, err := url.Parse(w.CurrentOrigin())
	if err != nil {
		return ""
	}
	return u.Hostname()
}

type agentSlugLock struct {
	mu   sync.Mutex
	refs int
}

// State is the shared authoritative Hub runtime state used by both internal/hubapi
// (programmatic APIs, Core MCP, OAuth, Gateway) and the upcoming HTML UI package.
type State struct {
	Sources                   store.Sources
	HubName                   string
	Others                    []string
	Writer                    *Writer
	Slices                    *Slices
	Gateway                   *gateway.Gateway
	TreePacks                 chan struct{}
	Cookies                   *CookieHub
	Board                     *store.FSBoardStore
	AgentStates               *agents.FileStateStore
	RoutineStates             coreroutines.StateStore
	Artifacts                 artifacts.ArtifactStore
	PasskeyOnly               bool
	UIEvents                  *webauth.UIEvents
	HubUpdater                *webauth.HubUpdater
	Tunnel                    TunnelManager
	GitHubAPIBase             string
	HTTPClient                *http.Client
	ArtifactPublicOrigin      string
	ArtifactDNSResolver       string
	ArtifactSharePBKDF2Rounds uint32
	ArtifactDomainProbe       func(ctx context.Context, host, challenge string) error

	agentLocksMu     sync.Mutex
	agentLocks       map[kernel.Slug]*agentSlugLock
	agentPushQueueMu sync.Mutex // pure leaf mutex for push-queue disk ops; never held while acquiring agentLocks
	routineLocksMu   sync.Mutex
	routineLocks     map[kernel.Slug]*agentSlugLock

	skillUpdates adminSkillUpdatesCache
}

// Hub is an alias for State so callers can refer to either Hub or State cleanly.
type Hub = State

// NewState constructs a shared Hub State from sources, hubName, tracked machine
// names, and an optional Writer (nil for read-only mode).
func NewState(sources store.Sources, hubName string, others []string, writer *Writer) *State {
	uiEvents := webauth.NewUIEvents()
	var (
		gw            *gateway.Gateway
		cookieHub     *CookieHub
		boardStore    *store.FSBoardStore
		agentStates   *agents.FileStateStore
		routineStates coreroutines.StateStore
		stateDir      string
	)
	if writer != nil {
		stateDir = writer.StateDir
		writer.Machines.Seed(others)
		origin := writer.CurrentOrigin()
		if openedGW, err := gateway.Open(writer.StateDir, sources.Home); err == nil {
			openedGW.SetHubOrigin(origin)
			openedGW.SetGuard(NewGatewayGuard(sources))
			gw = openedGW
		}
		if openedCookies, err := OpenCookieHub(writer.StateDir, origin, uiEvents); err == nil {
			cookieHub = openedCookies
		}
		if openedBoard, err := store.OpenFSBoardStore(writer.StateDir); err == nil {
			boardStore = openedBoard
		}
		if openedAgents, err := agents.OpenFileStateStore(writer.StateDir); err == nil {
			agentStates = openedAgents
		}
		if openedRoutines, err := routines.OpenFileStateStore(writer.StateDir); err == nil {
			routineStates = openedRoutines
		}
	}
	hubUpdater := webauth.NewHubUpdater(webauth.HubUpdaterConfig{
		StateDir: stateDir,
		UIEvents: uiEvents,
	})
	slices := NewSlices()
	slices.SetSubscriberCount(uiEvents.SubscriberCount)
	uiEvents.SetOnFirstSubscriber(slices.WakeWatch)
	return &State{
		Sources:       sources,
		HubName:       hubName,
		Others:        append([]string(nil), others...),
		Writer:        writer,
		Slices:        slices,
		Gateway:       gw,
		TreePacks:     make(chan struct{}, MaxConcurrentPacks),
		Cookies:       cookieHub,
		Board:         boardStore,
		AgentStates:   agentStates,
		RoutineStates: routineStates,
		UIEvents:      uiEvents,
		HubUpdater:    hubUpdater,
		GitHubAPIBase: "https://api.github.com",
		HTTPClient:    newGitHubHTTPClient("https://api.github.com"),
	}
}

func githubCheckRedirect(baseURL string) func(*http.Request, []*http.Request) error {
	base, err := url.Parse(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if err != nil || base == nil || base.Host == "" || (base.Scheme != "https" && base.Scheme != "http") {
			return errors.New("invalid GitHub API base URL")
		}
		if req == nil || req.URL == nil {
			return errors.New("invalid redirect target")
		}
		if !strings.EqualFold(req.URL.Scheme, base.Scheme) || !strings.EqualFold(req.URL.Host, base.Host) {
			return fmt.Errorf("refusing redirect to non-allowlisted target %s://%s", req.URL.Scheme, req.URL.Host)
		}
		return nil
	}
}

func newGitHubHTTPClient(baseURL string) *http.Client {
	return &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: githubCheckRedirect(baseURL),
	}
}

// GitHubFetchClient returns an HTTP client configured with the allowlisted
// GitHub API redirect policy (defaulting to https://api.github.com when
// GitHubAPIBase is empty).
func (s *State) GitHubFetchClient() *http.Client {
	base := strings.TrimRight(strings.TrimSpace(s.GitHubAPIBase), "/")
	if base == "" {
		base = "https://api.github.com"
	}
	client := &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: githubCheckRedirect(base),
	}
	if s.HTTPClient != nil {
		client.Transport = s.HTTPClient.Transport
		if s.HTTPClient.Timeout > 0 {
			client.Timeout = s.HTTPClient.Timeout
		}
	}
	return client
}

func (s *State) githubFetchClient() *http.Client {
	return s.GitHubFetchClient()
}

// WithArtifacts attaches an ArtifactStore implementation to the Hub state.
func (s *State) WithArtifacts(st artifacts.ArtifactStore) *State {
	s.Artifacts = st
	return s
}

// WithRoutineStates attaches a routine StateStore implementation to the Hub state.
func (s *State) WithRoutineStates(st coreroutines.StateStore) *State {
	s.RoutineStates = st
	return s
}

// WithTunnelManager attaches a live runtime outbound TunnelManager to State.
func (s *State) WithTunnelManager(m TunnelManager) *State {
	s.Tunnel = m
	return s
}

// TunnelStatus returns a read-only, secret-free snapshot of the Hub's outbound
// tunnel telemetry.
func (s *State) TunnelStatus() TunnelStatus {
	if s != nil && s.Tunnel != nil {
		return s.Tunnel.Status()
	}
	found, path := relay.DetectCloudflared()
	return TunnelStatus{
		State:            string(relay.TunnelStateStopped),
		CloudflaredFound: found,
		CloudflaredPath:  path,
	}
}

// MigrateOrigin atomically switches the Hub's runtime origin and RPID to
// newOrigin (strict https://<host>), updates gateway origin, invalidates all
// old sessions, and bumps UI state.
func (s *State) MigrateOrigin(newOrigin string) (string, error) {
	if s == nil || s.Writer == nil {
		return "", errors.New("read-only hub")
	}
	prev, err := s.Writer.MigrateOrigin(newOrigin)
	if err != nil {
		return "", err
	}
	if s.Gateway != nil {
		s.Gateway.SetHubOrigin(s.Writer.CurrentOrigin())
	}
	s.Invalidate()
	return prev, nil
}

// WithHubWalls configures bubblewrap isolation walls on the MCP gateway.
func (s *State) WithHubWalls(walls gateway.Walls) *State {
	if s.Gateway != nil {
		s.Gateway.SetWalls(walls)
	}
	return s
}

// WithGitHubAPIBase overrides the GitHub API endpoint (for local test stand-ins).
func (s *State) WithGitHubAPIBase(base string) *State {
	s.GitHubAPIBase = strings.TrimRight(base, "/")
	if s.HTTPClient == nil {
		s.HTTPClient = newGitHubHTTPClient(s.GitHubAPIBase)
	} else {
		s.HTTPClient.CheckRedirect = githubCheckRedirect(s.GitHubAPIBase)
	}
	return s
}

// StopEvents closes all active /api/events and /ui/events SSE streams for graceful shutdown.
func (s *State) StopEvents() {
	if s.Writer != nil && s.Writer.Wake != nil {
		s.Writer.Wake.Stop()
	}
	if s.UIEvents != nil {
		s.UIEvents.Stop()
	}
}

// Close releases background resources, gateway children, and delegation seeds.
func (s *State) Close() {
	s.StopEvents()
	if s.Slices != nil {
		s.Slices.StopWatch()
	}
	if s.Gateway != nil {
		ignoreErr(s.Gateway.Close())
	}
	if s.Writer != nil {
		s.Writer.Close()
	}
}

// Invalidate marks all cached store slices out of date and bumps UI SSE streams.
func (s *State) Invalidate() {
	if s.Slices != nil {
		s.Slices.Invalidate()
	}
	if s.UIEvents != nil {
		s.UIEvents.Bump()
	}
}

// KnownMachines returns the hub's tracked machine names.
func (s *State) KnownMachines() []string {
	if s.Writer != nil {
		return s.Writer.Machines.List()
	}
	return append([]string(nil), s.Others...)
}

// PairedMachines returns the names of all paired clients.
func (s *State) PairedMachines() []string {
	if s.Writer == nil {
		return nil
	}
	clients := s.Writer.Clients.List()
	out := make([]string, 0, len(clients))
	for _, c := range clients {
		out = append(out, c.Machine)
	}
	return out
}

// Catalog returns the cached store catalog slice (used by Core MCP and full snapshots).
func (s *State) Catalog() (*catalog.StoreCatalog, error) {
	cat, ok := s.Slices.Catalog.Get(&s.Slices.Generation, func() (*catalog.StoreCatalog, bool) {
		loaded := store.LoadCatalogWith(s.Sources, s.Slices.Cache)
		return &loaded, true
	})
	if !ok || cat == nil {
		return nil, errors.New("failed to load catalog")
	}
	return cat, nil
}

// Frame returns the lightweight page header slice without reading the catalog.
func (s *State) Frame() (Frame, error) {
	projs, ok := s.Slices.Projects.Get(&s.Slices.Generation, func() ([]catalog.ProjectView, bool) {
		return store.ScanProjects(s.Sources), true
	})
	if !ok {
		return Frame{}, errors.New("failed to scan projects")
	}
	problems := 0
	if cat, has := s.Slices.Catalog.Peek(); has && cat != nil {
		problems = len(cat.Problems)
	}
	return Frame{Projects: projs, Problems: problems}, nil
}

// MachineFacts returns local harness facts without reading the catalog.
func (s *State) MachineFacts() (*MachineFacts, error) {
	mf, ok := s.Slices.Machine.Get(&s.Slices.Generation, func() (*MachineFacts, bool) {
		return &MachineFacts{Harnesses: store.ScanHarnesses(s.Sources)}, true
	})
	if !ok || mf == nil {
		return nil, errors.New("failed to scan machine facts")
	}
	return mf, nil
}

// Snapshot returns the full cached hub snapshot (catalog, harnesses, projects,
// outside items, and active owner flag dismissals).
func (s *State) Snapshot() (*Snapshot, error) {
	snap, ok := s.Slices.Full.Get(&s.Slices.Generation, func() (*Snapshot, bool) {
		cat, err := s.Catalog()
		if err != nil {
			return nil, false
		}
		harnesses := store.ScanHarnesses(s.Sources)
		projects := store.ScanProjects(s.Sources)
		outside := store.ScanOutsideWith(s.Sources, cat, store.DefaultRules(), cat.Placements.Keep, s.HubName)
		var dismissed map[string]struct{}
		if s.Writer != nil {
			dismissed = ActiveDismissals(s.Sources, cat, s.Writer.FlagAcks)
		} else {
			dismissed = map[string]struct{}{}
		}
		return &Snapshot{
			Catalog:        cat,
			Harnesses:      harnesses,
			Projects:       projects,
			Outside:        outside,
			Delivered:      s.Writer != nil && s.Writer.Releases.Latest() != nil,
			DismissedFlags: dismissed,
		}, true
	})
	if !ok || snap == nil {
		return nil, errors.New("failed to load snapshot")
	}
	return snap, nil
}

// ArtifactsActive returns the ArtifactStore when Artifacts is enabled in
// Knowledge (`mixtape/artifacts.toml`) and a store is configured.
func (s *State) ArtifactsActive() artifacts.ArtifactStore {
	if s == nil || s.Artifacts == nil {
		return nil
	}
	cfgPath := filepath.Join(s.Sources.Knowledge, filepath.FromSlash(artifacts.ArtifactsFile))
	data, err := safefs.ReadBoundedRegular(cfgPath, 64*1024)
	if err != nil {
		return nil
	}
	settings, err := store.ParseArtifactConfig(string(data))
	if err != nil || !settings.Enabled {
		return nil
	}
	return s.Artifacts
}

// LoadGateway reloads the MCP gateway's servers strictly from the latest stored
// signature-verified update.
func (s *State) LoadGateway(ctx context.Context) {
	ReloadGateway(ctx, s)
}
