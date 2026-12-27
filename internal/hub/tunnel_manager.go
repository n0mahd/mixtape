package hub

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/relay"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/webauth"
	"golang.org/x/sys/unix"
)

const (
	tunnelTokenFilename = "tunnel.token"
	tunnelStopTimeout   = 3 * time.Second
	setupLinkTTL        = 15 * time.Minute
)

// TunnelManagerOptions configures a runtime TunnelManager.
type TunnelManagerOptions struct {
	Home         string
	ConfigPath   string
	StateDir     string
	AuthMode     AuthMode
	BindAddr     netip.AddrPort
	ArtifactBind string
	State        *hubapi.State
	BaseCtx      context.Context
	TLSConfig    *tls.Config
}

// TunnelManager supervises the Hub's live outbound tunnel at runtime, enforcing
// fail-closed security guards, symlink-safe 0600 token/config persistence,
// live TunnelStatus telemetry, and safe localhost -> HTTPS origin migration.
type TunnelManager struct {
	mu           sync.Mutex // serializes Apply, Disconnect, StartBootTunnel, Stop
	home         string
	configPath   string
	stateDir     string
	authMode     AuthMode
	bindAddr     netip.AddrPort
	artifactBind string
	state        *hubapi.State
	baseCtx      context.Context
	tlsCfg       *tls.Config

	running  *runningTunnel
	statusMu sync.RWMutex
	runGen   uint64
	status   hubapi.TunnelStatus
}

type runningTunnel struct {
	gen      uint64
	cancel   context.CancelFunc
	done     <-chan struct{}
	prepared *relay.PreparedTunnel
}

// NewTunnelManager constructs a TunnelManager in the stopped state.
func NewTunnelManager(opts TunnelManagerOptions) *TunnelManager {
	baseCtx := opts.BaseCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	found, cfPath := relay.DetectCloudflared()
	pubURL := ""
	if opts.State != nil && opts.State.Writer != nil {
		pubURL = opts.State.Writer.CurrentOrigin()
	}
	m := &TunnelManager{
		home:         opts.Home,
		configPath:   opts.ConfigPath,
		stateDir:     opts.StateDir,
		authMode:     opts.AuthMode,
		bindAddr:     opts.BindAddr,
		artifactBind: strings.TrimSpace(opts.ArtifactBind),
		state:        opts.State,
		baseCtx:      baseCtx,
		tlsCfg:       opts.TLSConfig,
		status: hubapi.TunnelStatus{
			Enabled:          false,
			Provider:         "",
			State:            string(relay.TunnelStateStopped),
			PublicURL:        pubURL,
			HasToken:         tunnelTokenExists(opts.StateDir),
			CloudflaredFound: found,
			CloudflaredPath:  cfPath,
		},
	}
	return m
}

// SetBindAddr updates the Hub's active TCP bind address after net.Listen binds.
func (m *TunnelManager) SetBindAddr(addr netip.AddrPort) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bindAddr = addr
}

// SetTLSConfig overrides the TLS configuration used by outbound relay clients
// (primarily for loopback TLS tests).
func (m *TunnelManager) SetTLSConfig(cfg *tls.Config) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tlsCfg = cfg
}

// Status returns a read-only, secret-free snapshot of the current tunnel state.
func (m *TunnelManager) Status() hubapi.TunnelStatus {
	found, cfPath := relay.DetectCloudflared()
	m.statusMu.RLock()
	snap := m.status
	m.statusMu.RUnlock()
	snap.CloudflaredFound = found
	snap.CloudflaredPath = cfPath
	return snap
}

// StartBootTunnel validates all fail-closed security guards and starts a
// pre-prepared `[tunnel]` configuration from hub.toml at Hub boot.
// Ownership of prepared transfers to TunnelManager on success (and is closed
// on failure).
func (m *TunnelManager) StartBootTunnel(prepared *relay.PreparedTunnel, cfg relay.TunnelConfig, publicURL string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if prepared == nil {
		return errors.New("tunnel is not prepared")
	}
	canonicalURL, err := m.validateGuardsLocked(publicURL)
	if err != nil {
		prepared.Close()
		return err
	}
	if m.tlsCfg != nil && prepared.TLSConfig == nil {
		prepared.TLSConfig = m.tlsCfg
	}
	m.stopRunningLocked()
	m.startPreparedLocked(prepared, cfg, canonicalURL)
	return nil
}

