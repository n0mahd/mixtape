//go:build unix

package nativeui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"net/url"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"gioui.org/app"
	"gioui.org/io/key"
	"gioui.org/io/system"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"

	"github.com/n0mahd/mixtape/desktop/internal/ipc"
	"github.com/n0mahd/mixtape/desktop/internal/policy"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
)

// RunConfig configures the native Pure-Go Gio Mixtape Desktop window.
type RunConfig struct {
	Title           string
	WindowMode      policy.WindowMode
	HubOrigin       string
	MainOrigin      string
	InitialRoute    string
	Home            string
	ClientID        string
	CookieDir       string
	Width           int
	Height          int
	MinWidth        int
	MinHeight       int
	DarkMode        bool
	LightMode       bool
	AutoCloseTestMS int
	IPC             *ipc.Client
}

type authModalMode uint8

const (
	authModalNone authModalMode = iota
	authModalSignIn
	authModalUnlock
	authModalConfirmAction
	authModalSendReview
	authModalDelegation
	authModalEnrol
)

type pendingMutation struct {
	act         coreui.Action
	secretField string
	secretBytes []byte
	onGrant     func(grant string)
	onCancel    func()
}

func (p *pendingMutation) clearSecret() {
	if p != nil && len(p.secretBytes) > 0 {
		clear(p.secretBytes)
		p.secretBytes = nil
	}
}

func (p *pendingMutation) cancel() {
	if p == nil {
		return
	}
	p.clearSecret()
	if fn := p.onCancel; fn != nil {
		p.onCancel = nil
		fn()
	}
}

// DesktopApp owns the unified native Gio window state across all 14 Mixtape surfaces.
type DesktopApp struct {
	cfg      RunConfig
	win      *app.Window
	shaper   *Theme
	lightTh  *Theme
	darkTh   *Theme
	cache    *LocalCache
	hub      *HubClient
	passkeys *PasskeyClient
	prefs    *PrefsStore
	renderer *ScreenRenderer
	machine  *ThisMachineView

	authGen       atomic.Uint64
	enrolInFlight atomic.Bool

	mu                   sync.RWMutex
	enrolSeq             uint64
	enrolActiveSeq       uint64
	route                string
	screen               coreui.Screen
	screenSeq            uint64
	hasScreen            bool
	offline              bool
	lastSSEGen           int64
	toastText            string
	toastIsErr           bool
	toastUntil           time.Time
	modalMode            authModalMode
	modalIsActionConfirm bool
	modalConfirmAction   string
	modalTitle           string
	modalBody            string
	modalCode            string
	modalURL             string
	modalPoll            string
	modalBusy            bool
	modalErr             string
	pending              *pendingMutation
	confirmAct           *coreui.Action
	confirmSecF          string
	confirmSecB          []byte
	pollCancel           context.CancelFunc
	themeMode            ThemeMode
	systemDark           bool
	dismissedTips        map[string]bool

	chrome              ChromeState
	unpairedThemeClicks [3]widget.Clickable
	modalPrimaryBtn     widget.Clickable
	modalCancelBtn      widget.Clickable
	modalReopenBtn      widget.Clickable
	openExternalFn      func(string) error
	ctx                 context.Context
	cancel              context.CancelFunc
	freeMemMu           sync.Mutex
	freeMemCancel       context.CancelFunc
}

type ipcAdapter struct {
	client *ipc.Client
}

func (a ipcAdapter) Call(method, pageURL string, params json.RawMessage) (json.RawMessage, error) {
	if a.client == nil {
		return nil, errors.New("desktop IPC unavailable")
	}
	resp, err := a.client.Call(method, pageURL, params)
	if err != nil {
		return nil, err
	}
	return resp.Result, nil
}

// Run launches the native Pure-Go Gio window (unified for ModeHub and ModeMain)
// and blocks until the window is closed or signaled to exit.
func Run(cfg RunConfig) error {
	if strings.TrimSpace(cfg.Title) == "" {
		cfg.Title = "Mixtape"
	}
	if cfg.Width <= 0 {
		cfg.Width = policy.DefaultWindowWidth
	}
	if cfg.Height <= 0 {
		cfg.Height = policy.DefaultWindowHeight
	}
	if cfg.MinWidth <= 0 {
		cfg.MinWidth = policy.MinWindowWidth
	}
	if cfg.MinHeight <= 0 {
		cfg.MinHeight = policy.MinWindowHeight
	}

	shaper, err := NewShaper()
	if err != nil {
		return fmt.Errorf("load nativeui fonts: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var store *SessionStore
	var prefsStore *PrefsStore
	if cfg.CookieDir != "" || cfg.Home != "" {
		if st, sErr := NewSessionStore(cfg.CookieDir, cfg.Home); sErr == nil {
			store = st
		}
		if ps, pErr := NewPrefsStore(cfg.CookieDir, cfg.Home); pErr == nil {
			prefsStore = ps
		}
	}

	var savedPrefs UserPrefs
	if prefsStore != nil {
		if loaded, lErr := prefsStore.Load(); lErr == nil {
			savedPrefs = loaded
		}
	}
	if savedPrefs.DismissedTips == nil {
		savedPrefs.DismissedTips = make(map[string]bool)
	}

	var hubClient *HubClient
	if cfg.WindowMode == policy.ModeHub && strings.TrimSpace(cfg.HubOrigin) != "" {
		if hc, hErr := NewHubClient(cfg.HubOrigin, cfg.ClientID, store); hErr == nil {
			hubClient = hc
			defer hubClient.Close()
		}
	}

	var cache *LocalCache
	if strings.TrimSpace(cfg.Home) != "" {
		cache = NewLocalCache(cfg.Home)
	}

	initialRoute := normalizeDesktopRoute(cfg.InitialRoute)
	if cfg.WindowMode == policy.ModeMain {
		initialRoute = policy.ThisMachinePath
	}

	// Default to ThemeSystem; apply persisted prefs unless explicit --dark-mode/--light-mode override was passed.
	mode := ThemeSystem
	if savedMode, ok := parseThemeModeString(savedPrefs.ThemeMode); ok {
		mode = savedMode
	}
	if cfg.DarkMode {
		mode = ThemeDark
	} else if cfg.LightMode {
		mode = ThemeLight
	}

	var passkeyClient *PasskeyClient
	if cfg.WindowMode == policy.ModeHub && cfg.IPC != nil && strings.TrimSpace(cfg.HubOrigin) != "" {
		passkeyClient = NewPasskeyClient(ipcAdapter{client: cfg.IPC}, cfg.HubOrigin)
	}

	d := &DesktopApp{
		cfg:           cfg,
		lightTh:       NewTheme(shaper, false),
		darkTh:        NewTheme(shaper, true),
		cache:         cache,
		hub:           hubClient,
		passkeys:      passkeyClient,
		prefs:         prefsStore,
		renderer:      &ScreenRenderer{},
		route:         initialRoute,
		themeMode:     mode,
		systemDark:    cfg.DarkMode,
		dismissedTips: savedPrefs.DismissedTips,
		ctx:           ctx,
		cancel:        cancel,
		chrome: ChromeState{
			ThemeMode: mode,
			Sync:      SyncStatus{Tone: LEDLive, Label: "Synced"},
		},
	}

	// Detect OS dark mode asynchronously off the main UI thread.
	d.refreshSystemThemeAsync()

	ipcURL := cfg.HubOrigin + policy.ThisMachinePath
	updURL := cfg.HubOrigin + "/"
	if cfg.WindowMode == policy.ModeMain {
		ipcURL = cfg.MainOrigin + "/index.html"
		updURL = cfg.MainOrigin + "/index.html"
	}
	d.machine = NewThisMachineView(ipcAdapter{client: cfg.IPC}, ipcURL, updURL, cfg.WindowMode == policy.ModeMain, d.invalidate)
	d.machine.SetOnNavigate(d.navigate)
	if hubClient != nil {
		d.machine.SetOnSignOut(d.signOut)
	}

	// Frame 1: instantaneously populate from LocalCache (<10ms, zero network wait).
	if cfg.WindowMode == policy.ModeHub && initialRoute != policy.ThisMachinePath {
		d.loadLocalInstant(initialRoute, true)
	}
	d.scheduleFreeOSMemory(2 * time.Second)

	// Start daemon IPC control event subscriber.
	var bgWG sync.WaitGroup
	if cfg.IPC != nil {
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			_ = cfg.IPC.Subscribe(ctx, d.handleControlEvent)
		}()
	}

	// Kick off live Hub screen load + SSE stream + initial This Machine status.
	d.machine.Refresh()
	if hubClient != nil {
		if initialRoute != policy.ThisMachinePath {
			d.fetchLiveScreen(initialRoute)
		}
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			hubClient.StreamEvents(ctx, func(gen int64) {
				d.mu.Lock()
				reload := shouldReloadForSSEGen(&d.lastSSEGen, gen)
				curRoute := d.route
				d.mu.Unlock()
				if reload && curRoute != policy.ThisMachinePath {
					d.fetchLiveScreen(curRoute)
				}
			})
		}()
	}

	errCh := make(chan error, 1)
	go func() {
		w := new(app.Window)
		w.Option(
			app.Title(cfg.Title),
			app.Size(unit.Dp(cfg.Width), unit.Dp(cfg.Height)),
			app.MinSize(unit.Dp(cfg.MinWidth), unit.Dp(cfg.MinHeight)),
		)
		d.mu.Lock()
		d.win = w
		d.mu.Unlock()

		// Handle SIGINT / SIGTERM cleanly.
		sigCh := make(chan os.Signal, 2)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		go func() {
			select {
			case <-sigCh:
				w.Perform(system.ActionClose)
			case <-ctx.Done():
			}
			signal.Stop(sigCh)
		}()

		if cfg.AutoCloseTestMS > 0 {
			go func(ms int) {
				timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
				defer timer.Stop()
				select {
				case <-timer.C:
					w.Perform(system.ActionClose)
				case <-ctx.Done():
				}
			}(cfg.AutoCloseTestMS)
		}

		loopErr := d.eventLoop(w)
		cancel()
		bgWG.Wait()
		if hubClient != nil {
			hubClient.Close()
		}
		if cfg.IPC != nil {
			cfg.IPC.Close()
		}
		errCh <- loopErr
		if loopErr != nil {
			fmt.Fprintf(os.Stderr, "mixtape-desktop-ui: %v\n", loopErr)
			os.Exit(1)
		}
		os.Exit(0)
	}()

	app.Main()
	return <-errCh
}

