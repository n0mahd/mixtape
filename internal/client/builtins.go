package client

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// GatewayDir is the home-relative directory holding this machine's 0600 gateway token files.
const GatewayDir = ".local/state/mixtape-client/gateway"

// GatewayRevokedMessage is the problem message shown when the owner revoked this login's gateway token.
const GatewayRevokedMessage = "this machine's gateway token was revoked on the hub, so its agents can't reach hub and remote MCP servers until it is paired again"

// BuiltinSkillName is the slug of the built-in `mixtape` agent skill.
const BuiltinSkillName = "mixtape"

// BuiltinDreamSkillName is the slug of the built-in `dream` agent skill.
const BuiltinDreamSkillName = "dream"

// BuiltinArtifactsName is the slug of the built-in `mixtape-artifacts` skill and hook.
const BuiltinArtifactsName = "mixtape-artifacts"

// BuiltinArtifactsNudge is the PostToolUse reminder emitted when an agent writes an HTML/SVG outside git.
const BuiltinArtifactsNudge = "Mixtape Artifacts is on: publish with `mxtp artifacts publish <dir> --slug <s>` (or `publish_artifact`) and give the user the hub link, not the file path."

// BuiltinArtifactsMatcher is the PostToolUse tool matcher for the built-in Artifacts nudge hook
// on Claude Code and Claude-compatible harnesses.
const BuiltinArtifactsMatcher = "Write|Edit|MultiEdit"

// BuiltinArtifactsAntigravityMatcher is the PostToolUse tool matcher for Antigravity,
// whose tool names are lowercase (write_file, edit_file, and legacy IDE file-write tools).
const BuiltinArtifactsAntigravityMatcher = "write_file|edit_file|write_to_file|replace_file_content|multi_replace_file_content"

// BuiltinMixtapeSkillMD is the read-only built-in `mixtape` skill installed on every paired machine.
const BuiltinMixtapeSkillMD = `---
name: mixtape
description: Manage the user's shared Mixtape setup — add or update skills, instructions, memory notes, hooks, MCP servers, check synced machines, fix what the hub flags (duplicate MCP servers, hooks that run scripts outside Mixtape, machine faults) and bring in skills, MCP servers, hooks and notes found outside Mixtape, directly on the Mixtape hub rather than editing local read-only copies.
---

# Mixtape

Mixtape keeps this user's agent setup (skills, AGENTS.md instructions, memory notes, hooks, MCP servers) in one hub and links it into every agent on every paired machine. When the user asks you to add, change or remove any of these, change it **on the hub** via the mixtape MCP server or the mxtp CLI, never by editing local read-only copies under ~/.local/share/mixtape/ or managed agent folders.

## The mxtp CLI

For terminal commands or scripts, after mxtp login <hub-url> once (--json to parse):

    mxtp skills list --json                # also: mxtp skills outside|import|propose [--allow-tool]
    mxtp skills add ./my-skill             # or: mxtp skills add owner/repo --name pdf
    mxtp skills toggle pdf --agent codex --off    # or: mxtp skills machines pdf --off laptop
    mxtp hooks list|show|enable|disable|remove # Standard & Custom (code) hooks (MIXTAPE_HOOK_EVENT)
    mxtp memory set deploy-notes --file notes.md
    mxtp instructions set global --file AGENTS.md
    mxtp mcp secrets set search-api-key    # stdin or hidden prompt
    mxtp sync status
    mxtp board status [--local] [--machine M] [--project P] [--json]
    mxtp board reply|signal|resume|withdraw|context|previews|actions|remote-actions|sync
    mxtp agents list|show|connect|discovered|import-discovered|probe|sync|migrate|migrate-undo|export|push|remove # per-agent skills & opt-in two-way in Hub
    mxtp routines list|show|sync|remove        # read-only scheduled task & routine backups
    mxtp hub init [--local|--public-url URL]   # standalone passkey hub setup (Settings → Remote access & Recovery codes)
    mxtp status                            # this machine: pairing and pending changes
`

