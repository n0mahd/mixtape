package client

import (
	"context"
	"encoding/json"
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
	"sync"
	"time"

	"github.com/n0mahd/mixtape/internal/core/dream"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	// DreamActiveEnv is set in spawned dreaming agents and checked before
	// spawning or running scheduled passes to prevent recursive dreaming.
	DreamActiveEnv = "MIXTAPE_DREAM_ACTIVE"

	dreamFailureBackoffSecs    uint64 = 3600
	dreamCheckThrottleSecs     uint64 = 900
	dreamMaxScanDepth                 = 5
	dreamMaxScanEntriesPerRoot        = 2500
	dreamMaxCaptureBytes              = 64 * 1024
	dreamMaxAgySettingsBytes   int64  = 256 * 1024
	dreamMaxSummaryBytes              = 4000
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

// allMixtapeWriteTools enumerates every write, propose, or destructive tool on
// the built-in Mixtape MCP server so out-of-scope tools can be session-denied.
var allMixtapeWriteTools = []string{
	"upsert_memory",
	"bring_in",
	"upsert_instruction",
	"upsert_skill",
	"propose_edit",
	"delete_skill",
	"set_skill_placement",
	"set_skill_agents",
	"add_skill_from_github",
	"propose_hook",
	"request_secret_link",
	"publish_artifact",
	"promote_artifact",
	"reply_artifact_comment",
	"upsert_subagent",
	"delete_subagent",
}

// DreamAgentCommand is the allowlisted executable and argument vector for one
// headless dreaming agent invocation (never executed via a shell).
type DreamAgentCommand struct {
	Program string
	Args    []string
}

func isRealDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&fs.ModeSymlink == 0 && info.IsDir()
}

func isNewerRegularFile(path string, sinceUnix uint64) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&fs.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false
	}
	mtime := info.ModTime().Unix()
	return mtime > 0 && uint64(mtime) > sinceUnix //nolint:gosec // positive unix timestamp
}

func isJSONLFile(name string) bool {
	return strings.EqualFold(filepath.Ext(name), ".jsonl")
}

func isClaudeSubagentJSONL(name string) bool {
	return isJSONLFile(name) && name != "journal.jsonl" && !slices.Contains(DreamSessionDenyList, name)
}

func countRecursiveJSONLMatching(dir string, sinceUnix uint64, depth int, visited *int, count *uint32, match func(string) bool) {
	if depth > dreamMaxScanDepth || *visited >= dreamMaxScanEntriesPerRoot || !isRealDir(dir) {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if *visited >= dreamMaxScanEntriesPerRoot {
			return
		}
		*visited++
		name := entry.Name()
		if slices.Contains(DreamSessionDenyList, name) {
			continue
		}
		full := filepath.Join(dir, name)
		info, lerr := os.Lstat(full)
		if lerr != nil || info.Mode()&fs.ModeSymlink != 0 {
			continue
		}
		if info.IsDir() {
			countRecursiveJSONLMatching(full, sinceUnix, depth+1, visited, count, match)
			continue
		}
		if !info.Mode().IsRegular() || !match(name) {
			continue
		}
		mtime := info.ModTime().Unix()
		if mtime > 0 && uint64(mtime) > sinceUnix { //nolint:gosec // positive unix timestamp
			*count++
		}
	}
}

