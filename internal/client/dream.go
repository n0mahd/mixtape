package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/core/dream"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	dreamFailureBackoffSecs uint64 = 3600
	dreamCheckThrottleSecs  uint64 = 600
)

// DreamSessionDenyList names filenames and directories excluded from cross-harness
// session counting so metadata, caches, and backups never inflate session counts.
var DreamSessionDenyList = []string{
	".git",
	"node_modules",
	"cache",
	"tmp",
	"logs",
	"state.json",
	"settings.json",
	"history.jsonl",
}

// CountRecentSessions counts recent non-symlinked agent session files across
// local harness transcript directories newer than sinceUnix, enforcing
// DreamSessionDenyList and symlink refusal via os.Lstat.
func CountRecentSessions(home string, sinceUnix uint64) uint32 {
	roots := []string{
		filepath.Join(home, ".claude", "projects"),
		filepath.Join(home, ".codex", "sessions"),
		filepath.Join(home, ".pi", "agent", "sessions"),
		filepath.Join(home, ".config", "opencode", "sessions"),
	}
	var count uint32
	for _, root := range roots {
		info, err := os.Lstat(root)
		if err != nil || info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
			continue
		}
		walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, wErr error) error {
			if wErr != nil {
				return nil //nolint:nilerr // best-effort session scan skips unreadable entries
			}
			name := d.Name()
			if slices.Contains(DreamSessionDenyList, name) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			linfo, lerr := os.Lstat(p)
			if lerr != nil || linfo.Mode()&fs.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if linfo.IsDir() {
				return nil
			}
			ext := strings.ToLower(filepath.Ext(name))
			if ext != ".jsonl" && ext != ".json" && ext != ".md" {
				return nil
			}
			mtime := linfo.ModTime().Unix()
			if mtime > 0 && uint64(mtime) > sinceUnix { //nolint:gosec // positive unix timestamp
				count++
			}
			return nil
		})
		if walkErr != nil {
			_ = walkErr
		}
	}
	return count
}

// DynamicDreamTools returns the exact Mixtape MCP tool allowlist derived from
// the active Off / Suggest / On scopes (enforcing scope boundaries at runtime).
func DynamicDreamTools(scopes dream.Scopes) []string {
	tools := []string{
		"mixtape_status",
		"list_review_items",
		"list_proposals",
	}
	addIfNotOff := func(mode dream.ScopeMode, readTools, suggestTools, onTools []string) {
		switch mode {
		case dream.ScopeOff:
			return
		case dream.ScopeSuggest:
			tools = append(tools, readTools...)
			tools = append(tools, suggestTools...)
		case dream.ScopeOn:
			tools = append(tools, readTools...)
			tools = append(tools, suggestTools...)
			tools = append(tools, onTools...)
		}
	}
	addIfNotOff(scopes.Memory,
		[]string{"list_memory", "read_memory"},
		[]string{"propose_edit"},
		[]string{"upsert_memory", "bring_in"},
	)
	addIfNotOff(scopes.Instructions,
		[]string{"list_instructions", "read_instruction"},
		[]string{"propose_edit"},
		[]string{"upsert_instruction"},
	)
	addIfNotOff(scopes.Skills,
		[]string{"list_skills", "read_skill"},
		[]string{"propose_edit"},
		[]string{"upsert_skill"},
	)
	slices.Sort(tools)
	return slices.Compact(tools)
}

// BuildDreamPrompt renders the headless dreaming pass prompt encoding mode and scopes.
func BuildDreamPrompt(mode dream.Mode, scopes dream.Scopes) string {
	return fmt.Sprintf(
		"Run a %s Mixtape Dreaming pass following the `dream` skill. Active scopes: Memory=%s, Instructions=%s, Skills=%s. "+
			"Strictly honor Off (skip completely), Suggest (propose_edit only, never commit), and On (direct writes; skills with automated=true). "+
			"Enforce the 3-5 proposal cap and 2+ session evidence bar.",
		mode, scopes.Memory, scopes.Instructions, scopes.Skills,
	)
}

// RunDreamCLI dispatches `mxtp dream [status|configure|run|maybe]`.
func RunDreamCLI(ctx context.Context, paths Paths, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return runDreamStatus(ctx, paths, false, stdout)
	}
	switch args[0] {
	case "status":
		asJSON := slices.Contains(args[1:], "--json")
		return runDreamStatus(ctx, paths, asJSON, stdout)
	case "configure":
		return runDreamConfigure(ctx, paths, args[1:], stdout)
	case "run":
		return runDreamPassCLI(ctx, paths, args[1:], stdout, stderr)
	case "maybe":
		return runDreamMaybe(ctx, paths, stdout, stderr)
	default:
		return errors.New("usage: mxtp dream [status [--json] | configure ... | run [--light|--deep] [--agent A] [--dry-run] | maybe]")
	}
}