func (d *DesktopApp) invalidate() {
	d.mu.RLock()
	w := d.win
	d.mu.RUnlock()
	if w != nil {
		w.Invalidate()
	}
}

func (d *DesktopApp) activeTheme() *Theme {
	d.mu.RLock()
	mode := d.themeMode
	sysDark := d.systemDark
	d.mu.RUnlock()
	if mode == ThemeDark || (mode == ThemeSystem && sysDark) {
		return d.darkTh
	}
	return d.lightTh
}

func (d *DesktopApp) refreshSystemThemeAsync() {
	if d == nil || d.ctx == nil {
		return
	}
	go func() {
		dark := detectSystemDarkMode(d.ctx)
		d.mu.Lock()
		changed := d.systemDark != dark
		d.systemDark = dark
		isSys := d.themeMode == ThemeSystem
		d.mu.Unlock()
		if changed && isSys {
			d.invalidate()
		}
	}()
}

func (d *DesktopApp) setThemeMode(mode ThemeMode) {
	d.mu.Lock()
	d.themeMode = mode
	d.mu.Unlock()
	if mode == ThemeSystem {
		d.refreshSystemThemeAsync()
	}
	d.savePrefsAsync()
	d.invalidate()
}

func (d *DesktopApp) dismissTip(key string) {
	key = strings.TrimSpace(key)
	if key == "" {
		return
	}
	d.mu.Lock()
	if d.dismissedTips == nil {
		d.dismissedTips = make(map[string]bool)
	}
	d.dismissedTips[key] = true
	d.mu.Unlock()
	d.savePrefsAsync()
	d.invalidate()
}

func (d *DesktopApp) isTipDismissed(key string) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return false
	}
	d.mu.RLock()
	ok := d.dismissedTips[key]
	d.mu.RUnlock()
	return ok
}

func (d *DesktopApp) savePrefsAsync() {
	if d == nil || d.prefs == nil {
		return
	}
	d.mu.RLock()
	tips := make(map[string]bool, len(d.dismissedTips))
	for k, v := range d.dismissedTips {
		if v {
			tips[k] = true
		}
	}
	snapshot := UserPrefs{
		ThemeMode:     themeModeString(d.themeMode),
		DismissedTips: tips,
	}
	d.mu.RUnlock()
	go func() {
		if saveErr := d.prefs.Save(snapshot); saveErr != nil {
			_ = saveErr
		}
	}()
}

func (d *DesktopApp) handleControlEvent(ev ipc.ControlEvent) {
	switch ev.Kind {
	case ipc.EventNavigate:
		if rel := extractRouteFromURL(ev.URL); rel != "" {
			d.navigate(rel)
		}
		d.mu.RLock()
		w := d.win
		d.mu.RUnlock()
		if w != nil {
			w.Perform(system.ActionRaise)
		}
	case ipc.EventFocus:
		d.mu.RLock()
		w := d.win
		d.mu.RUnlock()
		if w != nil {
			w.Perform(system.ActionRaise)
		}
	case ipc.EventReload:
		d.mu.RLock()
		cur := d.route
		d.mu.RUnlock()
		if cur == policy.ThisMachinePath {
			d.machine.Refresh()
		} else {
			d.fetchLiveScreen(cur)
		}
	case ipc.EventLocalSynced:
		if d.cache != nil {
			d.cache.Invalidate()
		}
		d.machine.Refresh()
		d.mu.RLock()
		cur := d.route
		off := d.offline
		d.mu.RUnlock()
		if cur != policy.ThisMachinePath {
			if off {
				d.loadLocalInstant(cur, false)
			} else {
				d.fetchLiveScreen(cur)
			}
		}
	case ipc.EventEvalUpdate:
		var st DesktopUpdateStatus
		if len(ev.Payload) > 0 && json.Unmarshal(ev.Payload, &st) == nil {
			d.machine.SetUpdateStatus(st)
		}
	case ipc.EventMainEvent:
		if ev.Event == "prefill-pair" && len(ev.Payload) > 0 {
			var p policy.PairInput
			if json.Unmarshal(ev.Payload, &p) == nil {
				d.machine.PrefillPair(p.Hub, p.Code)
			}
		} else if ev.Event == "status-changed" {
			d.machine.Refresh()
		}
	case ipc.EventClose:
		d.mu.RLock()
		w := d.win
		d.mu.RUnlock()
		if w != nil {
			w.Perform(system.ActionClose)
		}
	}
}

func (d *DesktopApp) navigate(route string) {
	norm := normalizeDesktopRoute(route)
	d.mu.Lock()
	d.route = norm
	useLocal := d.hub == nil || d.offline || !d.hasScreen
	coldBoot := !d.hasScreen && !d.offline && d.hub != nil
	d.mu.Unlock()
	d.scheduleFreeOSMemory(2 * time.Second)

	if norm == policy.ThisMachinePath {
		d.machine.Refresh()
		d.invalidate()
		return
	}
	if useLocal {
		d.loadLocalInstant(norm, coldBoot)
	}
	d.fetchLiveScreen(norm)
}

// shouldReloadForSSEGen returns true only for strictly newer generations after the
// initial SSE snapshot handshake has been observed.
func shouldReloadForSSEGen(lastGen *int64, gen int64) bool {
	if lastGen == nil || gen <= 0 {
		return false
	}
	if *lastGen == 0 {
		*lastGen = gen
		return false
	}
	if gen <= *lastGen {
		return false
	}
	*lastGen = gen
	return true
}

func (d *DesktopApp) scheduleFreeOSMemory(delay time.Duration) {
	if d == nil || d.ctx == nil {
		return
	}
	d.freeMemMu.Lock()
	if d.freeMemCancel != nil {
		d.freeMemCancel()
	}
	timerCtx, cancel := context.WithCancel(d.ctx)
	d.freeMemCancel = cancel
	d.freeMemMu.Unlock()

	go func() {
		defer cancel()
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
			debug.FreeOSMemory()
		case <-timerCtx.Done():
		}
	}()
}

func (d *DesktopApp) loadLocalInstant(route string, coldBoot bool) {
	if d.cache == nil {
		return
	}
	d.mu.RLock()
	mode := d.themeMode.ToCoreThemeMode()
	hubURL := d.screen.Shell.Auth.HubURL
	d.mu.RUnlock()

	if hubURL == "" {
		hubURL = d.cfg.HubOrigin
	}
	// Never copy EditUnlocked / EditUntilUnix / SignedIn onto a local-cache fallback.
	auth := coreui.AuthState{
		HubURL:    hubURL,
		Offline:   !coldBoot,
		SyncState: coreui.SyncOffline,
		SyncLabel: "Offline",
	}
	if coldBoot {
		auth.SyncState = coreui.SyncSyncing
		auth.SyncLabel = "Syncing…"
	}
	if scr, err := d.cache.BuildScreen(route, auth, mode); err == nil {
		d.mu.Lock()
		if d.route == route {
			d.screen = scr
			d.screenSeq++
			d.hasScreen = true
		}
		d.mu.Unlock()
		d.invalidate()
	}
}