// countClaudeSessions scans `~/.claude/projects/*/*.jsonl` and
// `~/.claude/projects/*/*/subagents/**/*.jsonl` (excluding `.md` files,
// `~/.claude/projects/*/memory/`, `journal.jsonl`, deny-listed names, and symlinks).
func countClaudeSessions(root string, sinceUnix uint64, visited *int, count *uint32) {
	if *visited >= dreamMaxScanEntriesPerRoot || !isRealDir(root) {
		return
	}
	projects, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, proj := range projects {
		if *visited >= dreamMaxScanEntriesPerRoot {
			return
		}
		*visited++
		if slices.Contains(DreamSessionDenyList, proj.Name()) {
			continue
		}
		projPath := filepath.Join(root, proj.Name())
		if !isRealDir(projPath) {
			continue
		}
		entries, err := os.ReadDir(projPath)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if *visited >= dreamMaxScanEntriesPerRoot {
				return
			}
			*visited++
			name := entry.Name()
			if slices.Contains(DreamSessionDenyList, name) {
				continue
			}
			entryPath := filepath.Join(projPath, name)
			info, lerr := os.Lstat(entryPath)
			if lerr != nil || info.Mode()&fs.ModeSymlink != 0 {
				continue
			}
			if info.Mode().IsRegular() {
				if isJSONLFile(name) {
					mtime := info.ModTime().Unix()
					if mtime > 0 && uint64(mtime) > sinceUnix { //nolint:gosec // positive unix timestamp
						*count++
					}
				}
			} else if info.IsDir() && name != "memory" {
				countRecursiveJSONLMatching(
					filepath.Join(entryPath, "subagents"),
					sinceUnix,
					1,
					visited,
					count,
					isClaudeSubagentJSONL,
				)
			}
		}
	}
}

// countAntigravityBrain scans `<brain>/*/.system_generated/logs/transcript.jsonl`
// without following symlinks.
func countAntigravityBrain(brainDir string, sinceUnix uint64, visited *int, count *uint32) {
	if *visited >= dreamMaxScanEntriesPerRoot || !isRealDir(brainDir) {
		return
	}
	convs, err := os.ReadDir(brainDir)
	if err != nil {
		return
	}
	for _, conv := range convs {
		if *visited >= dreamMaxScanEntriesPerRoot {
			return
		}
		*visited++
		convDir := filepath.Join(brainDir, conv.Name())
		if !isRealDir(convDir) {
			continue
		}
		sysDir := filepath.Join(convDir, ".system_generated")
		if !isRealDir(sysDir) {
			continue
		}
		logsDir := filepath.Join(sysDir, "logs")
		if !isRealDir(logsDir) {
			continue
		}
		transcript := filepath.Join(logsDir, "transcript.jsonl")
		if isNewerRegularFile(transcript, sinceUnix) {
			*count++
		}
	}
}

// countAntigravityT3 scans
// `~/.t3/userdata/providers/antigravity/*/antigravity-acp/brain/*/.system_generated/logs/transcript.jsonl`.
func countAntigravityT3(root string, sinceUnix uint64, visited *int, count *uint32) {
	if *visited >= dreamMaxScanEntriesPerRoot || !isRealDir(root) {
		return
	}
	providers, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, provider := range providers {
		if *visited >= dreamMaxScanEntriesPerRoot {
			return
		}
		*visited++
		providerDir := filepath.Join(root, provider.Name())
		if !isRealDir(providerDir) {
			continue
		}
		acpDir := filepath.Join(providerDir, "antigravity-acp")
		if !isRealDir(acpDir) {
			continue
		}
		countAntigravityBrain(filepath.Join(acpDir, "brain"), sinceUnix, visited, count)
	}
}

// CountRecentSessions counts recent non-symlinked agent session transcript files
// across local harness directories newer than sinceUnix, enforcing
// DreamSessionDenyList, bounded depth/visits, and symlink refusal via os.Lstat.
func CountRecentSessions(home string, sinceUnix uint64) uint32 {
	var count uint32

	claudeVisited := 0
	countClaudeSessions(filepath.Join(home, ".claude", "projects"), sinceUnix, &claudeVisited, &count)

	codexVisited := 0
	countRecursiveJSONLMatching(filepath.Join(home, ".codex", "sessions"), sinceUnix, 0, &codexVisited, &count, isJSONLFile)

	piVisited := 0
	countRecursiveJSONLMatching(filepath.Join(home, ".pi", "agent", "sessions"), sinceUnix, 0, &piVisited, &count, isJSONLFile)

	opencodeVisited := 0
	countRecursiveJSONLMatching(filepath.Join(home, ".config", "opencode", "sessions"), sinceUnix, 0, &opencodeVisited, &count, isJSONLFile)

	agyVisited := 0
	countAntigravityBrain(filepath.Join(home, ".gemini", "antigravity", "brain"), sinceUnix, &agyVisited, &count)

	agyCLIVisited := 0
	countAntigravityBrain(filepath.Join(home, ".gemini", "antigravity-cli", "brain"), sinceUnix, &agyCLIVisited, &count)

	t3Visited := 0
	countAntigravityT3(filepath.Join(home, ".t3", "userdata", "providers", "antigravity"), sinceUnix, &t3Visited, &count)

	return count
}

