package client

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/dream"
)

func TestDreamConfigureGetAndPatchWithNullClearAndSessionThreshold(t *testing.T) {
	var method string
	var rawBody []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		if r.Body != nil {
			var buf bytes.Buffer
			if _, readErr := buf.ReadFrom(r.Body); readErr != nil {
				t.Errorf("read request body: %v", readErr)
			}
			rawBody = buf.Bytes()
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"config": map[string]any{
					"enabled": true,
					"cadence": "both",
					"scopes":  map[string]any{"memory": "on", "instructions": "suggest", "skills": "off"},
				},
			}); encErr != nil {
				t.Errorf("encode GET dream: %v", encErr)
			}
			return
		}
		if encErr := json.NewEncoder(w).Encode(map[string]any{"message": "Updated Dreaming."}); encErr != nil {
			t.Errorf("encode PATCH dream: %v", encErr)
		}
	}))
	defer srv.Close()

	hc := NewHubHTTPClientWith(srv.Client())
	cli := CLIConfig{Hub: srv.URL, Token: NewSecretString("tok")}
	ctx := context.Background()

	// 1. No changes -> GET /api/admin/dream.
	var out bytes.Buffer
	if err := runDreamConfigureWith(ctx, hc, cli, nil, &out); err != nil {
		t.Fatalf("dream configure (no args): %v", err)
	}
	if method != http.MethodGet {
		t.Fatalf("expected GET on no-op dream configure, got %s", method)
	}
	if !strings.Contains(out.String(), "Dreaming: on") {
		t.Fatalf("unexpected GET output:\n%s", out.String())
	}

	// 2. Changes -> PATCH /api/admin/dream with session_threshold and JSON null for "none".
	out.Reset()
	if err := runDreamConfigureWith(ctx, hc, cli, []string{
		"--enable", "--sessions", "25", "--deep-days", "14", "--machine", "none", "--agent", "none",
	}, &out); err != nil {
		t.Fatalf("dream configure (patch): %v", err)
	}
	if method != http.MethodPatch {
		t.Fatalf("expected PATCH on dream configure changes, got %s", method)
	}
	var decoded map[string]any
	if err := json.Unmarshal(rawBody, &decoded); err != nil {
		t.Fatalf("decode PATCH body %q: %v", string(rawBody), err)
	}
	if _, hasMin := decoded["min_sessions"]; hasMin {
		t.Fatalf("must not send deprecated min_sessions: %s", string(rawBody))
	}
	if decoded["session_threshold"] != float64(25) {
		t.Fatalf("session_threshold = %v, want 25", decoded["session_threshold"])
	}
	if decoded["deep_interval_days"] != float64(14) {
		t.Fatalf("deep_interval_days = %v, want 14", decoded["deep_interval_days"])
	}
	if val, exists := decoded["machine"]; !exists || val != nil {
		t.Fatalf("expected machine: null, got exists=%v val=%v (%s)", exists, val, string(rawBody))
	}
	if val, exists := decoded["agent"]; !exists || val != nil {
		t.Fatalf("expected agent: null, got exists=%v val=%v (%s)", exists, val, string(rawBody))
	}
}

