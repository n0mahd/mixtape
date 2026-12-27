package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/n0mahd/mixtape/internal/board"
	"github.com/n0mahd/mixtape/internal/cookies"
	"github.com/n0mahd/mixtape/internal/overlay"
	"github.com/n0mahd/mixtape/internal/tailscale"
)

const (
	// DaemonTick is how often `mxtp daemon` runs a sync pass when nothing pokes it.
	DaemonTick = time.Minute
	// DaemonCooldown is the minimum interval between a pass and a poke-triggered pass.
	DaemonCooldown = WakeCooldown
	// DaemonSocketName is the Unix socket filename for daemon pokes.
	DaemonSocketName = "apply.sock"
	// DaemonMemoryLimitBytes is the soft Go memory limit applied on daemon/wake entry (24 MiB).
	DaemonMemoryLimitBytes int64 = 24 << 20
	// DaemonGCPercent is the GOGC target applied on daemon/wake entry to keep RSS low.
	DaemonGCPercent = 30
)

// TuneRuntimeMemory configures Go's GC and soft memory limit for long-lived
// daemon and wake processes to stay well within the <= 25 MiB idle RSS budget.
func TuneRuntimeMemory() {
	debug.SetGCPercent(DaemonGCPercent)
	debug.SetMemoryLimit(DaemonMemoryLimitBytes)
}

// ReleaseIdleMemory returns unused heap pages to the OS after bursty sync or
// cookie passes.
func ReleaseIdleMemory() {
	debug.FreeOSMemory()
}

// DaemonSocketPath returns $XDG_RUNTIME_DIR/mixtape/apply.sock when runtimeDir
// is an absolute path, otherwise ~/.local/state/mixtape-client/run/apply.sock.
func DaemonSocketPath(paths Paths, runtimeDir string) string {
	if runtimeDir != "" && filepath.IsAbs(runtimeDir) {
		return filepath.Join(runtimeDir, "mixtape", DaemonSocketName)
	}
	return filepath.Join(filepath.Dir(paths.State), "run", DaemonSocketName)
}

// RuntimeDir returns XDG_RUNTIME_DIR when set to an absolute path.
func RuntimeDir() string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir != "" && filepath.IsAbs(dir) {
		return dir
	}
	return ""
}

// ListenDaemonSocket binds a private (0600) Unix domain socket inside a 0700
// parent directory. Stale sockets with no listener are replaced; an active
// daemon socket or any non-socket file is refused.
func ListenDaemonSocket(path string) (net.Listener, error) {
	dir := filepath.Dir(path)
	if err := ensurePrivateDir(dir); err != nil {
		return nil, fmt.Errorf("couldn't prepare %s: %w", dir, err)
	}
	info, lerr := os.Lstat(path)
	if lerr == nil {
		if info.Mode()&fs.ModeSocket == 0 {
			return nil, fmt.Errorf("%s is there and isn't a socket; remove it", path)
		}
		// Check whether an active daemon is already listening.
		dialer := net.Dialer{Timeout: 500 * time.Millisecond}
		conn, dErr := dialer.DialContext(context.Background(), "unix", path)
		if dErr == nil {
			if closeErr := conn.Close(); closeErr != nil {
				_ = closeErr
			}
			return nil, fmt.Errorf("another mxtp daemon is listening at %s", path)
		}
		if rmErr := os.Remove(path); rmErr != nil {
			return nil, fmt.Errorf("couldn't replace %s: %w", path, rmErr)
		}
	} else if !os.IsNotExist(lerr) {
		return nil, fmt.Errorf("couldn't inspect %s: %w", path, lerr)
	}

	lc := net.ListenConfig{}
	ln, err := lc.Listen(context.Background(), "unix", path)
	if err != nil {
		return nil, fmt.Errorf("couldn't listen at %s: %w", path, err)
	}
	if chErr := os.Chmod(path, 0o600); chErr != nil {
		if closeErr := ln.Close(); closeErr != nil {
			_ = closeErr
		}
		return nil, fmt.Errorf("couldn't make %s private: %w", path, chErr)
	}
	return ln, nil
}

// PokeDaemon connects to the daemon socket at path and immediately closes,
// delivering a zero-payload wake poke.
func PokeDaemon(path string) error {
	dialer := net.Dialer{Timeout: time.Second}
	conn, err := dialer.DialContext(context.Background(), "unix", path)
	if err != nil {
		return err
	}
	return conn.Close()
}

