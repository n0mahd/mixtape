package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/board"
	"github.com/n0mahd/mixtape/internal/client/ui"
	"github.com/n0mahd/mixtape/internal/cookies"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/crypto"
	"golang.org/x/sys/unix"
)

// ClientUsage is the top-level `mxtp --help` output.
const ClientUsage = `usage:
  mxtp pair <hub-url> <code> [--machine NAME] [--adopt DIR]... [--memory-store DIR]
  mxtp run [--dry-run | --summary]
  mxtp sync [--dry-run | --summary]
  mxtp preview
  mxtp daemon
  mxtp wake [--trigger=systemd|launchd|exec]
  mxtp --version | version
  mxtp status [--json]
  mxtp mcp-stdio [--server <name>]
  mxtp mcp-proxy [server|all]
  mxtp sandbox-paths
  mxtp ui [--print]
  mxtp t3-overlay [enable [--configure-t3-desktop] [--port 47391] [--frontend-dir DIR] | disable | status [--json] | serve [--port 47391] [--frontend-dir DIR]]
  mxtp herdr-overlay [enable [--port 47391] | disable | status [--json]]
  mxtp themes [status [--json] | apply <herdr-desktop|t3> | remove <herdr-desktop|t3>]
  mxtp dream [status [--json] | configure ... | run [--light|--deep] [--agent A] [--dry-run]]
  mxtp board [status [--local] [--machine M] [--project P] [--json] | reply | signal | resume | withdraw | context | previews list|fetch | actions | remote-actions | sync]
  mxtp login <hub-url> [token]
  mxtp pair-code
  mxtp machines [list | add <user@host> | track <name> | remove <name-or-id>]
  mxtp hub [serve|init|setup|pair-local|pair-code|token|keystore]
  mxtp relay --domain <domain> --tokens <tokens.toml> [--bind 127.0.0.1:8443]
  mxtp gateway status

The hub, from the terminal (add --json for JSON output):
` + AdminUsage

type runMode uint8

const (
	runModeFull runMode = iota
	runModeDryRun
	runModeSummary
)

type runSession struct {
	warm        *Warm
	backoff     OutboxBackoff
	unreachable bool
}

func newRunSession(daemon bool) *runSession {
	w := ColdWarm()
	if daemon {
		w = DaemonWarm()
	}
	return &runSession{warm: w}
}

type runOutcome struct {
	ExitCode    int
	SelfUpdated bool
}

// RunCLI executes the full `mxtp` client command set (excluding argv[0]).
// Returns a process exit code (0 on success, non-zero on failure).
func RunCLI(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 2 && args[0] == "artifacts" && args[1] == "nudge" {
		RunArtifactsNudge(stdin, stdout)
		return 0
	}
	if len(args) == 1 && (args[0] == "--version" || args[0] == "-V" || args[0] == "version") {
		writeLine(stdout, FormatVersion())
		return 0
	}
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		writeLine(stdout, ClientUsage)
		return 0
	}
	if len(args) == 0 {
		writeLine(stderr, ClientUsage)
		return 1
	}
	if args[0] == "help" && len(args) >= 2 {
		if printNounHelp(stdout, args[1], args[2:]) {
			return 0
		}
		writeFmt(stderr, "mxtp: unknown command %q\n%s\n", args[1], ClientUsage)
		return 1
	}
	if len(args) >= 2 && isHelpRequest(args[1:]) {
		if printNounHelp(stdout, args[0], args[1:]) {
			return 0
		}
	}

	home, err := resolveHome()
	if err != nil {
		writeFmt(stderr, "mxtp: %v\n", err)
		return 1
	}
	paths := NewPaths(home)

	code, runErr := dispatchClient(ctx, paths, args, stdin, stdout, stderr)
	if runErr != nil {
		writeFmt(stderr, "mxtp: %v\n", runErr)
		if code == 0 {
			return 1
		}
		return code
	}
	return code
}

func resolveHome() (string, error) {
	h := os.Getenv("HOME")
	if h == "" || !filepath.IsAbs(h) {
		return "", errors.New("HOME isn't set to an absolute path")
	}
	return h, nil
}

func defaultMachineName() string {
	h, err := os.Hostname()
	if err != nil || strings.TrimSpace(h) == "" {
		return "machine"
	}
	short, _, _ := strings.Cut(strings.TrimSpace(h), ".")
	return strings.ToLower(short)
}