func runDreamStatus(ctx context.Context, paths Paths, asJSON bool, stdout io.Writer) error {
	cfg, err := LoadConfig(paths.Config)
	if err != nil {
		return err
	}
	st, err := defaultHubHTTP.DreamStatus(ctx, cfg.Hub, cfg.Token)
	if err != nil {
		return err
	}
	if asJSON {
		return writePrettyJSON(stdout, st)
	}
	stateWord := "disabled"
	if st.Enabled {
		stateWord = "enabled"
	}
	agentName := "auto"
	if st.Agent != nil {
		agentName = st.Agent.String()
	}
	writeFmt(stdout, "Dreaming: %s (cadence: %s, agent: %s)\n", stateWord, st.Cadence, agentName)
	writeFmt(stdout, "Scopes: Memory=%s, Instructions=%s, Skills=%s\n", st.Scopes.Memory, st.Scopes.Instructions, st.Scopes.Skills)
	var since uint64
	if st.LastRun != nil {
		since = st.LastRun.At
	}
	recent := CountRecentSessions(paths.Home, since)
	writeFmt(stdout, "Recent sessions on this machine: %d (threshold: %d)\n", recent, st.SessionThreshold)
	return nil
}

func runDreamConfigure(ctx context.Context, paths Paths, args []string, stdout io.Writer) error {
	cli, err := LoadCLIConfig(paths.CLI)
	if err != nil {
		return err
	}
	body := make(map[string]any)
	asJSON := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--json":
			asJSON = true
		case "--enable":
			body["enabled"] = true
		case "--disable":
			body["enabled"] = false
		case "--memory", "--instructions", "--skills", "--cadence", "--machine", "--agent":
			if i+1 >= len(args) {
				return fmt.Errorf("%s requires a value", args[i])
			}
			key := strings.TrimPrefix(args[i], "--")
			body[key] = args[i+1]
			i++
		case "--sessions", "--deep-days":
			if i+1 >= len(args) {
				return fmt.Errorf("%s requires a number", args[i])
			}
			n, pErr := strconv.ParseUint(args[i+1], 10, 32)
			if pErr != nil {
				return fmt.Errorf("%s expects a positive integer", args[i])
			}
			if args[i] == "--sessions" {
				body["min_sessions"] = n
			} else {
				body["deep_interval_days"] = n
			}
			i++
		default:
			return fmt.Errorf("unknown dream configure flag %q", args[i])
		}
	}
	resp, err := defaultHubHTTP.AdminCall(ctx, cli.Hub, cli.Token, "POST", "/api/admin/dream", body)
	if err != nil {
		return err
	}
	if asJSON {
		return writePrettyJSON(stdout, resp)
	}
	if msg, ok := resp["message"].(string); ok && msg != "" {
		writeLine(stdout, msg)
	} else {
		writeLine(stdout, "Saved Dreaming settings on the hub.")
	}
	return nil
}

func runDreamPassCLI(ctx context.Context, paths Paths, args []string, stdout, stderr io.Writer) error {
	mode := dream.ModeLight
	agentOverride := ""
	dryRun := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--light":
			mode = dream.ModeLight
		case "--deep":
			mode = dream.ModeDeep
		case "--dry-run":
			dryRun = true
		case "--agent":
			if i+1 >= len(args) {
				return errors.New("--agent requires a value")
			}
			agentOverride = args[i+1] //nolint:gosec // bounds checked above
			i++
		default:
			return fmt.Errorf("unknown dream run flag %q", args[i])
		}
	}
	cfg, err := LoadConfig(paths.Config)
	if err != nil {
		return err
	}
	st, err := defaultHubHTTP.DreamStatus(ctx, cfg.Hub, cfg.Token)
	if err != nil {
		return err
	}
	scopes := st.Scopes
	if scopes.Memory == dream.ScopeOff && scopes.Instructions == dream.ScopeOff && scopes.Skills == dream.ScopeOff {
		writeLine(stdout, "All Dreaming scopes are Off; nothing to run.")
		return nil
	}
	agent := dream.AgentClaudeCode
	if st.Agent != nil {
		agent = *st.Agent
	}
	if agentOverride != "" {
		parsed, ok := dream.ParseAgent(agentOverride)
		if !ok {
			return fmt.Errorf("unknown dreaming agent %q", agentOverride)
		}
		agent = parsed
	}
	prompt := BuildDreamPrompt(mode, scopes)
	tools := DynamicDreamTools(scopes)
	if dryRun {
		writeFmt(stdout, "Dry run (%s, agent=%s)\nAllowed tools: %s\nPrompt: %s\n", mode, agent, strings.Join(tools, ", "), prompt)
		return nil
	}

	if mkErr := ensurePrivateDir(filepath.Dir(paths.DreamLock)); mkErr != nil {
		return mkErr
	}
	lock, err := safefs.OpenFileLock(paths.DreamLock)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := lock.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	acquired, err := lock.TryLockExclusive()
	if err != nil || !acquired {
		return errors.New("another Dreaming pass is already running on this machine")
	}

	writeDreamTimestamp(paths.DreamLastAttempt, NowSecs())
	var since uint64
	if st.LastRun != nil {
		since = st.LastRun.At
	}
	scanned := CountRecentSessions(paths.Home, since)
	summary, runErr := invokeDreamAgent(ctx, agent, prompt, tools)
	if runErr != nil && summary == "" {
		summary = runErr.Error()
	}
	rep := dream.RunReport{
		At:              NowSecs(),
		Mode:            mode,
		Agent:           agent,
		Machine:         cfg.Machine,
		OK:              runErr == nil,
		Summary:         summary,
		SessionsScanned: scanned,
	}
	if repErr := defaultHubHTTP.DreamReport(ctx, cfg.Hub, cfg.Token, rep); repErr != nil {
		writeFmt(stderr, "problem: couldn't report dreaming run: %v\n", repErr)
	}
	if runErr != nil {
		return runErr
	}
	writeLine(stdout, summary)
	return nil
}