// DaemonWhy indicates why a daemon pass was triggered.
type DaemonWhy uint8

const (
	// DaemonWhyTick means the initial pass or periodic minute timer fired.
	DaemonWhyTick DaemonWhy = iota + 1
	// DaemonWhyPoked means a same-UID peer poked apply.sock.
	DaemonWhyPoked
)

// DaemonAfter instructs the daemon loop whether to keep running or exit.
type DaemonAfter struct {
	Exit     bool
	ExitCode int
}

// DaemonTiming controls the daemon's periodic tick and poke cooldown.
type DaemonTiming struct {
	Tick     time.Duration
	Cooldown time.Duration
}

// DefaultDaemonTiming returns the production daemon timing (1m tick, 5s cooldown).
func DefaultDaemonTiming() DaemonTiming {
	return DaemonTiming{
		Tick:     DaemonTick,
		Cooldown: DaemonCooldown,
	}
}

// ServeDaemon runs passFn immediately, then on every timing.Tick and on each
// same-UID poke received on listener (rate-limited by timing.Cooldown), until
// ctx is canceled or passFn requests exit. All background goroutines exit before
// ServeDaemon returns.
func ServeDaemon(ctx context.Context, listener net.Listener, timing DaemonTiming, passFn func(DaemonWhy) DaemonAfter) int {
	if timing.Tick <= 0 {
		timing.Tick = DaemonTick
	}
	if timing.Cooldown <= 0 {
		timing.Cooldown = DaemonCooldown
	}

	serveCtx, serveCancel := context.WithCancel(ctx)
	myUID := uint32(os.Getuid()) //nolint:gosec // OS uid fits uint32
	pokes := make(chan struct{}, 1)
	var wg sync.WaitGroup

	if listener != nil {
		// Close listener when serveCtx is canceled so Accept unblocks promptly.
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-serveCtx.Done()
			if closeErr := listener.Close(); closeErr != nil {
				_ = closeErr
			}
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				conn, err := listener.Accept()
				if err != nil {
					if serveCtx.Err() != nil || errors.Is(err, net.ErrClosed) {
						return
					}
					select {
					case <-serveCtx.Done():
						return
					case <-time.After(100 * time.Millisecond):
					}
					continue
				}
				peerUID, ok := tailscale.PeerUID(conn)
				if closeErr := conn.Close(); closeErr != nil {
					_ = closeErr
				}
				if !ok || peerUID != myUID {
					continue
				}
				select {
				case pokes <- struct{}{}:
				default:
				}
			}
		}()
	}

	defer func() {
		serveCancel()
		if listener != nil {
			if closeErr := listener.Close(); closeErr != nil {
				_ = closeErr
			}
		}
		wg.Wait()
	}()

	next := time.Now()
	var last time.Time
	hasLast := false
	poked := false

	for {
		if ctx.Err() != nil {
			return 0
		}
		now := time.Now()
		due := next
		if poked {
			cd := now
			if hasLast {
				cd = last.Add(timing.Cooldown)
			}
			if cd.Before(due) {
				due = cd
			}
		}
		if due.After(now) {
			timer := time.NewTimer(due.Sub(now))
			select {
			case <-ctx.Done():
				timer.Stop()
				return 0
			case <-pokes:
				timer.Stop()
				poked = true
				continue
			case <-timer.C:
			}
		}

		why := DaemonWhyTick
		if poked {
			why = DaemonWhyPoked
		}
		poked = false
		last = time.Now()
		hasLast = true

		after := passFn(why)
		ReleaseIdleMemory()
		if after.Exit {
			return after.ExitCode
		}
		next = time.Now().Add(timing.Tick)

		// Coalesce any pokes that arrived while passFn ran into one follow-up pass.
		select {
		case <-pokes:
			poked = true
		default:
		}
	}
}