func dispatchClient(ctx context.Context, paths Paths, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	cmd := args[0]
	rest := args[1:]

	if isHelpRequest(rest) && printNounHelp(stdout, cmd, rest) {
		return 0, nil
	}

	switch cmd {
	case "pair":
		return runPairCmd(ctx, paths, rest, stdout)
	case "run", "sync":
		if cmd == "sync" && len(rest) > 0 && (rest[0] == "status" || rest[0] == "pause" || rest[0] == "lock") {
			cli, err := LoadCLIConfig(paths.CLI)
			if err != nil {
				return 1, err
			}
			return 0, RunAdminNoun(ctx, defaultHubHTTP, cli.Hub, cli.Token, "sync", rest, stdin, stdout, stderr)
		}
		return runSyncCmd(ctx, paths, rest, stdout, stderr)
	case "preview":
		return runSyncCmd(ctx, paths, []string{"--dry-run"}, stdout, stderr)
	case "daemon":
		return RunDaemon(ctx, paths, writerPair{w: stdout}, writerPair{w: stderr})
	case "wake":
		trig := DetectWakeTrigger()
		if len(rest) == 1 {
			if raw, ok := strings.CutPrefix(rest[0], "--trigger="); ok {
				parsed, okP := ParseWakeTrigger(raw)
				if !okP {
					return 1, errors.New(ClientUsage)
				}
				trig = parsed
			} else {
				return 1, errors.New(ClientUsage)
			}
		} else if len(rest) == 2 && rest[0] == "--trigger" {
			parsed, okP := ParseWakeTrigger(rest[1])
			if !okP {
				return 1, errors.New(ClientUsage)
			}
			trig = parsed
		} else if len(rest) > 0 {
			return 1, errors.New(ClientUsage)
		}
		return 0, RunWake(ctx, paths, trig, stdout, stderr)
	case "status":
		if len(rest) == 1 && rest[0] == "--json" {
			st := CollectStatus(ctx, paths)
			data, err := json.MarshalIndent(st, "", "  ")
			if err != nil {
				return 1, err
			}
			writeLine(stdout, string(data))
			return 0, nil
		}
		if len(rest) > 0 {
			return 1, errors.New("usage: mxtp status [--json]")
		}
		return 0, runStatusText(ctx, paths, stdout)
	case "mcp-stdio":
		return 0, RunMCPStdioCLI(ctx, paths, rest, stdin, stdout, stderr)
	case "mcp-proxy":
		server := "all"
		if len(rest) == 1 {
			server = rest[0]
		} else if len(rest) > 1 {
			return 1, errors.New("usage: mxtp mcp-proxy [server|all]")
		}
		return 0, RunMCPProxy(ctx, paths, server, stdin, stdout, stderr)
	case "sandbox-paths":
		return 0, runSandboxPaths(paths, stdout, stderr)
	case "ui":
		mode := ui.OpenBrowser
		if len(rest) == 1 && rest[0] == "--print" {
			mode = ui.OpenPrint
		} else if len(rest) > 0 {
			return 1, errors.New("usage: mxtp ui [--print]")
		}
		return 0, ui.Run(ctx, NewLocalUIBackend(paths, defaultHubHTTP), mode, RuntimeDir(), stdout)
	case "t3-overlay":
		return 0, runT3OverlayCLI(ctx, paths, rest, stdout)
	case "herdr-overlay":
		return 0, runHerdrOverlayCLI(ctx, paths, rest, stdout)
	case "themes":
		return 0, runThemesCLI(ctx, paths, rest, stdout)
	case "dream":
		return 0, RunDreamCLI(ctx, paths, rest, stdout, stderr)
	case "board":
		return 0, runLocalBoardCLI(ctx, paths, rest, stdout, stderr)
	case "relay":
		return 0, RunRelayCLI(ctx, rest, stdout)
	case "gateway":
		return 0, runGatewayCLI(paths, stdout)
	case "login", "auth":
		return 0, runLoginCmd(ctx, paths, rest, stdin, stdout)
	case "pair-code":
		return 0, runPairCodeCmd(ctx, paths, stdout)
	case "machines":
		return 0, runMachinesCmd(ctx, paths, rest, stdout, stderr)
	case "cookies":
		if isLocalCookieSubcmd(rest) {
			return 0, runLocalCookiesCLIWithIO(ctx, paths, rest, stdin, stdout, stderr)
		}
		cli, err := LoadCLIConfig(paths.CLI)
		if err != nil {
			return 1, err
		}
		return 0, RunAdminNoun(ctx, defaultHubHTTP, cli.Hub, cli.Token, "cookies", rest, stdin, stdout, stderr)
	case "skills":
		if len(rest) > 0 && rest[0] == "propose" {
			return 0, RunSkillsProposeCLI(ctx, paths, rest[1:], stdout, stderr)
		}
		cli, err := LoadCLIConfig(paths.CLI)
		if err != nil {
			return 1, err
		}
		return 0, RunAdminNoun(ctx, defaultHubHTTP, cli.Hub, cli.Token, "skills", rest, stdin, stdout, stderr)
	case "hooks":
		if len(rest) > 0 && rest[0] == "propose" {
			return 0, RunHooksProposeCLI(ctx, paths, rest[1:], stdout, stderr)
		}
		cli, err := LoadCLIConfig(paths.CLI)
		if err != nil {
			return 1, err
		}
		return 0, RunAdminNoun(ctx, defaultHubHTTP, cli.Hub, cli.Token, "hooks", rest, stdin, stdout, stderr)
	case "instructions":
		if len(rest) > 0 && rest[0] == "propose" {
			return 0, RunInstructionsProposeCLI(ctx, paths, rest[1:], stdout, stderr)
		}
		cli, err := LoadCLIConfig(paths.CLI)
		if err != nil {
			return 1, err
		}
		return 0, RunAdminNoun(ctx, defaultHubHTTP, cli.Hub, cli.Token, "instructions", rest, stdin, stdout, stderr)
	case "memory":
		if len(rest) > 0 && rest[0] == "propose" {
			return 0, RunMemoryProposeCLI(ctx, paths, rest[1:], stdout, stderr)
		}
		cli, err := LoadCLIConfig(paths.CLI)
		if err != nil {
			return 1, err
		}
		return 0, RunAdminNoun(ctx, defaultHubHTTP, cli.Hub, cli.Token, "memory", rest, stdin, stdout, stderr)
	case "mcp":
		if len(rest) > 0 && rest[0] == "propose" {
			return 0, RunMCPProposeCLI(ctx, paths, rest[1:], stdout, stderr)
		}
		cli, err := LoadCLIConfig(paths.CLI)
		if err != nil {
			return 1, err
		}
		return 0, RunAdminNoun(ctx, defaultHubHTTP, cli.Hub, cli.Token, "mcp", rest, stdin, stdout, stderr)
	case "subagents":
		if len(rest) > 0 && rest[0] == "propose" {
			return 0, RunSubagentsProposeCLI(ctx, paths, rest[1:], stdout, stderr)
		}
		cli, err := LoadCLIConfig(paths.CLI)
		if err != nil {
			return 1, err
		}
		return 0, RunAdminNoun(ctx, defaultHubHTTP, cli.Hub, cli.Token, "subagents", rest, stdin, stdout, stderr)
	case "artifacts":
		return 0, runArtifactsCmd(ctx, paths, rest, stdin, stdout, stderr)
	case "agents":
		if len(rest) > 0 && rest[0] == "sync" {
			return 0, RunLocalAgentsSync(ctx, paths, defaultHubHTTP, rest[1:], stdout, stderr)
		}
		cli, err := LoadCLIConfig(paths.CLI)
		if err != nil {
			return 1, err
		}
		return 0, RunAdminNoun(ctx, defaultHubHTTP, cli.Hub, cli.Token, "agents", rest, stdin, stdout, stderr)
	case "routines":
		if len(rest) > 0 && rest[0] == "sync" {
			return 0, RunLocalRoutinesSync(ctx, paths, defaultHubHTTP, rest[1:], stdout, stderr)
		}
		cli, err := LoadCLIConfig(paths.CLI)
		if err != nil {
			return 1, err
		}
		return 0, RunAdminNoun(ctx, defaultHubHTTP, cli.Hub, cli.Token, "routines", rest, stdin, stdout, stderr)
	default:
		if slices.Contains(AdminNouns, cmd) {
			cli, err := LoadCLIConfig(paths.CLI)
			if err != nil {
				return 1, err
			}
			return 0, RunAdminNoun(ctx, defaultHubHTTP, cli.Hub, cli.Token, cmd, rest, stdin, stdout, stderr)
		}
		return 1, errors.New(ClientUsage)
	}
}