// BuiltinDreamSkillMD is the read-only built-in `dream` skill installed when Dreaming is active.
const BuiltinDreamSkillMD = `---
name: dream
description: Consolidate and maintain the user's shared Mixtape setup across Memory, Instructions, and Skills — harvest durable corrections and decisions from recent agent sessions, resolve contradictions, prune stale notes, lighten instructions, and stage focused proposals honoring each area's Off / Suggest / On scope.
---

# Dreaming

Run a structured maintenance pass over the user's Mixtape setup honoring the active Off / Suggest / On scopes for Memory, Instructions, and Skills. Write only through the mixtape MCP server (upsert_memory, upsert_instruction, upsert_skill, propose_edit, bring_in) or mxtp CLI. Enforce the 3-5 proposal cap and 2+ session evidence bar.
`

// BuiltinArtifactsSkillMD is the read-only built-in `mixtape-artifacts` skill installed while Artifacts is enabled.
const BuiltinArtifactsSkillMD = `---
name: mixtape-artifacts
description: Publish HTML pages, reports, diagrams and small static sites you make to the user's Mixtape hub as Artifacts, and give the user the hub link instead of a local file path.
---

# Mixtape Artifacts

When you create a standalone HTML page, report, or SVG meant for the user to open, publish it with publish_artifact or mxtp artifacts publish <dir> --slug <slug> and share the hub link.
`

// GatewayBase returns the `<hub>/gateway/` base URL with trailing slash.
func GatewayBase(hub string) string {
	return strings.TrimRight(hub, "/") + "/gateway/"
}

// GatewayAccess describes the gateway endpoint and token directory for MCP rendering.
type GatewayAccess struct {
	Base string
	Dir  string
}

// GatewayPresent reports whether all three 0600 gateway token files exist and are non-empty.
func GatewayPresent(home string) bool {
	dir := filepath.Join(home, GatewayDir)
	for _, name := range []string{"token", "auth", "headers.json"} {
		data, err := safefs.ReadBoundedRegular(filepath.Join(dir, name), 8192)
		if err != nil {
			return false
		}
		empty := len(strings.TrimSpace(string(data))) == 0
		clear(data)
		if empty {
			return false
		}
	}
	return true
}

// ReadGatewayToken reads the local machine's gateway token from ~/.local/state/mixtape-client/gateway/token.
func ReadGatewayToken(home string) (SecretString, error) {
	path := filepath.Join(home, GatewayDir, "token")
	data, err := safefs.ReadBoundedRegular(path, 8192)
	if err != nil {
		return SecretString{}, fmt.Errorf("no gateway token on this machine yet; run `mxtp run` after pairing")
	}
	defer clear(data)
	tok := NewSecretString(string(data))
	if tok.IsEmpty() {
		return SecretString{}, fmt.Errorf("gateway token file is empty; run `mxtp run`")
	}
	return tok, nil
}