// Apply validates all fail-closed security guards, persists the wiped tunnel
// token (`0600`, symlink-refused) and `[tunnel]` config in `hub.toml` (with
// rollback on failure), performs safe `http://localhost` -> `https://<host>`
// origin migration when needed, and starts or reloads the live outbound tunnel
// without restarting the Hub.
func (m *TunnelManager) Apply(_ context.Context, req hubapi.TunnelApplyRequest, tokenBytes []byte) (hubapi.TunnelApplyResult, error) {
	defer func() { clear(tokenBytes) }()

	m.mu.Lock()
	defer m.mu.Unlock()

	canonicalURL, err := m.validateGuardsLocked(req.PublicURL)
	if err != nil {
		return hubapi.TunnelApplyResult{}, err
	}

	provider, ok := relay.NormalizeTunnelProvider(req.Provider)
	if !ok {
		return hubapi.TunnelApplyResult{}, fmt.Errorf("unsupported tunnel provider %q (expected \"cloudflared\" or \"relay\")", req.Provider)
	}

	tokenPath := filepath.Join(m.stateDir, tunnelTokenFilename)
	tunCfg := relay.TunnelConfig{
		Provider:  provider,
		TokenFile: tokenPath,
		PublicURL: canonicalURL,
	}

	if provider == relay.ProviderRelay {
		if _, rErr := relay.ValidateRelayURL(strings.TrimSpace(req.RelayURL)); rErr != nil {
			return hubapi.TunnelApplyResult{}, rErr
		}
		tunCfg.RelayURL = strings.TrimSpace(req.RelayURL)
		sub := strings.ToLower(strings.TrimSpace(req.Subdomain))
		if sub == "" {
			sub = deriveSubdomainFromOrigin(canonicalURL)
		}
		if !relay.IsValidSubdomain(sub) {
			return hubapi.TunnelApplyResult{}, fmt.Errorf("invalid relay subdomain %q", sub)
		}
		tunCfg.Subdomain = sub
	}

	if vErr := relay.ValidateTunnelConfig(tunCfg); vErr != nil {
		return hubapi.TunnelApplyResult{}, vErr
	}

	// Handle tunnel token strictly in wiped []byte buffers (never Go string).
	trimmedTok := bytes.TrimSpace(tokenBytes)
	var (
		wroteToken     bool
		prevTokenBytes []byte
		prevTokenExist bool
	)
	defer func() { clear(prevTokenBytes) }()

	if len(trimmedTok) > 0 {
		if vErr := relay.ValidateTunnelTokenBytes(trimmedTok); vErr != nil {
			return hubapi.TunnelApplyResult{}, vErr
		}
		prev, existed, wErr := writeTunnelTokenAtomic(m.stateDir, trimmedTok)
		if wErr != nil {
			clear(prev)
			return hubapi.TunnelApplyResult{}, wErr
		}
		prevTokenBytes = prev
		prevTokenExist = existed
		wroteToken = true
	} else {
		// Reuse existing 0600 tunnel.token if present and valid; otherwise fail closed.
		existingTok, rErr := relay.ReadTokenFile(tokenPath)
		if rErr != nil {
			return hubapi.TunnelApplyResult{}, errors.New("tunnel token is required")
		}
		existingTok.Zero()
	}

	rollbackToken := func() {
		if !wroteToken {
			return
		}
		if prevTokenExist {
			if prev, _, rErr := writeTunnelTokenAtomic(m.stateDir, prevTokenBytes); rErr == nil {
				clear(prev)
			}
		} else {
			ignoreErr(wipeAndRemoveTunnelToken(m.stateDir))
		}
	}

	prepared, err := relay.PrepareTunnel(m.home, tunCfg)
	if err != nil {
		rollbackToken()
		return hubapi.TunnelApplyResult{}, err
	}
	if m.tlsCfg != nil {
		prepared.TLSConfig = m.tlsCfg
	}

	// Persist [tunnel] and public_url atomically to hub.toml (mode 0600, symlink-refused).
	var (
		prevCfgBytes []byte
		prevCfgExist bool
	)
	if strings.TrimSpace(m.configPath) != "" {
		pb, ex, cErr := UpdateConfigFileTunnel(m.configPath, canonicalURL, &tunCfg)
		if cErr != nil {
			prepared.Close()
			rollbackToken()
			return hubapi.TunnelApplyResult{}, cErr
		}
		prevCfgBytes = pb
		prevCfgExist = ex
	}

	rollbackAll := func() {
		prepared.Close()
		if prevCfgExist {
			ignoreErr(RestoreConfigFileAtomic(m.configPath, prevCfgBytes, prevCfgExist))
		}
		rollbackToken()
	}

	// Safe localhost -> HTTPS (or hostname-change) origin migration.
	var (
		migrated       bool
		setupLink      string
		previousOrigin string
	)
	if m.state != nil && m.state.Writer != nil {
		curOrigin := strings.TrimRight(m.state.Writer.CurrentOrigin(), "/")
		if needsOriginMigration(curOrigin, canonicalURL) {
			link, prevOrig, mErr := m.migrateOriginLocked(canonicalURL)
			if mErr != nil {
				rollbackAll()
				return hubapi.TunnelApplyResult{}, mErr
			}
			migrated = true
			setupLink = link
			previousOrigin = prevOrig
		}
	}

	// Stop any previously running tunnel and start the newly prepared one.
	m.stopRunningLocked()
	m.startPreparedLocked(prepared, tunCfg, canonicalURL)

	if m.state != nil {
		m.state.Invalidate()
	}

	res := hubapi.TunnelApplyResult{
		Status: m.Status(),
	}
	if migrated {
		res.Migrated = true
		res.SetupLink = setupLink
		res.PreviousOrigin = previousOrigin
		res.NewOrigin = canonicalURL
	}
	return res, nil
}