func runPairCmd(ctx context.Context, paths Paths, args []string, stdout io.Writer) (int, error) {
	if len(args) < 2 {
		return 1, errors.New("usage: mxtp pair <hub-url> <code> [--machine NAME] [--adopt DIR]... [--memory-store DIR]")
	}
	hub := args[0]
	code := args[1]
	machine := ""
	var adopt []string
	memoryStore := ""
	for i := 2; i < len(args); i++ {
		if i+1 >= len(args) {
			return 1, errors.New(ClientUsage)
		}
		switch args[i] {
		case "--machine":
			machine = args[i+1]
		case "--adopt":
			adopt = append(adopt, args[i+1])
		case "--memory-store":
			memoryStore = args[i+1]
		default:
			return 1, errors.New(ClientUsage)
		}
		i++
	}
	if err := PairMachine(ctx, paths, defaultHubHTTP, hub, code, machine, adopt, memoryStore, stdout); err != nil {
		return 1, err
	}
	return 0, nil
}

// PairMachine pairs this login with hub using a one-time pairing code, writing
// client.toml and state.json (mode 0600) and minting a gateway token if available.
func PairMachine(ctx context.Context, paths Paths, httpClient *HubHTTPClient, hub, code, machine string, adoptDirs []string, memoryStore string, stdout io.Writer) error {
	if httpClient == nil {
		httpClient = defaultHubHTTP
	}
	origin, _, err := OriginAndRP(hub)
	if err != nil {
		return err
	}
	var earlierCfg *Config
	if loaded, lErr := LoadConfig(paths.Config); lErr == nil {
		earlierCfg = &loaded
	}
	sameHub := false
	if earlierCfg != nil {
		if prevOrigin, _, oErr := OriginAndRP(earlierCfg.Hub); oErr == nil && prevOrigin == origin {
			sameHub = true
		}
	}

	if machine == "" {
		machine = defaultMachineName()
	}
	user := os.Getenv("USER")
	if user == "" {
		user = "unknown"
	}
	var replaces *string
	if sameHub && earlierCfg != nil {
		tok := earlierCfg.Token.Expose()
		replaces = &tok
	}
	resp, err := httpClient.Pair(ctx, origin, catalog.PairRequest{
		Code:     code,
		Hub:      origin,
		Machine:  machine,
		User:     user,
		Replaces: replaces,
	})
	if err != nil {
		return err
	}
	respOrigin, _, err := OriginAndRP(resp.Hub)
	if err != nil {
		return err
	}
	if respOrigin != origin {
		return fmt.Errorf("the hub calls itself %s, not %s; pair using that address", resp.Hub, origin)
	}
	if len(resp.OwnerKeys) == 0 {
		return errors.New("the hub has no owner passkey yet, so no update could be trusted")
	}

	ownerKeys := make([]crypto.OwnerKey, 0, len(resp.OwnerKeys))
	for _, k := range resp.OwnerKeys {
		ownerKeys = append(ownerKeys, crypto.OwnerKey{
			CredentialID: k.CredentialID,
			Alg:          string(k.Alg),
			PublicKey:    k.PublicKey,
			Name:         k.Name,
		})
	}

	var earlierState *State
	if sameHub {
		if st, sErr := LoadState(paths.State); sErr == nil {
			earlierState = &st
		}
	}
	nextState := PairedState(earlierState, ownerKeys, resp.LatestRelease)

	var adopt []string
	if earlierCfg != nil {
		adopt = slices.Clone(earlierCfg.Adopt)
	}
	for _, d := range adoptDirs {
		if !slices.Contains(adopt, d) {
			adopt = append(adopt, d)
		}
	}
	roots := DefaultProjectRoots()
	if earlierCfg != nil {
		roots = slices.Clone(earlierCfg.ProjectRoots)
	}
	cookiesCfg := DefaultCookiesConfig()
	if sameHub && earlierCfg != nil {
		cookiesCfg = earlierCfg.Cookies
	}
	artCfg := DefaultArtifactsConfig()
	if earlierCfg != nil {
		artCfg = earlierCfg.Artifacts
	}
	boardRemote := sameHub && earlierCfg != nil && earlierCfg.BoardRemoteActions
	if memoryStore == "" && earlierCfg != nil {
		memoryStore = earlierCfg.MemoryStore
	}
	name := machine
	if resp.Machine != nil && *resp.Machine != "" {
		name = *resp.Machine
	}
	cfg := Config{
		Hub:                resp.Hub,
		ClientID:           resp.ClientID,
		Token:              NewSecretString(resp.Token),
		Machine:            name,
		Adopt:              adopt,
		ProjectRoots:       roots,
		MemoryStore:        memoryStore,
		Cookies:            cookiesCfg,
		Artifacts:          artCfg,
		BoardRemoteActions: boardRemote,
	}
	if err := cfg.Save(paths.Config); err != nil {
		return err
	}
	if err := nextState.Save(paths.State); err != nil {
		return err
	}
	if gwTok, gwErr := httpClient.GatewayToken(ctx, origin, cfg.Token); gwErr == nil {
		if storeErr := StoreGatewayToken(paths.Home, gwTok); storeErr != nil {
			_ = storeErr
		}
	}
	writeFmt(stdout, "Paired %s (%s) with %s.\n", name, user, origin)
	return nil
}