// RunDaemon starts `mxtp daemon`: tunes runtime memory, binds apply.sock,
// spawns cooperative background cookie sync, Work Board sync, and optional
// overlay proxy goroutines, runs sync passes, and cleans up cleanly on ctx cancel.
func RunDaemon(ctx context.Context, paths Paths, out, errOut writerPair) (int, error) {
	TuneRuntimeMemory()
	defer ReleaseIdleMemory()

	sockPath := DaemonSocketPath(paths, RuntimeDir())
	ln, err := ListenDaemonSocket(sockPath)
	if err != nil {
		if strings.Contains(err.Error(), "another mxtp daemon") {
			return 1, err
		}
		writeFmt(errOut.w, "problem: %v; passes still run every minute\n", err)
		ln = nil
	} else {
		defer func() {
			if rmErr := os.Remove(sockPath); rmErr != nil && !os.IsNotExist(rmErr) {
				_ = rmErr
			}
		}()
	}

	layout := NewUpdateLayout(paths.Home)
	currentBuild := func() string {
		p, rErr := filepath.EvalSymlinks(layout.BinLink)
		if rErr != nil {
			return ""
		}
		return p
	}
	startedAs := currentBuild()

	if ln != nil {
		writeFmt(out.w, "mxtp %s runs passes every minute and when poked at %s.\n", CurrentVersion(), sockPath)
	} else {
		writeFmt(out.w, "mxtp %s runs passes every minute.\n", CurrentVersion())
	}

	daemonCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var bgWG sync.WaitGroup

	// Cooperative background cookie sync loop using strict no-redirect HTTPHubTransport (REV-173 Nit #1).
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		runCookieSyncLoop(daemonCtx, paths)
	}()

	// Cooperative background Live Work Board WAL-debounced sync.
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		runBoardSyncLoop(daemonCtx, paths)
	}()

	// Cooperative background external agent backup sync loop (auto-discovers
	// Hub-connected OpenBot workspaces synced for this machine, plus any
	// explicit [[agents]] entries in client.toml; zero overhead when unused).
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		runAgentSyncLoop(daemonCtx, paths)
	}()

	// Cooperative background scheduled-task/routine backup sync loop (opt-in via
	// Hub mixtape/routines.toml or client.toml [routines]; WAL-mtime-gated for
	// zero SQLite forks when idle).
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		runRoutineSyncLoop(daemonCtx, paths)
	}()

	// Optional zero-fork overlay proxy when opted in via [t3] overlay = true or Herdr overlay.
	if t3, t3Err := LoadT3Config(paths.Config); t3Err == nil && (t3.Overlay || overlay.IsHerdrOverlayEnabled(paths.OverlayPaths())) {
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			runOverlayInDaemon(daemonCtx, paths, t3, errOut.w)
		}()
	}

	sess := newRunSession(true)
	var lastErrSaid string

	code := ServeDaemon(daemonCtx, ln, DefaultDaemonTiming(), func(_ DaemonWhy) DaemonAfter {
		if currentBuild() != startedAs {
			writeLine(out.w, "A new mxtp build is installed; exiting so the service starts it.")
			return DaemonAfter{Exit: true, ExitCode: 0}
		}
		ran, runErr := runInSession(daemonCtx, paths, runModeFull, false, sess, out.w, errOut.w)
		if runErr != nil {
			if lastErrSaid != runErr.Error() {
				writeFmt(errOut.w, "mxtp: %v\n", runErr)
				lastErrSaid = runErr.Error()
			}
			return DaemonAfter{}
		}
		lastErrSaid = ""
		if ran.SelfUpdated {
			writeLine(out.w, "A new mxtp build is installed; exiting so the service starts it.")
			return DaemonAfter{Exit: true, ExitCode: 0}
		}
		return DaemonAfter{}
	})

	cancel()
	bgWG.Wait()
	return code, nil
}

func runCookieSyncLoop(ctx context.Context, paths Paths) {
	transport := NewCookieTransport()
	engine := cookies.NewEngine(cookies.CurrentOS())
	defer engine.Zero()
	ticker := time.NewTicker(cookies.TickInterval)
	defer ticker.Stop()

	tick := func() {
		cfg, err := LoadConfig(paths.Config)
		if err != nil {
			return
		}
		localCfg := cookies.LocalConfig{
			Source:   cfg.Cookies.Source,
			Sink:     cfg.Cookies.Sink,
			Browsers: cfg.Cookies.Browsers,
			CDPPort:  cfg.Cookies.EffectiveCDPPort(),
		}
		if syncErr := runCookieSyncOnce(ctx, paths, cfg, localCfg, transport, engine); syncErr != nil {
			_ = syncErr
		}
		ReleaseIdleMemory()
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			tick()
		}
	}
}