func (d *DesktopApp) fetchLiveScreen(route string) {
	if d.hub == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(d.ctx, 15*time.Second)
		defer cancel()

		scr, err := d.hub.FetchScreen(ctx, route)
		if err != nil {
			if errors.Is(err, ErrSignInRequired) {
				d.startSignInIfInactive(route)
				return
			}
			// Network unreachable: stay smoothly on local cache with quiet Offline pill.
			d.mu.Lock()
			d.offline = true
			d.screen.Shell.Auth.Offline = true
			d.screen.Shell.Auth.EditUnlocked = false
			d.screen.Shell.Auth.EditUntilUnix = 0
			d.screen.Shell.Auth.SyncState = coreui.SyncOffline
			d.screen.Shell.Auth.SyncLabel = "Offline"
			d.screenSeq++
			d.mu.Unlock()
			d.invalidate()
			return
		}

		d.mu.Lock()
		d.offline = false
		if d.route == route {
			d.screen = scr
			d.screenSeq++
			d.hasScreen = true
		}
		d.mu.Unlock()
		if d.cache != nil {
			d.cache.Release()
		}
		d.scheduleFreeOSMemory(500 * time.Millisecond)
		d.invalidate()
	}()
}

func (d *DesktopApp) signOut() {
	if d.hub == nil {
		return
	}
	d.hub.ClearSession()
	d.mu.Lock()
	d.lastSSEGen = 0
	d.screen.Shell.Auth.SignedIn = false
	d.screen.Shell.Auth.EditUnlocked = false
	d.screen.Shell.Auth.EditUntilUnix = 0
	d.screenSeq++
	cur := d.route
	d.mu.Unlock()
	d.setToast("Signed out.", false)
	d.startSignInFlow(cur)
}

func (d *DesktopApp) bumpAuthGenLocked() uint64 {
	return d.authGen.Add(1)
}

func (d *DesktopApp) isAuthGenLocked(gen uint64) bool {
	return d.authGen.Load() == gen
}

func (d *DesktopApp) isAuthGen(gen uint64) bool {
	return d.authGen.Load() == gen
}

func (d *DesktopApp) takeAndResetAuthModalLocked() (context.CancelFunc, *pendingMutation) {
	oldPoll := d.pollCancel
	d.pollCancel = nil
	oldPending := d.pending
	d.pending = nil
	if len(d.confirmSecB) > 0 {
		clear(d.confirmSecB)
		d.confirmSecB = nil
	}
	d.confirmAct = nil
	d.confirmSecF = ""
	d.modalMode = authModalNone
	d.modalIsActionConfirm = false
	d.modalConfirmAction = ""
	d.modalTitle = ""
	d.modalBody = ""
	d.modalCode = ""
	d.modalURL = ""
	d.modalPoll = ""
	d.modalErr = ""
	d.modalBusy = false
	return oldPoll, oldPending
}

func (d *DesktopApp) beginEnrol() (uint64, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.enrolInFlight.Load() {
		return 0, false
	}
	d.enrolSeq++
	d.enrolActiveSeq = d.enrolSeq
	d.enrolInFlight.Store(true)
	return d.enrolActiveSeq, true
}

func (d *DesktopApp) endEnrol(seq uint64) {
	d.mu.Lock()
	if d.enrolActiveSeq == seq {
		d.enrolActiveSeq = 0
		d.enrolInFlight.Store(false)
	}
	d.mu.Unlock()
}

func (d *DesktopApp) startSignInIfInactive(nextRoute string) {
	d.startSignInFlowInternal(nextRoute, true)
}

func (d *DesktopApp) startSignInFlow(nextRoute string) {
	d.startSignInFlowInternal(nextRoute, false)
}

func (d *DesktopApp) startSignInFlowInternal(nextRoute string, onlyIfInactive bool) {
	if d.hub == nil {
		return
	}
	initialBody := "Approve this sign-in in your browser using your Mixtape passkey."
	if d.passkeys != nil {
		initialBody = "Checking for a passkey on this device…"
	}
	d.mu.Lock()
	if onlyIfInactive {
		d.offline = false
		signInActive := d.modalMode == authModalSignIn && (d.modalBusy || d.modalPoll != "") && d.modalErr == ""
		if signInActive {
			d.mu.Unlock()
			return
		}
	}
	oldPoll, oldPending := d.takeAndResetAuthModalLocked()
	gen := d.bumpAuthGenLocked()
	d.modalMode = authModalSignIn
	d.modalTitle = "SIGN IN WITH PASSKEY"
	d.modalBody = initialBody
	d.modalBusy = true
	d.mu.Unlock()
	if oldPoll != nil {
		oldPoll()
	}
	oldPending.cancel()
	d.invalidate()

	go func() {
		if d.passkeys != nil {
			st, stErr := d.passkeys.Status(nextRoute, nil)
			if !d.isAuthGen(gen) {
				return
			}
			if stErr == nil && st.Available && st.HasCredential {
				startCtx, startCancel := context.WithTimeout(d.ctx, 15*time.Second)
				signStart, err := d.hub.StartSignIn(startCtx, nextRoute)
				startCancel()
				if !d.isAuthGen(gen) {
					return
				}
				if err != nil {
					d.mu.Lock()
					updated := d.isAuthGenLocked(gen)
					if updated {
						d.modalBusy = false
						d.modalErr = err.Error()
					}
					d.mu.Unlock()
					if updated {
						d.invalidate()
					}
					return
				}

				useLocal := true
				actionLabel := backendActionLabel(st.EffectiveBackend())
				if allowIDs := AllowCredentialIDs(signStart.Options.AllowCredentials); len(allowIDs) > 0 {
					st2, st2Err := d.passkeys.Status(nextRoute, allowIDs)
					if !d.isAuthGen(gen) {
						return
					}
					if st2Err != nil || !st2.Available || !st2.HasCredential {
						useLocal = false
					} else {
						actionLabel = backendActionLabel(st2.EffectiveBackend())
					}
				}

				if useLocal {
					d.mu.Lock()
					updated := d.isAuthGenLocked(gen)
					if updated {
						d.modalBody = fmt.Sprintf("Confirm with %s to sign in to Mixtape.", actionLabel)
					}
					d.mu.Unlock()
					if updated {
						d.invalidate()
					}

					assertion, getErr := d.passkeys.Get(nextRoute, signStart.Options)
					if !d.isAuthGen(gen) {
						return
					}
					if getErr == nil {
						finCtx, finCancel := context.WithTimeout(d.ctx, 15*time.Second)
						next, finErr := d.hub.FinishSignIn(finCtx, signStart.Flow, assertion)
						finCancel()
						if !d.isAuthGen(gen) {
							return
						}
						if finErr != nil {
							d.mu.Lock()
							updatedFin := d.isAuthGenLocked(gen)
							if updatedFin {
								d.modalBusy = false
								d.modalErr = finErr.Error()
							}
							d.mu.Unlock()
							if updatedFin {
								d.invalidate()
							}
							return
						}
						if !d.closeAuthModalIfGen(gen) {
							return
						}
						target := nextRoute
						if coreui.IsSafeRoute(next) {
							target = next
						}
						d.navigate(target)
						return
					}
					if errors.Is(getErr, ErrPasskeyCancelled) {
						if d.closeAuthModalIfGen(gen) {
							d.setToast("Passkey sign-in cancelled.", false)
						}
						return
					}
					if !errors.Is(getErr, ErrNoLocalCredential) && !errors.Is(getErr, ErrPasskeyIPCUnavailable) {
						d.mu.Lock()
						updatedErr := d.isAuthGenLocked(gen)
						if updatedErr {
							d.modalBusy = false
							d.modalErr = getErr.Error()
						}
						d.mu.Unlock()
						if updatedErr {
							d.invalidate()
						}
						return
					}
				}
			}
		}

		d.mu.Lock()
		updatedBody := d.isAuthGenLocked(gen)
		if updatedBody {
			d.modalBody = "Approve this sign-in in your browser using your Mixtape passkey."
		}
		d.mu.Unlock()
		if updatedBody {
			d.invalidate()
		}

		ctx, cancel := context.WithTimeout(d.ctx, 15*time.Second)
		handoff, err := d.hub.StartAppSignIn(ctx, nextRoute)
		cancel()
		if !d.isAuthGen(gen) {
			return
		}
		if err != nil {
			d.mu.Lock()
			updated := d.isAuthGenLocked(gen)
			if updated {
				d.modalBusy = false
				d.modalErr = err.Error()
			}
			d.mu.Unlock()
			if updated {
				d.invalidate()
			}
			return
		}
		pollCtx, pollCancel := context.WithTimeout(d.ctx, 6*time.Minute)
		defer pollCancel()
		d.mu.Lock()
		if !d.isAuthGenLocked(gen) {
			d.mu.Unlock()
			return
		}
		d.modalBusy = false
		d.modalCode = handoff.Code
		d.modalURL = handoff.ApproveURL
		d.modalPoll = handoff.Poll
		d.pollCancel = pollCancel
		d.mu.Unlock()
		d.invalidate()

		if openErr := d.openExternalURL(handoff.ApproveURL); openErr != nil {
			d.mu.Lock()
			updated := d.isAuthGenLocked(gen)
			if updated {
				d.modalErr = openErr.Error()
			}
			d.mu.Unlock()
			if updated {
				d.invalidate()
			}
		}

		ticker := time.NewTicker(1200 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-pollCtx.Done():
				if errors.Is(pollCtx.Err(), context.DeadlineExceeded) {
					d.mu.Lock()
					updated := d.isAuthGenLocked(gen) && d.modalMode == authModalSignIn && d.modalPoll == handoff.Poll
					if updated {
						d.modalErr = "That sign-in code expired. Try again."
						d.modalCode = ""
						d.modalURL = ""
					}
					d.mu.Unlock()
					if updated {
						d.invalidate()
					}
				}
				return
			case <-ticker.C:
				if !d.isAuthGen(gen) {
					return
				}
				approved, next, pErr := d.hub.PollAppSignIn(pollCtx, handoff.Poll)
				if !d.isAuthGen(gen) {
					return
				}
				if pErr != nil {
					if errors.Is(pErr, ErrHandoffExpired) {
						d.mu.Lock()
						updated := d.isAuthGenLocked(gen)
						if updated {
							d.modalErr = "That sign-in code expired. Try again."
							d.modalCode = ""
							d.modalURL = ""
						}
						d.mu.Unlock()
						if updated {
							d.invalidate()
						}
						return
					}
					continue
				}
				if approved {
					if !d.closeAuthModalIfGen(gen) {
						return
					}
					target := nextRoute
					if coreui.IsSafeRoute(next) {
						target = next
					}
					d.navigate(target)
					return
				}
			}
		}
	}()
}