// MigrateOrigin performs a safe origin migration from the Hub's current origin
// (typically http://localhost:<port>) to a strict https://<host> origin:
// issues a one-time 15-minute /setup/<64-hex> link bound to newPublicURL,
// updates hub.toml (if configured), switches runtime Origin/RPID/Signer, and
// invalidates all old sessions.
func (m *TunnelManager) MigrateOrigin(newPublicURL string) (setupLink, previousOrigin string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	canonicalURL, err := m.validateGuardsLocked(newPublicURL)
	if err != nil {
		return "", "", err
	}
	var (
		prevCfgBytes []byte
		prevCfgExist bool
	)
	if strings.TrimSpace(m.configPath) != "" {
		// Preserve existing [tunnel] section while updating public_url.
		existingCfg, lErr := LoadConfig(m.configPath)
		if lErr != nil {
			return "", "", lErr
		}
		pb, ex, uErr := UpdateConfigFileTunnel(m.configPath, canonicalURL, existingCfg.Tunnel)
		if uErr != nil {
			return "", "", uErr
		}
		prevCfgBytes = pb
		prevCfgExist = ex
	}
	link, prevOrig, mErr := m.migrateOriginLocked(canonicalURL)
	if mErr != nil {
		if prevCfgExist {
			ignoreErr(RestoreConfigFileAtomic(m.configPath, prevCfgBytes, prevCfgExist))
		}
		return "", "", mErr
	}
	m.statusMu.Lock()
	m.status.PublicURL = canonicalURL
	m.statusMu.Unlock()
	return link, prevOrig, nil
}

func (m *TunnelManager) migrateOriginLocked(canonicalURL string) (setupLink, previousOrigin string, err error) {
	if m.state == nil || m.state.Writer == nil {
		return "", "", errors.New("read-only hub cannot migrate origin")
	}
	tok, err := hubapi.IssueSetupLink(m.stateDir, setupLinkTTL)
	if err != nil {
		return "", "", fmt.Errorf("issue migration setup link: %w", err)
	}
	defer tok.Zero()

	prevOrigin, err := m.state.MigrateOrigin(canonicalURL)
	if err != nil {
		_, revokeErr := hubapi.RedeemSetupLink(m.stateDir, tok.Expose())
		ignoreErr(revokeErr)
		return "", "", err
	}
	return strings.TrimRight(canonicalURL, "/") + "/setup/" + tok.Expose(), prevOrigin, nil
}