// DynamicDreamTools returns the exact Mixtape MCP tool allowlist derived from
// the active Off / Suggest / On scopes (enforcing scope boundaries at runtime).
func DynamicDreamTools(scopes dream.Scopes) []string {
	if !scopes.AnyActive() {
		return nil
	}
	tools := []string{
		"mixtape_status",
		"list_proposals",
		"list_review_items",
		"list_machines",
		"list_mcp_servers",
		"list_hooks",
		"read_hook",
		"list_subagents",
		"read_subagent",
		"list_agent_workspaces",
		"read_agent_workspace",
	}
	if scopes.Memory.IsActive() {
		tools = append(tools, "list_memory", "read_memory")
	}
	if scopes.Instructions.IsActive() {
		tools = append(tools, "list_instructions", "read_instruction")
	}
	if scopes.Skills.IsActive() {
		tools = append(tools, "list_skills", "read_skill")
	}
	if scopes.Memory == dream.ScopeOn {
		tools = append(tools, "upsert_memory", "bring_in")
	}
	if scopes.Instructions == dream.ScopeOn {
		tools = append(tools, "upsert_instruction")
	}
	if scopes.Skills == dream.ScopeOn {
		tools = append(tools, "upsert_skill")
	}
	if scopes.Memory == dream.ScopeSuggest || scopes.Instructions == dream.ScopeSuggest || scopes.Skills.IsActive() {
		tools = append(tools, "propose_edit")
	}
	slices.Sort(tools)
	return slices.Compact(tools)
}

// DreamDenyMCPTools returns every Mixtape MCP write/propose/destructive tool
// NOT permitted by scopes.
func DreamDenyMCPTools(scopes dream.Scopes) []string {
	allowed := DynamicDreamTools(scopes)
	var denied []string
	for _, tool := range allMixtapeWriteTools {
		if !slices.Contains(allowed, tool) {
			denied = append(denied, tool)
		}
	}
	return denied
}

// ClaudeDreamDisallowedTools returns Claude Code `--disallowedTools` entries for
// every Mixtape write/propose/destructive tool outside scopes (both direct and
// Mixtape plugin tool prefixes).
func ClaudeDreamDisallowedTools(scopes dream.Scopes) []string {
	denied := DreamDenyMCPTools(scopes)
	out := make([]string, 0, len(denied)*2)
	for _, tool := range denied {
		out = append(out, "mcp__mixtape__"+tool)
		out = append(out, "mcp__plugin_mixtape-mcp_mixtape__"+tool)
	}
	return out
}

type agySessionSettings struct {
	Permissions agySessionPermissions `json:"permissions"`
}

type agySessionPermissions struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny,omitempty"`
	Ask   []string `json:"ask,omitempty"`
}