func (d *DesktopApp) startUnlockFlow(confirmAction, summary string, pending *pendingMutation) {
	if d.hub == nil {
		pending.cancel()
		return
	}
	if confirmAction == "" {
		confirmAction = "unlock_edit"
	}
	if summary == "" {
		summary = "Confirm with your passkey to unlock editing on this machine."
	}

	isActionConfirm := confirmAction != "unlock_edit" || pending != nil
	title := "UNLOCK MIXTAPE"
	if isActionConfirm {
		title = "CONFIRM ACTION"
	}

	d.mu.Lock()
	oldPoll, oldPending := d.takeAndResetAuthModalLocked()
	gen := d.bumpAuthGenLocked()
	d.pending = pending
	d.modalMode = authModalUnlock
	d.modalIsActionConfirm = isActionConfirm
	d.modalConfirmAction = confirmAction
	d.modalTitle = title
	d.modalBody = summary
	d.modalBusy = true
	d.mu.Unlock()
	if oldPoll != nil {
		oldPoll()
	}
	oldPending.cancel()
	d.invalidate()

	go func() {
		ctx, cancel := context.WithTimeout(d.ctx, 15*time.Second)
		cStart, cErr := d.hub.StartConfirm(ctx, confirmAction)
		cancel()
		if !d.isAuthGen(gen) {
			return
		}
		if cErr != nil {
			var hse *hubStatusError
			if errors.Is(cErr, ErrSignInRequired) {
				if d.clearPendingIfGen(gen) {
					d.startSignInFlow(d.currentRoute())
				}
				return
			}
			// Fall back to /auth/app/confirm/start only if /auth/confirm/start is absent (404).
			if !errors.As(cErr, &hse) || hse.status != 404 {
				d.clearPendingIfGen(gen)
				d.mu.Lock()
				updated := d.isAuthGenLocked(gen)
				if updated {
					d.modalBusy = false
					d.modalErr = cErr.Error()
				}
				d.mu.Unlock()
				if updated {
					d.invalidate()
				}
				return
			}
		} else {
			if strings.TrimSpace(cStart.Grant) != "" {
				d.finishUnlockWithGrant(gen, cStart.Grant)
				return
			}

			if d.passkeys != nil {
				route := d.currentRoute()
				allowIDs := AllowCredentialIDs(cStart.Options.AllowCredentials)
				st, stErr := d.passkeys.Status(route, allowIDs)
				if !d.isAuthGen(gen) {
					return
				}
				if stErr == nil && st.Available && st.HasCredential {
					actionLabel := backendActionLabel(st.EffectiveBackend())
					d.mu.Lock()
					updated := d.isAuthGenLocked(gen)
					if updated {
						d.modalBody = fmt.Sprintf("Confirm with %s…", actionLabel)
					}
					d.mu.Unlock()
					if updated {
						d.invalidate()
					}

					assertion, getErr := d.passkeys.Get(route, cStart.Options)
					if !d.isAuthGen(gen) {
						return
					}
					if getErr == nil {
						finCtx, finCancel := context.WithTimeout(d.ctx, 15*time.Second)
						grant, finErr := d.hub.FinishConfirm(finCtx, cStart.Flow, assertion)
						finCancel()
						if !d.isAuthGen(gen) {
							return
						}
						if finErr != nil {
							if errors.Is(finErr, ErrSignInRequired) {
								if d.clearPendingIfGen(gen) {
									d.startSignInFlow(d.currentRoute())
								}
								return
							}
							d.mu.Lock()
							updatedFin := d.isAuthGenLocked(gen)
							if updatedFin {
								d.modalBusy = false
								d.modalErr = finErr.Error()
							}
							d.mu.Unlock()
							if updatedFin {
								d.invalidate()
							}
							return
						}
						d.finishUnlockWithGrant(gen, grant)
						return
					}
					if errors.Is(getErr, ErrPasskeyCancelled) {
						if d.closeAuthModalIfGen(gen) {
							d.setToast("Passkey confirmation cancelled.", false)
						}
						return
					}
					if !errors.Is(getErr, ErrNoLocalCredential) && !errors.Is(getErr, ErrPasskeyIPCUnavailable) {
						d.mu.Lock()
						updatedErr := d.isAuthGenLocked(gen)
						if updatedErr {
							d.modalBusy = false
							d.modalErr = getErr.Error()
						}
						d.mu.Unlock()
						if updatedErr {
							d.invalidate()
						}
						return
					}
				}
			}
		}

		// Seamless browser handoff fallback when no local credential or IPC is unavailable.
		appCtx, appCancel := context.WithTimeout(d.ctx, 15*time.Second)
		started, err := d.hub.StartAppConfirm(appCtx, confirmAction)
		appCancel()
		if !d.isAuthGen(gen) {
			return
		}
		if err != nil {
			if !d.clearPendingIfGen(gen) {
				return
			}
			if errors.Is(err, ErrSignInRequired) {
				d.startSignInFlow(d.currentRoute())
				return
			}
			d.mu.Lock()
			updated := d.isAuthGenLocked(gen)
			if updated {
				d.modalBusy = false
				d.modalErr = err.Error()
			}
			d.mu.Unlock()
			if updated {
				d.invalidate()
			}
			return
		}
		if strings.TrimSpace(started.Grant) != "" {
			d.finishUnlockWithGrant(gen, started.Grant)
			return
		}
		pollCtx, pollCancel := context.WithTimeout(d.ctx, 6*time.Minute)
		defer pollCancel()
		d.mu.Lock()
		if !d.isAuthGenLocked(gen) {
			d.mu.Unlock()
			return
		}
		d.modalBusy = false
		d.modalCode = started.Code
		d.modalURL = started.ApproveURL
		d.modalPoll = started.Poll
		d.pollCancel = pollCancel
		d.mu.Unlock()
		d.invalidate()

		if openErr := d.openExternalURL(started.ApproveURL); openErr != nil {
			d.mu.Lock()
			updated := d.isAuthGenLocked(gen)
			if updated {
				d.modalErr = openErr.Error()
			}
			d.mu.Unlock()
			if updated {
				d.invalidate()
			}
		}

		ticker := time.NewTicker(1200 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-pollCtx.Done():
				if errors.Is(pollCtx.Err(), context.DeadlineExceeded) {
					var expiredPend *pendingMutation
					d.mu.Lock()
					updated := d.isAuthGenLocked(gen) && d.modalMode == authModalUnlock && d.modalPoll == started.Poll
					if updated {
						expiredPend = d.pending
						d.pending = nil
						d.modalErr = "Confirmation expired. Try again."
						d.modalCode = ""
						d.modalURL = ""
					}
					d.mu.Unlock()
					expiredPend.cancel()
					if updated {
						d.invalidate()
					}
				}
				return
			case <-ticker.C:
				if !d.isAuthGen(gen) {
					return
				}
				approved, grant, pErr := d.hub.PollAppConfirm(pollCtx, started.Poll)
				if !d.isAuthGen(gen) {
					return
				}
				if pErr != nil {
					if errors.Is(pErr, ErrHandoffExpired) {
						var expiredPend *pendingMutation
						d.mu.Lock()
						updated := d.isAuthGenLocked(gen)
						if updated {
							expiredPend = d.pending
							d.pending = nil
							d.modalErr = "Confirmation expired. Try again."
							d.modalCode = ""
							d.modalURL = ""
						}
						d.mu.Unlock()
						expiredPend.cancel()
						if updated {
							d.invalidate()
						}
						return
					}
					continue
				}
				if approved {
					d.finishUnlockWithGrant(gen, grant)
					return
				}
			}
		}
	}()
}

