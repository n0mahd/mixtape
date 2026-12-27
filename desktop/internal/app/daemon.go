//go:build unix

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"

	"github.com/n0mahd/mixtape/desktop/internal/control"
	"github.com/n0mahd/mixtape/desktop/internal/ipc"
	"github.com/n0mahd/mixtape/desktop/internal/passkey"
	"github.com/n0mahd/mixtape/desktop/internal/policy"
	"github.com/n0mahd/mixtape/desktop/internal/tray"
	"github.com/n0mahd/mixtape/desktop/internal/updater"
)

const (
	pairLimit   = 60 * time.Second
	runLimit    = 300 * time.Second
	statusLimit = 120 * time.Second

	defaultStatusCacheTTL = 2500 * time.Millisecond
	statusQueryTimeout    = queryTimeout

	trayPollInterval          = 15 * time.Second
	trayIdlePollInterval      = 60 * time.Second
	nativePasskeyPromptOrigin = "http://127.0.0.1:1" // #nosec G101 -- synthetic loopback origin, not a credential
	nativeMainOrigin          = "http://127.0.0.1:2" // #nosec G101 -- synthetic loopback origin, not a credential
	updateInitialDelay        = 10 * time.Second
	updatePollInterval        = 6 * time.Hour
	localHubWatchPoll         = 1500 * time.Millisecond
	localHubWatchMax          = 30 * time.Minute
	localHubWatchMaxTries     = 3
	postPairGrace             = 10 * time.Second
	postPairPromptMaxWait     = 120 * time.Second
	postCeremonyDelegWait     = 8 * time.Second
	postCeremonySettle        = 1500 * time.Millisecond
	postPairPollInterval      = 500 * time.Millisecond
	postCeremonyPollIntvl     = 250 * time.Millisecond
	systemctlShowEnvTimeout   = 1 * time.Second
	maxUIShutdownStderrBytes  = 4096
)

var waylandSocketNameRe = regexp.MustCompile(`\Awayland-[0-9A-Za-z._-]{1,56}\z`)

// StartupPlanKind enumerates startup/reopen routing outcomes.
type StartupPlanKind int

// Standard startup routing plan kinds.
const (
	PlanPaired StartupPlanKind = iota + 1
	PlanUnpairedLocalHubReadyToPair
	PlanUnpairedLocalHubNeedsPasskey
	PlanUnpairedNoHub
)

// StartupPlan is the pure routing decision for startup, Dock reopen, and tray open.
type StartupPlan struct {
	Kind     StartupPlanKind
	Origin   string
	ClientID string
	LocalHub *LocalHubInfo
}

// PlanStartupState computes StartupPlan without performing any I/O.
func PlanStartupState(pairedOrigin, pairedClientID string, localHub *LocalHubInfo, localHubHasPasskey bool) StartupPlan {
	if pairedOrigin != "" {
		return StartupPlan{
			Kind:     PlanPaired,
			Origin:   pairedOrigin,
			ClientID: pairedClientID,
		}
	}
	if localHub != nil {
		cp := *localHub
		if localHubHasPasskey {
			return StartupPlan{Kind: PlanUnpairedLocalHubReadyToPair, LocalHub: &cp}
		}
		return StartupPlan{Kind: PlanUnpairedLocalHubNeedsPasskey, LocalHub: &cp}
	}
	return StartupPlan{Kind: PlanUnpairedNoHub}
}

// OpenPathActionKind routes `open <path>` from startup argv or the single-instance socket.
type OpenPathActionKind int

// Standard control-socket open path routing actions.
const (
	OpenActionThisMachine OpenPathActionKind = iota + 1
	OpenActionShowOrDefault
	OpenActionNavigatePath
)

// PlanOpenHubPath decides how to route a validated relative hub path.
func PlanOpenHubPath(path string) (OpenPathActionKind, string) {
	if path == policy.ThisMachinePath {
		return OpenActionThisMachine, path
	}
	if path == "/" {
		return OpenActionShowOrDefault, "/"
	}
	return OpenActionNavigatePath, path
}

// ShouldResetHub reports whether an unpaired machine should tear down an active hub window.
func ShouldResetHub(pairedHubURL, activeOrigin, localHubURL, localSetupOrigin string) bool {
	if pairedHubURL != "" {
		return false
	}
	active, ok := policy.ParseOriginString(activeOrigin)
	if !ok {
		return activeOrigin != ""
	}
	if localHubURL != "" {
		if l, lOK := policy.ParseOriginString(localHubURL); lOK && l == active {
			return false
		}
	}
	if localSetupOrigin != "" {
		if s, sOK := policy.ParseOriginString(localSetupOrigin); sOK && s == active {
			return false
		}
	}
	return true
}

// TrayUpdateLabel returns the dynamic label for the tray's updater item.
func TrayUpdateLabel(st updater.UpdateStatus) string {
	switch st.State {
	case updater.StateReadyToRestart:
		if st.LatestVersion != nil && strings.TrimSpace(*st.LatestVersion) != "" {
			return fmt.Sprintf("Restart to update (v%s)", updater.NormalizeVersionDisplay(*st.LatestVersion))
		}
		return "Restart to update"
	case updater.StateAvailable:
		if st.LatestVersion != nil && strings.TrimSpace(*st.LatestVersion) != "" {
			return fmt.Sprintf("Update available (v%s)", updater.NormalizeVersionDisplay(*st.LatestVersion))
		}
		return "Update available"
	case updater.StateChecking:
		return "Checking for updates…"
	case updater.StateDownloading:
		return "Downloading update…"
	case updater.StateInstalling:
		return "Installing update…"
	case updater.StateIdle, updater.StateUpToDate, updater.StateUnsupported, updater.StateError:
		return "Check for updates…"
	default:
		return "Check for updates…"
	}
}

// ComputeTrayMenuState computes the 9-item tray state from pairing, hub origin, syncing, and update status.
func ComputeTrayMenuState(summary TraySummary, hasHubOrigin, syncing bool, upd updater.UpdateStatus) tray.MenuState {
	syncLabel := "Sync now"
	if syncing {
		syncLabel = "Syncing…"
	}
	return tray.MenuState{
		StatusText:        summary.Headline,
		Tooltip:           Tooltip(summary.Headline, summary.MachineName, summary.HubHost),
		HomeEnabled:       summary.Paired,
		ReloadEnabled:     summary.Paired,
		HubBrowserEnabled: hasHubOrigin,
		SyncEnabled:       summary.Paired && !syncing,
		SyncLabel:         syncLabel,
		UpdatesLabel:      TrayUpdateLabel(upd),
	}
}

// PostPairWaitConfig parameterizes post-pair SignInSync settlement waits (for fast unit tests).
type PostPairWaitConfig struct {
	Grace            time.Duration
	PromptMax        time.Duration
	PostCeremonyWait time.Duration
	GracePoll        time.Duration
	PostPoll         time.Duration
	Settle           time.Duration
}

// DefaultPostPairWaitConfig matches desktop/src/app.rs DEFAULT_POST_PAIR_WAIT.
var DefaultPostPairWaitConfig = PostPairWaitConfig{
	Grace:            postPairGrace,
	PromptMax:        postPairPromptMaxWait,
	PostCeremonyWait: postCeremonyDelegWait,
	GracePoll:        postPairPollInterval,
	PostPoll:         postCeremonyPollIntvl,
	Settle:           postCeremonySettle,
}

// WaitForPostPairSettlement waits for SignInSync (delegation.json) and any in-flight passkey
// ceremony + POST /signin/finish round-trip to finish cleanly before refreshing the Hub UI.
func WaitForPostPairSettlement(cfg PostPairWaitConfig, hasDelegation, isBusy func() bool, sleep func(time.Duration)) bool {
	delegationSeen := false
	waitedOnCeremony := false
	for elapsed := time.Duration(0); elapsed < cfg.Grace; elapsed += cfg.GracePoll {
		if isBusy() {
			waitedOnCeremony = true
		}
		if hasDelegation() {
			delegationSeen = true
			break
		}
		sleep(cfg.GracePoll)
	}

	promptElapsed := time.Duration(0)
	for isBusy() && promptElapsed < cfg.PromptMax {
		waitedOnCeremony = true
		sleep(cfg.GracePoll)
		promptElapsed += cfg.GracePoll
	}
	if isBusy() {
		return false
	}

	if waitedOnCeremony && !delegationSeen {
		for postElapsed := time.Duration(0); postElapsed < cfg.PostCeremonyWait; {
			if isBusy() {
				for isBusy() && promptElapsed < cfg.PromptMax {
					sleep(cfg.GracePoll)
					promptElapsed += cfg.GracePoll
				}
				if isBusy() {
					return false
				}
				postElapsed = 0
				continue
			}
			if hasDelegation() {
				delegationSeen = true
				break
			}
			sleep(cfg.PostPoll)
			postElapsed += cfg.PostPoll
		}
	}

	if delegationSeen || waitedOnCeremony {
		sleep(cfg.Settle)
	}
	return !isBusy()
}

// PairResult mirrors desktop/src/app.rs PairResult.
type PairResult struct {
	Installed      *RunOutput `json:"installed"`
	Pair           RunOutput  `json:"pair"`
	FirstRun       *RunOutput `json:"first_run"`
	BackgroundSync *RunOutput `json:"background_sync"`
}

// Config configures the resident Mixtape Desktop daemon.
type Config struct {
	Home              string
	HubOriginOverride string
	ClientIDOverride  string
	UIBin             string
	IPCDir            string
	SocketPath        string
	RuntimeDir        string
	CookieDir         string
	DarkMode          bool
	LightMode         bool
	AutoCloseTestMS   int
	PendingPair       *policy.PairInput
	PasskeyStore      *passkey.Store
	Updater           *updater.Manager
	OnQuit            func()
	ReleaseControl    func()
	RebindControl     func() error
}