// Disconnect immediately stops any active outbound tunnel supervisor, wipes
// and removes <stateDir>/tunnel.token, removes [tunnel] from hub.toml, resets
// live status to stopped, and bumps State.Invalidate().
func (m *TunnelManager) Disconnect(_ context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.stopRunningLocked()

	pubURL := ""
	if m.state != nil && m.state.Writer != nil {
		pubURL = m.state.Writer.CurrentOrigin()
	}

	if err := wipeAndRemoveTunnelToken(m.stateDir); err != nil {
		found, cfPath := relay.DetectCloudflared()
		m.statusMu.Lock()
		m.runGen++
		m.status = hubapi.TunnelStatus{
			Enabled:          false,
			Provider:         "",
			State:            string(relay.TunnelStateStopped),
			PublicURL:        pubURL,
			RelayURL:         "",
			Subdomain:        "",
			LastError:        "",
			HasToken:         tunnelTokenExists(m.stateDir),
			CloudflaredFound: found,
			CloudflaredPath:  cfPath,
		}
		m.statusMu.Unlock()
		if m.state != nil {
			m.state.Invalidate()
		}
		return err
	}

	var cfgErr error
	if strings.TrimSpace(m.configPath) != "" {
		if _, stErr := os.Lstat(m.configPath); stErr == nil {
			if _, _, err := UpdateConfigFileTunnel(m.configPath, "", nil); err != nil {
				cfgErr = err
			}
		} else if !errors.Is(stErr, os.ErrNotExist) {
			cfgErr = fmt.Errorf("inspect config %s: %w", m.configPath, stErr)
		}
	}

	found, cfPath := relay.DetectCloudflared()
	m.statusMu.Lock()
	m.runGen++
	m.status = hubapi.TunnelStatus{
		Enabled:          false,
		Provider:         "",
		State:            string(relay.TunnelStateStopped),
		PublicURL:        pubURL,
		RelayURL:         "",
		Subdomain:        "",
		LastError:        "",
		HasToken:         false,
		CloudflaredFound: found,
		CloudflaredPath:  cfPath,
	}
	m.statusMu.Unlock()

	if m.state != nil {
		m.state.Invalidate()
	}
	return cfgErr
}

// Stop halts the running tunnel supervisor cleanly during Hub shutdown without
// removing tunnel.token or clearing [tunnel] from hub.toml.
func (m *TunnelManager) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.stopRunningLocked()
	m.statusMu.Lock()
	m.runGen++
	m.status.State = string(relay.TunnelStateStopped)
	m.statusMu.Unlock()
}

func (m *TunnelManager) validateGuardsLocked(publicURL string) (string, error) {
	// Guard 1: auth MUST be "passkey" (never Tailscale or anonymous).
	if m.authMode != AuthModePasskey {
		return "", errors.New(`outbound tunnel requires auth = "passkey" (refused in Tailscale or anonymous mode)`)
	}
	// Guard 2: bind MUST be loopback (127.0.0.1 or [::1]), never non-loopback or artifact_bind.
	if !m.bindAddr.IsValid() || m.bindAddr.Port() == 0 {
		return "", errors.New("outbound tunnel requires a bound loopback TCP listener (127.0.0.1 or [::1])")
	}
	if !m.bindAddr.Addr().IsLoopback() {
		return "", fmt.Errorf("outbound tunnel requires a loopback bind address (127.0.0.1 or [::1]), refusing %s", m.bindAddr.Addr())
	}
	if m.artifactBind != "" {
		if artAP, parseErr := netip.ParseAddrPort(m.artifactBind); parseErr == nil {
			bindNorm := netip.AddrPortFrom(m.bindAddr.Addr().Unmap(), m.bindAddr.Port())
			artNorm := netip.AddrPortFrom(artAP.Addr().Unmap(), artAP.Port())
			if bindNorm == artNorm || (artNorm.Addr().IsUnspecified() && bindNorm.Port() == artNorm.Port()) {
				return "", errors.New("outbound tunnel bind address must not match artifact_bind")
			}
		} else if m.bindAddr.String() == m.artifactBind {
			return "", errors.New("outbound tunnel bind address must not match artifact_bind")
		}
	}
	// Guard 3: public_url MUST pass ValidatePublicURL AND be strict https://.
	canonicalURL, err := ValidateTunnelPublicURL(publicURL)
	if err != nil {
		return "", err
	}
	// Guard 4: Signer.HasKeys() MUST be true OR a live single-use /setup/<token> bootstrap is active.
	if m.state == nil || m.state.Writer == nil || m.state.Writer.CurrentSigner() == nil {
		return "", errors.New("refusing to enable outbound tunnel on a read-only or unauthenticated hub")
	}
	if !m.state.Writer.CurrentSigner().HasKeys() && !hasActiveSetupLink(m.stateDir, webauth.NowUnix()) {
		return "", errors.New("refusing to enable outbound tunnel: enroll a passkey (or issue a one-time setup link) first so the hub is never exposed unauthenticated")
	}
	return canonicalURL, nil
}

