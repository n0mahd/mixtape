package hub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/keystore"
	"github.com/n0mahd/mixtape/internal/relay"
	"github.com/n0mahd/mixtape/internal/routines"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/tailscale"
	"github.com/n0mahd/mixtape/internal/web"
	"github.com/n0mahd/mixtape/internal/webauth"
)

const (
	// ShutdownDrainTimeout bounds graceful HTTP drain on SIGINT/SIGTERM or restart latch.
	ShutdownDrainTimeout = 8 * time.Second
	// HubMemoryLimitBytes tunes Go runtime memory targeting <= 45 MiB idle RSS.
	HubMemoryLimitBytes int64 = 48 << 20
	// HubGCPercent sets a tighter GC target for low idle RSS.
	HubGCPercent = 50
)

// Usage is the top-level help text for `mxtp hub`.
const Usage = `usage: mxtp hub [serve] [options]          serve the hub (Tailscale or standalone passkey mode)
       mxtp hub init [options]             initialize hub.toml and starter ~/Knowledge (zero-TOML setup)
       mxtp hub setup                      print a one-time link (and QR code) to add a passkey
       mxtp hub pair-local [--config <path>]
                                           print a one-time local pairing code for this machine
       mxtp hub pair-code                  print a one-time pairing code and command for another machine
       mxtp hub token <name>               create a CLI token for managing machines remotely
       mxtp hub keystore <cmd>             manage the hub's post-quantum MCP keystore

Serve options:
  --config <path>                          Override hub.toml path (default: $MIXTAPE_HUB_CONFIG or ~/.config/mixtape/hub.toml)
  --bind <addr>                            Override TCP listen address (passkey / --dev mode)
  --public-url <url>                       Override public_url
  --knowledge <path>                       Override knowledge repo path
  --state-dir <path>                       Override state directory
  --dev                                    Local loopback passkey dev/test mode

Auth modes in hub.toml:
  auth = "tailscale"  (default) Unix socket behind tailscale serve with allowed_logins
  auth = "passkey"    Standalone TCP/socket listener with fail-closed passkey auth (no Tailscale)`

// CLIOptions supplies host metadata (such as binary version) to RunCLI.
type CLIOptions struct {
	Version string
}

// RunCLI executes `mxtp hub <args>` and returns a process exit code.
func RunCLI(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, opts CLIOptions) int {
	home := strings.TrimSpace(os.Getenv("HOME"))
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}
	if home == "" {
		writeLine(stderr, "mxtp hub: HOME is not set")
		return 1
	}

	if len(args) == 0 {
		return runServeCLI(ctx, home, nil, stdout, stderr, opts)
	}
	switch args[0] {
	case "serve":
		return runServeCLI(ctx, home, args[1:], stdout, stderr, opts)
	case "init":
		return RunInitCLI(home, args[1:], stdout, stderr)
	case "setup":
		return runSetupCLI(home, args[1:], stdout, stderr)
	case "pair-code":
		return runPairCodeCLI(home, args[1:], stdout, stderr)
	case "pair-local":
		return runPairLocalCLI(home, args[1:], stdout, stderr)
	case "token":
		if len(args) != 2 || strings.TrimSpace(args[1]) == "" {
			writeLine(stderr, "mxtp hub: token takes a name, such as workstation\n"+Usage)
			return 1
		}
		return runTokenCLI(home, args[1], stdout, stderr)
	case "keystore":
		cfg, err := LoadConfig(ConfigPath(home))
		if err != nil {
			writeLine(stderr, "mxtp hub: "+err.Error())
			return 1
		}
		if kErr := RunKeystore(ResolveStateDir(home, cfg), args[1:], stdin, stdout, stderr); kErr != nil {
			writeLine(stderr, "mxtp hub keystore: "+kErr.Error())
			return 1
		}
		return 0
	case "add-machine":
		writeLine(stderr, "mxtp hub: the hub no longer installs over SSH. From your own computer run `mxtp machines add you@host` (after `mxtp login`), or `mxtp hub pair-code` for the command to run on the machine")
		return 1
	case "-h", "--help", "help":
		writeLine(stdout, Usage+"\n"+KeystoreUsage)
		return 0
	default:
		if strings.HasPrefix(args[0], "-") {
			return runServeCLI(ctx, home, args, stdout, stderr, opts)
		}
		writeLine(stderr, fmt.Sprintf("mxtp hub: unknown command %q\n%s\n%s", args[0], Usage, KeystoreUsage))
		return 1
	}
}