// Daemon is the resident Mixtape Desktop core (zero WebKit/GTK dependencies).
type Daemon struct {
	cfg           Config
	updater       *updater.Manager
	promptMgr     *passkey.PromptManager
	syncing       atomic.Bool
	watchActive   atomic.Bool
	healActive    atomic.Bool
	refreshActive atomic.Bool
	localPairing  atomic.Bool
	shuttingDown  atomic.Bool
	ceremonies    atomic.Int64

	passkeyMu    sync.Mutex
	passkeyStore *passkey.Store

	pairMu      sync.Mutex
	pendingPair *policy.PairInput
	setupOrigin string

	trayMu                 sync.Mutex
	trayHandle             tray.Handle
	hasLastTrayState       bool
	lastTrayState          tray.MenuState
	appliedSeen            bool
	hasApplied             bool
	lastApplied            uint64
	trayStatusHealthy      atomic.Bool
	trayActivePollInterval time.Duration
	trayIdlePollInterval   time.Duration
	trayWakeCh             chan struct{}
	trayReschedCh          chan struct{}

	childMu        sync.Mutex
	activeCmd      *exec.Cmd
	stoppingCmd    *exec.Cmd
	activeIPC      *ipc.Server
	activeMode     policy.WindowMode
	activeOrigin   string
	activeClientID string

	displayEnvMu       sync.Mutex
	displayEnv         map[string]string
	systemctlShowEnvFn func(ctx context.Context) (string, error)
	baseEnvFn          func() []string
	stderrLogMu        sync.Mutex
	stderrLog          io.Writer

	statusMu            sync.Mutex
	statusCache         Status
	statusCacheAt       time.Time
	statusCacheSyncing  bool
	statusCacheValid    bool
	statusGen           uint64
	statusCacheTTL      time.Duration
	statusTimeout       time.Duration
	nowFn               func() time.Time
	mxtpBinFn           func() string
	queryMxtpFn         func(ctx context.Context, bin string) (MachineStatus, bool)
	queryHerdrFn        func(ctx context.Context, bin string) *HerdrOverlayStatus
	checkServicesFn     func(ctx context.Context, home string) Services
	openExternalURLFn   func(rawURL string) error
	firstRunSetupPathFn func(home string) (string, string, error)
}

// NewDaemon initializes a Daemon with its updater manager and isolated PIN prompt manager.
func NewDaemon(cfg Config) *Daemon {
	upd := cfg.Updater
	if upd == nil {
		upd = updater.NewManager(cfg.Home)
	}
	d := &Daemon{
		cfg:                    cfg,
		updater:                upd,
		promptMgr:              passkey.NewPromptManager(),
		passkeyStore:           cfg.PasskeyStore,
		pendingPair:            cfg.PendingPair,
		trayActivePollInterval: trayPollInterval,
		trayIdlePollInterval:   trayIdlePollInterval,
		trayWakeCh:             make(chan struct{}, 1),
		trayReschedCh:          make(chan struct{}, 1),
		statusCacheTTL:         defaultStatusCacheTTL,
		statusTimeout:          statusQueryTimeout,
		nowFn:                  time.Now,
		queryMxtpFn:            QueryMxtpContext,
		queryHerdrFn:           QueryHerdrOverlayContext,
		checkServicesFn:        CheckServicesContext,
		openExternalURLFn:      OpenBrowser,
		firstRunSetupPathFn:    FirstRunSetupPath,
		systemctlShowEnvFn:     querySystemctlShowEnvironment,
		baseEnvFn:              os.Environ,
		stderrLog:              os.Stderr,
	}
	d.mxtpBinFn = func() string { return FindTool(d.cfg.Home, "mxtp") }
	return d
}

// SetTray attaches the active system tray Handle and performs an initial menu refresh.
func (d *Daemon) SetTray(h tray.Handle) {
	d.trayMu.Lock()
	d.trayHandle = h
	d.hasLastTrayState = false
	d.lastTrayState = tray.MenuState{}
	d.trayMu.Unlock()
	d.RefreshTray()
}

// Updater returns the Daemon's UpdaterManager.
func (d *Daemon) Updater() *updater.Manager {
	return d.updater
}

// PromptManager returns the Daemon's isolated PIN PromptManager.
func (d *Daemon) PromptManager() *passkey.PromptManager {
	return d.promptMgr
}

func (d *Daemon) getPasskeyStore() (*passkey.Store, error) {
	d.passkeyMu.Lock()
	defer d.passkeyMu.Unlock()
	if d.passkeyStore != nil {
		return d.passkeyStore, nil
	}
	st, err := passkey.OpenDefault()
	if err != nil {
		return nil, err
	}
	d.passkeyStore = st
	return st, nil
}

func (d *Daemon) isPasskeyBusy() bool {
	return d.ceremonies.Load() > 0 || d.promptMgr.IsActive()
}

func (d *Daemon) localSetupOrigin() string {
	d.pairMu.Lock()
	defer d.pairMu.Unlock()
	return d.setupOrigin
}

func (d *Daemon) setLocalSetupOrigin(origin string) {
	d.pairMu.Lock()
	d.setupOrigin = origin
	d.pairMu.Unlock()
}

func (d *Daemon) pairingSnapshot() PairingSnapshot {
	snap := ReadPairingSnapshot(d.cfg.Home)
	if !snap.Paired() && d.cfg.HubOriginOverride != "" {
		return PairingSnapshot{
			Pairing: &PairingConfig{
				Hub:      d.cfg.HubOriginOverride,
				ClientID: d.cfg.ClientIDOverride,
				Machine:  "this-machine",
			},
		}
	}
	return snap
}

func (d *Daemon) localHubURL() string {
	if info, ok := LocalHubInfoAt(d.cfg.Home); ok {
		return info.Origin
	}
	return ""
}

// StartupPlan computes what Mixtape Desktop should display right now.
func (d *Daemon) StartupPlan() StartupPlan {
	snap := d.pairingSnapshot()
	pairedOrigin := snap.HubURL()
	pairedClientID := snap.ClientID()
	var localHub *LocalHubInfo
	hasPasskey := false
	if pairedOrigin == "" {
		if info, ok := LocalHubInfoAt(d.cfg.Home); ok {
			localHub = &info
			hasPasskey = LocalHubHasPasskey(info.StateRoot, info.StateDir)
		}
	}
	return PlanStartupState(pairedOrigin, pairedClientID, localHub, hasPasskey)
}

func (d *Daemon) mxtpBin() string {
	if d.mxtpBinFn != nil {
		return d.mxtpBinFn()
	}
	return FindTool(d.cfg.Home, "mxtp")
}

func (d *Daemon) invalidateStatusCache() {
	d.statusMu.Lock()
	d.statusGen++
	d.statusCacheValid = false
	d.statusMu.Unlock()
}

func (d *Daemon) traySummary(syncing bool) TraySummary {
	if bin := d.mxtpBin(); bin != "" && d.cfg.HubOriginOverride == "" {
		timeout := d.statusTimeout
		if timeout <= 0 {
			timeout = statusQueryTimeout
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		machine, ok := d.queryMxtpFn(ctx, bin)
		cancel()
		if ok {
			return TraySummaryFromMachine(machine, syncing)
		}
	}
	summary := d.pairingSnapshot().TraySummary(syncing)
	if summary.AppliedUpdate == nil && d.cfg.Home != "" {
		summary.AppliedUpdate = readAppliedUpdateFromState(d.cfg.Home)
	}
	return summary
}

// Status computes the full Status JSON response (never contains any token).
// Results are cached for defaultStatusCacheTTL (2.5s) and immediately invalidated on any
// mutating IPC; cache misses run QueryMxtp, QueryHerdrOverlay, and CheckServices concurrently
// under a bounded context timeout.
func (d *Daemon) Status() Status {
	syncing := d.syncing.Load()
	now := d.nowFn()

	d.statusMu.Lock()
	if d.statusCacheValid && d.statusCacheSyncing == syncing && now.Sub(d.statusCacheAt) < d.statusCacheTTL {
		cached := d.statusCache
		d.statusMu.Unlock()
		return cached
	}
	gen := d.statusGen
	timeout := d.statusTimeout
	d.statusMu.Unlock()

	if timeout <= 0 {
		timeout = statusQueryTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	bin := d.mxtpBin()

	var (
		svcs        Services
		herdr       *HerdrOverlayStatus
		machine     MachineStatus
		machineOK   bool
		linuxHelper *LinuxPasskeyHelperStatus
	)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		svcs = d.checkServicesFn(ctx, d.cfg.Home)
	}()

	if bin != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			herdr = d.queryHerdrFn(ctx, bin)
		}()
	}

	if bin != "" && d.cfg.HubOriginOverride == "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			machine, machineOK = d.queryMxtpFn(ctx, bin)
		}()
	}

	installed := passkey.IsHelperInstalled()
	canInstall := passkey.CanInstallLinuxHelper()
	if installed || canInstall {
		linuxHelper = &LinuxPasskeyHelperStatus{Installed: installed, CanInstall: canInstall}
	}

	wg.Wait()

	var st Status
	if machineOK {
		st = StatusFromMachine(machine, true, syncing, svcs, herdr, linuxHelper)
	} else {
		snap := d.pairingSnapshot()
		var version string
		if bin != "" {
			if out, ok := RunStdoutContext(ctx, bin, []string{"--version"}); ok {
				version = strings.TrimSpace(out)
			}
		}
		st = snap.FallbackStatus(syncing, DetectAgents(d.cfg.Home), version, bin != "", svcs, herdr, linuxHelper)
	}

	d.statusMu.Lock()
	if d.statusGen == gen {
		d.statusCache = st
		d.statusCacheAt = d.nowFn()
		d.statusCacheSyncing = syncing
		d.statusCacheValid = true
	}
	d.statusMu.Unlock()

	return st
}

func (d *Daemon) runMxtp(args []string, limit time.Duration) RunOutput {
	bin := d.mxtpBin()
	if bin == "" {
		return FailedOutput("mxtp isn't installed for this login. Run the hub's install command in a terminal first.")
	}
	tok := d.pairingSnapshot().TokenValue()
	out := Run(bin, args, limit, []string{tok})
	afterTok := d.pairingSnapshot().TokenValue()
	if afterTok != "" && afterTok != tok {
		out.Text = Clean(out.Text, []string{afterTok})
	}
	return out
}

// RefreshTray updates the 9-item system tray menu state when anything changed,
// and emits ipc.EventLocalSynced whenever applied_update changes.
func (d *Daemon) RefreshTray() {
	syncing := d.syncing.Load()
	summary := d.traySummary(syncing)
	healthyIdle := !syncing && (summary.LED == LEDSynced || summary.LED == LEDNotPaired)
	if prev := d.trayStatusHealthy.Swap(healthyIdle); prev != healthyIdle {
		d.rescheduleTrayPoller()
	}

	hubOrigin := summary.HubURL
	if hubOrigin == "" {
		hubOrigin = d.localHubURL()
	}
	d.resetHubIfUnpaired(summary.HubURL)

	if d.observeAppliedUpdate(summary.AppliedUpdate) {
		d.emitLocalSynced()
	}

	upd := d.updater.Status()
	menuState := ComputeTrayMenuState(summary, hubOrigin != "", syncing, upd)

	d.trayMu.Lock()
	h := d.trayHandle
	if h == nil || (d.hasLastTrayState && d.lastTrayState == menuState) {
		d.trayMu.Unlock()
		return
	}
	d.lastTrayState = menuState
	d.hasLastTrayState = true
	d.trayMu.Unlock()

	h.Update(menuState)
}