func (d *DesktopApp) clearPendingIfGen(gen uint64) bool {
	d.mu.Lock()
	if !d.isAuthGenLocked(gen) {
		d.mu.Unlock()
		return false
	}
	pend := d.pending
	d.pending = nil
	d.mu.Unlock()
	pend.cancel()
	return true
}

func (d *DesktopApp) finishUnlockWithGrant(gen uint64, grant string) bool {
	grant = strings.TrimSpace(grant)
	d.mu.Lock()
	if !d.isAuthGenLocked(gen) {
		d.mu.Unlock()
		return false
	}
	d.bumpAuthGenLocked()
	oldPoll, pend := d.takeAndResetAuthModalLocked()
	d.mu.Unlock()
	if oldPoll != nil {
		oldPoll()
	}
	d.invalidate()

	if pend != nil {
		if grant == "" {
			pend.cancel()
			d.setToast("Passkey confirmation failed. Try again.", true)
			return true
		}
		if pend.onGrant != nil {
			pend.onCancel = nil
			pend.clearSecret()
			pend.onGrant(grant)
			return true
		}
		pend.onCancel = nil
		d.executeMutation(pend.act, pend.secretField, pend.secretBytes, grant)
		return true
	}
	d.setToast("Editing unlocked.", false)
	d.fetchLiveScreen(d.currentRoute())
	return true
}

func (d *DesktopApp) startDelegationFlow(summary string) {
	if d.hub == nil {
		d.setToast("Connect to your Hub to resume background sync.", true)
		return
	}
	if strings.TrimSpace(summary) == "" {
		summary = "Confirm with your passkey to resume automatic background sync."
	}

	d.mu.Lock()
	oldPoll, oldPending := d.takeAndResetAuthModalLocked()
	gen := d.bumpAuthGenLocked()
	d.modalMode = authModalDelegation
	d.modalIsActionConfirm = true
	d.modalConfirmAction = "sync_resume"
	d.modalTitle = "RESUME BACKGROUND SYNC"
	d.modalBody = summary
	d.modalBusy = true
	d.mu.Unlock()
	if oldPoll != nil {
		oldPoll()
	}
	oldPending.cancel()
	d.invalidate()

	go func() {
		ctx, cancel := context.WithTimeout(d.ctx, 15*time.Second)
		delStart, err := d.hub.StartDelegation(ctx)
		cancel()
		if !d.isAuthGen(gen) {
			return
		}
		if err != nil {
			if errors.Is(err, ErrSignInRequired) {
				if d.closeAuthModalIfGen(gen) {
					d.startSignInFlow(d.currentRoute())
				}
				return
			}
			d.mu.Lock()
			updated := d.isAuthGenLocked(gen)
			if updated {
				d.modalBusy = false
				d.modalErr = err.Error()
			}
			d.mu.Unlock()
			if updated {
				d.invalidate()
			}
			return
		}

		fallbackBrowser := func() {
			if !d.closeAuthModalIfGen(gen) {
				return
			}
			fallbackURL := d.hub.Origin() + "/settings#sync"
			if openErr := d.openExternalURL(fallbackURL); openErr != nil {
				d.setToast(openErr.Error(), true)
				return
			}
			d.setToast("Finish resuming sync in your browser.", false)
		}

		if d.passkeys == nil {
			fallbackBrowser()
			return
		}

		route := d.currentRoute()
		allowIDs := AllowCredentialIDs(delStart.Options.AllowCredentials)
		st, stErr := d.passkeys.Status(route, allowIDs)
		if !d.isAuthGen(gen) {
			return
		}
		if stErr != nil || !st.Available || !st.HasCredential {
			fallbackBrowser()
			return
		}

		actionLabel := backendActionLabel(st.EffectiveBackend())
		d.mu.Lock()
		updated := d.isAuthGenLocked(gen)
		if updated {
			d.modalBody = fmt.Sprintf("Confirm with %s to resume automatic background sync.", actionLabel)
		}
		d.mu.Unlock()
		if updated {
			d.invalidate()
		}

		resp, getErr := d.passkeys.Get(route, delStart.Options)
		if !d.isAuthGen(gen) {
			return
		}
		if getErr != nil {
			if errors.Is(getErr, ErrPasskeyCancelled) {
				if d.closeAuthModalIfGen(gen) {
					d.setToast("Sync resume cancelled.", false)
				}
				return
			}
			if errors.Is(getErr, ErrNoLocalCredential) || errors.Is(getErr, ErrPasskeyIPCUnavailable) {
				fallbackBrowser()
				return
			}
			d.mu.Lock()
			updatedErr := d.isAuthGenLocked(gen)
			if updatedErr {
				d.modalBusy = false
				d.modalErr = getErr.Error()
			}
			d.mu.Unlock()
			if updatedErr {
				d.invalidate()
			}
			return
		}

		finCtx, finCancel := context.WithTimeout(d.ctx, 15*time.Second)
		finErr := d.hub.FinishDelegation(finCtx, delStart.Flow, resp.ToCryptoAssertion())
		finCancel()
		if !d.isAuthGen(gen) {
			return
		}
		if finErr != nil {
			if errors.Is(finErr, ErrSignInRequired) {
				if d.closeAuthModalIfGen(gen) {
					d.startSignInFlow(d.currentRoute())
				}
				return
			}
			d.mu.Lock()
			updatedFin := d.isAuthGenLocked(gen)
			if updatedFin {
				d.modalBusy = false
				d.modalErr = finErr.Error()
			}
			d.mu.Unlock()
			if updatedFin {
				d.invalidate()
			}
			return
		}

		if d.closeAuthModalIfGen(gen) {
			d.setToast("Sync resumed", false)
			d.fetchLiveScreen(d.currentRoute())
		}
	}()
}

func (d *DesktopApp) startDesktopPasskeyEnrol() {
	if d.hub == nil {
		d.setToast("Connect to your Hub to enroll a passkey.", true)
		return
	}
	if d.passkeys == nil {
		d.setToast("Desktop passkey storage is unavailable. Use Add passkey in browser instead.", true)
		return
	}
	enrolSeq, ok := d.beginEnrol()
	if !ok {
		d.setToast("Passkey enrollment is already in progress.", false)
		return
	}

	d.startUnlockFlow("enrol", "Confirm with an existing passkey to enroll this device.", &pendingMutation{
		onGrant: func(grant string) {
			go d.completeDesktopPasskeyEnrol(enrolSeq, grant)
		},
		onCancel: func() {
			d.endEnrol(enrolSeq)
		},
	})
}