func runSetupCLI(home string, _ []string, stdout, stderr io.Writer) int {
	cfg, err := LoadConfig(ConfigPath(home))
	if err != nil {
		writeLine(stderr, "mxtp hub: "+err.Error())
		return 1
	}
	if strings.TrimSpace(cfg.PublicURL) == "" {
		writeLine(stderr, "mxtp hub: public_url isn't set in the config, so Mixtape is read-only and has no passkeys")
		return 1
	}
	webauth.EnableTestClockForOrigin(cfg.PublicURL)
	stateDir := ResolveStateDir(home, cfg)
	tok, err := hubapi.IssueSetupLink(stateDir, 15*time.Minute)
	if err != nil {
		writeLine(stderr, "mxtp hub: can't write the setup link: "+err.Error())
		return 1
	}
	link := strings.TrimRight(cfg.PublicURL, "/") + "/setup/" + tok.Expose()
	writeLine(stdout, fmt.Sprintf("Open this link to add a passkey (works once, for 15 minutes):\n\n  %s\n", link))
	if qr, ok := webauth.EncodeQR([]byte(link), webauth.ECLevelL); ok {
		writeLine(stdout, "Or scan it with your phone:\n\n"+renderUnicodeQR(qr))
	}
	return 0
}

func renderUnicodeQR(qr *webauth.QRCode) string {
	var b strings.Builder
	quiet := 2
	total := qr.Size + quiet*2
	dark := func(x, y int) bool {
		qx := x - quiet
		qy := y - quiet
		if qx < 0 || qy < 0 || qx >= qr.Size || qy >= qr.Size {
			return false
		}
		return qr.At(qx, qy)
	}
	for y := 0; y < total; y += 2 {
		for x := 0; x < total; x++ {
			top := dark(x, y)
			bot := y+1 < total && dark(x, y+1)
			switch {
			case top && bot:
				b.WriteString("█")
			case top:
				b.WriteString("▀")
			case bot:
				b.WriteString("▄")
			default:
				b.WriteString(" ")
			}
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func runPairCodeCLI(home string, _ []string, stdout, stderr io.Writer) int {
	cfg, err := LoadConfig(ConfigPath(home))
	if err != nil {
		writeLine(stderr, "mxtp hub: "+err.Error())
		return 1
	}
	if strings.TrimSpace(cfg.PublicURL) == "" {
		writeLine(stderr, "mxtp hub: public_url isn't set in the config, so machines can't pair with this hub")
		return 1
	}
	stateDir := ResolveStateDir(home, cfg)
	code, err := IssueLocalPairingCode(stateDir)
	if err != nil {
		writeLine(stderr, "mxtp hub: "+err.Error())
		return 1
	}
	origin := strings.TrimRight(cfg.PublicURL, "/")
	if hubapi.HasBuilds(stateDir) {
		cmd := hubapi.InstallCommand(origin, code)
		writeLine(stdout, fmt.Sprintf("On the machine, as the account Mixtape should manage (works once, for 15 minutes):\n\n  %s\n\nOr from another computer:\n\n  ssh you@machine '%s'\n\nOr, from a computer where mxtp has a CLI token (`mxtp hub token <name>`):\n\n  mxtp machines add you@machine", cmd, cmd))
	} else {
		writeLine(stdout, fmt.Sprintf("Pairing code (works once, for 15 minutes):\n\n  Hub:  %s\n  Code: %s\n\nPaste these into Mixtape Desktop, or run on a machine where mxtp is already installed:\n\n  mxtp pair %s %s\n\nNote: %s (Only needed for `curl %s/install | sh`.)", origin, code, origin, code, hubapi.NoBuildsMessage, origin))
	}
	return 0
}

func runPairLocalCLI(home string, args []string, stdout, stderr io.Writer) int {
	cfgOverride := ""
	for i := 0; i < len(args); i++ {
		if args[i] == "--config" && i+1 < len(args) {
			i++
			cfgOverride = args[i]
		}
	}
	ctxInfo, err := LoadLocalPairContext(home, cfgOverride)
	if err != nil {
		writeLine(stderr, "mxtp hub pair-local: "+err.Error())
		return 1
	}
	code, err := IssueLocalPairingCode(ctxInfo.StateDir)
	if err != nil {
		writeLine(stderr, "mxtp hub pair-local: "+err.Error())
		return 1
	}
	writeLine(stdout, fmt.Sprintf("mxtp pair %s %s", ctxInfo.Origin, code))
	return 0
}

func runTokenCLI(home, name string, stdout, stderr io.Writer) int {
	cfg, err := LoadConfig(ConfigPath(home))
	if err != nil {
		writeLine(stderr, "mxtp hub: "+err.Error())
		return 1
	}
	if strings.TrimSpace(cfg.PublicURL) == "" {
		writeLine(stderr, "mxtp hub: public_url isn't set in the config, so machines can't connect with a CLI token")
		return 1
	}
	stateDir := ResolveStateDir(home, cfg)
	tokens, err := webauth.OpenCLITokens(stateDir)
	if err != nil {
		writeLine(stderr, "mxtp hub: "+err.Error())
		return 1
	}
	rec, raw, err := tokens.Create(name)
	if err != nil {
		writeLine(stderr, "mxtp hub: "+err.Error())
		return 1
	}
	origin := strings.TrimRight(cfg.PublicURL, "/")
	writeLine(stdout, fmt.Sprintf("Created CLI token %q (shown once; revoke anytime in Settings -> CLI tokens).\n\nRun on that machine, and paste the token when it asks (it stays out of shell history):\n\n  mxtp login %s\n\nToken:\n\n  %s", rec.Name, origin, raw.Expose()))
	return 0
}

// ServeOptions configures Serve programmatically (used by CLI and integration tests).
type ServeOptions struct {
	Home       string
	ConfigPath string
	Version    string
	DevMode    bool
	Stdout     io.Writer
	Stderr     io.Writer
	OnListen   func(addr string)
}

type serveFlags struct {
	configPath string
	bind       string
	publicURL  string
	knowledge  string
	stateDir   string
	dev        bool
}

func parseServeFlags(args []string) (serveFlags, error) {
	var f serveFlags
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--config":
			i++
			if i >= len(args) {
				return f, errors.New("--config requires a path")
			}
			f.configPath = args[i]
		case "--bind":
			i++
			if i >= len(args) {
				return f, errors.New("--bind requires an IP:port address")
			}
			f.bind = args[i]
		case "--public-url":
			i++
			if i >= len(args) {
				return f, errors.New("--public-url requires a URL")
			}
			f.publicURL = args[i]
		case "--knowledge":
			i++
			if i >= len(args) {
				return f, errors.New("--knowledge requires a path")
			}
			f.knowledge = args[i]
		case "--state-dir":
			i++
			if i >= len(args) {
				return f, errors.New("--state-dir requires a path")
			}
			f.stateDir = args[i]
		case "--dev":
			f.dev = true
		case "-h", "--help":
			return f, errors.New(Usage)
		default:
			return f, fmt.Errorf("unknown serve option %q", args[i])
		}
	}
	return f, nil
}

func runServeCLI(ctx context.Context, home string, args []string, stdout, stderr io.Writer, opts CLIOptions) int {
	flags, err := parseServeFlags(args)
	if err != nil {
		writeLine(stderr, err.Error())
		if strings.HasPrefix(err.Error(), "usage:") {
			return 0
		}
		return 1
	}

	var cfg Config
	cfgPath := flags.configPath
	if cfgPath == "" {
		cfgPath = ConfigPath(home)
	}
	loadedFromFile := false
	if loaded, lErr := LoadConfig(cfgPath); lErr == nil {
		cfg = loaded
		loadedFromFile = true
	} else if flags.dev {
		bind := flags.bind
		if bind == "" {
			bind = DefaultPasskeyBind
		}
		pub := flags.publicURL
		if pub == "" {
			if ap, pErr := netip.ParseAddrPort(bind); pErr == nil {
				pub = fmt.Sprintf("http://localhost:%d", ap.Port())
			} else {
				pub = "http://localhost:7443"
			}
		}
		know := flags.knowledge
		if know == "" {
			know = filepath.Join(home, "Knowledge")
		}
		cfg = Config{
			Auth:      AuthModePasskey,
			Bind:      bind,
			PublicURL: pub,
			Knowledge: know,
			StateDir:  flags.stateDir,
		}
	} else {
		writeLine(stderr, "mxtp hub: "+lErr.Error())
		return 1
	}

	if flags.bind != "" {
		cfg.Bind = flags.bind
	}
	if flags.publicURL != "" {
		cfg.PublicURL = flags.publicURL
	}
	if flags.knowledge != "" {
		cfg.Knowledge = flags.knowledge
	}
	if flags.stateDir != "" {
		cfg.StateDir = flags.stateDir
	}
	if flags.dev {
		cfg.Auth = AuthModePasskey
		cfg.AllowedLogins = nil
		cfg.ServeUID = nil
	}

	serveCfgPath := ""
	if loadedFromFile {
		serveCfgPath = cfgPath
	}
	restartPath, serveErr := Serve(ctx, cfg, ServeOptions{
		Home:       home,
		ConfigPath: serveCfgPath,
		Version:    opts.Version,
		DevMode:    flags.dev || os.Getenv("MIXTAPE_HUB_TEST_PASSKEY") != "",
		Stdout:     stdout,
		Stderr:     stderr,
	})
	if serveErr != nil {
		writeLine(stderr, "mxtp hub: "+serveErr.Error())
		return 1
	}
	if restartPath != "" {
		if exErr := execUpdatedBinary(restartPath, os.Args[1:]); exErr != nil {
			writeLine(stderr, fmt.Sprintf("mxtp hub: failed to re-exec updated binary %s: %v", restartPath, exErr))
			return 1
		}
	}
	return 0
}

// Serve runs the complete Mixtape Hub HTTP server until ctx is cancelled or the
// Hub self-updater triggers an in-place restart (returning the new executable path).
func Serve(ctx context.Context, cfg Config, opts ServeOptions) (string, error) {
	// Tune Go GC and memory ceiling targeting <= 45 MiB idle RSS.
	debug.SetGCPercent(HubGCPercent)
	debug.SetMemoryLimit(HubMemoryLimitBytes)

	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	if opts.Stdout == nil {
		opts.Stdout = io.Discard
	}

	plan, err := ValidateConfig(cfg)
	if err != nil {
		return "", err
	}

	var preparedTunnel *relay.PreparedTunnel
	if cfg.Tunnel != nil {
		pt, tErr := relay.PrepareTunnel(opts.Home, *cfg.Tunnel)
		if tErr != nil {
			return "", tErr
		}
		preparedTunnel = pt
		defer func() {
			if preparedTunnel != nil {
				preparedTunnel.Close()
			}
		}()
	}

	var projects []store.Project
	if strings.TrimSpace(cfg.ProjectsDir) != "" {
		found, _ := store.DiscoverProjects(ExpandPath(opts.Home, cfg.ProjectsDir))
		projects = found
	}
	sources := store.Sources{
		Home:         opts.Home,
		Knowledge:    ExpandPath(opts.Home, cfg.Knowledge),
		PublicSkills: expandOptional(opts.Home, cfg.PublicSkills),
		Projects:     projects,
	}
	hubName := cfg.HubName
	if hubName == "" {
		hubName = store.MachineHostname()
	}
	stateDir := ResolveStateDir(opts.Home, cfg)

	firstRun := 30 * time.Minute
	if plan.Mode == AuthModePasskey {
		firstRun = 0
	} else if cfg.FirstRunMinutes != nil {
		mins := *cfg.FirstRunMinutes
		if mins > 10080 {
			mins = 10080
		}
		firstRun = time.Duration(mins) * time.Minute // #nosec G115 -- clamped to <= 10080 minutes
	}

	var writer *hubapi.Writer
	if strings.TrimSpace(cfg.PublicURL) != "" {
		wr, wErr := hubapi.OpenWriter(cfg.PublicURL, stateDir, firstRun)
		if wErr != nil {
			return "", fmt.Errorf("can't set up passkeys: %w", wErr)
		}
		writer = wr
		if _, upErr := keystore.UpgradeOnStartup(stateDir); upErr != nil {
			writer.Close()
			return "", fmt.Errorf("can't upgrade keystore to post-quantum: %w", upErr)
		}
	}

	if plan.Mode == AuthModePasskey && writer != nil && !writer.Signer.HasKeys() {
		tok, tErr := hubapi.IssueSetupLink(stateDir, 15*time.Minute)
		if tErr == nil {
			link := strings.TrimRight(writer.Origin, "/") + "/setup/" + tok.Expose()
			writeLine(opts.Stderr, fmt.Sprintf("\nOpen this one-time link to register your first passkey: %s\n(Works once, for 15 minutes. Run `mxtp hub setup` anytime for a new link.)\n", link))
		}
	}

	state := hubapi.NewState(sources, hubName, cfg.Machines, writer)
	defer state.Close()

	// Configure bubblewrap isolation walls on MCP gateway and log status on startup.
	iso := gateway.DetectIsolationFromEnv()
	writeLine(opts.Stderr, iso.Describe())
	walls := gateway.Walls{
		Isolation: iso,
		Hidden:    collectHiddenPaths(opts.Home, cfg, stateDir, projects),
	}
	state.WithHubWalls(walls)

	// Open artifact store and ensure routine state store is wired when writable.
	if writer != nil {
		quota := artifacts.DefaultQuotaBytes
		if cfg.ArtifactQuotaMB != nil {
			quota = (*cfg.ArtifactQuotaMB) * (1 << 20)
		}
		if artStore, aErr := store.OpenFSArtifactStore(stateDir, quota); aErr == nil {
			state.WithArtifacts(artStore)
		}
		if state.RoutineStates == nil {
			if rtStore, rErr := routines.OpenFileStateStore(stateDir); rErr == nil {
				state.WithRoutineStates(rtStore)
			}
		}
	}

	var access hubapi.Access
	if plan.Mode == AuthModePasskey {
		access = hubapi.PasskeyOnlyAccess()
	} else {
		access = hubapi.TailscaleAccess(cfg.AllowedLogins, tailscale.NewServe(plan.ServeUID))
	}

	serveCtx, cancelServe := context.WithCancel(ctx)
	defer cancelServe()

	tunMgr := NewTunnelManager(TunnelManagerOptions{
		Home:         opts.Home,
		ConfigPath:   opts.ConfigPath,
		StateDir:     stateDir,
		AuthMode:     plan.Mode,
		ArtifactBind: cfg.ArtifactBind,
		State:        state,
		BaseCtx:      serveCtx,
	})
	state.WithTunnelManager(tunMgr)
	defer tunMgr.Stop()

	pubMgr := &publicListenerManager{}
	artCfg := web.ArtifactConfig{
		PublicURL:   cfg.ArtifactPublicURL,
		Bind:        cfg.ArtifactBind,
		DNSResolver: cfg.ArtifactDNSResolver,
	}
	webSrv := web.NewServer(
		state,
		access,
		web.WithArtifactConfig(artCfg),
		web.WithArtifactFileLocks(cfg.ArtifactBind != "", cfg.ArtifactPublicURL != ""),
		web.WithPublicListenerControl(pubMgr),
		web.WithVersion(opts.Version),
		web.WithDevTestMode(opts.DevMode),
	)
	pubMgr.init(state, webSrv.ArtifactsRuntime())

	// Start isolated public artifact listener if configured.
	if bindStr := webSrv.ArtifactsRuntime().Config().Bind; bindStr != "" {
		if ap, pErr := netip.ParseAddrPort(bindStr); pErr == nil {
			if aErr := pubMgr.Apply(ctx, &ap); aErr != nil && cfg.ArtifactBind != "" {
				return "", aErr
			}
		} else if cfg.ArtifactBind != "" {
			return "", fmt.Errorf("artifact_bind %q isn't a valid IP:port address", bindStr)
		}
	}
	defer func() { ignoreErr(pubMgr.Apply(context.Background(), nil)) }()

	// Load signed MCP gateway servers and start background watchers.
	state.LoadGateway(ctx)
	state.Slices.Watch(sources, nil)

	restartCh := make(chan string, 1)
	if state.HubUpdater != nil {
		state.HubUpdater.SetRestartHandler(func(execPath string) {
			select {
			case restartCh <- execPath:
			default:
			}
			cancelServe()
		})
		state.HubUpdater.StartBackgroundCheck(serveCtx)
	}

	// Background sync loop (decision 0108): nudges delegated release when active.
	if writer != nil {
		go runBackgroundSyncLoop(serveCtx, state)
	}

	type boundServer struct {
		srv *http.Server
		ln  net.Listener
	}
	var (
		bound      []boundServer
		boundTCP   netip.AddrPort
		hasTCP     bool
		cleanupSck string
		lc         net.ListenConfig
	)
	closeBound := func() {
		for _, b := range bound {
			ignoreErr(b.ln.Close())
		}
	}

	if plan.Mode == AuthModeTailscale {
		sockPath := resolveTailscaleSocket(opts.Home, plan.Socket)
		ln, lErr := bindPrivateUnixSocket(serveCtx, sockPath)
		if lErr != nil {
			return "", lErr
		}
		ownUID, pErr := checkSocketDirPrivate(sockPath)
		if pErr != nil {
			ignoreErr(ln.Close())
			ignoreErr(os.Remove(sockPath))
			return "", pErr
		}
		if warn, uErr := serveUIDCheck(plan.ServeUID, ownUID); uErr != nil {
			ignoreErr(ln.Close())
			ignoreErr(os.Remove(sockPath))
			return "", uErr
		} else if warn != "" {
			writeLine(opts.Stderr, "mxtp hub: "+warn)
		}
		cleanupSck = sockPath
		srv := newHubHTTPServer(webSrv.Handler(), true)
		bound = append(bound, boundServer{srv: srv, ln: ln})
		writeLine(opts.Stderr, "mxtp hub: listening on "+sockPath+" (tailscale mode)")
		if opts.OnListen != nil {
			opts.OnListen(sockPath)
		}
	} else {
		if plan.TCP != nil {
			ln, lErr := lc.Listen(serveCtx, "tcp", plan.TCP.String())
			if lErr != nil {
				return "", fmt.Errorf("can't listen on %s: %w", plan.TCP.String(), lErr)
			}
			if ta, ok := ln.Addr().(*net.TCPAddr); ok {
				if ap, errAP := netip.ParseAddrPort(ta.String()); errAP == nil {
					boundTCP = ap
					hasTCP = true
				}
			}
			srv := newHubHTTPServer(webSrv.Handler(), false)
			bound = append(bound, boundServer{srv: srv, ln: ln})
			writeLine(opts.Stderr, "mxtp hub: listening on "+ln.Addr().String()+" (passkey-only mode)")
			if opts.OnListen != nil {
				opts.OnListen(ln.Addr().String())
			}
		}
		if strings.TrimSpace(plan.Socket) != "" {
			sockPath := ExpandPath(opts.Home, plan.Socket)
			ln, lErr := bindPrivateUnixSocket(serveCtx, sockPath)
			if lErr != nil {
				closeBound()
				return "", lErr
			}
			if _, pErr := checkSocketDirPrivate(sockPath); pErr != nil {
				ignoreErr(ln.Close())
				ignoreErr(os.Remove(sockPath))
				closeBound()
				return "", pErr
			}
			cleanupSck = sockPath
			srv := newHubHTTPServer(webSrv.Handler(), false)
			bound = append(bound, boundServer{srv: srv, ln: ln})
			writeLine(opts.Stderr, "mxtp hub: listening on "+sockPath+" (passkey-only mode)")
		}
	}
	if cleanupSck != "" {
		defer func() { ignoreErr(os.Remove(cleanupSck)) }()
	}

	if hasTCP {
		tunMgr.SetBindAddr(boundTCP)
	}
	if preparedTunnel != nil && hasTCP {
		pt := preparedTunnel
		preparedTunnel = nil
		if tErr := tunMgr.StartBootTunnel(pt, *cfg.Tunnel, cfg.PublicURL); tErr != nil {
			closeBound()
			return "", tErr
		}
	}

	errCh := make(chan error, len(bound))
	var wg sync.WaitGroup
	for _, b := range bound {
		wg.Add(1)
		srv := b.srv
		ln := b.ln
		go func() {
			defer wg.Done()
			if sErr := srv.Serve(ln); sErr != nil && !errors.Is(sErr, http.ErrServerClosed) {
				errCh <- sErr
			}
		}()
	}

	var serveErr error
	select {
	case <-serveCtx.Done():
	case sErr := <-errCh:
		serveErr = sErr
		cancelServe()
	}

	// End all SSE streams immediately so graceful drain completes promptly.
	state.StopEvents()
	ignoreErr(pubMgr.Apply(context.Background(), nil))

	drainCtx, drainCancel := context.WithTimeout(context.Background(), ShutdownDrainTimeout)
	defer drainCancel()
	for _, b := range bound {
		if shErr := b.srv.Shutdown(drainCtx); shErr != nil {
			ignoreErr(b.srv.Close())
		}
	}
	wg.Wait()
	tunMgr.Stop()

	var restartPath string
	select {
	case restartPath = <-restartCh:
	default:
	}
	return restartPath, serveErr
}

func newHubHTTPServer(handler http.Handler, peerCred bool) *http.Server {
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	if peerCred {
		srv.ConnContext = tailscale.ConnContext
	}
	return srv
}

func resolveTailscaleSocket(home, configured string) string {
	if strings.TrimSpace(configured) != "" {
		return ExpandPath(home, configured)
	}
	if rt := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); rt != "" {
		return filepath.Join(rt, "mixtape", "hub.sock")
	}
	return filepath.Join(home, ".local", "state", "mixtape-hub", "hub.sock")
}