func (d *Daemon) hasOpenUIWindow() bool {
	d.childMu.Lock()
	open := d.activeCmd != nil || d.activeIPC != nil
	d.childMu.Unlock()
	return open
}

func (d *Daemon) nextTrayPollInterval() time.Duration {
	active := d.trayActivePollInterval
	if active <= 0 {
		active = trayPollInterval
	}
	idle := d.trayIdlePollInterval
	if idle <= 0 {
		idle = trayIdlePollInterval
	}
	if !d.hasOpenUIWindow() &&
		d.trayStatusHealthy.Load() &&
		!d.syncing.Load() &&
		!d.localPairing.Load() &&
		!d.watchActive.Load() &&
		!d.healActive.Load() {
		return idle
	}
	return active
}

// TriggerTrayRefresh wakes the background tray poller to run an immediate RefreshTray
// and re-arm its interval (used on window open and tray actions).
func (d *Daemon) TriggerTrayRefresh() {
	if d == nil || d.trayWakeCh == nil {
		return
	}
	select {
	case d.trayWakeCh <- struct{}{}:
	default:
	}
}

func (d *Daemon) rescheduleTrayPoller() {
	if d == nil || d.trayReschedCh == nil {
		return
	}
	select {
	case d.trayReschedCh <- struct{}{}:
	default:
	}
}

func (d *Daemon) observeAppliedUpdate(cur *uint64) bool {
	hasCur := cur != nil
	var curVal uint64
	if hasCur {
		curVal = *cur
	}
	d.trayMu.Lock()
	defer d.trayMu.Unlock()
	if !d.appliedSeen {
		d.appliedSeen = true
		d.hasApplied = hasCur
		d.lastApplied = curVal
		return false
	}
	if d.hasApplied == hasCur && (!hasCur || d.lastApplied == curVal) {
		return false
	}
	d.hasApplied = hasCur
	d.lastApplied = curVal
	return true
}

func (d *Daemon) emitLocalSynced() {
	d.childMu.Lock()
	srv := d.activeIPC
	mode := d.activeMode
	d.childMu.Unlock()
	if srv != nil && mode == policy.ModeHub {
		srv.SendEvent(ipc.ControlEvent{Kind: ipc.EventLocalSynced})
	}
}

func (d *Daemon) notifyChanged() {
	d.invalidateStatusCache()
	d.RefreshTray()
	d.emitMainEvent("status-changed", nil)
}

func (d *Daemon) notifyUpdateChanged(st updater.UpdateStatus) {
	d.RefreshTray()
	raw, err := json.Marshal(st)
	if err != nil {
		return
	}
	d.childMu.Lock()
	srv := d.activeIPC
	mode := d.activeMode
	d.childMu.Unlock()
	if srv == nil {
		return
	}
	if mode == policy.ModeMain {
		srv.SendEvent(ipc.ControlEvent{Kind: ipc.EventMainEvent, Event: "update-status-changed", Payload: raw})
		return
	}
	if mode == policy.ModeHub {
		srv.SendEvent(ipc.ControlEvent{Kind: ipc.EventEvalUpdate, Payload: raw})
	}
}

func (d *Daemon) emitMainEvent(eventName string, payload any) {
	var raw json.RawMessage
	if payload != nil {
		b, err := json.Marshal(payload)
		if err == nil {
			raw = b
		}
	}
	d.childMu.Lock()
	srv := d.activeIPC
	mode := d.activeMode
	d.childMu.Unlock()
	if srv != nil && mode == policy.ModeMain {
		srv.SendEvent(ipc.ControlEvent{
			Kind:    ipc.EventMainEvent,
			Event:   eventName,
			Payload: raw,
		})
	}
}

func (d *Daemon) emitStep(eventName, step, state string) {
	d.emitMainEvent(eventName, map[string]string{"step": step, "state": state})
}