func runSyncCmd(ctx context.Context, paths Paths, args []string, stdout, stderr io.Writer) (int, error) {
	mode := runModeFull
	afterSelfUpdate := false
	for _, arg := range args {
		switch arg {
		case "--dry-run":
			mode = runModeDryRun
		case "--summary":
			mode = runModeSummary
		case "--after-self-update":
			afterSelfUpdate = true
		default:
			return 1, errors.New("usage: mxtp run [--dry-run | --summary]")
		}
	}
	sess := newRunSession(false)
	ran, err := runInSession(ctx, paths, mode, afterSelfUpdate, sess, stdout, stderr)
	if err != nil {
		return 1, err
	}
	if mode != runModeDryRun && !ran.SelfUpdated {
		runOneShotCookieSync(ctx, paths, stdout, stderr)
		runOneShotBoardSync(ctx, paths)
		runOneShotRoutineSync(ctx, paths)
	}
	if afterSelfUpdate {
		return 0, nil
	}
	return ran.ExitCode, nil
}

func runOneShotCookieSync(ctx context.Context, paths Paths, stdout, stderr io.Writer) {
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
	engine := cookies.NewEngine(cookies.CurrentOS())
	defer engine.Zero()
	ticked := cookies.Tick(ctx, cookies.SyncConfig{
		Home:      paths.Home,
		StatePath: paths.CookiesState,
		HubURL:    cfg.Hub,
		Token:     cfg.Token.Expose(),
		Local:     localCfg,
	}, NewCookieTransport(), engine)
	for _, line := range ticked.Lines {
		writeLine(stdout, line)
	}
	for _, prob := range ticked.Problems {
		writeFmt(stderr, "problem: %s\n", prob)
	}
}