func serveUIDCheck(serveUID, ownUID uint32) (string, error) {
	if serveUID == ownUID {
		return fmt.Sprintf("serve_uid is this hub's own user id (%d), so any process running as this user can claim a Tailscale login", ownUID), nil
	}
	if serveUID == tailscale.DefaultServeUID {
		return "", nil
	}
	return "", fmt.Errorf("serve_uid = %d can't work: only root (0) and this hub's own user (%d) can open the hub's socket, so tailscaled must run as one of them; set serve_uid to 0, or leave it out", serveUID, ownUID)
}

func bindPrivateUnixSocket(ctx context.Context, sockPath string) (net.Listener, error) {
	dir := filepath.Dir(sockPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("can't create %s: %w", dir, err)
	}
	if err := os.Remove(sockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("can't replace %s: %w", sockPath, err)
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", sockPath)
	if err != nil {
		return nil, fmt.Errorf("can't listen on %s: %w", sockPath, err)
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		ignoreErr(ln.Close())
		ignoreErr(os.Remove(sockPath))
		return nil, fmt.Errorf("can't restrict %s: %w", sockPath, err)
	}
	return ln, nil
}

func expandOptional(home, raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	return ExpandPath(home, raw)
}

func collectHiddenPaths(home string, cfg Config, stateDir string, projects []store.Project) []string {
	cfgFile := ConfigPath(home)
	hidden := []string{
		cfgFile,
		filepath.Dir(cfgFile),
		ExpandPath(home, cfg.Knowledge),
		stateDir,
	}
	if cfg.PublicSkills != "" {
		hidden = append(hidden, ExpandPath(home, cfg.PublicSkills))
	}
	if cfg.ProjectsDir != "" {
		hidden = append(hidden, ExpandPath(home, cfg.ProjectsDir))
	}
	if rt := os.Getenv("XDG_RUNTIME_DIR"); rt != "" {
		hidden = append(hidden, rt)
	}
	for _, p := range projects {
		hidden = append(hidden, p.Root)
	}
	return hidden
}

func runBackgroundSyncLoop(ctx context.Context, state *hubapi.State) {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	var lastFP uint64
	hasFP := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if state.Writer == nil || !state.Writer.Delegation.IsActive(webauth.NowUnix()) {
				continue
			}
			fp := store.Fingerprint(state.Sources, nil)
			shouldNudge := hasFP && fp != lastFP
			if !shouldNudge {
				if repo, err := state.Writer.Repo(state.Sources.Knowledge); err == nil {
					if info, iErr := repo.RemoteInfo(); iErr == nil && info.Ahead != nil && *info.Ahead > 0 {
						shouldNudge = true
					}
				}
			}
			if shouldNudge {
				hubapi.NudgeSync(state)
			}
			lastFP = fp
			hasFP = true
		}
	}
}