func (d *DesktopApp) completeDesktopPasskeyEnrol(enrolSeq uint64, grant string) {
	defer d.endEnrol(enrolSeq)

	grant = strings.TrimSpace(grant)
	if grant == "" || d.hub == nil || d.passkeys == nil {
		d.setToast("Passkey enrollment could not start. Try again.", true)
		return
	}

	d.mu.Lock()
	oldPoll, oldPending := d.takeAndResetAuthModalLocked()
	gen := d.bumpAuthGenLocked()
	d.modalMode = authModalEnrol
	d.modalIsActionConfirm = true
	d.modalConfirmAction = "enrol"
	d.modalTitle = "ENROLL THIS DEVICE"
	d.modalBody = "Preparing a passkey for this device…"
	d.modalBusy = true
	d.mu.Unlock()
	if oldPoll != nil {
		oldPoll()
	}
	oldPending.cancel()
	d.invalidate()

	deviceLabel := d.defaultDesktopPasskeyLabel()
	ctx, cancel := context.WithTimeout(d.ctx, 15*time.Second)
	enrolStart, err := d.hub.StartEnrol(ctx, grant, deviceLabel)
	cancel()
	if !d.isAuthGen(gen) {
		return
	}
	if err != nil {
		if !d.closeAuthModalIfGen(gen) {
			return
		}
		if errors.Is(err, ErrSignInRequired) {
			d.startSignInFlow(d.currentRoute())
			return
		}
		d.setToast(err.Error(), true)
		return
	}

	route := d.currentRoute()
	actionLabel := "Passkey"
	if st, stErr := d.passkeys.Status(route, nil); stErr == nil {
		actionLabel = backendActionLabel(st.Backend)
	}
	d.mu.Lock()
	updated := d.isAuthGenLocked(gen)
	if updated {
		d.modalBody = fmt.Sprintf("Confirm with %s to save a passkey on this device.", actionLabel)
	}
	d.mu.Unlock()
	if updated {
		d.invalidate()
	}

	created, err := d.passkeys.Create(route, enrolStart.Options)
	if !d.isAuthGen(gen) {
		return
	}
	if err != nil {
		if !d.closeAuthModalIfGen(gen) {
			return
		}
		if errors.Is(err, ErrPasskeyCancelled) {
			d.setToast("Passkey enrollment cancelled.", false)
			return
		}
		d.setToast(err.Error(), true)
		return
	}

	finCtx, finCancel := context.WithTimeout(d.ctx, 15*time.Second)
	err = d.hub.FinishEnrol(finCtx, enrolStart.Flow, created)
	finCancel()
	if !d.isAuthGen(gen) {
		return
	}
	if err != nil {
		if !d.closeAuthModalIfGen(gen) {
			return
		}
		if errors.Is(err, ErrSignInRequired) {
			d.startSignInFlow(d.currentRoute())
			return
		}
		d.setToast(err.Error(), true)
		return
	}

	if d.closeAuthModalIfGen(gen) {
		d.setToast("Desktop passkey added", false)
		d.fetchLiveScreen(d.currentRoute())
	}
}

func (d *DesktopApp) defaultDesktopPasskeyLabel() string {
	const maxLabelRunes = 60
	var base string
	if d.machine != nil {
		d.machine.mu.RLock()
		base = strings.TrimSpace(d.machine.status.MachineName)
		d.machine.mu.RUnlock()
	}
	if base == "" {
		if host, err := os.Hostname(); err == nil {
			base = strings.TrimSuffix(strings.TrimSpace(host), ".local")
		}
	}
	if base == "" {
		return "Mixtape Desktop"
	}
	label := base + " (Desktop)"
	if utf8.RuneCountInString(label) <= maxLabelRunes {
		return label
	}
	var b strings.Builder
	count := 0
	for _, r := range label {
		if count >= maxLabelRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}

func (d *DesktopApp) lockEdits() {
	if d.hub == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(d.ctx, 15*time.Second)
		defer cancel()
		res, err := d.hub.PostAction(ctx, ActionRequest{Action: "lock_edit"})
		if err != nil {
			d.setToast(err.Error(), true)
			return
		}
		d.mu.Lock()
		d.screen.Shell.Auth = res.Auth
		d.screenSeq++
		d.mu.Unlock()
		d.setToast("Editing locked.", false)
		d.invalidate()
	}()
}

func (d *DesktopApp) openSendReviewModal(summary, reviewURL string) {
	if d.hub == nil {
		d.setToast("Connect to your Hub to review and sign updates.", true)
		return
	}
	safeURL, err := d.hub.validateSameOriginSendReviewURL(reviewURL)
	if err != nil {
		d.setToast(err.Error(), true)
		return
	}
	if strings.TrimSpace(summary) == "" {
		summary = "Signing and sending this update requires your passkey. Review and sign it in your browser."
	}
	d.mu.Lock()
	oldPoll, oldPending := d.takeAndResetAuthModalLocked()
	d.bumpAuthGenLocked()
	d.modalMode = authModalSendReview
	d.modalTitle = "SIGN UPDATE WITH PASSKEY"
	d.modalBody = summary
	d.modalURL = safeURL
	d.mu.Unlock()
	if oldPoll != nil {
		oldPoll()
	}
	oldPending.cancel()
	d.invalidate()
}

func (d *DesktopApp) openExternalURL(raw string) error {
	if d != nil && d.openExternalFn != nil {
		return d.openExternalFn(raw)
	}
	return OpenExternalURL(raw)
}

func (d *DesktopApp) executeMutation(act coreui.Action, secretField string, secretBytes []byte, grant string) {
	if d.hub == nil {
		clear(secretBytes)
		d.setToast("Connect to your Hub to save changes.", true)
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(d.ctx, 20*time.Second)
		defer cancel()

		res, err := d.hub.PostAction(ctx, ActionRequest{
			Action:      act.ID,
			Target:      act.Target,
			Grant:       grant,
			Payload:     act.Payload,
			SecretField: secretField,
			SecretBytes: secretBytes,
		})
		if err != nil {
			var delErr *DelegationRequiredError
			if errors.As(err, &delErr) {
				clear(secretBytes)
				d.startDelegationFlow(delErr.Error())
				return
			}
			var pkErr *PasskeyRequiredError
			if errors.As(err, &pkErr) {
				if pkErr.SendReviewURL != "" {
					clear(secretBytes)
					d.openSendReviewModal(pkErr.Error(), pkErr.SendReviewURL)
					return
				}
				// Allow at most 1 automatic passkey-unlock retry. If a grant was already
				// supplied (including a cached grant from StartAppConfirm), refuse re-entering
				// startUnlockFlow so a rejected or mismatched grant never loops.
				if grant != "" {
					clear(secretBytes)
					d.setToast(pkErr.Error(), true)
					return
				}
				d.startUnlockFlow(pkErr.Action, pkErr.Summary, &pendingMutation{
					act:         act,
					secretField: secretField,
					secretBytes: secretBytes,
				})
				return
			}
			clear(secretBytes)
			if errors.Is(err, ErrSignInRequired) {
				d.startSignInFlow(d.currentRoute())
				return
			}
			d.setToast(err.Error(), true)
			return
		}
		clear(secretBytes)
		if res.Message != "" {
			d.setToast(res.Message, false)
		}
		if res.Redirect != "" && coreui.IsSafeRoute(res.Redirect) {
			d.navigate(res.Redirect)
			return
		}
		d.fetchLiveScreen(d.currentRoute())
	}()
}

func (d *DesktopApp) closeAuthModal() {
	d.mu.Lock()
	d.bumpAuthGenLocked()
	oldPoll, oldPending := d.takeAndResetAuthModalLocked()
	d.mu.Unlock()
	if oldPoll != nil {
		oldPoll()
	}
	oldPending.cancel()
	d.invalidate()
}

func (d *DesktopApp) closeAuthModalIfGen(gen uint64) bool {
	d.mu.Lock()
	if !d.isAuthGenLocked(gen) {
		d.mu.Unlock()
		return false
	}
	d.bumpAuthGenLocked()
	oldPoll, oldPending := d.takeAndResetAuthModalLocked()
	d.mu.Unlock()
	if oldPoll != nil {
		oldPoll()
	}
	oldPending.cancel()
	d.invalidate()
	return true
}

func (d *DesktopApp) currentRoute() string {
	d.mu.RLock()
	r := d.route
	d.mu.RUnlock()
	return r
}

func (d *DesktopApp) setToast(msg string, isErr bool) {
	d.mu.Lock()
	d.toastText = msg
	d.toastIsErr = isErr
	d.toastUntil = time.Now().Add(5 * time.Second)
	d.mu.Unlock()
	d.invalidate()
}

func (d *DesktopApp) eventLoop(w *app.Window) error {
	var (
		ops          op.Ops
		trimmedMetal bool
		wasFocused   bool
	)
	for {
		switch e := w.Event().(type) {
		case app.DestroyEvent:
			d.closeAuthModal()
			return e.Err
		case app.ConfigEvent:
			if e.Config.Focused && !wasFocused {
				d.refreshSystemThemeAsync()
			}
			wasFocused = e.Config.Focused
		case app.FrameEvent:
			gtx := app.NewContext(&ops, e)
			d.layoutFrame(gtx)
			e.Frame(gtx.Ops)
			if !trimmedMetal {
				trimmedMetal = true
				trimMetalDrawables()
			}
		}
	}
}