func runCookieSyncOnce(ctx context.Context, paths Paths, cfg Config, localCfg cookies.LocalConfig, transport *cookies.HTTPHubTransport, engine *cookies.Engine) error {
	_, err := runCookieSyncDetailed(ctx, paths, cfg, localCfg, transport, engine, false)
	return err
}

func runCookieSyncDetailed(ctx context.Context, paths Paths, cfg Config, localCfg cookies.LocalConfig, transport *cookies.HTTPHubTransport, engine *cookies.Engine, force bool) (cookies.Ticked, error) {
	explicit := engine == nil
	if engine == nil {
		engine = cookies.NewEngine(cookies.CurrentOS())
		defer engine.Zero()
	}
	syncCfg := cookies.SyncConfig{
		Home:      paths.Home,
		StatePath: paths.CookiesState,
		HubURL:    cfg.Hub,
		Token:     cfg.Token.Expose(),
		Local:     localCfg,
	}
	var ticked cookies.Ticked
	switch {
	case force:
		ticked = cookies.TickForce(ctx, syncCfg, transport, engine, true)
	case explicit:
		ticked = cookies.TickExplicit(ctx, syncCfg, transport, engine)
	default:
		ticked = cookies.Tick(ctx, syncCfg, transport, engine)
	}
	if len(ticked.Problems) > 0 {
		return ticked, errors.New(strings.Join(ticked.Problems, "; "))
	}
	return ticked, nil
}

func runBoardSyncLoop(ctx context.Context, paths Paths) {
	t3Dir := board.DefaultT3UserdataDir(paths.Home)
	board.Serve(ctx, t3Dir, func() (board.SyncConfig, board.SyncTransport, board.CollectorConfig, board.ActionRunnerConfig, bool) {
		cfg, err := LoadConfig(paths.Config)
		if err != nil {
			return board.SyncConfig{}, nil, board.CollectorConfig{}, board.ActionRunnerConfig{}, false
		}
		syncCfg := board.SyncConfig{RemoteActionsEnabled: cfg.BoardRemoteActions}
		hubClient := NewBoardHubClient(cfg.Hub, cfg.Token)
		collectorCfg := board.DefaultCollectorConfig(paths.Home, cfg.Machine)
		runnerCfg := defaultBoardActionRunnerConfig(paths.Home, cfg.Machine)
		return syncCfg, hubClient, collectorCfg, runnerCfg, true
	})
}

func defaultBoardActionRunnerConfig(home, configuredMachine string) board.ActionRunnerConfig {
	runnerCfg := board.DefaultActionRunnerConfig(home)
	runnerCfg.MachineName = resolveActionMachineName(configuredMachine)
	return runnerCfg
}

func resolveActionMachineName(configured string) string {
	if name := strings.TrimSpace(configured); name != "" {
		return name
	}
	if host, err := os.Hostname(); err == nil {
		return strings.TrimSpace(host)
	}
	return ""
}

func runOverlayInDaemon(ctx context.Context, paths Paths, t3 T3Config, errOut io.Writer) {
	ovPaths := paths.OverlayPaths()
	ovState, err := overlay.NewState(ovPaths, t3.OverlayPort)
	if err != nil {
		return
	}
	if t3.OverlayFrontendDir != "" {
		resolved, rErr := overlay.ResolveFrontendDir(paths.Home, t3.OverlayFrontendDir)
		if rErr != nil {
			if errOut != nil {
				writeFmt(errOut, "t3-overlay: ignoring invalid overlay_frontend_dir: %v\n", rErr)
			}
		} else if vErr := overlay.ValidateFrontendDirWithIndex(resolved); vErr != nil {
			if errOut != nil {
				writeFmt(errOut, "t3-overlay: ignoring overlay_frontend_dir %s: %v\n", resolved, vErr)
			}
		} else {
			ovState.FrontendDir = resolved
		}
	}
	lc := net.ListenConfig{}
	ln, err := lc.Listen(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", t3.OverlayPort))
	if err != nil {
		return
	}
	if serveErr := ovState.ServeWithSession(ctx, ln); serveErr != nil {
		_ = serveErr
	}
}

type writerPair struct {
	w interface {
		Write([]byte) (int, error)
	}
}