func (m *TunnelManager) startPreparedLocked(prepared *relay.PreparedTunnel, cfg relay.TunnelConfig, canonicalURL string) {
	found, cfPath := relay.DetectCloudflared()

	m.statusMu.Lock()
	m.runGen++
	gen := m.runGen
	m.status = hubapi.TunnelStatus{
		Enabled:          true,
		Provider:         relay.StatusProviderName(cfg.Provider),
		State:            string(relay.TunnelStateConnecting),
		PublicURL:        canonicalURL,
		RelayURL:         cfg.RelayURL,
		Subdomain:        cfg.Subdomain,
		LastError:        "",
		HasToken:         prepared.Token.Len() > 0,
		CloudflaredFound: found,
		CloudflaredPath:  cfPath,
	}
	m.statusMu.Unlock()
	m.bumpUI()

	runCtx, cancel := context.WithCancel(m.baseCtx)
	localTarget := m.bindAddr.String()
	done := prepared.StartWithObserver(runCtx, localTarget, func(ev relay.TunnelEvent) {
		m.onSupervisorEvent(gen, ev)
	})
	m.running = &runningTunnel{
		gen:      gen,
		cancel:   cancel,
		done:     done,
		prepared: prepared,
	}
}

func (m *TunnelManager) onSupervisorEvent(gen uint64, ev relay.TunnelEvent) {
	changed := false
	m.statusMu.Lock()
	if m.runGen == gen {
		nextState := string(ev.State)
		if m.status.State != nextState || m.status.LastError != ev.Err || !ev.ConnectedAt.IsZero() {
			changed = true
		}
		m.status.State = nextState
		if !ev.ConnectedAt.IsZero() {
			m.status.LastConnectedAt = ev.ConnectedAt
			m.status.LastError = ""
		} else if ev.State == relay.TunnelStateStopped {
			m.status.LastError = ""
		} else if ev.Err != "" {
			m.status.LastError = ev.Err
		}
	}
	m.statusMu.Unlock()
	if changed {
		m.bumpUI()
	}
}

func (m *TunnelManager) bumpUI() {
	if m.state != nil && m.state.UIEvents != nil {
		m.state.UIEvents.Bump()
	}
}

func (m *TunnelManager) stopRunningLocked() {
	if m.running == nil {
		return
	}
	r := m.running
	m.running = nil

	// Advance runGen before cancelling so late events from the stopping supervisor
	// cannot overwrite the next state.
	m.statusMu.Lock()
	m.runGen++
	m.statusMu.Unlock()

	r.cancel()
	if r.done != nil {
		timer := time.NewTimer(tunnelStopTimeout)
		select {
		case <-r.done:
			timer.Stop()
			r.prepared.Close()
		case <-timer.C:
			go func(done <-chan struct{}, prep *relay.PreparedTunnel) {
				<-done
				prep.Close()
			}(r.done, r.prepared)
		}
		return
	}
	r.prepared.Close()
}

func needsOriginMigration(currentOrigin, nextOrigin string) bool {
	if currentOrigin == "" {
		return false
	}
	if webauth.IsLocalHTTPOrigin(currentOrigin) {
		return true
	}
	return !strings.EqualFold(strings.TrimRight(currentOrigin, "/"), strings.TrimRight(nextOrigin, "/"))
}

func deriveSubdomainFromOrigin(canonicalURL string) string {
	u, err := url.Parse(canonicalURL)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	label, _, ok := strings.Cut(host, ".")
	if !ok {
		return ""
	}
	return label
}

func tunnelTokenExists(stateDir string) bool {
	if strings.TrimSpace(stateDir) == "" {
		return false
	}
	tokenPath := filepath.Join(stateDir, tunnelTokenFilename)
	if safefs.CheckNoSymlinksAlong(tokenPath) != nil {
		return false
	}
	info, err := os.Lstat(tokenPath)
	if err != nil {
		return false
	}
	return info.Mode().IsRegular() && info.Mode().Perm()&0o077 == 0 && info.Size() > 0
}