func (d *DesktopApp) layoutFrame(gtx layout.Context) {
	th := d.activeTheme()

	// Global keyboard shortcuts: Cmd/Ctrl+K (search), Cmd/Ctrl+R (reload).
	for {
		ev, ok := gtx.Event(
			key.Filter{Name: "K", Required: key.ModShortcut},
			key.Filter{Name: "R", Required: key.ModShortcut},
		)
		if !ok {
			break
		}
		ke, isKey := ev.(key.Event)
		if !isKey || ke.State != key.Press {
			continue
		}
		switch ke.Name {
		case "K":
			d.renderer.FocusSearch(gtx)
		case "R":
			cur := d.currentRoute()
			if cur == policy.ThisMachinePath {
				d.machine.Refresh()
			} else {
				d.fetchLiveScreen(cur)
			}
		}
	}

	d.mu.RLock()
	curRoute := d.route
	scr := d.screen
	screenSeq := d.screenSeq
	hasScreen := d.hasScreen
	offline := d.offline
	modalMode := d.modalMode
	toast := d.toastText
	toastErr := d.toastIsErr
	toastActive := toast != "" && time.Now().Before(d.toastUntil)
	d.mu.RUnlock()

	if modalMode != authModalNone {
		for {
			ev, ok := gtx.Event(key.Filter{Name: key.NameEscape})
			if !ok {
				break
			}
			if ke, isKey := ev.(key.Event); isKey && ke.State == key.Press {
				d.closeAuthModal()
				modalMode = authModalNone
			}
		}
	}

	// Dedicated rail-free Tactile Studio pairing frame for ModeMain / unpaired onboarding.
	if d.cfg.WindowMode == policy.ModeMain {
		d.layoutUnpairedFrame(gtx, th)
		return
	}

	// Sync ChromeState from active Screen & Desktop updater.
	d.chrome.ActiveSection = navSectionForRoute(curRoute)
	d.mu.RLock()
	d.chrome.ThemeMode = d.themeMode
	d.mu.RUnlock()
	d.chrome.UpdateAvailable = d.machine.UpdatePillLabel()
	if offline || scr.Shell.Auth.Offline {
		d.chrome.Sync = SyncStatus{Tone: LEDMuted, Label: "Offline"}
	} else {
		d.chrome.Sync = syncStatusFromCore(scr.Shell.Auth)
	}

	var navItems []NavItem
	if len(scr.Shell.Nav) > 0 {
		navItems = NavItemsFromShell(scr.Shell)
	} else {
		navItems = DefaultNavItems(0, 0, 0, 0, 0, 0, 0)
	}

	var onSignOut func()
	if d.hub != nil {
		onSignOut = d.signOut
	}
	chromeCB := ChromeCallbacks{
		OnSelectSection: func(sec NavSection) {
			d.navigate(routeForNavSection(sec))
		},
		OnUpdate: func() {
			d.machine.TriggerSidebarUpdate()
		},
		OnSignOut:   onSignOut,
		OnThemeMode: d.setThemeMode,
	}

	d.renderer.ScreenSeq = screenSeq

	layout.Stack{}.Layout(gtx,
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			return LayoutAppChrome(gtx, th, &d.chrome, navItems, chromeCB, func(gtx layout.Context) layout.Dimensions {
				return layout.Stack{Alignment: layout.SE}.Layout(gtx,
					layout.Expanded(func(gtx layout.Context) layout.Dimensions {
						if curRoute == policy.ThisMachinePath || d.cfg.WindowMode == policy.ModeMain {
							return d.machine.Layout(gtx, th)
						}
						if !hasScreen {
							return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								return th.StatusLED(gtx, LEDAccent, "Loading Mixtape…")
							})
						}
						return d.renderer.Layout(gtx, th, scr, ScreenCallbacks{
							OnNavigate: d.navigate,
							OnSearch: func(q string) {
								base := stripRouteQuery(curRoute)
								if q == "" {
									d.navigate(base)
								} else {
									d.navigate(base + "?q=" + url.QueryEscape(q))
								}
							},
							OnOpenExternal: func(raw string) {
								if err := d.openExternalURL(raw); err != nil {
									d.setToast(err.Error(), true)
								}
							},
							OnBoardReply: func(machineID, threadID, msg string) {
								d.executeMutation(coreui.Action{
									ID:     "board_reply",
									Kind:   coreui.ActionMutate,
									Target: threadID,
									Payload: map[string]string{
										"machine_id": machineID,
										"thread_id":  threadID,
										"message":    msg,
									},
								}, "", nil, "")
							},
							IsTipDismissed: d.isTipDismissed,
							OnDismissTip:   d.dismissTip,
							OnToast: func(msg string) {
								d.setToast(msg, false)
							},
							OnAction: func(act coreui.Action, secretField string, secretBytes []byte) {
								if act.Kind == coreui.ActionUnlockEdit {
									clear(secretBytes)
									d.startUnlockFlow("unlock_edit", "", nil)
									return
								}
								if act.Kind == coreui.ActionLockEdit {
									clear(secretBytes)
									d.lockEdits()
									return
								}
								if act.ID == "desktop_passkey_enrol" {
									clear(secretBytes)
									d.startDesktopPasskeyEnrol()
									return
								}
								if act.ConfirmText != "" {
									cp := act
									d.mu.Lock()
									oldPoll, oldPending := d.takeAndResetAuthModalLocked()
									d.bumpAuthGenLocked()
									d.modalMode = authModalConfirmAction
									d.modalTitle = strings.ToUpper(act.Label)
									d.modalBody = act.ConfirmText
									d.confirmAct = &cp
									d.confirmSecF = secretField
									d.confirmSecB = secretBytes
									d.mu.Unlock()
									if oldPoll != nil {
										oldPoll()
									}
									oldPending.cancel()
									d.invalidate()
									return
								}
								d.executeMutation(act, secretField, secretBytes, "")
							},
						})
					}),
					layout.Stacked(func(gtx layout.Context) layout.Dimensions {
						if !toastActive {
							return layout.Dimensions{}
						}
						return layout.Inset{Bottom: unit.Dp(20), Right: unit.Dp(20)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							tone := LEDLive
							if toastErr {
								tone = LEDProblem
							}
							return SectionCard{}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
								return th.StatusLED(gtx, tone, toast)
							})
						})
					}),
				)
			})
		}),
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			if modalMode == authModalNone {
				return layout.Dimensions{}
			}
			return d.layoutAuthModal(gtx, th)
		}),
	)
}

func (d *DesktopApp) layoutUnpairedFrame(gtx layout.Context, th *Theme) layout.Dimensions {
	d.mu.RLock()
	mode := d.themeMode
	d.mu.RUnlock()

	themeOrder := [3]ThemeMode{ThemeSystem, ThemeLight, ThemeDark}
	for i, m := range themeOrder {
		if d.unpairedThemeClicks[i].Clicked(gtx) && mode != m {
			d.setThemeMode(m)
			mode = m
		}
	}

	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(DrawTopBrandTrim),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			th.DrawGroundWithGrain(gtx, gtx.Constraints.Max)
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				// Top header: Cassette emblem + MIXTAPE wordmark on left, compact icon theme switch on right.
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Inset{
						Top:    unit.Dp(18),
						Bottom: unit.Dp(12),
						Left:   unit.Dp(26),
						Right:  unit.Dp(26),
					}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return DrawCassetteMark(gtx, unit.Dp(28))
							}),
							layout.Rigid(layout.Spacer{Width: unit.Dp(10)}.Layout),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return th.Text(gtx, FontDisplay(), unit.Sp(18), th.Palette.BrandInk, "MIXTAPE")
							}),
							layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
								return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 0)}
							}),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								gtx.Constraints.Max.X = gtx.Dp(unit.Dp(114))
								return layoutThemeIconSwitch(gtx, th, mode, &d.unpairedThemeClicks, unit.Dp(32))
							}),
						)
					})
				}),
				// Centered constrained pairing sheet (~540dp wide).
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					return d.machine.LayoutUnpaired(gtx, th)
				}),
			)
		}),
	)
}