// StartPollers starts the adaptive tray poller (15s while a UI window is open or status is
// unhealthy/syncing, backing off to 60s when closed and healthy/idle) and the 6h quiet
// background update checker.
func (d *Daemon) StartPollers(ctx context.Context) {
	go func() {
		timer := time.NewTimer(d.nextTrayPollInterval())
		stopTimer := func() {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}
		defer stopTimer()

		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				d.RefreshTray()
				timer.Reset(d.nextTrayPollInterval())
			case <-d.trayWakeCh:
				stopTimer()
				d.RefreshTray()
				timer.Reset(d.nextTrayPollInterval())
			case <-d.trayReschedCh:
				stopTimer()
				timer.Reset(d.nextTrayPollInterval())
			}
		}
	}()

	if updater.IsBackgroundCheckDisabled() {
		return
	}
	go func() {
		initial := time.NewTimer(updateInitialDelay)
		defer initial.Stop()
		select {
		case <-ctx.Done():
			return
		case <-initial.C:
		}
		ticker := time.NewTicker(updatePollInterval)
		defer ticker.Stop()
		for {
			if _, chkErr := d.updater.CheckForUpdates(ctx, true, func(st updater.UpdateStatus) {
				d.notifyUpdateChanged(st)
			}); chkErr != nil {
				_ = chkErr
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

// HandleControlCommand routes a startup argv or single-instance Unix socket command.
func (d *Daemon) HandleControlCommand(cmd control.Command) {
	d.mergeDisplayEnv(cmd.DisplayEnv)
	switch cmd.Kind {
	case control.KindOpen:
		d.OpenHubPathOrDefault(cmd.Path)
	case control.KindPair:
		cp := cmd.Pair
		d.pairMu.Lock()
		d.pendingPair = &cp
		d.pairMu.Unlock()
		d.ShowMain("")
		d.emitMainEvent("prefill-pair", cp)
	}
}

// OpenHubPathOrDefault routes a validated relative hub path.
func (d *Daemon) OpenHubPathOrDefault(relPath string) {
	validPath, err := policy.ValidateOpenPath(relPath)
	if err != nil {
		validPath = "/"
	}
	action, targetPath := PlanOpenHubPath(validPath)
	switch action {
	case OpenActionThisMachine:
		d.ShowThisMachineSection("")
		return
	case OpenActionShowOrDefault:
		d.ShowMixtape()
		return
	case OpenActionNavigatePath:
	}

	plan := d.StartupPlan()
	switch plan.Kind {
	case PlanPaired:
		if d.preserveBusyHub(plan.Origin) {
			return
		}
		d.showHubPath(plan.Origin, plan.ClientID, targetPath, "")
	case PlanUnpairedLocalHubReadyToPair:
		d.spawnLocalHubHeal(*plan.LocalHub, true, targetPath, "")
	case PlanUnpairedLocalHubNeedsPasskey:
		d.spawnLocalHubHeal(*plan.LocalHub, false, "", "")
	case PlanUnpairedNoHub:
		d.resetHubIfUnpaired("")
		d.ShowMain("")
	}
}

// ShowMixtape shows the paired Hub (or heals a local Hub), falling back to local onboarding.
func (d *Daemon) ShowMixtape() {
	d.TriggerTrayRefresh()
	plan := d.StartupPlan()
	switch plan.Kind {
	case PlanPaired:
		if d.preserveBusyHub(plan.Origin) {
			return
		}
		// If already open on the same hub origin & client ID, focus in place!
		if d.focusExistingHub(plan.Origin, plan.ClientID) {
			return
		}
		d.showHubPath(plan.Origin, plan.ClientID, "/", "")
	case PlanUnpairedLocalHubReadyToPair:
		d.spawnLocalHubHeal(*plan.LocalHub, true, "/", "")
	case PlanUnpairedLocalHubNeedsPasskey:
		d.spawnLocalHubHeal(*plan.LocalHub, false, "", "")
	case PlanUnpairedNoHub:
		d.resetHubIfUnpaired("")
		d.ShowMain("")
	}
}

// ShowHubHome navigates the Hub window to `/` in-place or opens it.
func (d *Daemon) ShowHubHome() {
	d.TriggerTrayRefresh()
	plan := d.StartupPlan()
	switch plan.Kind {
	case PlanPaired:
		if d.preserveBusyHub(plan.Origin) {
			return
		}
		d.showHubPath(plan.Origin, plan.ClientID, "/", "")
	case PlanUnpairedLocalHubReadyToPair:
		d.spawnLocalHubHeal(*plan.LocalHub, true, "/", "")
	case PlanUnpairedLocalHubNeedsPasskey:
		d.spawnLocalHubHeal(*plan.LocalHub, false, "", "")
	case PlanUnpairedNoHub:
		d.resetHubIfUnpaired("")
		d.ShowMain("")
	}
}

// ReloadHub reloads an already-open Hub window in-place or opens it.
func (d *Daemon) ReloadHub() {
	d.TriggerTrayRefresh()
	plan := d.StartupPlan()
	switch plan.Kind {
	case PlanPaired:
		if d.preserveBusyHub(plan.Origin) {
			return
		}
		d.childMu.Lock()
		sameHub := d.activeCmd != nil && d.activeIPC != nil &&
			d.activeMode == policy.ModeHub &&
			d.activeOrigin == plan.Origin &&
			d.activeClientID == plan.ClientID
		srv := d.activeIPC
		d.childMu.Unlock()
		if sameHub && srv.SendEvent(ipc.ControlEvent{Kind: ipc.EventReload}) {
			return
		}
		d.showHubPath(plan.Origin, plan.ClientID, "/", "")
	case PlanUnpairedLocalHubReadyToPair:
		d.spawnLocalHubHeal(*plan.LocalHub, true, "/", "")
	case PlanUnpairedLocalHubNeedsPasskey:
		d.spawnLocalHubHeal(*plan.LocalHub, false, "", "")
	case PlanUnpairedNoHub:
		d.resetHubIfUnpaired("")
		d.ShowMain("")
	}
}

// ShowThisMachineSection opens /_desktop/this-machine (with optional #fragment) or main fallback.
func (d *Daemon) ShowThisMachineSection(section string) {
	d.TriggerTrayRefresh()
	plan := d.StartupPlan()
	switch plan.Kind {
	case PlanPaired:
		if d.preserveBusyHub(plan.Origin) {
			return
		}
		d.showHubPath(plan.Origin, plan.ClientID, policy.ThisMachinePath, section)
	case PlanUnpairedLocalHubReadyToPair:
		d.spawnLocalHubHeal(*plan.LocalHub, true, policy.ThisMachinePath, section)
	case PlanUnpairedLocalHubNeedsPasskey:
		d.spawnLocalHubHeal(*plan.LocalHub, false, policy.ThisMachinePath, section)
	case PlanUnpairedNoHub:
		d.ShowMain(section)
	}
}

// OpenHubInBrowser opens the paired or local Hub origin in the OS default browser.
func (d *Daemon) OpenHubInBrowser() {
	d.TriggerTrayRefresh()
	u := d.pairingSnapshot().HubURL()
	if u == "" {
		u = d.localHubURL()
	}
	if u != "" {
		if openErr := OpenBrowser(u); openErr != nil {
			_ = openErr
		}
	}
}

// TriggerTrayUpdates opens the App updates section and kicks off a check if idle/up-to-date/error.
func (d *Daemon) TriggerTrayUpdates() {
	d.ShowThisMachineSection("app-updates")
	if updater.IsBackgroundCheckDisabled() {
		return
	}
	st := d.updater.Status().State
	if st == updater.StateIdle || st == updater.StateUpToDate || st == updater.StateError {
		go func() {
			if _, chkErr := d.updater.CheckForUpdates(context.Background(), false, func(next updater.UpdateStatus) {
				d.notifyUpdateChanged(next)
			}); chkErr != nil {
				_ = chkErr
			}
		}()
	}
}

// RunSync runs one `mxtp run --summary` pass safely with single-flight locking.
func (d *Daemon) RunSync() RunOutput {
	if !d.syncing.CompareAndSwap(false, true) {
		return FailedOutput("A sync is already running.")
	}
	d.notifyChanged()
	out := d.runMxtp([]string{"run", "--summary"}, runLimit)
	d.syncing.Store(false)
	d.notifyChanged()
	d.emitLocalSynced()
	d.emitMainEvent("sync-finished", out)
	return out
}

func mainWindowURL(indexURL, section string) string {
	switch section {
	case "browser-signins":
		return indexURL + "#browser-signins"
	case "app-updates":
		return indexURL + "#app-updates"
	default:
		return indexURL
	}
}

// ShowMain reveals the native Gio unpaired onboarding / This Machine window.
func (d *Daemon) ShowMain(section string) {
	mainOrigin := nativeMainOrigin
	initialURL := mainWindowURL(mainOrigin+"/index.html", section)

	d.childMu.Lock()
	alreadyMain := d.activeCmd != nil && d.activeIPC != nil && d.activeMode == policy.ModeMain
	srv := d.activeIPC
	d.childMu.Unlock()

	if alreadyMain {
		srv.SendEvent(ipc.ControlEvent{Kind: ipc.EventFocus})
		switch section {
		case "browser-signins":
			d.emitMainEvent("focus-cookies", nil)
		case "app-updates":
			d.emitMainEvent("focus-app-updates", nil)
		default:
			d.emitMainEvent("show-dashboard", nil)
		}
		return
	}

	d.StopUI()
	d.launchChild(policy.ModeMain, "", mainOrigin, initialURL, "", d.cfg.Home)
}

func (d *Daemon) focusExistingHub(origin, clientID string) bool {
	d.childMu.Lock()
	same := d.activeCmd != nil && d.activeIPC != nil &&
		d.activeMode == policy.ModeHub &&
		d.activeOrigin == origin &&
		d.activeClientID == clientID
	srv := d.activeIPC
	d.childMu.Unlock()
	if !same {
		return false
	}
	return srv.SendEvent(ipc.ControlEvent{Kind: ipc.EventFocus})
}

func (d *Daemon) preserveBusyHub(origin string) bool {
	d.childMu.Lock()
	hasHub := d.activeCmd != nil && d.activeIPC != nil && d.activeMode == policy.ModeHub
	sameOrigin := d.activeOrigin == origin
	srv := d.activeIPC
	d.childMu.Unlock()
	if !hasHub {
		return false
	}
	if d.isPasskeyBusy() || (sameOrigin && d.refreshActive.Load()) {
		srv.SendEvent(ipc.ControlEvent{Kind: ipc.EventFocus})
		return true
	}
	return false
}

func (d *Daemon) resetHubIfUnpaired(pairedHubURL string) {
	d.childMu.Lock()
	hasHub := d.activeCmd != nil && d.activeMode == policy.ModeHub
	activeOrig := d.activeOrigin
	d.childMu.Unlock()
	if !hasHub {
		return
	}
	if ShouldResetHub(pairedHubURL, activeOrig, d.localHubURL(), d.localSetupOrigin()) {
		d.setLocalSetupOrigin("")
		d.StopUI()
	}
}

func (d *Daemon) showHubPath(origin, clientID, relPath, section string) {
	u, err := policy.HubPathURL(origin, relPath)
	if err != nil {
		u, err = policy.HubPathURL(origin, "/")
		if err != nil {
			return
		}
	}
	if section != "" && isValidFragment(section) {
		u.Fragment = section
	}
	targetURL := u.String()

	d.childMu.Lock()
	sameHub := d.activeCmd != nil && d.activeIPC != nil &&
		d.activeMode == policy.ModeHub &&
		d.activeOrigin == origin &&
		d.activeClientID == clientID
	srv := d.activeIPC
	d.childMu.Unlock()

	if sameHub {
		if srv.SendEvent(ipc.ControlEvent{Kind: ipc.EventNavigate, URL: targetURL}) {
			return
		}
		// If the child just launched and is still attaching its Subscribe socket,
		// wait briefly before falling back to teardown so single-window routing holds.
		waitUntil := time.Now().Add(400 * time.Millisecond)
		for time.Now().Before(waitUntil) {
			time.Sleep(15 * time.Millisecond)
			d.childMu.Lock()
			stillSame := d.activeIPC == srv && d.activeCmd != nil
			d.childMu.Unlock()
			if !stillSame {
				break
			}
			if srv.SendEvent(ipc.ControlEvent{Kind: ipc.EventNavigate, URL: targetURL}) {
				return
			}
		}
	}

	homeForChild := ""
	if d.pairingSnapshot().Paired() {
		homeForChild = d.cfg.Home
	}

	d.StopUI()
	d.launchChild(policy.ModeHub, origin, "", targetURL, clientID, homeForChild)
}

func isValidFragment(frag string) bool {
	for i := range len(frag) {
		b := frag[i]
		ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
		if !ok {
			return false
		}
	}
	return true
}

// linuxUIEnvDefaults appends low-RAM malloc tunables and Wayland/GL vblank
// overrides for the Linux native Gio UI child process, strictly preserving any
// key already present in baseEnv.
func linuxUIEnvDefaults(baseEnv []string) []string {
	defaults := [][2]string{
		{"MALLOC_ARENA_MAX", "2"},
		{"GLIBC_TUNABLES", "glibc.malloc.trim_threshold=131072:glibc.malloc.mmap_threshold=131072"},
		{"vblank_mode", "0"},
		{"__GL_SYNC_TO_VBLANK", "0"},
	}
	out := make([]string, len(baseEnv), len(baseEnv)+len(defaults))
	copy(out, baseEnv)
	for _, kv := range defaults {
		prefix := kv[0] + "="
		found := false
		for _, entry := range baseEnv {
			if strings.HasPrefix(entry, prefix) {
				found = true
				break
			}
		}
		if !found {
			out = append(out, prefix+kv[1])
		}
	}
	return out
}

func (d *Daemon) mergeDisplayEnv(in map[string]string) {
	valid := control.ValidateDisplayEnv(in)
	if len(valid) == 0 {
		return
	}
	d.displayEnvMu.Lock()
	if d.displayEnv == nil {
		d.displayEnv = make(map[string]string, len(valid))
	}
	for k, v := range valid {
		d.displayEnv[k] = v
	}
	d.displayEnvMu.Unlock()
}

func (d *Daemon) displayEnvSnapshot() map[string]string {
	d.displayEnvMu.Lock()
	defer d.displayEnvMu.Unlock()
	return control.ValidateDisplayEnv(d.displayEnv)
}

func querySystemctlShowEnvironment(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, "systemctl", "--user", "show-environment") // #nosec G204 -- fixed systemctl command, zero shell
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func parseSystemctlDisplayEnv(out string) map[string]string {
	if strings.TrimSpace(out) == "" {
		return nil
	}
	return control.SanitizeDisplayEnv(strings.Split(out, "\n"))
}

func hasDisplayVar(env []string) bool {
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || v == "" {
			continue
		}
		if k == "WAYLAND_DISPLAY" || k == "DISPLAY" {
			return true
		}
	}
	return false
}

func applyDisplayEnvEntries(env []string, entries map[string]string, onlyIfMissing bool) []string {
	valid := control.ValidateDisplayEnv(entries)
	if len(valid) == 0 {
		return env
	}
	keys := make([]string, 0, len(valid))
	for k := range valid {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]string, len(env), len(env)+len(keys))
	copy(out, env)

	for _, k := range keys {
		val := valid[k]
		prefix := k + "="
		replaced := false
		hasNonEmpty := false
		for i, entry := range out {
			if !strings.HasPrefix(entry, prefix) {
				continue
			}
			cur := entry[len(prefix):]
			if onlyIfMissing && cur != "" {
				hasNonEmpty = true
				break
			}
			if !replaced {
				out[i] = prefix + val
				replaced = true
			} else {
				out[i] = ""
			}
		}
		if hasNonEmpty {
			continue
		}
		if !replaced {
			out = append(out, prefix+val)
		}
	}
	filtered := out[:0]
	for _, entry := range out {
		if entry != "" {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

func findWaylandSocket(runtimeDir string) string {
	if runtimeDir == "" || !filepath.IsAbs(runtimeDir) {
		return ""
	}
	entries, err := os.ReadDir(runtimeDir)
	if err != nil {
		return ""
	}
	myUID := uint32(os.Geteuid()) // #nosec G115
	for _, entry := range entries {
		name := entry.Name()
		if strings.Contains(name, "..") || !waylandSocketNameRe.MatchString(name) {
			continue
		}
		info, lstatErr := os.Lstat(filepath.Join(runtimeDir, name))
		if lstatErr != nil || info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeSocket == 0 {
			continue
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || st == nil || st.Uid != myUID {
			continue
		}
		return name
	}
	return ""
}

func (d *Daemon) linuxChildEnv(baseEnv []string) []string {
	env := linuxUIEnvDefaults(baseEnv)
	if forwarded := d.displayEnvSnapshot(); len(forwarded) > 0 {
		env = applyDisplayEnvEntries(env, forwarded, false)
	}
	if !hasDisplayVar(env) && d.systemctlShowEnvFn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), systemctlShowEnvTimeout)
		out, err := d.systemctlShowEnvFn(ctx)
		cancel()
		if err == nil {
			if fromSystemd := parseSystemctlDisplayEnv(out); len(fromSystemd) > 0 {
				env = applyDisplayEnvEntries(env, fromSystemd, true)
			}
		}
	}
	if !hasDisplayVar(env) {
		runtimeDir := d.cfg.RuntimeDir
		if runtimeDir == "" {
			runtimeDir = os.Getenv("XDG_RUNTIME_DIR")
		}
		if sock := findWaylandSocket(runtimeDir); sock != "" {
			env = applyDisplayEnvEntries(env, map[string]string{"WAYLAND_DISPLAY": sock}, true)
		}
	}
	return env
}

type cappedTailBuffer struct {
	mu        sync.Mutex
	max       int
	buf       []byte
	truncated bool
}

func (b *cappedTailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.max <= 0 {
		return len(p), nil
	}
	if len(p) >= b.max {
		b.buf = append(b.buf[:0], p[len(p)-b.max:]...)
		b.truncated = true
		return len(p), nil
	}
	if len(b.buf)+len(p) > b.max {
		drop := len(b.buf) + len(p) - b.max
		copy(b.buf, b.buf[drop:])
		b.buf = b.buf[:len(b.buf)-drop]
		b.truncated = true
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *cappedTailBuffer) Snapshot() (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf), b.truncated
}

func sanitizeChildStderr(raw string, secrets []string) string {
	cleaned := Clean(raw, secrets)
	if cleaned == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(cleaned))
	for _, r := range cleaned {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r == '\r':
			continue
		case unicode.IsControl(r):
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func (d *Daemon) logChildExitError(waitErr error, rawStderr string, truncated bool, secrets []string) {
	tail := sanitizeChildStderr(rawStderr, secrets)
	d.stderrLogMu.Lock()
	w := d.stderrLog
	if w == nil {
		w = os.Stderr
	}
	if tail != "" {
		prefix := ""
		if truncated {
			prefix = "(truncated) "
		}
		_, _ = fmt.Fprintf(w, "mixtape-desktop: UI child exited with error (%v); stderr %s:\n%s\n", waitErr, prefix, tail)
	} else {
		_, _ = fmt.Fprintf(w, "mixtape-desktop: UI child exited with error (%v)\n", waitErr)
	}
	d.stderrLogMu.Unlock()
}

func (d *Daemon) launchChild(mode policy.WindowMode, hubOrigin, mainOrigin, initialURL, clientID, home string) {
	if d.shuttingDown.Load() {
		return
	}
	d.childMu.Lock()
	if d.activeCmd != nil || d.shuttingDown.Load() {
		d.childMu.Unlock()
		return
	}

	ipcSrv, token, err := ipc.NewServerWithConfig(ipc.ServerConfig{
		SocketDir:  d.cfg.IPCDir,
		Mode:       mode,
		HubOrigin:  hubOrigin,
		MainOrigin: mainOrigin,
		Handler:    d.HandleIPC,
	})
	if err != nil {
		d.childMu.Unlock()
		fmt.Fprintf(os.Stderr, "mixtape-desktop: start per-child IPC failed: %v\n", err)
		return
	}

	backendName := string(passkey.BackendEncryptedVault)
	credBackend := ""
	if mode == policy.ModeHub {
		if st, sErr := d.getPasskeyStore(); sErr == nil {
			backendName = string(st.ActiveBackend())
			if parsed, pErr := url.Parse(hubOrigin); pErr == nil {
				if cb := st.CredentialBackendFor(parsed.Hostname(), nil); cb != nil {
					credBackend = string(*cb)
				}
			}
		}
	}

	cookieDir := ""
	if mode == policy.ModeHub {
		cookieDir = d.cfg.CookieDir
	}

	rPipe, err := ipc.NewBootstrapPipe(ipc.Bootstrap{
		IPCSocket:         ipcSrv.SocketPath(),
		Token:             token,
		WindowMode:        mode,
		HubOrigin:         hubOrigin,
		MainOrigin:        mainOrigin,
		InitialURL:        initialURL,
		Home:              home,
		ClientID:          clientID,
		BackendName:       backendName,
		CredentialBackend: credBackend,
		Title:             "Mixtape",
		DarkMode:          d.cfg.DarkMode,
		LightMode:         d.cfg.LightMode,
		AutoCloseTestMS:   d.cfg.AutoCloseTestMS,
		CookieDir:         cookieDir,
	})
	if err != nil {
		closeQuiet(ipcSrv)
		d.childMu.Unlock()
		fmt.Fprintf(os.Stderr, "mixtape-desktop: create bootstrap pipe failed: %v\n", err)
		return
	}

	cmd := exec.CommandContext(context.Background(), d.cfg.UIBin, "--bootstrap-fd", "3") // #nosec G204 -- configured mixtape-desktop-ui path
	if runtime.GOOS == "linux" {
		baseEnv := os.Environ()
		if d.baseEnvFn != nil {
			baseEnv = d.baseEnvFn()
		}
		cmd.Env = d.linuxChildEnv(baseEnv)
	}
	cmd.Stdin = nil
	cmd.Stdout = os.Stdout
	stderrCap := &cappedTailBuffer{max: maxUIShutdownStderrBytes}
	cmd.Stderr = stderrCap
	cmd.ExtraFiles = []*os.File{rPipe}
	childSecrets := []string{token, d.pairingSnapshot().TokenValue()}
	if err := cmd.Start(); err != nil {
		closeQuiet(rPipe)
		closeQuiet(ipcSrv)
		d.childMu.Unlock()
		fmt.Fprintf(os.Stderr, "mixtape-desktop: spawn %s failed: %v\n", d.cfg.UIBin, err)
		return
	}
	closeQuiet(rPipe)

	d.activeCmd = cmd
	d.activeIPC = ipcSrv
	d.activeMode = mode
	d.activeOrigin = hubOrigin
	d.activeClientID = clientID
	d.childMu.Unlock()
	d.TriggerTrayRefresh()

	go func(child *exec.Cmd, srv *ipc.Server, capBuf *cappedTailBuffer, secrets []string) {
		if waitErr := child.Wait(); waitErr != nil {
			d.childMu.Lock()
			intentional := d.stoppingCmd == child || d.shuttingDown.Load()
			if d.stoppingCmd == child {
				d.stoppingCmd = nil
			}
			d.childMu.Unlock()
			if !intentional {
				rawStderr, truncated := capBuf.Snapshot()
				d.logChildExitError(waitErr, rawStderr, truncated, secrets)
			}
		}
		closeQuiet(srv)
		d.childMu.Lock()
		if d.activeCmd == child {
			d.activeCmd = nil
			d.activeIPC = nil
			d.activeMode = ""
			d.activeOrigin = ""
			d.activeClientID = ""
		}
		if d.stoppingCmd == child {
			d.stoppingCmd = nil
		}
		d.childMu.Unlock()
		d.rescheduleTrayPoller()
		runtime.GC()
		debug.FreeOSMemory()
	}(cmd, ipcSrv, stderrCap, childSecrets)
}

// StopUI terminates any open UI child cleanly and waits for reaping.
func (d *Daemon) StopUI() {
	d.childMu.Lock()
	cmd := d.activeCmd
	srv := d.activeIPC
	if cmd != nil {
		d.stoppingCmd = cmd
	}
	d.childMu.Unlock()

	if srv != nil {
		srv.SendEvent(ipc.ControlEvent{Kind: ipc.EventClose})
	}
	if cmd != nil && cmd.Process != nil {
		signalQuiet(cmd.Process, syscall.SIGTERM)
		deadline := time.Now().Add(3 * time.Second)
		exited := false
		for time.Now().Before(deadline) {
			d.childMu.Lock()
			done := d.activeCmd != cmd
			d.childMu.Unlock()
			if done {
				exited = true
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if !exited {
			signalQuiet(cmd.Process, syscall.SIGKILL)
			killDeadline := time.Now().Add(1 * time.Second)
			for time.Now().Before(killDeadline) {
				d.childMu.Lock()
				done := d.activeCmd != cmd
				d.childMu.Unlock()
				if done {
					break
				}
				time.Sleep(25 * time.Millisecond)
			}
		}
	}
	if srv != nil {
		closeQuiet(srv)
	}
}

// Shutdown stops open UI children cleanly.
func (d *Daemon) Shutdown() {
	d.shuttingDown.Store(true)
	d.promptMgr.CancelActive("Mixtape Desktop is shutting down.")
	d.StopUI()
}

func closeQuiet(c io.Closer) {
	if err := c.Close(); err != nil {
		_ = err
	}
}

func signalQuiet(p *os.Process, sig os.Signal) {
	if err := p.Signal(sig); err != nil {
		_ = err
	}
}

func (d *Daemon) newPromptPinProvider() passkey.PinProvider {
	return &passkey.UIPinProvider{
		Manager: d.promptMgr,
		Launcher: func(promptID uint64, _ passkey.PinPromptRequest) (func(), error) {
			ipcSrv, token, err := ipc.NewServerWithConfig(ipc.ServerConfig{
				SocketDir:  d.cfg.IPCDir,
				Mode:       policy.ModePasskeyPrompt,
				MainOrigin: nativePasskeyPromptOrigin,
				Handler:    d.HandlePromptIPC,
			})
			if err != nil {
				return nil, err
			}
			rPipe, err := ipc.NewBootstrapPipe(ipc.Bootstrap{
				IPCSocket:    ipcSrv.SocketPath(),
				Token:        token,
				WindowMode:   policy.ModePasskeyPrompt,
				MainOrigin:   nativePasskeyPromptOrigin,
				InitialURL:   nativePasskeyPromptOrigin + "/passkey-prompt.html",
				Title:        "Mixtape · Passkey",
				Width:        420,
				Height:       380,
				MinWidth:     380,
				MinHeight:    340,
				NonResizable: true,
				AlwaysOnTop:  true,
				DarkMode:     d.cfg.DarkMode,
				LightMode:    d.cfg.LightMode,
			})
			if err != nil {
				closeQuiet(ipcSrv)
				return nil, err
			}

			cmd := exec.CommandContext(context.Background(), d.cfg.UIBin, "--bootstrap-fd", "3") // #nosec G204 -- isolated passkey-prompt UI child
			if runtime.GOOS == "linux" {
				cmd.Env = linuxUIEnvDefaults(os.Environ())
			}
			cmd.ExtraFiles = []*os.File{rPipe}
			if err := cmd.Start(); err != nil {
				closeQuiet(rPipe)
				closeQuiet(ipcSrv)
				return nil, err
			}
			closeQuiet(rPipe)

			doneCh := make(chan struct{})
			go func() {
				if waitErr := cmd.Wait(); waitErr != nil {
					_ = waitErr
				}
				closeQuiet(ipcSrv)
				d.promptMgr.CancelIfID(promptID, "Passkey prompt was closed.")
				close(doneCh)
			}()

			return func() {
				ipcSrv.SendEvent(ipc.ControlEvent{Kind: ipc.EventClose})
				if cmd.Process != nil {
					signalQuiet(cmd.Process, syscall.SIGTERM)
				}
				select {
				case <-doneCh:
				case <-time.After(1 * time.Second):
					if cmd.Process != nil {
						signalQuiet(cmd.Process, syscall.SIGKILL)
					}
				}
				closeQuiet(ipcSrv)
			}, nil
		},
	}
}

// HandlePromptIPC services the 3 isolated passkey-prompt modal IPC methods.
func (d *Daemon) HandlePromptIPC(method, _ string, params json.RawMessage) (any, error) {
	defer clear(params)
	switch method {
	case "passkey_prompt_info":
		return d.promptMgr.CurrentInfo()
	case "passkey_prompt_submit":
		var p struct {
			PIN string `json:"pin"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, errors.New("invalid PIN payload")
		}
		pin := passkey.NewSecretPIN(p.PIN)
		if err := d.promptMgr.SubmitPIN(pin); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	case "passkey_prompt_cancel":
		d.promptMgr.CancelActive("Passkey prompt was cancelled.")
		return map[string]bool{"ok": true}, nil
	default:
		return nil, fmt.Errorf("%w: unsupported prompt IPC %q", policy.ErrSecurity, method)
	}
}

// HandleIPC dispatches all 28 authenticated Hub + Main Desktop IPC methods.
// Caller (ipc.Server) has already enforced peer UID, constant-time bearer token,
// window mode, origin, and untrusted-artifact path checks fail-closed.
func (d *Daemon) HandleIPC(method, pageURL string, params json.RawMessage) (any, error) {
	switch method {
	// --- 13 /_desktop/this-machine IPCs ---
	case "get_status":
		type statusWithPID struct {
			Status
			DaemonPID int `json:"daemonPid"`
		}
		return statusWithPID{Status: d.Status(), DaemonPID: os.Getpid()}, nil

	case "sync_now":
		return d.RunSync(), nil

	case "cli_status":
		return d.runMxtp([]string{"status"}, statusLimit), nil

	case "set_cookie_consent":
		var p struct {
			Role    string `json:"role"`
			Enabled bool   `json:"enabled"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, errors.New("invalid cookie consent parameters")
		}
		flag := ""
		switch p.Role {
		case "source":
			flag = "--source"
		case "sink":
			flag = "--sink"
		default:
			return nil, errors.New("role must be source or sink")
		}
		verb := "disable"
		if p.Enabled {
			verb = "enable"
		}
		out := friendlyCookieOutput(d.runMxtp([]string{"cookies", verb, flag}, pairLimit))
		d.notifyChanged()
		return out, nil

	case "sync_cookies_now":
		out := friendlyCookieOutput(d.runMxtp([]string{"cookies", "sync"}, runLimit))
		d.notifyChanged()
		return out, nil

	case "launch_cookie_browser":
		out := friendlyCookieOutput(d.runMxtp([]string{"cookies", "launch"}, pairLimit))
		d.notifyChanged()
		return out, nil

	case "set_t3_overlay":
		var p struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, errors.New("invalid t3_overlay parameters")
		}
		args := []string{"t3-overlay", "disable"}
		if p.Enabled {
			args = []string{"t3-overlay", "enable", "--configure-t3-desktop"}
		}
		out := friendlyT3OverlayOutput(d.runMxtp(args, pairLimit))
		d.notifyChanged()
		return out, nil

	case "set_herdr_overlay":
		var p struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, errors.New("invalid herdr_overlay parameters")
		}
		args := []string{"herdr-overlay", "disable"}
		if p.Enabled {
			args = []string{"herdr-overlay", "enable"}
		}
		out := friendlyHerdrOverlayOutput(d.runMxtp(args, pairLimit))
		d.notifyChanged()
		return out, nil

	case "set_board_remote_actions":
		var p struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, errors.New("invalid board_remote_actions parameters")
		}
		verb := "disable"
		if p.Enabled {
			verb = "enable"
		}
		toggle := friendlyBoardRemoteActionsOutput(d.runMxtp([]string{"board", "remote-actions", verb}, pairLimit))
		if !toggle.OK {
			d.notifyChanged()
			return toggle, nil
		}
		syncOut := d.runMxtp([]string{"board", "sync"}, 30*time.Second)
		out := combineBoardToggleAndSync(toggle, syncOut)
		d.notifyChanged()
		return out, nil

	case "apply_app_theme":
		var p struct {
			AppID       string `json:"appId"`
			AppIDSnake  string `json:"app_id"`
			Mode        string `json:"mode"`
			InstallOnly bool   `json:"installOnly"`
			InstallSnk  bool   `json:"install_only"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, errors.New("invalid app theme parameters")
		}
		appID := p.AppID
		if appID == "" {
			appID = p.AppIDSnake
		}
		appArg, err := ValidateAppThemeApp(appID)
		if err != nil {
			return nil, err
		}
		modeArg, err := ValidateAppThemeMode(p.Mode)
		if err != nil {
			return nil, err
		}
		args := []string{"themes", "apply", appArg, "--mode", modeArg}
		if p.InstallOnly || p.InstallSnk {
			args = append(args, "--install-only")
		}
		out := friendlyThemesOutput(d.runMxtp(args, pairLimit))
		d.notifyChanged()
		return out, nil

	case "remove_app_theme":
		var p struct {
			AppID      string `json:"appId"`
			AppIDSnake string `json:"app_id"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, errors.New("invalid app theme parameters")
		}
		appID := p.AppID
		if appID == "" {
			appID = p.AppIDSnake
		}
		appArg, err := ValidateAppThemeApp(appID)
		if err != nil {
			return nil, err
		}
		out := friendlyThemesOutput(d.runMxtp([]string{"themes", "remove", appArg}, pairLimit))
		d.notifyChanged()
		return out, nil

	case "connect_local_hub":
		return d.handleConnectLocalHub()

	case "install_linux_passkey_helper":
		return d.handleInstallLinuxPasskeyHelper(pageURL)

	// --- 4 Updater IPCs ---
	case "get_update_status":
		return d.updater.Status(), nil

	case "check_for_updates":
		return d.updater.CheckForUpdates(context.Background(), false, func(st updater.UpdateStatus) {
			d.notifyUpdateChanged(st)
		})

	case "install_app_update":
		return d.updater.InstallUpdate(context.Background(), func(st updater.UpdateStatus) {
			d.notifyUpdateChanged(st)
		})

	case "restart_to_update":
		return d.handleRestartToUpdate()

	// --- 3 Passkey IPCs ---
	case "passkey_status":
		return d.handlePasskeyStatus(pageURL, params)

	case "passkey_create":
		return d.handlePasskeyCreate(pageURL, params)

	case "passkey_get":
		return d.handlePasskeyGet(pageURL, params)

	// --- 8 Main-only Onboarding & Local-Hub IPCs ---
	case "take_pending_pair":
		d.pairMu.Lock()
		p := d.pendingPair
		d.pendingPair = nil
		d.pairMu.Unlock()
		return p, nil

	case "parse_pair_input":
		var p struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, errors.New("invalid pairing input")
		}
		return policy.ParsePairCommand(p.Text)

	case "pair_machine":
		return d.handlePairMachine(params)

	case "open_hub":
		plan := d.StartupPlan()
		if plan.Kind == PlanUnpairedNoHub {
			return nil, errors.New("this machine isn't paired with a hub yet")
		}
		go d.ShowMixtape()
		return map[string]bool{"ok": true}, nil

	case "open_hub_path":
		var p struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, errors.New("invalid hub path")
		}
		valid, err := policy.ValidateOpenPath(p.Path)
		if err != nil {
			return nil, errors.New("invalid hub path")
		}
		plan := d.StartupPlan()
		if plan.Kind == PlanUnpairedNoHub {
			return nil, errors.New("this machine isn't paired with a hub yet")
		}
		go d.OpenHubPathOrDefault(valid)
		return map[string]bool{"ok": true}, nil

	case "hub_setup_checks":
		return CheckHubSetup(d.cfg.Home), nil

	case "open_hub_first_run":
		origin, setupPath, err := d.firstRunSetupPath()
		if err != nil {
			return nil, err
		}
		if err := d.openFirstRunSetupInBrowser(origin, setupPath); err != nil {
			return nil, err
		}
		d.setLocalSetupOrigin(origin)
		d.spawnLocalHubAutoPairWatcher()
		return map[string]bool{"ok": true}, nil

	case "setup_local_hub":
		return d.handleSetupLocalHub(params)

	default:
		return nil, fmt.Errorf("%w: unsupported method %q", policy.ErrSecurity, method)
	}
}