func runOneShotBoardSync(ctx context.Context, paths Paths) {
	cfg, err := LoadConfig(paths.Config)
	if err != nil {
		return
	}
	st := &board.SyncState{}
	if _, syncErr := board.SyncOnce(
		ctx,
		board.SyncConfig{RemoteActionsEnabled: cfg.BoardRemoteActions},
		NewBoardHubClient(cfg.Hub, cfg.Token),
		st,
		board.DefaultCollectorConfig(paths.Home, cfg.Machine),
		board.DefaultActionRunnerConfig(paths.Home),
		false,
	); syncErr != nil {
		_ = syncErr
	}
}

func fetchRelease(ctx context.Context, httpClient *HubHTTPClient, cfg Config, st State) (Fetched, ReleaseAnswer) {
	if httpClient == nil {
		httpClient = defaultHubHTTP
	}
	ans, unreach, err := httpClient.Release(ctx, cfg.Hub, cfg.Token, st.LastApplied)
	if errors.Is(err, ErrUnpaired) {
		return Fetched{Kind: FetchedUnpaired}, ReleaseAnswer{}
	}
	if unreach != nil {
		return Fetched{Kind: FetchedUnreachable, Unreachable: *unreach}, ReleaseAnswer{}
	}
	if ans.Release == nil {
		return Fetched{Kind: FetchedNothing}, ans
	}
	return Fetched{Kind: FetchedRelease, Release: ans.Release}, ans
}

func runInSession(ctx context.Context, paths Paths, mode runMode, afterSelfUpdate bool, sess *runSession, stdout, stderr io.Writer) (runOutcome, error) {
	dryRun := mode == runModeDryRun
	cfg, err := LoadConfig(paths.Config)
	if err != nil {
		return runOutcome{ExitCode: 1}, err
	}
	st, err := LoadState(paths.State)
	if err != nil {
		return runOutcome{ExitCode: 1}, err
	}

	first := true
	var gwProb string
	var swapProb *catalog.ReportedProblem

	for {
		fetched, ans := fetchRelease(ctx, defaultHubHTTP, cfg, st)
		reachable := fetched.Kind != FetchedUnreachable && fetched.Kind != FetchedUnpaired
		if first {
			if reachable && sess.unreachable {
				sess.backoff.HubBack()
			}
			sess.unreachable = !reachable
		}

		if first && !dryRun && !afterSelfUpdate && fetched.Kind == FetchedRelease && fetched.Release != nil {
			childArgs := []string{"run"}
			if mode == runModeSummary {
				childArgs = append(childArgs, "--summary")
			}
			childArgs = append(childArgs, "--after-self-update")
			upOut := ConsiderSelfUpdate(ctx, NewUpdateLayout(paths.Home), cfg.Hub, st, *fetched.Release, childArgs, NowSecs(), HubBuildSource{Hub: cfg.Hub, HTTP: defaultHubHTTP})
			if upOut.Kind == UpdateOutcomeUpdated {
				return runOutcome{ExitCode: 0, SelfUpdated: true}, nil
			}
			if upOut.Kind == UpdateOutcomeProblem {
				swapProb = upOut.Problem
			}
		}

		if first && !dryRun && reachable {
			gwProb = reconcileGatewayToken(ctx, paths, cfg, ans.Gateway)
		}

		trees := &HubTrees{Hub: cfg.Hub, Token: cfg.Token, HTTP: defaultHubHTTP}
		pass := RunPassWarm(ctx, paths, cfg, st, fetched, trees, PassOptions{
			DryRun: dryRun,
			Clock:  SystemClock(),
			Warm:   sess.warm,
		})

		if swapProb != nil {
			if first {
				pass.AddProblem(swapProb.Kind, swapProb.Text)
			} else {
				pass.ReportProblem(swapProb.Kind, swapProb.Text)
			}
		}
		if gwProb != "" {
			var kind catalog.ProblemKind = catalog.ProblemOther{}
			if gwProb == GatewayRevokedMessage {
				kind = catalog.ProblemAuthRevoked{}
			}
			if first {
				pass.AddProblem(kind, gwProb)
			} else {
				pass.ReportProblem(kind, gwProb)
			}
		}

		printPassOutput(paths, pass, mode, stdout, stderr)

		applied := !uint64PtrEqual(pass.State.LastApplied, st.LastApplied)
		if !dryRun {
			if !pass.State.Equal(st) {
				if saveErr := pass.State.Save(paths.State); saveErr != nil {
					return runOutcome{ExitCode: 1}, saveErr
				}
			}
			if pass.Changed != nil {
				lu := LastUpdate{
					Number:   *pass.Changed,
					At:       NowSecs(),
					Summary:  pass.Summary,
					Lines:    pass.Lines,
					Problems: pass.Problems,
				}
				if saveErr := lu.Save(paths.LastUpdate); saveErr != nil {
					writeFmt(stderr, "problem: %v\n", saveErr)
				}
			}
		}

		behind := ans.Latest != nil && pass.State.LastApplied != nil && *pass.State.LastApplied < *ans.Latest
		if first && !dryRun && !pass.Failed && applied && behind {
			first = false
			st = pass.State
			continue
		}

		if !dryRun && reachable {
			if repErr := defaultHubHTTP.Report(ctx, cfg.Hub, cfg.Token, pass.Report); repErr != nil {
				writeFmt(stderr, "problem: couldn't send the report: %v\n", repErr)
			} else if !pass.Failed {
				if pass.State.LastContactError != nil || pass.State.LastHubOKAt == nil {
					pass.State.LastContactError = nil
					now := NowSecs()
					pass.State.LastHubOKAt = &now
					if saveErr := pass.State.Save(paths.State); saveErr != nil {
						return runOutcome{ExitCode: 1}, saveErr
					}
				}
			}
			returned := QueueNewMemoryNotes(paths, cfg, pass.State, NowSecs(), pass.Checkouts)
			for _, held := range returned.Held {
				writeFmt(stderr, "problem: %s\n", held)
			}
			instReturned := QueueNewInstructions(paths, cfg, pass.State, NowSecs())
			for _, held := range instReturned.Held {
				writeFmt(stderr, "problem: %s\n", held)
			}
			skillReturned := QueueNewSkills(paths, cfg, pass.State, NowSecs())
			for _, held := range skillReturned.Held {
				writeFmt(stderr, "problem: %s\n", held)
			}
			subagentReturned := QueueNewSubagents(paths, cfg, pass.State, NowSecs())
			for _, held := range subagentReturned.Held {
				writeFmt(stderr, "problem: %s\n", held)
			}
			flushed := FlushOutbox(ctx, paths.Outbox, cfg, defaultHubHTTP, &sess.backoff, time.Now())
			for _, s := range flushed.Sent {
				writeFmt(stdout, "Sent the proposal %s %s to the hub.\n", s.Kind.Word(), s.Name)
			}
			for _, r := range flushed.Refused {
				writeFmt(stderr, "problem: the hub refused the proposal %s: %s\n", r.Name, r.Why)
			}
			if !pass.Failed {
				SpawnDreamMaybeIfDue(paths)
			}
		}

		exitCode := 0
		if pass.Failed {
			exitCode = 1
		}
		return runOutcome{ExitCode: exitCode}, nil
	}
}