func readUserAgyPermissions(home string) agySessionPermissions {
	var out agySessionPermissions
	if home == "" {
		return out
	}
	geminiDir := filepath.Join(home, ".gemini")
	if !isRealDir(geminiDir) {
		return out
	}
	agyDir := filepath.Join(geminiDir, "antigravity-cli")
	if !isRealDir(agyDir) {
		return out
	}
	settingsPath := filepath.Join(agyDir, "settings.json")
	raw, err := safefs.ReadBoundedRegular(settingsPath, dreamMaxAgySettingsBytes)
	if err != nil {
		return out
	}
	var root map[string]any
	if json.Unmarshal(raw, &root) != nil {
		return out
	}
	perms, ok := root["permissions"].(map[string]any)
	if !ok {
		return out
	}
	out.Allow = dedupeStrings(jsonStrList(perms["allow"]))
	out.Deny = dedupeStrings(jsonStrList(perms["deny"]))
	out.Ask = dedupeStrings(jsonStrList(perms["ask"]))
	return out
}

func dedupeStrings(in []string) []string {
	var out []string
	for _, s := range in {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// AgyDreamSettingsJSON builds the session-only `--settings=<json>` payload for
// Antigravity (`agy`), preserving user permissions while explicitly denying
// out-of-scope Mixtape write tools and allowing in-scope Mixtape tools.
func AgyDreamSettingsJSON(home string, scopes dream.Scopes) string {
	user := readUserAgyPermissions(home)
	deny := make([]string, 0, len(user.Deny)+len(allMixtapeWriteTools))
	for _, entry := range user.Deny {
		if !slices.Contains(deny, entry) {
			deny = append(deny, entry)
		}
	}
	for _, tool := range DreamDenyMCPTools(scopes) {
		entry := "mcp(mixtape/" + tool + ")"
		if !slices.Contains(deny, entry) {
			deny = append(deny, entry)
		}
	}
	allow := make([]string, 0, len(user.Allow)+len(allMixtapeWriteTools))
	for _, entry := range user.Allow {
		if !slices.Contains(deny, entry) && !slices.Contains(allow, entry) {
			allow = append(allow, entry)
		}
	}
	for _, tool := range DynamicDreamTools(scopes) {
		entry := "mcp(mixtape/" + tool + ")"
		if !slices.Contains(deny, entry) && !slices.Contains(user.Ask, entry) && !slices.Contains(allow, entry) {
			allow = append(allow, entry)
		}
	}
	settings := agySessionSettings{
		Permissions: agySessionPermissions{
			Allow: allow,
			Deny:  deny,
			Ask:   user.Ask,
		},
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return `{"permissions":{"allow":[]}}`
	}
	return string(data)
}

// BuildDreamAgentCommand maps agent to its allowlisted executable and argument
// vector with option termination before the prompt (never invokes a shell).
func BuildDreamAgentCommand(agent dream.Agent, prompt, home string, scopes dream.Scopes) (DreamAgentCommand, error) {
	switch agent {
	case dream.AgentClaudeCode:
		args := []string{"-p"}
		if disallowed := ClaudeDreamDisallowedTools(scopes); len(disallowed) > 0 {
			args = append(args, "--disallowedTools", strings.Join(disallowed, ","))
		}
		args = append(args, "--", prompt)
		return DreamAgentCommand{Program: "claude", Args: args}, nil
	case dream.AgentCodex:
		return DreamAgentCommand{
			Program: "codex",
			Args:    []string{"exec", "--skip-git-repo-check", "--color", "never", "--", prompt},
		}, nil
	case dream.AgentOpenCode:
		return DreamAgentCommand{
			Program: "opencode",
			Args:    []string{"run", "--", prompt},
		}, nil
	case dream.AgentPi:
		return DreamAgentCommand{
			Program: "pi",
			Args:    []string{"-p", "--", prompt},
		}, nil
	case dream.AgentAntigravity:
		settingsJSON := AgyDreamSettingsJSON(home, scopes)
		return DreamAgentCommand{
			Program: "agy",
			Args: []string{
				"--settings=" + settingsJSON,
				"--print=" + prompt,
			},
		}, nil
	default:
		return DreamAgentCommand{}, fmt.Errorf("unsupported dreaming agent %q", agent)
	}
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

func readLocalDreamConfig(paths Paths) (dream.Config, bool) {
	raw, err := safefs.ReadBoundedRegular(filepath.Join(paths.Sources, "knowledge", dream.File), 64*1024)
	if err != nil {
		return dream.Config{}, false
	}
	doc, err := parseSimpleTOMLStrict(string(raw))
	if err != nil {
		return dream.Config{}, false
	}
	cfg := dream.DefaultConfig()
	if doc.has("", "enabled") {
		cfg.Enabled = doc.getBool("", "enabled", false)
	}
	if cStr := doc.getString("", "cadence"); cStr != "" {
		if cad, ok := dream.ParseCadence(cStr); ok {
			cfg.Cadence = cad
		}
	}
	if doc.has("", "session_threshold") {
		cfg.SessionThreshold = uint32(doc.getUint64("", "session_threshold", uint64(dream.DefaultSessionThreshold))) //nolint:gosec // bounded below
	}
	if doc.has("", "deep_interval_days") {
		cfg.DeepIntervalDays = uint32(doc.getUint64("", "deep_interval_days", uint64(dream.DefaultDeepIntervalDays))) //nolint:gosec // bounded below
	}
	if m := strings.TrimSpace(doc.getString("", "machine")); m != "" {
		cfg.Machine = &m
	}
	if a := strings.TrimSpace(doc.getString("", "agent")); a != "" {
		if parsed, ok := dream.ParseAgent(a); ok {
			cfg.Agent = &parsed
		}
	}
	if s := doc.getString("scopes", "memory"); s != "" {
		if mode, ok := dream.ParseScopeMode(s); ok {
			cfg.Scopes.Memory = mode
		}
	}
	if s := doc.getString("scopes", "instructions"); s != "" {
		if mode, ok := dream.ParseScopeMode(s); ok {
			cfg.Scopes.Instructions = mode
		}
	}
	if s := doc.getString("scopes", "skills"); s != "" {
		if mode, ok := dream.ParseScopeMode(s); ok {
			cfg.Scopes.Skills = mode
		}
	}
	return cfg, true
}

func dreamConfigFromStatus(st dream.Status) dream.Config {
	return dream.Config{
		Enabled:          st.Enabled,
		Cadence:          st.Cadence,
		SessionThreshold: st.SessionThreshold,
		DeepIntervalDays: st.DeepIntervalDays,
		Machine:          st.Machine,
		Agent:            st.Agent,
		Scopes:           st.Scopes,
	}
}

func effectiveLastDreamAt(st dream.Status) *uint64 {
	if st.LastRun != nil && st.LastRun.OK {
		v := st.LastRun.At
		return &v
	}
	if st.LastDeepAt != nil {
		v := *st.LastDeepAt
		return &v
	}
	return nil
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
	if last := effectiveLastDreamAt(st); last != nil {
		since = *last
	}
	recent := CountRecentSessions(paths.Home, since)
	writeFmt(stdout, "Recent sessions on this machine: %d (threshold: %d)\n", recent, st.SessionThreshold)
	return nil
}

func parseDreamBoolFlag(flag, raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "on", "yes", "1":
		return true, nil
	case "false", "off", "no", "0":
		return false, nil
	default:
		return false, fmt.Errorf("%s takes true or false (got %q)", flag, raw)
	}
}

func runDreamConfigure(ctx context.Context, paths Paths, args []string, stdout io.Writer) error {
	cli, err := LoadCLIConfig(paths.CLI)
	if err != nil {
		return err
	}
	return runDreamConfigureWith(ctx, defaultHubHTTP, cli, args, stdout)
}

func runDreamConfigureWith(ctx context.Context, httpClient *HubHTTPClient, cli CLIConfig, args []string, stdout io.Writer) error {
	if httpClient == nil {
		httpClient = defaultHubHTTP
	}
	body := make(map[string]any)
	asJSON := false
	hasEnable := false
	hasDisable := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		takeVal := func(flag string) (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s requires a value", flag)
			}
			i++
			return args[i], nil
		}
		var flagName, val string
		hasEq := false
		if k, v, ok := strings.Cut(arg, "="); ok && strings.HasPrefix(k, "--") {
			flagName, val, hasEq = k, v, true
		} else {
			flagName = arg
		}

		switch flagName {
		case "--json":
			asJSON = true
		case "--enable":
			if hasDisable {
				return errors.New("cannot pass both --enable and --disable")
			}
			hasEnable = true
			body["enabled"] = true
		case "--disable":
			if hasEnable {
				return errors.New("cannot pass both --enable and --disable")
			}
			hasDisable = true
			body["enabled"] = false
		case "--enabled":
			if !hasEq {
				var err error
				val, err = takeVal("--enabled")
				if err != nil {
					return err
				}
			}
			b, err := parseDreamBoolFlag("--enabled", val)
			if err != nil {
				return err
			}
			body["enabled"] = b
		case "--memory", "--instructions", "--skills", "--cadence":
			if !hasEq {
				var err error
				val, err = takeVal(flagName)
				if err != nil {
					return err
				}
			}
			key := strings.TrimPrefix(flagName, "--")
			body[key] = val
		case "--machine", "--agent":
			if !hasEq {
				var err error
				val, err = takeVal(flagName)
				if err != nil {
					return err
				}
			}
			key := strings.TrimPrefix(flagName, "--")
			trimmed := strings.TrimSpace(val)
			if trimmed == "" || strings.EqualFold(trimmed, "none") {
				body[key] = nil
			} else {
				body[key] = trimmed
			}
		case "--sessions", "--deep-days":
			if !hasEq {
				var err error
				val, err = takeVal(flagName)
				if err != nil {
					return err
				}
			}
			n, pErr := strconv.ParseUint(val, 10, 32)
			if pErr != nil {
				return fmt.Errorf("%s expects a positive integer", flagName)
			}
			if flagName == "--sessions" {
				body["session_threshold"] = n
			} else {
				body["deep_interval_days"] = n
			}
		default:
			return fmt.Errorf("unknown dream configure flag %q", arg)
		}
	}

	if len(body) == 0 {
		resp, err := httpClient.AdminCall(ctx, cli.Hub, cli.Token, "GET", "/api/admin/dream", nil)
		if err != nil {
			return err
		}
		if asJSON {
			return writePrettyJSON(stdout, resp)
		}
		cfgMap := resp
		if inner, ok := resp["config"].(map[string]any); ok && inner != nil {
			cfgMap = inner
		}
		stateWord := "off"
		if en, ok := cfgMap["enabled"].(bool); ok && en {
			stateWord = "on"
		}
		writeFmt(stdout, "Dreaming: %s\n", stateWord)
		if sc, ok := cfgMap["scopes"].(map[string]any); ok {
			writeFmt(stdout, "Scopes: Memory=%s, Instructions=%s, Skills=%s\n",
				defaultOrValue(jsonStr(sc["memory"]), "on"),
				defaultOrValue(jsonStr(sc["instructions"]), "suggest"),
				defaultOrValue(jsonStr(sc["skills"]), "suggest"),
			)
		}
		if cad := jsonStr(cfgMap["cadence"]); cad != "" {
			writeFmt(stdout, "Cadence: %s\n", cad)
		}
		if m := jsonStr(cfgMap["machine"]); m != "" {
			writeFmt(stdout, "Machine: %s\n", m)
		}
		if ag := jsonStr(cfgMap["agent"]); ag != "" {
			writeFmt(stdout, "Agent: %s\n", ag)
		}
		return nil
	}

	resp, err := httpClient.AdminCall(ctx, cli.Hub, cli.Token, "PATCH", "/api/admin/dream", body)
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
	var explicitMode *dream.Mode
	agentOverride := ""
	dryRun := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--light":
			m := dream.ModeLight
			explicitMode = &m
		case "--deep":
			m := dream.ModeDeep
			explicitMode = &m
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
	policy := dreamConfigFromStatus(st)
	scopes := st.Scopes
	if localCfg, hasLocal := readLocalDreamConfig(paths); hasLocal {
		scopes = localCfg.Scopes.IntersectStricter(st.Scopes)
		policy.DeepIntervalDays = localCfg.DeepIntervalDays
		policy.SessionThreshold = localCfg.SessionThreshold
	}
	if !scopes.AnyActive() {
		writeLine(stdout, "All Dreaming scopes are Off; nothing to run.")
		return nil
	}
	mode := policy.RecommendedMode(NowSecs(), st.LastDeepAt)
	if explicitMode != nil {
		mode = *explicitMode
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
	if last := effectiveLastDreamAt(st); last != nil {
		since = *last
	}
	scanned := CountRecentSessions(paths.Home, since)
	summary, runErr := invokeDreamAgent(ctx, agent, prompt, paths.Home, scopes)
	if runErr == nil {
		clearDreamTimestamp(paths.DreamLastAttempt)
	}
	if runErr != nil && summary == "" {
		summary = dream.SanitizeSummary(runErr.Error(), dreamMaxSummaryBytes)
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

// selectScheduledDreamMode evaluates whether a scheduled dreaming pass should
// run right now and, if so, which mode (light or deep) it should run.
func selectScheduledDreamMode(policy dream.Config, st dream.Status, machine string, recentSessions uint32, now uint64) (dream.Mode, bool) {
	if !st.Enabled || !policy.AnyActive() || policy.Cadence == dream.CadenceManual || st.Cadence == dream.CadenceManual {
		return "", false
	}
	if st.Machine != nil && *st.Machine != "" && !strings.EqualFold(*st.Machine, machine) {
		return "", false
	}
	if policy.Machine != nil && *policy.Machine != "" && !strings.EqualFold(*policy.Machine, machine) {
		return "", false
	}
	lastDreamAt := effectiveLastDreamAt(st)
	if !policy.IsDue(now, lastDreamAt, recentSessions) {
		return "", false
	}
	return policy.RecommendedMode(now, st.LastDeepAt), true
}

func runDreamMaybe(ctx context.Context, paths Paths, stdout, stderr io.Writer) error {
	if os.Getenv(DreamActiveEnv) != "" {
		return nil
	}
	now := NowSecs()
	if lastAttempt := readDreamTimestamp(paths.DreamLastAttempt); lastAttempt > 0 && now < lastAttempt+dreamFailureBackoffSecs {
		return nil
	}
	cfg, cfgErr := LoadConfig(paths.Config)
	if cfgErr != nil {
		return nil //nolint:nilerr // maybe is a silent no-op when unpaired
	}
	if localCfg, hasLocal := readLocalDreamConfig(paths); hasLocal {
		if !localCfg.AnyActive() || localCfg.Cadence == dream.CadenceManual {
			return nil
		}
		if localCfg.Machine != nil && *localCfg.Machine != "" && !strings.EqualFold(*localCfg.Machine, cfg.Machine) {
			return nil
		}
	}
	st, stErr := defaultHubHTTP.DreamStatus(ctx, cfg.Hub, cfg.Token)
	if stErr != nil || !st.Enabled {
		return nil //nolint:nilerr // maybe is a silent no-op when hub is unreachable
	}
	policy := dreamConfigFromStatus(st)
	if localCfg, hasLocal := readLocalDreamConfig(paths); hasLocal {
		policy = localCfg
		policy.Scopes = localCfg.Scopes.IntersectStricter(st.Scopes)
	}
	var since uint64
	if last := effectiveLastDreamAt(st); last != nil {
		since = *last
	}
	recent := CountRecentSessions(paths.Home, since)
	mode, due := selectScheduledDreamMode(policy, st, cfg.Machine, recent, now)
	if !due {
		return nil
	}
	return runDreamPassCLI(ctx, paths, []string{"--" + mode.ID()}, stdout, stderr)
}

// shouldSpawnDreamMaybe checks recursion guard, local signed policy (disabled,
// manual cadence, machine assignment), and throttle window without spawning.
func shouldSpawnDreamMaybe(paths Paths, now uint64) bool {
	if os.Getenv(DreamActiveEnv) != "" {
		return false
	}
	if localCfg, hasLocal := readLocalDreamConfig(paths); hasLocal {
		if !localCfg.AnyActive() || localCfg.Cadence == dream.CadenceManual {
			return false
		}
		if localCfg.Machine != nil && *localCfg.Machine != "" {
			if cfg, err := LoadConfig(paths.Config); err == nil && !strings.EqualFold(*localCfg.Machine, cfg.Machine) {
				return false
			}
		}
	}
	if last := readDreamTimestamp(paths.DreamLastCheck); last > 0 && now < last+dreamCheckThrottleSecs {
		return false
	}
	return true
}

// SpawnDreamMaybeIfDue spawns `mxtp dream maybe` in the background if dreaming
// is eligible and the local check throttle window has elapsed.
func SpawnDreamMaybeIfDue(paths Paths) {
	now := NowSecs()
	if !shouldSpawnDreamMaybe(paths, now) {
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

func invokeDreamAgent(ctx context.Context, agent dream.Agent, prompt, home string, scopes dream.Scopes) (string, error) {
	runCtx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	spec, err := BuildDreamAgentCommand(agent, prompt, home, scopes)
	if err != nil {
		return "", err
	}
	if _, lookErr := exec.LookPath(spec.Program); lookErr != nil {
		return "", fmt.Errorf("dreaming agent %q (%s) is not installed on PATH", agent, spec.Program)
	}
	cmd := exec.CommandContext(runCtx, spec.Program, spec.Args...) //nolint:gosec // strict allowlisted agent binary
	cmd.Env = append(os.Environ(), DreamActiveEnv+"=1")
	if home != "" {
		cmd.Dir = home
	}
	stdoutBuf := newRollingTailBuffer(dreamMaxCaptureBytes)
	stderrBuf := newRollingTailBuffer(dreamMaxCaptureBytes)
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf
	err = cmd.Run()
	stdoutStr := strings.TrimSpace(string(stdoutBuf.Bytes()))
	stderrStr := strings.TrimSpace(string(stderrBuf.Bytes()))
	rawOut := stdoutStr
	switch {
	case err != nil && stdoutStr != "" && stderrStr != "":
		rawOut = stdoutStr + "\n" + stderrStr
	case rawOut == "":
		rawOut = stderrStr
	}
	text := dream.SanitizeSummary(rawOut, dreamMaxSummaryBytes)
	return text, err
}

type rollingTailBuffer struct {
	mu      sync.Mutex
	max     int
	buf     []byte
	dropped bool
}

func newRollingTailBuffer(maxBytes int) *rollingTailBuffer {
	return &rollingTailBuffer{max: maxBytes}
}

func (b *rollingTailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if b.max <= 0 {
		return n, nil
	}
	if len(p) >= b.max {
		if len(b.buf) > 0 || len(p) > b.max {
			b.dropped = true
		}
		b.buf = append(b.buf[:0], p[len(p)-b.max:]...)
		return n, nil
	}
	total := len(b.buf) + len(p)
	if total > b.max {
		drop := total - b.max
		b.dropped = true
		copy(b.buf, b.buf[drop:])
		b.buf = b.buf[:len(b.buf)-drop]
	}
	b.buf = append(b.buf, p...)
	return n, nil
}

func (b *rollingTailBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	src := b.buf
	if b.dropped {
		// Advance past any leading UTF-8 continuation bytes left after trimming the head.
		for len(src) > 0 && (src[0]&0xC0) == 0x80 {
			src = src[1:]
		}
	}
	out := make([]byte, len(src))
	copy(out, src)
	return out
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

func clearDreamTimestamp(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = err
	}
}
