//go:build unix

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/ipc"
	"github.com/n0mahd/mixtape/desktop/internal/localui"
	"github.com/n0mahd/mixtape/desktop/internal/policy"
)

const (
	hubProbeInterval = 15 * time.Second
	hubProbeTimeout  = 2500 * time.Millisecond
	maxNavPathLen    = 512

	statusTitleOnline  = "Serving locally from synced cache · Hub reachable"
	statusTitleOffline = "Serving locally from synced cache · Offline"
)

// reachabilitySnapshot is returned by the local_reachability IPC method.
type reachabilitySnapshot struct {
	Online      bool   `json:"online"`
	StatusTitle string `json:"statusTitle"`
	HubOrigin   string `json:"hubOrigin"`
}

// hubReachability probes HubOrigin asynchronously without ever blocking local page paint,
// updating localui.Server's LocalOnline / LocalStatusTitle via SetHubOnline.
type hubReachability struct {
	hubOrigin     string
	localSrv      *localui.Server
	client        *http.Client
	probeInterval time.Duration

	mu          sync.RWMutex
	online      bool
	statusTitle string

	idle      atomic.Bool
	triggerCh chan struct{}
	idleCh    chan struct{}
}

func newHubReachability(hubOrigin string, localSrv *localui.Server) *hubReachability {
	canon, _ := policy.ParseOriginString(hubOrigin)
	return &hubReachability{
		hubOrigin:     canon,
		localSrv:      localSrv,
		probeInterval: hubProbeInterval,
		online:        false,
		statusTitle:   statusTitleOffline,
		triggerCh:     make(chan struct{}, 1),
		idleCh:        make(chan struct{}, 1),
		client: &http.Client{
			Timeout: hubProbeTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				DisableKeepAlives:     true,
				MaxIdleConns:          1,
				TLSHandshakeTimeout:   2 * time.Second,
				ResponseHeaderTimeout: 2 * time.Second,
			},
		},
	}
}

func (r *hubReachability) Snapshot() reachabilitySnapshot {
	if r == nil {
		return reachabilitySnapshot{Online: false, StatusTitle: statusTitleOffline}
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return reachabilitySnapshot{
		Online:      r.online,
		StatusTitle: r.statusTitle,
		HubOrigin:   r.hubOrigin,
	}
}

func (r *hubReachability) TriggerProbe() {
	if r == nil {
		return
	}
	select {
	case r.triggerCh <- struct{}{}:
	default:
	}
}

// SetWindowIdle pauses periodic Hub reachability probes while the Desktop window
// is unfocused/occluded or hibernated, and triggers an immediate probe on wake.
func (r *hubReachability) SetWindowIdle(idle bool) {
	if r == nil {
		return
	}
	prev := r.idle.Swap(idle)
	if prev == idle {
		return
	}
	select {
	case r.idleCh <- struct{}{}:
	default:
	}
	if !idle {
		r.TriggerProbe()
	}
}

func (r *hubReachability) setState(online bool) {
	title := statusTitleOffline
	if online {
		title = statusTitleOnline
	}
	r.mu.Lock()
	r.online = online
	r.statusTitle = title
	r.mu.Unlock()
	if r.localSrv != nil {
		r.localSrv.SetHubOnline(online, title)
	}
}

func (r *hubReachability) probeOnce(ctx context.Context) bool {
	if r == nil || r.hubOrigin == "" {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, hubProbeTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(probeCtx, http.MethodHead, r.hubOrigin+"/", nil)
	if err != nil {
		r.setState(false)
		return false
	}
	req.Header.Set("User-Agent", policy.UserAgent(""))

	resp, err := r.client.Do(req) // #nosec G704 -- validated paired HubOrigin only, no redirects
	if err != nil {
		r.setState(false)
		return false
	}
	if _, copyErr := io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)); copyErr != nil {
		_ = copyErr
	}
	if closeErr := resp.Body.Close(); closeErr != nil {
		_ = closeErr
	}

	online := resp.StatusCode >= 100 && resp.StatusCode < 500
	r.setState(online)
	return online
}

// Start runs the initial background probe and periodic re-probes until ctx is canceled.
// Periodic probes pause automatically while SetWindowIdle(true) is active and resume
// with an immediate probe on wake.
func (r *hubReachability) Start(ctx context.Context) {
	if r == nil || r.hubOrigin == "" {
		return
	}
	r.probeOnce(ctx)
	interval := r.probeInterval
	if interval <= 0 {
		interval = hubProbeInterval
	}

	var (
		timer   *time.Timer
		timerCh <-chan time.Time
	)
	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer = nil
			timerCh = nil
		}
	}
	defer stopTimer()

	armTimer := func() {
		stopTimer()
		if r.idle.Load() {
			return
		}
		timer = time.NewTimer(interval)
		timerCh = timer.C
	}

	armTimer()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timerCh:
			timer = nil
			timerCh = nil
			if !r.idle.Load() {
				r.probeOnce(ctx)
			}
			armTimer()
		case <-r.idleCh:
			armTimer()
		case <-r.triggerCh:
			if !r.idle.Load() {
				r.probeOnce(ctx)
				armTimer()
			}
		}
	}
}