func isValidGatewayToken(raw string) bool {
	hexPart, ok := strings.CutPrefix(raw, "atg_")
	if !ok || len(hexPart) != 64 {
		return false
	}
	for i := 0; i < len(hexPart); i++ {
		c := hexPart[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// StoreGatewayToken writes ~/.local/state/mixtape-client/gateway/{token,auth,headers.json} with mode 0600.
func StoreGatewayToken(home string, token SecretString) error {
	raw := token.Expose()
	if !isValidGatewayToken(raw) {
		return fmt.Errorf("the hub's gateway token isn't in the expected form")
	}
	dir := filepath.Join(home, GatewayDir)
	if err := ensurePrivateDir(dir); err != nil {
		return fmt.Errorf("couldn't prepare %s: %w", dir, err)
	}
	headersBytes, err := json.Marshal(map[string]string{
		"Authorization": "Bearer " + raw,
	})
	if err != nil {
		return err
	}
	defer clear(headersBytes)
	files := [3]struct {
		name string
		data []byte
	}{
		{name: "token", data: []byte(raw)},
		{name: "auth", data: []byte("Bearer " + raw)},
		{name: "headers.json", data: headersBytes},
	}
	defer func() {
		for _, f := range files {
			clear(f.data)
		}
	}()
	for _, f := range files {
		if err := safefs.WriteAtomicPath(filepath.Join(dir, f.name), f.data, 0o600); err != nil {
			return fmt.Errorf("can't write the gateway token: %w", err)
		}
	}
	return nil
}

// GatewayVerdict describes whether the local gateway token matches the hub's X-Mixtape-Gateway header.
type GatewayVerdict uint8

const (
	// GatewayFine means the token matches or the hub did not send the header.
	GatewayFine GatewayVerdict = iota
	// GatewayReplace means the hub holds a different token or none; fetch a fresh one.
	GatewayReplace
	// GatewayRevoked means the hub explicitly reports the token was revoked.
	GatewayRevoked
)

// CheckGatewayVerdict compares the local token's SHA-256 against the hub's X-Mixtape-Gateway header.
func CheckGatewayVerdict(home, header string) GatewayVerdict {
	h := strings.TrimSpace(header)
	if h == "" {
		return GatewayFine
	}
	if h == "revoked" {
		return GatewayRevoked
	}
	if h == "none" {
		return GatewayReplace
	}
	wantHex, ok := strings.CutPrefix(h, "sha256:")
	if !ok {
		return GatewayFine
	}
	tok, err := ReadGatewayToken(home)
	if err != nil {
		return GatewayReplace
	}
	rawBytes := []byte(tok.Expose())
	defer clear(rawBytes)
	sum := sha256.Sum256(rawBytes)
	if hex.EncodeToString(sum[:]) == strings.ToLower(wantHex) {
		return GatewayFine
	}
	return GatewayReplace
}

// EnsureBuiltinSkill writes a read-only built-in skill directory under builtinSkills/<name>/SKILL.md.
func EnsureBuiltinSkill(builtinSkills, name, content string) (string, error) {
	dir := filepath.Join(builtinSkills, name)
	skillFile := filepath.Join(dir, "SKILL.md")
	existing, err := safefs.ReadBoundedRegular(skillFile, 256*1024)
	if err == nil && string(existing) == content {
		return dir, nil
	}
	if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil { //nolint:gosec // read-only skill dir
		return "", mkErr
	}
	if chErr := os.Chmod(dir, 0o755); chErr != nil { //nolint:gosec // make writable before swap
		_ = chErr
	}
	if _, lerr := os.Lstat(skillFile); lerr == nil {
		if chErr := os.Chmod(skillFile, 0o644); chErr != nil { //nolint:gosec // unseal before replace
			_ = chErr
		}
	}
	if wErr := safefs.WriteAtomicPath(skillFile, []byte(content), 0o444); wErr != nil {
		return "", wErr
	}
	return dir, nil
}

// ArtifactsEnabledInKnowledge reports whether mixtape/artifacts.toml has enabled = true.
func ArtifactsEnabledInKnowledge(knowledgeDir string) bool {
	if knowledgeDir == "" {
		return false
	}
	raw, err := safefs.ReadBoundedRegular(filepath.Join(knowledgeDir, artifacts.ArtifactsFile), 64*1024)
	if err != nil {
		return false
	}
	doc := parseSimpleTOML(string(raw))
	return doc.getBool("", "enabled", false)
}

// EnsureArtifactsWrapper writes ~/.local/share/mixtape/builtin-hooks/artifacts/run.sh (0555).
func EnsureArtifactsWrapper(home, builtinHooks string) (string, error) {
	exe := resolveMxtpBinary(home)
	if exe == "" {
		return "", fmt.Errorf("cannot locate mxtp executable for artifacts nudge hook")
	}
	for _, r := range exe {
		if r < 0x20 || r == '"' || r == '$' || r == '`' || r == '\\' {
			return "", fmt.Errorf("mxtp path %q contains unsafe shell characters", exe)
		}
	}
	script := fmt.Sprintf("#!/bin/sh\nexec \"%s\" artifacts nudge\n", exe)
	wrapperPath := filepath.Join(builtinHooks, "artifacts", "run.sh")
	if existing, err := safefs.ReadBoundedRegular(wrapperPath, 64*1024); err == nil && string(existing) == script {
		return wrapperPath, nil
	}
	if err := os.MkdirAll(filepath.Dir(wrapperPath), 0o755); err != nil { //nolint:gosec // hook wrapper dir
		return "", err
	}
	if err := safefs.WriteAtomicPath(wrapperPath, []byte(script), 0o555); err != nil {
		return "", err
	}
	return wrapperPath, nil
}

func resolveMxtpBinary(home string) string {
	installed := filepath.Join(home, ".local", "bin", "mxtp")
	if info, err := os.Stat(installed); err == nil && !info.IsDir() {
		return installed
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(exe, " (deleted)")
}

// ArtifactsNudgeHook builds the ManagedHook specification for the built-in Artifacts nudge.
func ArtifactsNudgeHook(scriptPath string) HookSpec {
	slug, err := harness.NewSlug(BuiltinArtifactsName)
	if err != nil {
		panic(err)
	}
	return HookSpec{
		Hook: harness.ManagedHook{
			Name:       slug,
			Event:      harness.HookPostToolUse,
			Matcher:    BuiltinArtifactsMatcher,
			HasMatcher: true,
			Script:     scriptPath,
			Timeout:    5,
			HasTimeout: true,
		},
		MatcherByHarness: map[kernel.HarnessKind]string{
			kernel.HarnessAntigravity: BuiltinArtifactsAntigravityMatcher,
		},
	}
}

// RunArtifactsNudge implements `mxtp artifacts nudge`: reads a PostToolUse JSON
// event from stdin, emits a nudge to stdout only for .html/.htm/.svg files
// written outside a git work tree (or inside temp dir), and never fails.
//
// Antigravity payloads (camelCase protojson keys such as hookEventName/toolCall)
// receive strict protojson output (`{}` when silent, `{"overwriteResult":"..."}`
// when nudging). Claude Code and compatible harnesses receive `hookSpecificOutput`
// JSON when nudging and empty output when silent.
func RunArtifactsNudge(r io.Reader, w io.Writer) {
	const maxEventBytes = 1024 * 1024
	data, err := io.ReadAll(io.LimitReader(r, maxEventBytes))
	if err != nil || len(data) == 0 {
		return
	}
	// Drain any oversized tail so the harness never sees a closed pipe; ignore oversized events.
	if len(data) == maxEventBytes {
		n, copyErr := io.Copy(io.Discard, r)
		if copyErr != nil || n > 0 {
			return
		}
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		return
	}
	antigravity := isAntigravityPayload(payload)
	silent := func() {
		if antigravity {
			if _, wErr := io.WriteString(w, "{}\n"); wErr != nil {
				_ = wErr
			}
		}
	}
	if errStr, ok := payload["error"].(string); ok && strings.TrimSpace(errStr) != "" {
		silent()
		return
	}
	cwd := extractPayloadCwd(payload)
	matchedPath := ""
	for _, rawPath := range extractToolFilePaths(payload) {
		resolved := rawPath
		if !filepath.IsAbs(resolved) {
			if cwd == "" {
				continue
			}
			resolved = filepath.Join(cwd, resolved)
		}
		ext := strings.ToLower(filepath.Ext(resolved))
		if ext != ".html" && ext != ".htm" && ext != ".svg" {
			continue
		}
		if !isTempPath(resolved) && isInsideGitWorkTree(resolved) {
			continue
		}
		matchedPath = resolved
		break
	}
	if matchedPath == "" {
		silent()
		return
	}
	if antigravity {
		out, mErr := json.Marshal(struct {
			OverwriteResult string `json:"overwriteResult"`
		}{
			OverwriteResult: fmt.Sprintf("Wrote %s. %s", matchedPath, BuiltinArtifactsNudge),
		})
		if mErr != nil {
			silent()
			return
		}
		if _, wErr := fmt.Fprintln(w, string(out)); wErr != nil {
			_ = wErr
		}
		return
	}
	eventName := "PostToolUse"
	if s, ok := payload["hook_event_name"].(string); ok && s != "" {
		eventName = s
	}
	out, mErr := json.Marshal(struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}{
		HookSpecificOutput: struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		}{
			HookEventName:     eventName,
			AdditionalContext: BuiltinArtifactsNudge,
		},
	})
	if mErr != nil {
		return
	}
	if _, wErr := fmt.Fprintln(w, string(out)); wErr != nil {
		_ = wErr
	}
}

func isAntigravityPayload(payload map[string]any) bool {
	for _, k := range []string{
		"hookEventName",
		"toolCall",
		"conversationId",
		"workspacePaths",
		"stepIdx",
		"transcriptPath",
		"artifactDirectoryPath",
	} {
		if _, ok := payload[k]; ok {
			return true
		}
	}
	return false
}

func extractPayloadCwd(payload map[string]any) string {
	if s, ok := payload["cwd"].(string); ok && s != "" {
		return s
	}
	if ws, ok := payload["workspacePaths"].([]any); ok {
		for _, item := range ws {
			if s, okStr := item.(string); okStr && s != "" {
				return s
			}
		}
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return ""
}

func extractToolFilePaths(payload map[string]any) []string {
	var out []string
	appendPathsFromObj := func(obj map[string]any) {
		for _, k := range []string{"file_path", "path", "filePath", "Path", "TargetFile", "target_file", "AbsolutePath"} {
			if s, ok := obj[k].(string); ok && s != "" {
				out = append(out, s)
			}
		}
		if edits, ok := obj["edits"].([]any); ok {
			for _, item := range edits {
				if editObj, okObj := item.(map[string]any); okObj {
					for _, k := range []string{"file_path", "path", "filePath", "Path", "TargetFile", "target_file", "AbsolutePath"} {
						if s, okStr := editObj[k].(string); okStr && s != "" {
							out = append(out, s)
						}
					}
				}
			}
		}
	}

	places := []map[string]any{payload}
	for _, callKey := range []string{"toolCall", "tool_call"} {
		if callObj, ok := payload[callKey].(map[string]any); ok {
			places = append(places, callObj)
		}
	}
	for _, place := range places {
		for _, inputKey := range []string{"tool_input", "toolInput", "toolArgs", "input", "args", "arguments", "parameters"} {
			val, exists := place[inputKey]
			if !exists {
				continue
			}
			switch v := val.(type) {
			case map[string]any:
				appendPathsFromObj(v)
			case string:
				var parsed map[string]any
				if json.Unmarshal([]byte(v), &parsed) == nil && parsed != nil {
					appendPathsFromObj(parsed)
				}
			}
		}
		appendPathsFromObj(place)
	}
	return out
}

func isTempPath(path string) bool {
	clean := filepath.Clean(path)
	tmp := filepath.Clean(os.TempDir())
	return hasPathPrefix(clean, tmp) || hasPathPrefix(clean, "/tmp")
}

func isInsideGitWorkTree(path string) bool {
	dir := filepath.Dir(filepath.Clean(path))
	for range 32 {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return false
}

// SealSkillDirReadOnly makes a directory tree non-writable while keeping readable.
func SealSkillDirReadOnly(dir string) {
	walkErr := filepath.WalkDir(dir, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return nil //nolint:nilerr // best-effort read-only seal skips unreadable entries
		}
		if d.IsDir() {
			if chErr := os.Chmod(p, 0o555); chErr != nil { //nolint:gosec // read-only seal
				_ = chErr
			}
		}
		return nil
	})
	if walkErr != nil {
		_ = walkErr
	}
}