// ---------------------------------------------------------------- Live Public Artifact Listener Manager

type publicListenerManager struct {
	mu      sync.Mutex
	state   *hubapi.State
	rt      *web.ArtifactRuntime
	running *runningPublicListener
}

type runningPublicListener struct {
	addr netip.AddrPort
	srv  *http.Server
	done chan struct{}
}

func (m *publicListenerManager) init(state *hubapi.State, rt *web.ArtifactRuntime) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state = state
	m.rt = rt
}

func (m *publicListenerManager) Apply(ctx context.Context, addr *netip.AddrPort) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if addr == nil {
		if m.running != nil {
			m.stopRunningLocked(m.running)
			m.running = nil
		}
		return nil
	}
	if m.running != nil && m.running.addr == *addr {
		return nil
	}
	// Bind-before-stop: a bind error leaves the currently working listener running.
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", addr.String())
	if err != nil {
		return fmt.Errorf("could not bind public artifact listener on %s: %w", addr.String(), err)
	}
	srv := &http.Server{
		Handler:           web.PublicHandler(m.state, m.rt),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if sErr := srv.Serve(ln); sErr != nil && !errors.Is(sErr, http.ErrServerClosed) {
			_ = sErr
		}
	}()
	prev := m.running
	m.running = &runningPublicListener{addr: *addr, srv: srv, done: done}
	if prev != nil {
		m.stopRunningLocked(prev)
	}
	return nil
}

func (m *publicListenerManager) stopRunningLocked(r *runningPublicListener) {
	shCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := r.srv.Shutdown(shCtx); err != nil {
		ignoreErr(r.srv.Close())
	}
	<-r.done
}

func writeLine(w io.Writer, msg string) {
	if w == nil {
		return
	}
	_, err := fmt.Fprintln(w, msg)
	ignoreErr(err)
}

func ignoreErr(err error) {
	_ = err
}

// ValidateExecBinary verifies that execPath is an absolute, symlink-free,
// regular, executable file before re-execing an updated Hub binary.
func ValidateExecBinary(execPath string) error {
	if !filepath.IsAbs(execPath) {
		return fmt.Errorf("hub exec path must be absolute: %q", execPath)
	}
	if err := safefs.CheckNoSymlinksAlong(execPath); err != nil {
		return fmt.Errorf("hub exec path contains symlink or traversal: %w", err)
	}
	info, err := os.Lstat(execPath)
	if err != nil {
		return fmt.Errorf("stat hub exec path: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("hub exec path is not a regular file: %q", execPath)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("hub exec path is not executable: %q", execPath)
	}
	return nil
}