func reconcileGatewayToken(ctx context.Context, paths Paths, cfg Config, header string) string {
	replace := false
	if GatewayPresent(paths.Home) {
		switch CheckGatewayVerdict(paths.Home, header) {
		case GatewayFine:
			return ""
		case GatewayRevoked:
			return GatewayRevokedMessage
		case GatewayReplace:
			replace = true
		}
	}
	tok, err := defaultHubHTTP.GatewayToken(ctx, cfg.Hub, cfg.Token)
	if err == nil {
		if storeErr := StoreGatewayToken(paths.Home, tok); storeErr != nil {
			return storeErr.Error()
		}
		return ""
	}
	if errors.Is(err, ErrGatewayRevoked) && replace {
		return GatewayRevokedMessage
	}
	if replace {
		return fmt.Sprintf("the hub no longer has this machine's gateway token, and getting a new one failed (%v)", err)
	}
	return ""
}

func printPassOutput(paths Paths, pass PassResult, mode runMode, stdout, stderr io.Writer) {
	lines := pass.Lines
	if mode == runModeSummary {
		lines = pass.Summary
	}
	for _, l := range lines {
		writeLine(stdout, l)
	}
	said := CheckProblemsSaid(paths, pass.Problems, mode == runModeDryRun)
	if mode == runModeFull && said == SaidUnchanged {
		return
	}
	if mode == runModeFull && said == SaidCleared {
		writeLine(stdout, "Problems cleared.")
		return
	}
	for _, p := range pass.Problems {
		if mode == runModeSummary && slices.Contains(pass.LeftAlone, p) {
			continue
		}
		writeFmt(stderr, "problem: %s\n", p)
	}
	if pass.Detail != "" {
		writeFmt(stderr, "detail: %s\n", pass.Detail)
	}
}