// validateNavigationPath validates a relative path (with optional ?query and #fragment)
// by checking the pathname via policy.ValidateOpenPath and ensuring no control characters,
// whitespace, backslash, or scheme/host injection exist in any query or fragment suffix.
func validateNavigationPath(raw string) (string, string, error) {
	if raw == "" {
		return "/", "/", nil
	}
	if len(raw) > maxNavPathLen {
		return "", "", fmt.Errorf("%w: navigation path exceeds maximum length", policy.ErrSecurity)
	}
	for i := range len(raw) {
		b := raw[i]
		if b <= 0x20 || b == 0x7f || b == '\\' {
			return "", "", fmt.Errorf("%w: navigation path contains disallowed character", policy.ErrSecurity)
		}
	}
	pathPart := raw
	suffix := ""
	if idx := strings.IndexAny(raw, "?#"); idx != -1 {
		pathPart = raw[:idx]
		suffix = raw[idx:]
	}
	validPath, err := policy.ValidateOpenPath(pathPart)
	if err != nil {
		return "", "", fmt.Errorf("%w: %w", policy.ErrSecurity, err)
	}
	full := validPath + suffix
	u, err := url.Parse(full)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return "", "", fmt.Errorf("%w: navigation path must be relative", policy.ErrSecurity)
	}
	return full, validPath, nil
}

func relPathWithQueryAndFragment(u *url.URL) string {
	if u == nil {
		return "/"
	}
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	if u.Fragment != "" {
		p += "#" + u.Fragment
	}
	return p
}

// chooseInitialURL selects the initial WebView URL for mixtape-desktop-ui.
// In ModeHub with an active localui.Server, paired local-first routes boot directly onto
// LocalOrigin + LocalBase + path (< 5ms, zero Hub round-trip), while Hub-only routes
// (/board, /settings, /machines, /cookies, ?live=1, edit/new, /setup/*, /a/*) load HubOrigin.
func chooseInitialURL(cfg ipc.Bootstrap, localOrigin, localBase string) string {
	if cfg.EffectiveMode() != policy.ModeHub || localOrigin == "" || localBase == "" {
		return cfg.InitialURL
	}
	if strings.TrimSpace(cfg.InitialLocalPath) != "" {
		if full, _, err := validateNavigationPath(strings.TrimSpace(cfg.InitialLocalPath)); err == nil && policy.IsLocalFirstPath(full) {
			candidate := localOrigin + localBase + full
			if u, parseErr := url.Parse(candidate); parseErr == nil && policy.OnLocal(u, localOrigin, localBase) {
				return candidate
			}
		}
	}
	if strings.TrimSpace(cfg.InitialURL) == "" {
		return localOrigin + localBase + "/"
	}
	u, err := url.Parse(cfg.InitialURL)
	if err != nil {
		return cfg.InitialURL
	}
	if policy.OnLocal(u, localOrigin, localBase) {
		return cfg.InitialURL
	}
	if policy.OnHub(u, cfg.HubOrigin) {
		rel := relPathWithQueryAndFragment(u)
		if policy.IsLocalFirstPath(rel) {
			candidate := localOrigin + localBase + rel
			if lu, lErr := url.Parse(candidate); lErr == nil && policy.OnLocal(lu, localOrigin, localBase) {
				return candidate
			}
		}
	}
	return cfg.InitialURL
}

// resolveNavigateEventURL validates and routes a daemon-pushed EventNavigate URL.
// In ModeHub with local mode active, local-first Hub paths route to LocalOrigin + LocalBase + path
// and Hub-only paths route to HubOrigin + path in the same window.
func resolveNavigateEventURL(rawURL string, mode policy.WindowMode, hubOrigin, mainOrigin, localOrigin, localBase string) (string, bool) {
	if strings.TrimSpace(rawURL) == "" {
		return "", false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", false
	}
	if mode != policy.ModeHub {
		if policy.OnHub(u, mainOrigin) {
			return rawURL, true
		}
		return "", false
	}
	if localOrigin != "" && localBase != "" && policy.OnLocal(u, localOrigin, localBase) {
		return rawURL, true
	}
	if policy.OnHub(u, hubOrigin) {
		if localOrigin != "" && localBase != "" {
			rel := relPathWithQueryAndFragment(u)
			if policy.IsLocalFirstPath(rel) {
				candidate := localOrigin + localBase + rel
				if lu, lErr := url.Parse(candidate); lErr == nil && policy.OnLocal(lu, localOrigin, localBase) {
					return candidate, true
				}
			}
		}
		return rawURL, true
	}
	return "", false
}