func (d *Daemon) handleConnectLocalHub() (Status, error) {
	info, ok := LocalHubInfoAt(d.cfg.Home)
	if !ok {
		return Status{}, errors.New("no local hub is configured on this machine")
	}
	if !LocalHubHasPasskey(info.StateRoot, info.StateDir) {
		return Status{}, errors.New("enroll your first passkey on the hub before connecting this machine")
	}
	if !d.localPairing.CompareAndSwap(false, true) {
		return Status{}, errors.New("connecting to the local hub is already in progress")
	}
	defer d.localPairing.Store(false)

	mxtp := d.mxtpBin()
	if mxtp == "" {
		return Status{}, errors.New("mxtp isn't installed on this machine yet")
	}
	if _, startErr := EnsureLocalHubRunning(d.cfg.Home, mxtp, info.ListenPort); startErr != nil {
		_ = startErr
	}
	if err := PairLocalHub(d.cfg.Home, mxtp, true); err != nil {
		return Status{}, err
	}
	d.setLocalSetupOrigin("")
	d.invalidateStatusCache()
	st := d.Status()
	d.notifyChanged()
	return st, nil
}

func (d *Daemon) handleInstallLinuxPasskeyHelper(pageURL string) (passkey.Status, error) {
	if err := passkey.InstallHelperViaPkexec(); err != nil {
		return passkey.Status{}, err
	}
	st, err := d.getPasskeyStore()
	if err != nil {
		return passkey.Status{}, err
	}
	rpID := ""
	if u, uErr := url.Parse(pageURL); uErr == nil && u.Hostname() != "" && u.Hostname() != "127.0.0.1" {
		rpID = strings.ToLower(u.Hostname())
	} else if hubURL := d.pairingSnapshot().HubURL(); hubURL != "" {
		if hu, hErr := url.Parse(hubURL); hErr == nil {
			rpID = strings.ToLower(hu.Hostname())
		}
	}
	d.notifyChanged()
	return st.StatusFor(rpID, nil), nil
}