func runStatusText(ctx context.Context, paths Paths, stdout io.Writer) error {
	cfg, err := LoadConfig(paths.Config)
	if err != nil {
		return err
	}
	st, err := LoadState(paths.State)
	if err != nil {
		return err
	}
	writeFmt(stdout, "Hub: %s\n", cfg.Hub)
	writeFmt(stdout, "Machine: %s\n", cfg.Machine)
	applied := "none"
	if st.LastApplied != nil {
		applied = fmt.Sprintf("%d", *st.LastApplied)
	}
	writeFmt(stdout, "Last applied update: %s\n", applied)
	names := make([]string, len(st.OwnerKeys))
	for i, k := range st.OwnerKeys {
		names[i] = k.Name
	}
	writeFmt(stdout, "Trusted passkeys: %s\n", strings.Join(names, ", "))
	boardState := "disabled (run `mxtp board remote-actions enable` to opt in)"
	if cfg.BoardRemoteActions {
		boardState = "enabled"
	}
	writeFmt(stdout, "Work Board remote replies: %s\n", boardState)
	writeLine(stdout, "Plan for the hub's latest update:")
	fetched, _ := fetchRelease(ctx, defaultHubHTTP, cfg, st)
	trees := &HubTrees{Hub: cfg.Hub, Token: cfg.Token, HTTP: defaultHubHTTP}
	pass := RunPass(ctx, paths, cfg, st, fetched, trees, true, SystemClock())
	for _, l := range pass.Lines {
		writeFmt(stdout, "  %s\n", l)
	}
	for _, p := range pass.Problems {
		writeFmt(stdout, "  problem: %s\n", p)
	}
	return nil
}

func runSandboxPaths(paths Paths, stdout, stderr io.Writer) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	cfg, err := LoadConfig(paths.Config)
	if err != nil {
		return err
	}
	for _, item := range cfg.OutsideHomeWrites(paths.Home) {
		if item.Err != "" {
			writeFmt(stderr, "note: %s, so the mxtp service can't write there; move that folder to a simpler path or into your home.\n", item.Err)
			continue
		}
		writeLine(stdout, UnitLine(item.Path))
	}
	return nil
}

func runLoginCmd(ctx context.Context, paths Paths, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) < 1 || len(args) > 2 {
		return errors.New("usage: mxtp login <hub-url> [token]")
	}
	origin, _, err := OriginAndRP(args[0])
	if err != nil {
		return err
	}
	var tok SecretString
	if len(args) == 2 {
		tok = NewSecretString(args[1])
	} else {
		t, rErr := readSecretFromReader(stdin)
		if rErr != nil {
			return rErr
		}
		tok = t
	}
	list, err := defaultHubHTTP.AdminMachines(ctx, origin, tok)
	if err != nil {
		return err
	}
	if err := (CLIConfig{Hub: origin, Token: tok}).Save(paths.CLI); err != nil {
		return err
	}
	writeFmt(stdout, "Saved CLI token for %s (hub: %s, %d machines).\n", origin, list.Hub, len(list.Machines))
	return nil
}

func runPairCodeCmd(ctx context.Context, paths Paths, stdout io.Writer) error {
	cli, err := LoadCLIConfig(paths.CLI)
	if err != nil {
		return err
	}
	resp, err := defaultHubHTTP.AdminPairCode(ctx, cli.Hub, cli.Token)
	if err != nil {
		return err
	}
	writeFmt(stdout, "On the machine, as the account Mixtape should manage (works once, for %d minutes):\n\n  %s\n\nOr from here over SSH:\n\n  ssh you@machine '%s'\n\n(`mxtp machines add you@machine` does that for you with a fresh code.)\n",
		resp.TTLSeconds/60, resp.Command, resp.Command)
	return nil
}