// uiController handles local-first IPC methods and daemon control events inside mixtape-desktop-ui.
type uiController struct {
	mode        policy.WindowMode
	hubOrigin   string
	mainOrigin  string
	localOrigin string
	localBase   string
	localSrv    *localui.Server
	reach       *hubReachability

	navigate func(string)
	focus    func()
	reload   func()
	eval     func(string)
	closeWin func()
}

func (c *uiController) handleLocalIPC(method string, params json.RawMessage) (any, bool, error) {
	if c == nil || c.mode != policy.ModeHub || c.localOrigin == "" || c.localBase == "" {
		return nil, false, nil
	}
	switch method {
	case "open_local":
		rawPath, err := extractPathParam(params)
		if err != nil {
			return nil, true, err
		}
		fullPath, _, err := validateNavigationPath(rawPath)
		if err != nil {
			return nil, true, err
		}
		if !policy.IsLocalFirstPath(fullPath) {
			return nil, true, fmt.Errorf("%w: path %q is not a local-first route", policy.ErrSecurity, fullPath)
		}
		target := c.localOrigin + c.localBase + fullPath
		u, parseErr := url.Parse(target)
		if parseErr != nil || !policy.OnLocal(u, c.localOrigin, c.localBase) {
			return nil, true, fmt.Errorf("%w: invalid local navigation target", policy.ErrSecurity)
		}
		if c.navigate != nil {
			c.navigate(target)
		}
		return map[string]bool{"ok": true}, true, nil

	case "open_hub":
		rawPath, err := extractPathParam(params)
		if err != nil {
			return nil, true, err
		}
		fullPath, pathPart, err := validateNavigationPath(rawPath)
		if err != nil {
			return nil, true, err
		}
		if policy.IsUntrustedArtifactPath(pathPart) {
			return nil, true, fmt.Errorf("%w: open_hub cannot target untrusted artifact paths", policy.ErrSecurity)
		}
		canonHub, ok := policy.ParseOriginString(c.hubOrigin)
		if !ok {
			return nil, true, fmt.Errorf("%w: invalid paired hub origin", policy.ErrSecurity)
		}
		target := canonHub + fullPath
		u, parseErr := url.Parse(target)
		if parseErr != nil || !policy.OnHub(u, canonHub) {
			return nil, true, fmt.Errorf("%w: invalid hub navigation target", policy.ErrSecurity)
		}
		if c.navigate != nil {
			c.navigate(target)
		}
		return map[string]bool{"ok": true}, true, nil

	case "local_reachability":
		return c.reach.Snapshot(), true, nil

	default:
		return nil, false, nil
	}
}

func (c *uiController) handleControlEvent(ev ipc.ControlEvent) {
	if c == nil {
		return
	}
	switch ev.Kind {
	case ipc.EventNavigate:
		if target, ok := resolveNavigateEventURL(ev.URL, c.mode, c.hubOrigin, c.mainOrigin, c.localOrigin, c.localBase); ok && c.navigate != nil {
			c.navigate(target)
		}
	case ipc.EventFocus:
		if c.focus != nil {
			c.focus()
		}
	case ipc.EventReload:
		if c.reload != nil {
			c.reload()
		}
	case ipc.EventLocalSynced:
		if c.mode == policy.ModeHub && c.localSrv != nil {
			c.localSrv.NotifySynced()
			if c.reach != nil {
				c.reach.TriggerProbe()
			}
		}
	case ipc.EventEvalUpdate:
		if c.mode == policy.ModeHub && len(ev.Payload) > 0 && c.eval != nil {
			if js := policy.BuildHubUpdateStatusPushScript(c.hubOrigin, ev.Payload); js != "" {
				c.eval(js)
			}
			if c.localOrigin != "" && c.localBase != "" {
				if js := policy.BuildLocalUpdateStatusPushScript(c.localOrigin, c.localBase, ev.Payload); js != "" {
					c.eval(js)
				}
			}
		}
	case ipc.EventMainEvent:
		if c.mode == policy.ModeMain && ev.Event != "" && c.eval != nil {
			if js := policy.BuildMainEventPushScript(c.mainOrigin, ev.Event, ev.Payload); js != "" {
				c.eval(js)
			}
		}
	case ipc.EventClose:
		if c.closeWin != nil {
			c.closeWin()
		}
	}
}

func extractPathParam(params json.RawMessage) (string, error) {
	if len(params) == 0 {
		return "/", nil
	}
	var p struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return "", errors.New("invalid path parameter")
	}
	if p.Path == "" {
		return "/", nil
	}
	return p.Path, nil
}