func TestDreamAgentCommandBuildersAndAgySettings(t *testing.T) {
	home := t.TempDir()
	agyDir := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(agyDir, 0o750); err != nil {
		t.Fatal(err)
	}
	userSettings := `{"permissions":{"allow":["mcp(mixtape/upsert_skill)","read_file"],"deny":["run_command"],"ask":["write_file"]}}`
	if err := os.WriteFile(filepath.Join(agyDir, "settings.json"), []byte(userSettings), 0o600); err != nil {
		t.Fatal(err)
	}

	scopes := dream.Scopes{
		Memory:       dream.ScopeOn,
		Instructions: dream.ScopeSuggest,
		Skills:       dream.ScopeOff,
	}

	// 1. Claude Code uses --disallowedTools (NOT --allowedTools) with mcp__mixtape__ prefixes.
	claudeCmd, err := BuildDreamAgentCommand(dream.AgentClaudeCode, "run dream", home, scopes)
	if err != nil {
		t.Fatal(err)
	}
	if claudeCmd.Program != "claude" {
		t.Fatalf("program = %q", claudeCmd.Program)
	}
	if slices.Contains(claudeCmd.Args, "--allowedTools") {
		t.Fatalf("claude command must NOT pass --allowedTools: %v", claudeCmd.Args)
	}
	idx := slices.Index(claudeCmd.Args, "--disallowedTools")
	if idx < 0 || idx+1 >= len(claudeCmd.Args) {
		t.Fatalf("claude command missing --disallowedTools: %v", claudeCmd.Args)
	}
	disallowed := claudeCmd.Args[idx+1]
	if !strings.Contains(disallowed, "mcp__mixtape__upsert_skill") || !strings.Contains(disallowed, "mcp__mixtape__upsert_instruction") {
		t.Fatalf("disallowed missing out-of-scope tools: %s", disallowed)
	}
	if strings.Contains(disallowed, "mcp__mixtape__upsert_memory") {
		t.Fatalf("disallowed must not deny active Memory=On tool: %s", disallowed)
	}

	// 2. Antigravity uses --settings=<json> --print=<prompt> (NOT -p / --allowed-tools).
	agyCmd, err := BuildDreamAgentCommand(dream.AgentAntigravity, "run dream", home, scopes)
	if err != nil {
		t.Fatal(err)
	}
	if agyCmd.Program != "agy" || len(agyCmd.Args) != 2 {
		t.Fatalf("unexpected agy cmd: %+v", agyCmd)
	}
	if !strings.HasPrefix(agyCmd.Args[0], "--settings=") || agyCmd.Args[1] != "--print=run dream" {
		t.Fatalf("unexpected agy args: %v", agyCmd.Args)
	}
	var agyParsed agySessionSettings
	if unmErr := json.Unmarshal([]byte(strings.TrimPrefix(agyCmd.Args[0], "--settings=")), &agyParsed); unmErr != nil {
		t.Fatalf("invalid agy --settings JSON: %v", unmErr)
	}
	if !slices.Contains(agyParsed.Permissions.Deny, "mcp(mixtape/upsert_skill)") {
		t.Fatalf("agy settings must deny out-of-scope upsert_skill: %+v", agyParsed.Permissions)
	}
	if slices.Contains(agyParsed.Permissions.Allow, "mcp(mixtape/upsert_skill)") {
		t.Fatalf("agy settings must strip session-denied tool from user allow: %+v", agyParsed.Permissions)
	}
	if !slices.Contains(agyParsed.Permissions.Allow, "mcp(mixtape/upsert_memory)") || !slices.Contains(agyParsed.Permissions.Allow, "read_file") {
		t.Fatalf("agy settings missing allowed tools: %+v", agyParsed.Permissions)
	}

	// 3. Codex uses `exec --skip-git-repo-check`.
	codexCmd, err := BuildDreamAgentCommand(dream.AgentCodex, "run dream", home, scopes)
	if err != nil {
		t.Fatal(err)
	}
	if codexCmd.Program != "codex" || !slices.Contains(codexCmd.Args, "exec") || !slices.Contains(codexCmd.Args, "--skip-git-repo-check") {
		t.Fatalf("unexpected codex cmd: %+v", codexCmd)
	}
}