func runMachinesCmd(ctx context.Context, paths Paths, args []string, stdout, stderr io.Writer) error {
	cli, err := LoadCLIConfig(paths.CLI)
	if err != nil {
		return err
	}
	sub := "list"
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "list":
		resp, err := defaultHubHTTP.AdminMachines(ctx, cli.Hub, cli.Token)
		if err != nil {
			return err
		}
		for _, m := range resp.Machines {
			switch {
			case m.Hub:
				writeFmt(stdout, "%s  [hub]\n", m.Name)
			case len(m.Clients) == 0:
				writeFmt(stdout, "%s  (not paired yet)\n", m.Name)
			default:
				writeFmt(stdout, "%s  (%d paired)\n", m.Name, len(m.Clients))
			}
			for _, c := range m.Clients {
				status := "no update yet"
				if resp.LatestRelease != nil {
					if c.Release == nil {
						status = "hasn't applied an update"
					} else if *c.Release >= *resp.LatestRelease {
						status = fmt.Sprintf("update %d, up to date", *c.Release)
					} else {
						status = fmt.Sprintf("update %d, %d behind", *c.Release, *resp.LatestRelease-*c.Release)
					}
				}
				writeFmt(stdout, "  %s  id=%s  %s\n", c.User, c.ID, status)
				for _, p := range c.Problems {
					writeFmt(stdout, "    problem: %s\n", p)
				}
			}
		}
		return nil
	case "add":
		if len(args) < 2 {
			return errors.New("usage: mxtp machines add <you@host>")
		}
		target, err := ParseSSHTarget(args[1])
		if err != nil {
			return err
		}
		pc, err := defaultHubHTTP.AdminPairCode(ctx, cli.Hub, cli.Token)
		if err != nil {
			return err
		}
		respOrigin, _, err := OriginAndRP(pc.Origin)
		if err != nil {
			return err
		}
		if respOrigin != cli.Hub {
			return fmt.Errorf("the hub answered with origin %s, not %s; refusing to run install", respOrigin, cli.Hub)
		}
		beforeList, err := defaultHubHTTP.AdminMachines(ctx, cli.Hub, cli.Token)
		if err != nil {
			return err
		}
		before := make(map[string]struct{})
		for _, m := range beforeList.Machines {
			for _, c := range m.Clients {
				before[c.ID] = struct{}{}
			}
		}
		writeFmt(stderr, "Installing mxtp on %s over SSH…\n", target.Raw)
		if sshErr := InstallOverSSH(ctx, cli.Hub, pc.Code, target, stdout, stderr); sshErr != nil {
			return sshErr
		}
		afterList, err := defaultHubHTTP.AdminMachines(ctx, cli.Hub, cli.Token)
		if err != nil {
			return err
		}
		paired := false
		for _, m := range afterList.Machines {
			for _, c := range m.Clients {
				if _, existed := before[c.ID]; !existed {
					paired = true
				}
			}
		}
		if !paired {
			return fmt.Errorf("the install on %s didn't pair with the hub, so nothing was set up", target.Raw)
		}
		writeFmt(stdout, "\nInstalled and paired on %s. Run `mxtp machines` to check its status once it reports.\n", target.Raw)
		return nil
	case "track":
		if len(args) < 2 {
			return errors.New("usage: mxtp machines track <name>")
		}
		added, err := defaultHubHTTP.AdminAddMachine(ctx, cli.Hub, cli.Token, args[1])
		if err != nil {
			return err
		}
		writeFmt(stdout, "Added %s to the hub's machine list.\n", added)
		return nil
	case "remove":
		if len(args) < 2 {
			return errors.New("usage: mxtp machines remove <name-or-id>")
		}
		target := args[1]
		res, err := defaultHubHTTP.AdminRemoveMachine(ctx, cli.Hub, cli.Token, target)
		if err != nil {
			return err
		}
		switch {
		case res.RemovedMachine && res.RemovedClients > 0:
			writeFmt(stdout, "Removed %s and unpaired %d client(s). Their tokens no longer work.\n", target, res.RemovedClients)
		case res.RemovedMachine:
			writeFmt(stdout, "Removed %s from the hub's machine list.\n", target)
		default:
			writeFmt(stdout, "Unpaired %d client(s) matching %s. Their tokens no longer work.\n", res.RemovedClients, target)
		}
		return nil
	default:
		return errors.New("usage: mxtp machines [list | add <user@host> | track <name> | remove <name-or-id>]")
	}
}

func isTerminalReader(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok || f == nil {
		return false
	}
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	_, err = unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ)
	return err == nil
}

func resolveArtifactsAuth(paths Paths, asOwner, terminal bool) (string, SecretString, error) {
	_, statErr := os.Lstat(paths.Config)
	paired := statErr == nil
	if paired {
		cfg, err := LoadConfig(paths.Config)
		if err != nil {
			return "", SecretString{}, err
		}
		if asOwner {
			if !terminal {
				return "", SecretString{}, errors.New("--as-owner needs a terminal: on a paired machine, `mxtp artifacts` acts as this machine (an agent) unless the owner runs it by hand")
			}
			cli, cliErr := LoadCLIConfig(paths.CLI)
			if cliErr != nil {
				return "", SecretString{}, cliErr
			}
			return cli.Hub, cli.Token, nil
		}
		return cfg.Hub, cfg.Token, nil
	}
	if !errors.Is(statErr, os.ErrNotExist) {
		return "", SecretString{}, fmt.Errorf("can't inspect %s: %w", paths.Config, statErr)
	}
	cli, cliErr := LoadCLIConfig(paths.CLI)
	if cliErr != nil {
		return "", SecretString{}, cliErr
	}
	return cli.Hub, cli.Token, nil
}

func runArtifactsCmd(ctx context.Context, paths Paths, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	asOwner := slices.Contains(args, "--as-owner")
	filtered := make([]string, 0, len(args))
	for _, a := range args {
		if a != "--as-owner" {
			filtered = append(filtered, a)
		}
	}
	hub, tok, err := resolveArtifactsAuth(paths, asOwner, isTerminalReader(stdin))
	if err != nil {
		return err
	}
	return RunAdminNoun(ctx, defaultHubHTTP, hub, tok, "artifacts", filtered, stdin, stdout, stderr)
}

func uint64PtrEqual(a, b *uint64) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}