func (d *Daemon) handleRestartToUpdate() (any, error) {
	target, err := d.updater.BeginRestart()
	if err != nil {
		return nil, err
	}
	if d.cfg.ReleaseControl != nil {
		d.cfg.ReleaseControl()
	}
	if err := updater.SpawnRelaunch(target); err != nil {
		if d.cfg.RebindControl != nil {
			if rebindErr := d.cfg.RebindControl(); rebindErr != nil {
				fmt.Fprintf(os.Stderr, "mixtape-desktop: restore control socket after relaunch failure: %v\n", rebindErr)
			}
		}
		d.updater.CancelRestart()
		return nil, err
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		if d.cfg.OnQuit != nil {
			d.cfg.OnQuit()
		}
	}()
	return map[string]bool{"ok": true}, nil
}

func (d *Daemon) handlePasskeyStatus(pageURL string, params json.RawMessage) (passkey.Status, error) {
	origin, ok := policy.ParseOriginString(pageURL)
	if !ok {
		return passkey.Status{}, passkey.ErrSecurity("Invalid paired hub origin.")
	}
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" {
		return passkey.Status{}, passkey.ErrSecurity("Invalid paired hub origin.")
	}
	var p struct {
		AllowIDs []string `json:"allowIds"`
	}
	if len(params) > 0 {
		if uErr := json.Unmarshal(params, &p); uErr != nil {
			_ = uErr
		}
	}
	st, err := d.getPasskeyStore()
	if err != nil {
		return passkey.Status{}, err
	}
	return st.StatusFor(strings.ToLower(u.Hostname()), p.AllowIDs), nil
}