func writeTunnelTokenAtomic(stateDir string, tokenBytes []byte) (prev []byte, existed bool, err error) {
	if strings.TrimSpace(stateDir) == "" {
		return nil, false, errors.New("state directory is not configured")
	}
	tokenPath := filepath.Join(stateDir, tunnelTokenFilename)
	if symErr := safefs.CheckNoSymlinksAlong(tokenPath); symErr != nil {
		return nil, false, fmt.Errorf("tunnel token path refused: %w", symErr)
	}
	if mkErr := os.MkdirAll(stateDir, 0o700); mkErr != nil {
		return nil, false, fmt.Errorf("create state directory: %w", mkErr)
	}
	root, rErr := safefs.OpenRootNoSymlinkAncestors(stateDir)
	if rErr != nil {
		return nil, false, fmt.Errorf("state directory refused: %w", rErr)
	}
	defer func() { ignoreErr(root.Close()) }()

	if info, stErr := root.Lstat(tunnelTokenFilename); stErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, false, fmt.Errorf("tunnel token file must not be a symlink: %w", safefs.ErrSymlink)
		}
		if !info.Mode().IsRegular() {
			return nil, false, fmt.Errorf("tunnel token file must be a regular file: %w", safefs.ErrNotRegular)
		}
		if oldRaw, readErr := root.ReadFileCapped(tunnelTokenFilename, relay.MaxTokenFileBytes); readErr == nil {
			prev = oldRaw
			existed = true
		}
	} else if !errors.Is(stErr, os.ErrNotExist) {
		return nil, false, fmt.Errorf("inspect tunnel token file: %w", stErr)
	}

	if wErr := root.WriteAtomic(tunnelTokenFilename, tokenBytes, 0o600); wErr != nil {
		clear(prev)
		return nil, false, fmt.Errorf("write tunnel token file: %w", wErr)
	}
	return prev, existed, nil
}

func wipeAndRemoveTunnelToken(stateDir string) error {
	if strings.TrimSpace(stateDir) == "" {
		return nil
	}
	tokenPath := filepath.Join(stateDir, tunnelTokenFilename)
	if symErr := safefs.CheckNoSymlinksAlong(tokenPath); symErr != nil {
		if errors.Is(symErr, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("tunnel token path refused: %w", symErr)
	}
	root, rErr := safefs.OpenRootNoSymlinkAncestors(stateDir)
	if rErr != nil {
		if errors.Is(rErr, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("state directory refused: %w", rErr)
	}
	defer func() { ignoreErr(root.Close()) }()

	info, stErr := root.Lstat(tunnelTokenFilename)
	if stErr != nil {
		if errors.Is(stErr, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("inspect tunnel token file: %w", stErr)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("tunnel token file must not be a symlink: %w", safefs.ErrSymlink)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("tunnel token file must be a regular file: %w", safefs.ErrNotRegular)
	}

	// Best-effort overwrite in-place with zeros (O_NOFOLLOW) before unlinking.
	if f, oErr := root.Raw().OpenFile(tunnelTokenFilename, os.O_WRONLY|unix.O_NOFOLLOW, 0); oErr == nil {
		n := info.Size()
		if n > 0 && n <= relay.MaxTokenFileBytes {
			zeros := make([]byte, int(n))
			if _, wErr := f.Write(zeros); wErr == nil {
				ignoreErr(f.Sync())
			}
		}
		ignoreErr(f.Close())
	}

	if rmErr := root.Raw().Remove(tunnelTokenFilename); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		return fmt.Errorf("remove tunnel token file: %w", rmErr)
	}
	return nil
}

type setupLinksDisk struct {
	Links []struct {
		Hash    string `json:"hash"`
		Expires uint64 `json:"expires"`
	} `json:"links"`
}

func hasActiveSetupLink(stateDir string, nowUnix uint64) bool {
	if strings.TrimSpace(stateDir) == "" {
		return false
	}
	root, err := safefs.OpenRootNoSymlinkAncestors(stateDir)
	if err != nil {
		return false
	}
	defer func() { ignoreErr(root.Close()) }()

	raw, err := root.ReadFileCapped(signer.SetupLinksFile, maxStateJSONBytes)
	if err != nil {
		return false
	}
	var parsed setupLinksDisk
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return false
	}
	for _, l := range parsed.Links {
		if l.Hash != "" && l.Expires > nowUnix {
			return true
		}
	}
	return false
}