func TestDreamRecursionGuardManualCadenceAndDeepInterval(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)
	knowledge := filepath.Join(paths.Sources, "knowledge", "mixtape")
	if err := os.MkdirAll(knowledge, 0o750); err != nil {
		t.Fatal(err)
	}

	// 1. MIXTAPE_DREAM_ACTIVE=1 blocks shouldSpawnDreamMaybe and runDreamMaybe.
	t.Setenv(DreamActiveEnv, "1")
	if shouldSpawnDreamMaybe(paths, 10_000) {
		t.Fatal("shouldSpawnDreamMaybe must return false when MIXTAPE_DREAM_ACTIVE is set")
	}
	var out, errOut bytes.Buffer
	if err := runDreamMaybe(context.Background(), paths, &out, &errOut); err != nil {
		t.Fatalf("runDreamMaybe with recursion env: %v", err)
	}

	// 2. cadence = "manual" blocks shouldSpawnDreamMaybe and selectScheduledDreamMode.
	t.Setenv(DreamActiveEnv, "")
	manualTOML := "enabled = true\ncadence = \"manual\"\nsession_threshold = 1\ndeep_interval_days = 7\n[scopes]\nmemory = \"on\"\n"
	if err := os.WriteFile(filepath.Join(knowledge, "dream.toml"), []byte(manualTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if shouldSpawnDreamMaybe(paths, 10_000) {
		t.Fatal("shouldSpawnDreamMaybe must return false when cadence = manual")
	}
	manualPolicy := dream.DefaultConfig()
	manualPolicy.Enabled = true
	manualPolicy.Cadence = dream.CadenceManual
	if _, due := selectScheduledDreamMode(manualPolicy, dream.Status{
		Enabled:          true,
		Cadence:          dream.CadenceManual,
		SessionThreshold: 1,
		DeepIntervalDays: 7,
		Scopes:           dream.DefaultScopes(),
	}, "box-1", 99, 1_000_000); due {
		t.Fatal("selectScheduledDreamMode must never run when cadence = manual")
	}

	// 3. deep_interval_days triggers ModeDeep instead of hardcoded ModeLight.
	autoPolicy := dream.DefaultConfig()
	autoPolicy.Enabled = true
	autoPolicy.Cadence = dream.CadenceSessions
	autoPolicy.SessionThreshold = 5
	autoPolicy.DeepIntervalDays = 10

	now := uint64(20 * 86_400)
	oldDeep := uint64(5 * 86_400) // 15 days ago >= 10 deep_interval_days
	mode, due := selectScheduledDreamMode(autoPolicy, dream.Status{
		Enabled:          true,
		Cadence:          dream.CadenceSessions,
		SessionThreshold: 5,
		DeepIntervalDays: 10,
		Scopes:           dream.DefaultScopes(),
		LastDeepAt:       &oldDeep,
	}, "box-1", 6, now)
	if !due || mode != dream.ModeDeep {
		t.Fatalf("expected (deep, true) after deep_interval_days elapsed, got (%q, %v)", mode, due)
	}

	recentDeep := uint64(18 * 86_400) // 2 days ago < 10 deep_interval_days
	mode, due = selectScheduledDreamMode(autoPolicy, dream.Status{
		Enabled:          true,
		Cadence:          dream.CadenceSessions,
		SessionThreshold: 5,
		DeepIntervalDays: 10,
		Scopes:           dream.DefaultScopes(),
		LastDeepAt:       &recentDeep,
	}, "box-1", 6, now)
	if !due || mode != dream.ModeLight {
		t.Fatalf("expected (light, true) within deep_interval_days, got (%q, %v)", mode, due)
	}
}

func TestCountRecentSessionsExcludesClaudeMDAndIncludesAntigravity(t *testing.T) {
	home := t.TempDir()

	// Claude: .jsonl counts, .md and memory/*.md and journal.jsonl do NOT count.
	claudeProj := filepath.Join(home, ".claude", "projects", "demo")
	claudeMem := filepath.Join(claudeProj, "memory")
	claudeSub := filepath.Join(claudeProj, "sess1", "subagents")
	for _, d := range []string{claudeMem, claudeSub} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite := func(p string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(filepath.Join(claudeProj, "main.jsonl"))
	mustWrite(filepath.Join(claudeProj, "notes.md"))     // must NOT count
	mustWrite(filepath.Join(claudeMem, "MEMORY.md"))     // must NOT count
	mustWrite(filepath.Join(claudeSub, "child.jsonl"))   // counts
	mustWrite(filepath.Join(claudeSub, "journal.jsonl")) // must NOT count

	// Antigravity ~/.gemini/antigravity/brain/<id>/.system_generated/logs/transcript.jsonl
	mustWrite(filepath.Join(home, ".gemini", "antigravity", "brain", "conv-1", ".system_generated", "logs", "transcript.jsonl"))
	// Antigravity T3 ~/.t3/userdata/providers/antigravity/<prov>/antigravity-acp/brain/<id>/.system_generated/logs/transcript.jsonl
	mustWrite(filepath.Join(home, ".t3", "userdata", "providers", "antigravity", "p1", "antigravity-acp", "brain", "conv-2", ".system_generated", "logs", "transcript.jsonl"))

	if got := CountRecentSessions(home, 0); got != 4 {
		t.Fatalf("CountRecentSessions = %d, want 4 (claude main + subagent + agy brain + t3 agy brain)", got)
	}
}

func TestInvokeDreamAgentSetsActiveEnvAndTruncatesUTF8Safely(t *testing.T) {
	binDir := t.TempDir()
	// Create a fake `pi` executable that prints MIXTAPE_DREAM_ACTIVE and >4000 bytes of 3-byte UTF-8 runes.
	script := "#!/bin/sh\n" +
		"printf 'ACTIVE=%s\\n' \"$MIXTAPE_DREAM_ACTIVE\"\n" +
		"i=0\n" +
		"while [ $i -lt 1500 ]; do printf '日本語'; i=$((i+1)); done\n"
	piBin := filepath.Join(binDir, "pi")
	if err := os.WriteFile(piBin, []byte(script), 0o700); err != nil { //nolint:gosec // test executable
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	text, err := invokeDreamAgent(context.Background(), dream.AgentPi, "test", t.TempDir(), dream.DefaultScopes())
	if err != nil {
		t.Fatalf("invokeDreamAgent: %v", err)
	}
	if !strings.HasPrefix(text, "ACTIVE=1\n") {
		t.Fatalf("expected MIXTAPE_DREAM_ACTIVE=1 in child env, got prefix %q", text[:min(len(text), 40)])
	}
	if len(text) > dreamMaxSummaryBytes {
		t.Fatalf("summary exceeded %d bytes: %d", dreamMaxSummaryBytes, len(text))
	}
	if !utf8.ValidString(text) {
		t.Fatal("truncated summary split a multi-byte UTF-8 rune")
	}
}

func TestRollingTailBufferCapsAt64KiBAndPreservesFinalSummary(t *testing.T) {
	buf := newRollingTailBuffer(dreamMaxCaptureBytes)
	chunk := strings.Repeat("noisy-log-line-0123456789\n", 4000) // ~104 KiB
	if _, err := buf.Write([]byte(chunk)); err != nil {
		t.Fatal(err)
	}
	const tailMarker = "FINAL_DREAM_SUMMARY_OK\n"
	if _, err := buf.Write([]byte(tailMarker)); err != nil {
		t.Fatal(err)
	}
	got := buf.Bytes()
	if len(got) > dreamMaxCaptureBytes {
		t.Fatalf("rollingTailBuffer retained %d bytes, max %d", len(got), dreamMaxCaptureBytes)
	}
	if !strings.HasSuffix(string(got), tailMarker) {
		t.Fatalf("rollingTailBuffer lost final tail marker")
	}

	// Verify UTF-8 boundary cleanliness when dropping the head of multi-byte UTF-8 data.
	utf8Buf := newRollingTailBuffer(16)
	if _, err := utf8Buf.Write([]byte("日本語日本語日本語日本語")); err != nil {
		t.Fatal(err)
	}
	if !utf8.Valid(utf8Buf.Bytes()) {
		t.Fatalf("rollingTailBuffer produced invalid UTF-8 after head drop: %q", utf8Buf.Bytes())
	}
}

func TestClearDreamTimestampRemovesAttemptFile(t *testing.T) {
	dir := t.TempDir()
	attemptPath := filepath.Join(dir, "dream-last-attempt")
	writeDreamTimestamp(attemptPath, 12345)
	if got := readDreamTimestamp(attemptPath); got != 12345 {
		t.Fatalf("readDreamTimestamp = %d, want 12345", got)
	}
	clearDreamTimestamp(attemptPath)
	if got := readDreamTimestamp(attemptPath); got != 0 {
		t.Fatalf("readDreamTimestamp after clear = %d, want 0", got)
	}
	if _, err := os.Stat(attemptPath); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be removed, stat err = %v", attemptPath, err)
	}
	// Idempotent when file does not exist.
	clearDreamTimestamp(attemptPath)
}