func (d *Daemon) handlePasskeyCreate(pageURL string, params json.RawMessage) (passkey.CreateResponse, error) {
	origin, ok := policy.ParseOriginString(pageURL)
	if !ok {
		return passkey.CreateResponse{}, passkey.ErrSecurity("Invalid paired hub origin.")
	}
	var wrapper struct {
		Options passkey.CreateOptions `json:"options"`
	}
	if err := json.Unmarshal(params, &wrapper); err != nil {
		return passkey.CreateResponse{}, passkey.ErrInvalidInput("malformed passkey create options")
	}
	st, err := d.getPasskeyStore()
	if err != nil {
		return passkey.CreateResponse{}, err
	}
	d.ceremonies.Add(1)
	defer d.ceremonies.Add(-1)
	return st.Create(origin, wrapper.Options, d.newPromptPinProvider())
}

func (d *Daemon) handlePasskeyGet(pageURL string, params json.RawMessage) (passkey.GetResponse, error) {
	origin, ok := policy.ParseOriginString(pageURL)
	if !ok {
		return passkey.GetResponse{}, passkey.ErrSecurity("Invalid paired hub origin.")
	}
	var wrapper struct {
		Options passkey.GetOptions `json:"options"`
	}
	if err := json.Unmarshal(params, &wrapper); err != nil {
		return passkey.GetResponse{}, passkey.ErrInvalidInput("malformed passkey get options")
	}
	st, err := d.getPasskeyStore()
	if err != nil {
		return passkey.GetResponse{}, err
	}
	d.ceremonies.Add(1)
	defer d.ceremonies.Add(-1)
	return st.Get(origin, wrapper.Options, d.newPromptPinProvider())
}