func runDreamMaybe(ctx context.Context, paths Paths, stdout, stderr io.Writer) error {
	now := NowSecs()
	if lastAttempt := readDreamTimestamp(paths.DreamLastAttempt); lastAttempt > 0 && now < lastAttempt+dreamFailureBackoffSecs {
		return nil
	}
	cfg, cfgErr := LoadConfig(paths.Config)
	if cfgErr != nil {
		return nil //nolint:nilerr // maybe is a silent no-op when unpaired
	}
	st, stErr := defaultHubHTTP.DreamStatus(ctx, cfg.Hub, cfg.Token)
	if stErr != nil || !st.Enabled {
		return nil //nolint:nilerr // maybe is a silent no-op when hub is unreachable
	}
	if st.Machine != nil && *st.Machine != "" && !strings.EqualFold(*st.Machine, cfg.Machine) {
		return nil
	}
	var since uint64
	if st.LastRun != nil {
		since = st.LastRun.At
	}
	recent := CountRecentSessions(paths.Home, since)
	if recent < st.SessionThreshold {
		return nil
	}
	return runDreamPassCLI(ctx, paths, []string{"--light"}, stdout, stderr)
}

// SpawnDreamMaybeIfDue spawns `mxtp dream maybe` in the background if the
// local check throttle window has elapsed.
func SpawnDreamMaybeIfDue(paths Paths) {
	now := NowSecs()
	if last := readDreamTimestamp(paths.DreamLastCheck); last > 0 && now < last+dreamCheckThrottleSecs {
		return
	}
	writeDreamTimestamp(paths.DreamLastCheck, now)
	exe, err := os.Executable()
	if err != nil {
		return
	}
	cmd := exec.Command(exe, "dream", "maybe") //nolint:gosec,noctx // detached background check
	if startErr := cmd.Start(); startErr == nil {
		go func() {
			if waitErr := cmd.Wait(); waitErr != nil {
				_ = waitErr
			}
		}()
	}
}

func invokeDreamAgent(ctx context.Context, agent dream.Agent, prompt string, allowedTools []string) (string, error) {
	runCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	var bin string
	var argv []string
	switch agent {
	case dream.AgentClaudeCode:
		bin = "claude"
		argv = []string{"-p", prompt, "--allowedTools", strings.Join(allowedTools, ",")}
	case dream.AgentCodex:
		bin = "codex"
		argv = []string{"exec", prompt}
	case dream.AgentOpenCode:
		bin = "opencode"
		argv = []string{"run", prompt}
	case dream.AgentPi:
		bin = "pi"
		argv = []string{"-p", prompt}
	case dream.AgentGemini:
		bin = "gemini"
		argv = []string{"-p", prompt}
	case dream.AgentAntigravity:
		bin = "agy"
		argv = []string{"-p", prompt, "--allowed-tools", strings.Join(allowedTools, ",")}
	default:
		return "", fmt.Errorf("unsupported dreaming agent %q", agent)
	}
	if _, err := exec.LookPath(bin); err != nil {
		return "", fmt.Errorf("dreaming agent %q (%s) is not installed on PATH", agent, bin)
	}
	out, err := exec.CommandContext(runCtx, bin, argv...).CombinedOutput() //nolint:gosec // strict allowlisted agent binary
	text := strings.TrimSpace(string(out))
	if len(text) > 4000 {
		text = text[:4000] + "…"
	}
	return text, err
}

func readDreamTimestamp(path string) uint64 {
	raw, err := safefs.ReadBoundedRegular(path, 64)
	if err != nil {
		return 0
	}
	v, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return 0
	}
	return v
}

func writeDreamTimestamp(path string, ts uint64) {
	if err := writePrivateConfig(path, []byte(strconv.FormatUint(ts, 10)+"\n")); err != nil {
		_ = err
	}
}