func (d *DesktopApp) layoutAuthModal(gtx layout.Context, th *Theme) layout.Dimensions {
	d.mu.RLock()
	mode := d.modalMode
	isActionConfirm := d.modalIsActionConfirm
	confirmAction := d.modalConfirmAction
	title := d.modalTitle
	body := d.modalBody
	code := d.modalCode
	approveURL := d.modalURL
	busy := d.modalBusy
	errMsg := d.modalErr
	d.mu.RUnlock()

	if d.modalCancelBtn.Clicked(gtx) {
		d.closeAuthModal()
		return layout.Dimensions{}
	}

	if d.modalReopenBtn.Clicked(gtx) && approveURL != "" {
		if openErr := d.openExternalURL(approveURL); openErr != nil {
			d.mu.Lock()
			d.modalErr = openErr.Error()
			d.mu.Unlock()
			d.invalidate()
		}
	}

	if !busy && d.modalPrimaryBtn.Clicked(gtx) {
		switch mode {
		case authModalNone, authModalEnrol:
			// Closed or progress-only enrollment modal; no primary click action.
		case authModalSignIn:
			if approveURL != "" {
				if openErr := d.openExternalURL(approveURL); openErr != nil {
					d.mu.Lock()
					d.modalErr = openErr.Error()
					d.mu.Unlock()
					d.invalidate()
				}
			} else {
				d.startSignInFlow(d.currentRoute())
			}
		case authModalUnlock:
			if approveURL != "" {
				if openErr := d.openExternalURL(approveURL); openErr != nil {
					d.mu.Lock()
					d.modalErr = openErr.Error()
					d.mu.Unlock()
					d.invalidate()
				}
			} else {
				d.retryAuthModalUnlock(confirmAction, isActionConfirm, body)
			}
		case authModalDelegation:
			d.startDelegationFlow(body)
		case authModalSendReview:
			if approveURL != "" {
				if err := d.openExternalURL(approveURL); err != nil {
					d.mu.Lock()
					d.modalErr = err.Error()
					d.mu.Unlock()
					d.invalidate()
				} else {
					d.closeAuthModal()
					d.setToast("Opened Send review in your browser.", false)
					return layout.Dimensions{}
				}
			}
		case authModalConfirmAction:
			d.mu.Lock()
			act := d.confirmAct
			sf := d.confirmSecF
			sb := d.confirmSecB
			d.confirmAct = nil
			d.confirmSecF = ""
			d.confirmSecB = nil
			d.modalMode = authModalNone
			d.mu.Unlock()
			if act != nil {
				d.executeMutation(*act, sf, sb, "")
			}
			return layout.Dimensions{}
		}
	}

	return Modal(gtx, th, unit.Dp(430), func(gtx layout.Context) layout.Dimensions {
		primaryLabel, cancelLabel, primaryVariant := authModalButtonLabels(mode, isActionConfirm, approveURL)

		return layout.Inset{Top: unit.Dp(6), Bottom: unit.Dp(4), Left: unit.Dp(4), Right: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			var rows []layout.FlexChild
			rows = append(rows,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return DrawCassetteMark(gtx, unit.Dp(30))
						}),
						layout.Rigid(layout.Spacer{Width: unit.Dp(10)}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return th.Text(gtx, FontDisplay(), unit.Sp(17), th.Palette.BrandInk, title)
						}),
					)
				}),
				layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUI(), unit.Sp(13), th.Palette.InkSoft, body)
				}),
			)
			if busy {
				rows = append(rows,
					layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return th.StatusLED(gtx, LEDAccent, "Contacting Hub…")
					}),
				)
			}
			if code != "" {
				rows = append(rows,
					layout.Rigid(layout.Spacer{Height: unit.Dp(14)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layoutVerificationCodeRow(gtx, th, code)
					}),
				)
			}
			if errMsg != "" {
				rows = append(rows,
					layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontUIMedium(), unit.Sp(12.5), th.Palette.Problem, errMsg)
					}),
				)
			}
			rows = append(rows,
				layout.Rigid(layout.Spacer{Height: unit.Dp(16)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
						layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
							return HardwareButton{
								Label:   primaryLabel,
								Variant: primaryVariant,
								Icon:    IconUnlock,
								Fill:    true,
							}.Layout(gtx, th, &d.modalPrimaryBtn)
						}),
						layout.Rigid(layout.Spacer{Width: unit.Dp(10)}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return HardwareButton{
								Label:   cancelLabel,
								Variant: ButtonSecondary,
							}.Layout(gtx, th, &d.modalCancelBtn)
						}),
					)
				}),
			)
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
		})
	})
}

func authModalButtonLabels(mode authModalMode, isActionConfirm bool, approveURL string) (primaryLabel, cancelLabel string, primaryVariant ButtonVariant) {
	primaryLabel = "Open in browser"
	cancelLabel = "Cancel"
	primaryVariant = ButtonPrimary
	switch mode {
	case authModalNone:
		// No modal open; return defaults.
	case authModalSignIn:
		cancelLabel = "Continue offline"
		if approveURL == "" {
			primaryLabel = "Sign in with passkey"
		}
	case authModalUnlock:
		if isActionConfirm {
			cancelLabel = "Cancel"
			if approveURL == "" {
				primaryLabel = "Try again"
			}
		} else {
			cancelLabel = "Stay read-only"
			if approveURL == "" {
				primaryLabel = "Unlock with passkey"
			}
		}
	case authModalSendReview:
		primaryLabel = "Review & sign in browser"
		cancelLabel = "Cancel"
	case authModalDelegation:
		primaryLabel = "Try again"
		cancelLabel = "Cancel"
	case authModalEnrol:
		primaryLabel = "Enrolling…"
		cancelLabel = "Cancel"
	case authModalConfirmAction:
		primaryLabel = "Confirm"
		primaryVariant = ButtonDanger
	}
	return primaryLabel, cancelLabel, primaryVariant
}

func (d *DesktopApp) retryAuthModalUnlock(confirmAction string, isActionConfirm bool, body string) {
	if confirmAction == "enrol" {
		d.closeAuthModal()
		d.startDesktopPasskeyEnrol()
		return
	}
	retryAction := "unlock_edit"
	if isActionConfirm && confirmAction != "" {
		retryAction = confirmAction
	}
	d.mu.Lock()
	pend := d.pending
	d.pending = nil
	d.mu.Unlock()
	d.startUnlockFlow(retryAction, body, pend)
}

func layoutVerificationCodeRow(gtx layout.Context, th *Theme, code string) layout.Dimensions {
	formatted := strings.ReplaceAll(code, " ", " · ")
	return SectionCard{NoPad: true}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
		return layout.Inset{Top: unit.Dp(10), Bottom: unit.Dp(10), Left: unit.Dp(12), Right: unit.Dp(12)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return th.StatusLED(gtx, LEDAccent, "Verification code")
				}),
				layout.Rigid(layout.Spacer{Width: unit.Dp(12)}.Layout),
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 0)}
				}),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontMonoMedium(), unit.Sp(16), th.Palette.Ink, formatted)
				}),
			)
		})
	})
}

func normalizeDesktopRoute(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "/"
	}
	if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
		if rel := extractRouteFromURL(trimmed); rel != "" {
			return rel
		}
		return "/"
	}
	if norm, ok := coreui.NormalizeRoute(trimmed); ok {
		return norm
	}
	return "/"
}

func extractRouteFromURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	p := u.Path
	if p == "" {
		p = "/"
	}
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	if norm, ok := coreui.NormalizeRoute(p); ok {
		return norm
	}
	return ""
}

func stripRouteQuery(route string) string {
	if idx := strings.IndexAny(route, "?#"); idx >= 0 {
		return route[:idx]
	}
	return route
}

func navSectionForRoute(route string) NavSection {
	if meta, ok := coreui.RouteByPath(route); ok {
		return NavSection(meta.ID)
	}
	return NavHome
}

func routeForNavSection(sec NavSection) string {
	for _, r := range coreui.CanonicalRoutes {
		if NavSection(r.ID) == sec {
			return r.Path
		}
	}
	return "/"
}

func syncStatusFromCore(a coreui.AuthState) SyncStatus {
	lbl := a.SyncLabel
	switch a.SyncState {
	case coreui.SyncSyncing:
		if lbl == "" {
			lbl = "Syncing…"
		}
		return SyncStatus{Tone: LEDAccent, Label: lbl}
	case coreui.SyncPaused:
		if lbl == "" {
			lbl = "Paused"
		}
		return SyncStatus{Tone: LEDWarn, Label: lbl}
	case coreui.SyncOffline:
		if lbl == "" {
			lbl = "Offline"
		}
		return SyncStatus{Tone: LEDMuted, Label: lbl}
	case coreui.SyncAttention:
		if lbl == "" {
			lbl = "Needs attention"
		}
		return SyncStatus{Tone: LEDWarn, Label: lbl}
	default:
		if lbl == "" {
			lbl = "Synced"
		}
		return SyncStatus{Tone: LEDLive, Label: lbl}
	}
}

func formatUnlockRemaining(untilUnix int64) string {
	if untilUnix <= 0 {
		return "Edits unlocked"
	}
	rem := time.Until(time.Unix(untilUnix, 0))
	if rem <= 0 {
		return "Edits unlocked"
	}
	if rem >= time.Hour {
		return fmt.Sprintf("Edits unlocked · %dh", int(rem.Hours()))
	}
	return fmt.Sprintf("Edits unlocked · %dm", max(int(rem.Minutes()), 1))
}