func (d *Daemon) handlePairMachine(params json.RawMessage) (PairResult, error) {
	var p struct {
		Hub     string `json:"hub"`
		Code    string `json:"code"`
		Machine string `json:"machine"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return PairResult{}, errors.New("invalid pair_machine parameters")
	}
	hub, err := policy.HubOrigin(p.Hub)
	if err != nil {
		return PairResult{}, err
	}
	code, err := policy.PairingCode(p.Code)
	if err != nil {
		return PairResult{}, err
	}
	machine, err := policy.MachineName(p.Machine)
	if err != nil {
		return PairResult{}, err
	}
	if !d.syncing.CompareAndSwap(false, true) {
		return PairResult{}, errors.New("a sync is running. Try again when it finishes")
	}
	d.invalidateStatusCache()
	defer func() {
		d.syncing.Store(false)
		d.notifyChanged()
	}()

	var installed *RunOutput
	if d.mxtpBin() != "" {
		d.emitStep("pair-step", "install", "done")
	} else {
		d.emitStep("pair-step", "install", "running")
		outcome, instErr := InstallMxtpFromHub(context.Background(), d.cfg.Home, hub)
		if instErr != nil {
			d.emitStep("pair-step", "install", "failed")
			f := FailedOutput(instErr.Error())
			return PairResult{Installed: &f, Pair: f}, nil
		}
		d.emitStep("pair-step", "install", "done")
		zero := 0
		okOut := RunOutput{
			OK:   true,
			Code: &zero,
			Text: fmt.Sprintf("Installed mxtp (%s, %d bytes, SHA-256 verified) to %s.", outcome.Target, outcome.Bytes, outcome.Path),
		}
		installed = &okOut
	}

	d.emitStep("pair-step", "pair", "running")
	args := []string{"pair", hub, code}
	if machine != "" {
		args = append(args, "--machine", machine)
	}
	pairOut := d.runMxtp(args, pairLimit)
	if pairOut.OK {
		d.emitStep("pair-step", "pair", "done")
	} else {
		d.emitStep("pair-step", "pair", "failed")
		return PairResult{Installed: installed, Pair: pairOut}, nil
	}

	d.emitStep("pair-step", "run", "running")
	firstRun := d.runMxtp([]string{"run", "--summary"}, runLimit)
	if firstRun.OK {
		d.emitStep("pair-step", "run", "done")
	} else {
		d.emitStep("pair-step", "run", "failed")
	}

	d.emitStep("pair-step", "background", "running")
	var bgOut *RunOutput
	if bin := d.mxtpBin(); bin != "" {
		res := EnableBackgroundSync(d.cfg.Home, bin)
		bgOut = &res
	}
	if bgOut != nil && bgOut.OK {
		d.emitStep("pair-step", "background", "done")
	} else {
		d.emitStep("pair-step", "background", "failed")
	}

	d.setLocalSetupOrigin("")
	go d.ShowMixtape()

	return PairResult{
		Installed:      installed,
		Pair:           pairOut,
		FirstRun:       &firstRun,
		BackgroundSync: bgOut,
	}, nil
}

func (d *Daemon) handleSetupLocalHub(params json.RawMessage) (HubInitResult, error) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return HubInitResult{}, errors.New("setting up a Hub directly is supported on macOS and Linux only")
	}
	var wrapper struct {
		Request *HubInitRequest `json:"request"`
	}
	var req HubInitRequest
	if err := json.Unmarshal(params, &wrapper); err == nil && wrapper.Request != nil {
		req = *wrapper.Request
	} else if err := json.Unmarshal(params, &req); err != nil {
		return HubInitResult{}, errors.New("invalid setup_local_hub parameters")
	}
	defer req.CloudflareToken.Zero()

	checks := CheckHubSetup(d.cfg.Home)
	tsName := ""
	if checks.TailscaleName != nil {
		tsName = *checks.TailscaleName
	}
	plan, err := BuildHubInitPlan(d.cfg.Home, req, tsName)
	if err != nil {
		return HubInitResult{}, err
	}

	mxtpInstalledNow := false
	var logParts []string
	mxtp := d.mxtpBin()
	if mxtp != "" {
		d.emitStep("hub-setup-step", "install", "done")
	} else {
		d.emitStep("hub-setup-step", "install", "running")
		outcome, instErr := InstallMxtpFromGitHub(context.Background(), d.cfg.Home)
		if instErr != nil {
			d.emitStep("hub-setup-step", "install", "failed")
			return HubInitResult{}, instErr
		}
		mxtpInstalledNow = true
		mxtp = outcome.Path
		logParts = append(logParts, fmt.Sprintf("Downloaded and verified mxtp (%s, %d bytes).", outcome.Target, outcome.Bytes))
		d.emitStep("hub-setup-step", "install", "done")
	}

	d.emitStep("hub-setup-step", "init", "running")
	if plan.CloudflareTokenPath != "" {
		if err := WritePrivateTokenFile(plan.CloudflareTokenPath, &req.CloudflareToken); err != nil {
			d.emitStep("hub-setup-step", "init", "failed")
			return HubInitResult{}, err
		}
	}
	var secrets []string
	if tok := req.CloudflareToken.Trimmed(); tok != "" {
		secrets = []string{tok}
	}
	initOut := Run(mxtp, plan.Args, pairLimit, secrets)
	if strings.TrimSpace(initOut.Text) != "" {
		logParts = append(logParts, strings.TrimSpace(initOut.Text))
	}
	pubURL := plan.PublicURL
	if !initOut.OK {
		d.emitStep("hub-setup-step", "init", "failed")
		return HubInitResult{
			OK:               false,
			HubURL:           &pubURL,
			MxtpInstalledNow: mxtpInstalledNow,
			SetupOpened:      false,
			Notes:            []string{},
			Output:           strings.Join(logParts, "\n\n"),
		}, nil
	}
	d.emitStep("hub-setup-step", "init", "done")

	d.emitStep("hub-setup-step", "start", "running")
	notes, startErr := StartLocalHub(d.cfg.Home, mxtp, plan)
	if startErr != nil {
		d.emitStep("hub-setup-step", "start", "failed")
		return HubInitResult{}, startErr
	}
	d.emitStep("hub-setup-step", "start", "done")

	d.emitStep("hub-setup-step", "open", "running")
	origin, setupPath, setupErr := d.firstRunSetupPath()
	if setupErr == nil {
		setupErr = d.openFirstRunSetupInBrowser(origin, setupPath)
	}
	setupOpened := setupErr == nil
	if setupOpened {
		d.setLocalSetupOrigin(origin)
		d.emitStep("hub-setup-step", "open", "done")
		d.spawnLocalHubAutoPairWatcher()
	} else {
		d.emitStep("hub-setup-step", "open", "failed")
	}
	d.notifyChanged()
	return HubInitResult{
		OK:               true,
		HubURL:           &pubURL,
		MxtpInstalledNow: mxtpInstalledNow,
		SetupOpened:      setupOpened,
		Notes:            notes,
		Output:           strings.Join(logParts, "\n\n"),
	}, nil
}

func (d *Daemon) spawnDeferredHubRefresh(stateRoot, stateDir string) {
	if !d.refreshActive.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer d.refreshActive.Store(false)
		safe := WaitForPostPairSettlement(
			DefaultPostPairWaitConfig,
			func() bool { return LocalHubHasDelegation(stateRoot, stateDir) },
			d.isPasskeyBusy,
			time.Sleep,
		)
		if !safe {
			return
		}
		snap := d.pairingSnapshot()
		origin := snap.HubURL()
		if origin == "" {
			return
		}
		clientID := snap.ClientID()
		if d.isPasskeyBusy() {
			return
		}
		d.childMu.Lock()
		needsUpgrade := d.activeCmd != nil &&
			((d.activeMode == policy.ModeHub && d.activeClientID != clientID) || d.activeMode == policy.ModeMain)
		d.childMu.Unlock()
		if needsUpgrade {
			d.showHubPath(origin, clientID, "/", "")
		}
	}()
}

func (d *Daemon) spawnLocalHubAutoPairWatcher() {
	if !d.watchActive.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer d.watchActive.Store(false)
		started := time.Now()
		attempts := 0
		for time.Since(started) < localHubWatchMax {
			if d.pairingSnapshot().Paired() {
				d.setLocalSetupOrigin("")
				d.notifyChanged()
				return
			}
			info, ok := LocalHubInfoAt(d.cfg.Home)
			if !ok {
				return
			}
			if LocalHubHasPasskey(info.StateRoot, info.StateDir) {
				if !d.localPairing.CompareAndSwap(false, true) {
					time.Sleep(localHubWatchPoll)
					continue
				}
				var pairErr error
				if !d.pairingSnapshot().Paired() {
					if mxtp := d.mxtpBin(); mxtp != "" {
						pairErr = PairLocalHub(d.cfg.Home, mxtp, true)
					} else {
						d.localPairing.Store(false)
						return
					}
				}
				d.localPairing.Store(false)
				if pairErr == nil {
					d.setLocalSetupOrigin("")
					d.notifyChanged()
					d.spawnDeferredHubRefresh(info.StateRoot, info.StateDir)
					return
				}
				attempts++
				if attempts >= localHubWatchMaxTries {
					return
				}
			}
			time.Sleep(localHubWatchPoll)
		}
	}()
}

func (d *Daemon) spawnLocalHubHeal(info LocalHubInfo, hasPasskey bool, targetPath, section string) {
	if !hasPasskey && d.isPasskeyBusy() {
		d.focusExistingHub(info.Origin, "")
		d.spawnLocalHubAutoPairWatcher()
		return
	}
	if !d.healActive.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer d.healActive.Store(false)
		if hasPasskey {
			d.healLocalHubReadyToPair(info, targetPath, section)
		} else {
			d.healLocalHubNeedsPasskey(info)
		}
	}()
}

func (d *Daemon) healLocalHubReadyToPair(info LocalHubInfo, targetPath, section string) {
	deadline := time.Now().Add(10 * time.Second)
	for d.localPairing.Load() && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	var pairedMxtp string
	if !d.pairingSnapshot().Paired() && d.localPairing.CompareAndSwap(false, true) {
		if mxtp := d.mxtpBin(); mxtp != "" {
			if _, startErr := EnsureLocalHubRunning(d.cfg.Home, mxtp, info.ListenPort); startErr != nil {
				_ = startErr
			}
			if err := PairLocalHub(d.cfg.Home, mxtp, false); err == nil {
				d.setLocalSetupOrigin("")
				pairedMxtp = mxtp
			} else {
				d.setLocalSetupOrigin(info.Origin)
			}
		} else {
			d.setLocalSetupOrigin(info.Origin)
		}
		d.localPairing.Store(false)
	}

	d.notifyChanged()
	snap := d.pairingSnapshot()
	origin := snap.HubURL()
	clientID := snap.ClientID()
	if origin == "" {
		origin = info.Origin
		d.setLocalSetupOrigin(info.Origin)
	} else {
		d.setLocalSetupOrigin("")
	}

	if d.preserveBusyHub(origin) {
		d.spawnDeferredHubRefresh(info.StateRoot, info.StateDir)
	} else {
		if targetPath == "" {
			targetPath = "/"
		}
		d.showHubPath(origin, clientID, targetPath, section)
	}

	if pairedMxtp != "" {
		go func(bin string) {
			if !d.syncing.CompareAndSwap(false, true) {
				return
			}
			RunBestEffortInitialSync(bin)
			d.syncing.Store(false)
			d.notifyChanged()
			d.emitLocalSynced()
		}(pairedMxtp)
	}
}

func (d *Daemon) firstRunSetupPath() (string, string, error) {
	if d.firstRunSetupPathFn != nil {
		return d.firstRunSetupPathFn(d.cfg.Home)
	}
	return FirstRunSetupPath(d.cfg.Home)
}

func (d *Daemon) openFirstRunSetupInBrowser(origin, setupPath string) error {
	setupURL, err := ValidateFirstRunSetupURL(origin, setupPath)
	if err != nil {
		return err
	}
	opener := d.openExternalURLFn
	if opener == nil {
		opener = OpenBrowser
	}
	return opener(setupURL)
}

func (d *Daemon) healLocalHubNeedsPasskey(info LocalHubInfo) {
	if mxtp := d.mxtpBin(); mxtp != "" {
		if _, startErr := EnsureLocalHubRunning(d.cfg.Home, mxtp, info.ListenPort); startErr != nil {
			_ = startErr
		}
	}
	origin, setupPath, err := d.firstRunSetupPath()
	if err == nil {
		if openErr := d.openFirstRunSetupInBrowser(origin, setupPath); openErr == nil {
			d.setLocalSetupOrigin(origin)
			d.notifyChanged()
			d.ShowMain("")
			d.spawnLocalHubAutoPairWatcher()
			return
		}
	}
	d.setLocalSetupOrigin(info.Origin)
	d.notifyChanged()
	d.ShowMain("")
	d.spawnLocalHubAutoPairWatcher()
}

// ValidateAppThemeApp allows strictly "herdr-desktop" or "t3".
func ValidateAppThemeApp(appID string) (string, error) {
	switch appID {
	case "herdr-desktop", "t3":
		return appID, nil
	default:
		return "", errors.New("app must be herdr-desktop or t3")
	}
}

// ValidateAppThemeMode allows strictly "auto", "light", or "dark".
func ValidateAppThemeMode(mode string) (string, error) {
	switch mode {
	case "auto", "light", "dark":
		return mode, nil
	default:
		return "", errors.New("mode must be auto, light, or dark")
	}
}

func friendlyCookieOutput(out RunOutput) RunOutput {
	if !out.OK {
		if strings.Contains(out.Text, "cli.toml") ||
			strings.Contains(out.Text, "unknown: mxtp cookies") ||
			strings.Contains(out.Text, "unknown: mixtaped cookies") ||
			strings.Contains(out.Text, "isn't an mxtp command") ||
			strings.Contains(out.Text, "isn't a mixtaped command") {
			return FailedOutput("This machine's mxtp is too old for local browser sign-ins. Send a signed update from the hub's Settings → Updates, then try again.")
		}
		if strings.Contains(out.Text, "no Chromium browser") {
			return FailedOutput("No Chromium browser (Chrome, Chromium, Brave, or Edge) was found on this computer. Install one of those browsers to open a synced browser.")
		}
		if strings.Contains(out.Text, "DevTools didn't answer") {
			return FailedOutput("The synced browser started, but didn't finish opening in time. Close any extra Mixtape browser window and try again.")
		}
	}
	return out
}

func friendlyT3OverlayOutput(out RunOutput) RunOutput {
	if !out.OK && (strings.Contains(out.Text, "usage: mxtp t3-overlay [--port 47391]") || strings.Contains(out.Text, "isn't an mxtp command")) {
		return FailedOutput("This machine's mxtp is too old for 1-click T3 Code overlay setup. Send a signed update from the hub's Settings → Updates, then try again.")
	}
	return out
}

func friendlyHerdrOverlayOutput(out RunOutput) RunOutput {
	if !out.OK && (strings.Contains(out.Text, "unknown: mxtp herdr-overlay") || strings.Contains(out.Text, "isn't an mxtp command") || strings.Contains(out.Text, "usage:\n  mxtp pair")) {
		return FailedOutput("This machine's mxtp is too old for 1-click Herdr Desktop overlay setup. Send a signed update from the hub's Settings → Updates, then try again.")
	}
	return out
}

func friendlyBoardRemoteActionsOutput(out RunOutput) RunOutput {
	if !out.OK && (strings.Contains(out.Text, "unknown: mxtp board") || strings.Contains(out.Text, "unknown: mixtaped board") || strings.Contains(out.Text, "isn't an mxtp command") || strings.Contains(out.Text, "isn't a mixtaped command") || strings.Contains(out.Text, "usage:\n  mxtp pair")) {
		return FailedOutput("This machine's mxtp is too old for Work Board remote replies. Send a signed update from the hub's Settings → Updates, then try again.")
	}
	return out
}

func friendlyThemesOutput(out RunOutput) RunOutput {
	if !out.OK && (strings.Contains(out.Text, "unknown: mxtp themes") || strings.Contains(out.Text, "unknown: mixtaped themes") || strings.Contains(out.Text, "isn't an mxtp command") || strings.Contains(out.Text, "isn't a mixtaped command") || strings.Contains(out.Text, "unknown subcommand")) {
		return FailedOutput("This machine's mxtp is too old for App themes. Send a signed update from the hub's Settings → Updates, then try again.")
	}
	return out
}

func combineBoardToggleAndSync(toggle, syncOut RunOutput) RunOutput {
	if !toggle.OK {
		return toggle
	}
	if syncOut.OK {
		syncLine := strings.TrimSpace(syncOut.Text)
		if syncLine != "" {
			if strings.TrimSpace(toggle.Text) == "" {
				toggle.Text = syncLine
			} else {
				toggle.Text = strings.TrimSpace(toggle.Text) + "\n" + syncLine
			}
		}
	} else {
		const note = "Note: saved on this machine, but syncing with the hub didn't finish yet. It will update on the next sync."
		if strings.TrimSpace(toggle.Text) == "" {
			toggle.Text = note
		} else {
			toggle.Text = strings.TrimSpace(toggle.Text) + "\n" + note
		}
	}
	return toggle
}
