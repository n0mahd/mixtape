package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/store"
)

func TestArtifactsCLIPartyCommentsReplyListPromoteRollbackDomains(t *testing.T) {
	var seen []string
	var lastBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		if r.Body != nil {
			var m map[string]any
			if err := json.NewDecoder(r.Body).Decode(&m); err == nil {
				lastBody = m
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/artifacts/isolation-probe/comments":
			if r.URL.Query().Get("unresolved") == "true" {
				if _, wErr := w.Write([]byte(`{"comments":[]}`)); wErr != nil {
					t.Errorf("write: %v", wErr)
				}
				return
			}
			if _, wErr := w.Write([]byte(`{"comments":[{"id":"c1","version":2,"path":"index.html","body":"The heading should name the version.","resolved":false}]}`)); wErr != nil {
				t.Errorf("write: %v", wErr)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/artifacts/isolation-probe/comments":
			if _, wErr := w.Write([]byte(`{"ok":true}`)); wErr != nil {
				t.Errorf("write: %v", wErr)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/artifacts/index":
			if _, wErr := w.Write([]byte(`{"artifacts":[{"slug":"isolation-probe","visibility":"private","live":2,"preview":null,"title":"Isolation probe"}]}`)); wErr != nil {
				t.Errorf("write: %v", wErr)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/artifacts/isolation-probe/promote":
			if _, wErr := w.Write([]byte(`{"ok":true}`)); wErr != nil {
				t.Errorf("write: %v", wErr)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/admin/artifacts/domains":
			if _, wErr := w.Write([]byte(`{"status":"waiting","records":[{"type":"TXT","name":"_mixtape-challenge.demo.test","value":"mixtape-verify=abc"}]}`)); wErr != nil {
				t.Errorf("write: %v", wErr)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	hc := NewHubHTTPClient()
	tok := NewSecretString("tok")

	// 1. comments --json
	var out, errBuf bytes.Buffer
	err := RunAdminNoun(context.Background(), hc, srv.URL, tok, "artifacts",
		[]string{"comments", "isolation-probe", "--json"}, strings.NewReader(""), &out, &errBuf)
	if err != nil {
		t.Fatalf("artifacts comments --json: %v", err)
	}
	var listed struct {
		Comments []struct {
			ID       string `json:"id"`
			Version  int    `json:"version"`
			Path     string `json:"path"`
			Resolved bool   `json:"resolved"`
		} `json:"comments"`
	}
	if uErr := json.Unmarshal(out.Bytes(), &listed); uErr != nil {
		t.Fatalf("unmarshal comments json: %v (raw=%q)", uErr, out.String())
	}
	if len(listed.Comments) != 1 || listed.Comments[0].ID != "c1" || listed.Comments[0].Version != 2 || listed.Comments[0].Path != "index.html" {
		t.Fatalf("unexpected comments: %+v", listed.Comments)
	}

	// 2. comments --unresolved (text)
	out.Reset()
	err = RunAdminNoun(context.Background(), hc, srv.URL, tok, "artifacts",
		[]string{"comments", "isolation-probe", "--unresolved"}, strings.NewReader(""), &out, &errBuf)
	if err != nil {
		t.Fatalf("artifacts comments --unresolved: %v", err)
	}
	if !strings.Contains(out.String(), "No comments.") {
		t.Fatalf("expected No comments., got %q", out.String())
	}

	// 3. reply with body
	out.Reset()
	err = RunAdminNoun(context.Background(), hc, srv.URL, tok, "artifacts",
		[]string{"reply", "isolation-probe", "c1", "It does now, in v2."}, strings.NewReader(""), &out, &errBuf)
	if err != nil {
		t.Fatalf("artifacts reply: %v", err)
	}
	if !strings.Contains(out.String(), "Answered c1 on isolation-probe.") {
		t.Fatalf("unexpected reply output: %q", out.String())
	}
	if lastBody["reply_to"] != "c1" || lastBody["body"] != "It does now, in v2." {
		t.Fatalf("unexpected reply payload: %+v", lastBody)
	}

	// 4. reply --resolve
	out.Reset()
	err = RunAdminNoun(context.Background(), hc, srv.URL, tok, "artifacts",
		[]string{"reply", "isolation-probe", "c1", "--resolve"}, strings.NewReader(""), &out, &errBuf)
	if err != nil {
		t.Fatalf("artifacts reply --resolve: %v", err)
	}
	if lastBody["resolve"] != "c1" || lastBody["resolved"] != true {
		t.Fatalf("unexpected resolve payload: %+v", lastBody)
	}

	// 5. list uses /api/artifacts/index
	out.Reset()
	err = RunAdminNoun(context.Background(), hc, srv.URL, tok, "artifacts",
		[]string{"list"}, strings.NewReader(""), &out, &errBuf)
	if err != nil {
		t.Fatalf("artifacts list: %v", err)
	}
	if !strings.Contains(out.String(), "isolation-probe  private  live v2") {
		t.Fatalf("unexpected list output: %q", out.String())
	}

	// 6. promote sends uint32 version to /api/artifacts/<slug>/promote
	out.Reset()
	err = RunAdminNoun(context.Background(), hc, srv.URL, tok, "artifacts",
		[]string{"promote", "isolation-probe", "v2"}, strings.NewReader(""), &out, &errBuf)
	if err != nil {
		t.Fatalf("artifacts promote: %v", err)
	}
	if lastBody["version"] != float64(2) {
		t.Fatalf("expected numeric version 2, got %#v", lastBody["version"])
	}

	// 7. domains add
	out.Reset()
	err = RunAdminNoun(context.Background(), hc, srv.URL, tok, "artifacts",
		[]string{"domains", "add", "demo.test", "--target", "isolation-probe"}, strings.NewReader(""), &out, &errBuf)
	if err != nil {
		t.Fatalf("artifacts domains add: %v", err)
	}
	if !strings.Contains(out.String(), "TXT _mixtape-challenge.demo.test mixtape-verify=abc") {
		t.Fatalf("unexpected domains add output: %q", out.String())
	}
}

func TestBuildOutsideSkillsToolOwnerAndSecretBlocking(t *testing.T) {
	home := t.TempDir()
	claudeSkills := filepath.Join(home, ".claude", "skills")
	if err := os.MkdirAll(claudeSkills, 0o750); err != nil {
		t.Fatal(err)
	}
	// Clean owner skill
	cleanDir := filepath.Join(claudeSkills, "remote-clean")
	if err := os.MkdirAll(cleanDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cleanDir, "SKILL.md"), []byte("---\nname: remote-clean\ndescription: Clean skill\n---\nBody\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Secret-bearing skill
	leakyDir := filepath.Join(claudeSkills, "leaky-skill")
	if err := os.MkdirAll(leakyDir, 0o750); err != nil {
		t.Fatal(err)
	}
	fakeSecret := "sk_live_" + "R9mK4pQ2vX7tY5wZ8nB3cF6h"
	if err := os.WriteFile(filepath.Join(leakyDir, "SKILL.md"), []byte("---\nname: leaky-skill\ndescription: Leaky\n---\nAPI_KEY="+fakeSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Omarchy tool-owned symlinked skill
	omarchyDir := filepath.Join(home, ".local", "share", "omarchy", "skills", "omarchy-remote")
	if err := os.MkdirAll(omarchyDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(omarchyDir, "SKILL.md"), []byte("---\nname: omarchy-remote\ndescription: Omarchy helper\n---\nTheme helper\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(omarchyDir, filepath.Join(claudeSkills, "omarchy-remote")); err != nil {
		t.Fatal(err)
	}

	got := BuildOutsideSkills(home, nil)
	byName := make(map[string]catalog.OutsideSkill)
	for _, s := range got {
		byName[s.Name] = s
	}

	clean, ok := byName["remote-clean"]
	if !ok {
		t.Fatalf("missing remote-clean in %+v", got)
	}
	if clean.ToolOwner != nil || clean.Blocked != nil || clean.HasSecret || clean.Key == "" {
		t.Fatalf("unexpected remote-clean: %+v", clean)
	}

	om, ok := byName["omarchy-remote"]
	if !ok {
		t.Fatalf("missing omarchy-remote in %+v", got)
	}
	if om.ToolOwner == nil || *om.ToolOwner != "Omarchy" {
		t.Fatalf("expected ToolOwner=Omarchy, got %+v", om.ToolOwner)
	}
	if om.Blocked != nil {
		t.Fatalf("tool skill must not be blocked, got %q", *om.Blocked)
	}

	leaky, ok := byName["leaky-skill"]
	if !ok {
		t.Fatalf("missing leaky-skill in %+v", got)
	}
	if !leaky.HasSecret || leaky.Blocked == nil {
		t.Fatalf("expected leaky-skill blocked with HasSecret=true, got %+v", leaky)
	}
}

func TestQueueNewSkillsAutoStageAndSecurityRefusals(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)
	knowledge := filepath.Join(paths.Sources, "knowledge")
	if err := os.MkdirAll(knowledge, 0o750); err != nil {
		t.Fatal(err)
	}
	claudeSkills := filepath.Join(home, ".claude", "skills")
	if err := os.MkdirAll(claudeSkills, 0o750); err != nil {
		t.Fatal(err)
	}

	// 1. Clean skill -> auto-staged
	cleanDir := filepath.Join(claudeSkills, "remote-clean")
	if err := os.MkdirAll(cleanDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cleanDir, "SKILL.md"), []byte("---\nname: remote-clean\ndescription: Clean\n---\nSafe body.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Secret-bearing skill -> refused & held
	leakyDir := filepath.Join(claudeSkills, "leaky-skill")
	if err := os.MkdirAll(leakyDir, 0o750); err != nil {
		t.Fatal(err)
	}
	fakeSecret := "sk_live_" + "R9mK4pQ2vX7tY5wZ8nB3cF6h"
	if err := os.WriteFile(filepath.Join(leakyDir, "SKILL.md"), []byte("---\nname: leaky-skill\ndescription: Leaky\n---\nKEY="+fakeSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Skill containing an internal symlink -> refused
	symDir := filepath.Join(claudeSkills, "sym-skill")
	if err := os.MkdirAll(symDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(symDir, "SKILL.md"), []byte("---\nname: sym-skill\ndescription: Sym\n---\nBody\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hosts", filepath.Join(symDir, "escape.txt")); err != nil {
		t.Fatal(err)
	}

	// 4. Omarchy tool-owned skill -> never auto-staged
	omarchyDir := filepath.Join(home, ".local", "share", "omarchy", "skills", "omarchy-remote")
	if err := os.MkdirAll(omarchyDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(omarchyDir, "SKILL.md"), []byte("---\nname: omarchy-remote\ndescription: Omarchy\n---\nBody\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(omarchyDir, filepath.Join(claudeSkills, "omarchy-remote")); err != nil {
		t.Fatal(err)
	}

	applied := uint64(1)
	state := State{LastApplied: &applied}
	cfg := Config{Machine: "laptop", Hub: "https://hub.example"}

	res := QueueNewSkills(paths, cfg, state, 1700000000)
	if len(res.Queued) != 1 || res.Queued[0] != "remote-clean" {
		t.Fatalf("expected only remote-clean queued, got queued=%v held=%v", res.Queued, res.Held)
	}
	if len(res.Held) != 1 || !strings.Contains(res.Held[0], "leaky-skill") {
		t.Fatalf("expected leaky-skill held once, got %v", res.Held)
	}

	// Verify 0600 ledger permissions and idempotent second run
	ledgerPath := filepath.Join(filepath.Dir(paths.State), skillReturnLedgerName)
	fi, err := os.Lstat(ledgerPath)
	if err != nil {
		t.Fatalf("stat skills-returned.json: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 ledger perms, got %o", fi.Mode().Perm())
	}
	res2 := QueueNewSkills(paths, cfg, state, 1700000060)
	if len(res2.Queued) != 0 || len(res2.Held) != 0 {
		t.Fatalf("expected silent second pass, got queued=%v held=%v", res2.Queued, res2.Held)
	}

	// Symlinked ledger must fail closed
	if err := os.Remove(ledgerPath); err != nil {
		t.Fatal(err)
	}
	targetFile := filepath.Join(home, "outside.json")
	if err := os.WriteFile(targetFile, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetFile, ledgerPath); err != nil {
		t.Fatal(err)
	}
	res3 := QueueNewSkills(paths, cfg, state, 1700000120)
	if len(res3.Queued) != 0 || len(res3.Held) == 0 {
		t.Fatalf("expected symlinked ledger refusal, got queued=%v held=%v", res3.Queued, res3.Held)
	}
}

func TestQueueNewSubagentsAutoStageAndSecurityRefusals(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)
	knowledge := filepath.Join(paths.Sources, "knowledge")
	if err := os.MkdirAll(knowledge, 0o750); err != nil {
		t.Fatal(err)
	}
	codexAgents := filepath.Join(home, ".codex", "agents")
	claudeAgents := filepath.Join(home, ".claude", "agents")
	if err := os.MkdirAll(codexAgents, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(claudeAgents, 0o750); err != nil {
		t.Fatal(err)
	}

	// 1. Clean Codex TOML subagent -> auto-staged
	if err := os.WriteFile(filepath.Join(codexAgents, "remote-codex.toml"),
		[]byte("name = \"remote-codex\"\ndescription = \"Audits crates\"\ndeveloper_instructions = \"Audit carefully.\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 2. Leaky Claude subagent -> refused & held
	fakeSecret := "sk_live_" + "Q7xK2mP9vR4tY8wZ3nB6cF1h"
	if err := os.WriteFile(filepath.Join(claudeAgents, "leaky.md"),
		[]byte("---\nname: leaky\ndescription: Secret agent\n---\nToken "+fakeSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 3. Symlinked subagent -> refused (never scanned/staged)
	outsideFile := filepath.Join(home, "outside-agent.md")
	if err := os.WriteFile(outsideFile, []byte("---\nname: sym-agent\ndescription: Sym\n---\nBody\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(claudeAgents, "sym-agent.md")); err != nil {
		t.Fatal(err)
	}

	applied := uint64(1)
	state := State{LastApplied: &applied}
	cfg := Config{Machine: "laptop", Hub: "https://hub.example"}

	res := QueueNewSubagents(paths, cfg, state, 1700000000)
	if len(res.Queued) != 1 || res.Queued[0] != "remote-codex" {
		t.Fatalf("expected only remote-codex queued, got queued=%v held=%v", res.Queued, res.Held)
	}
	if len(res.Held) != 1 || !strings.Contains(res.Held[0], "leaky") {
		t.Fatalf("expected leaky held once, got %v", res.Held)
	}

	// Verify queued outbox proposal is ProposalSubagent and has no secret
	entries, err := os.ReadDir(paths.Outbox)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 outbox file, got %d (err=%v)", len(entries), err)
	}
	raw, err := os.ReadFile(filepath.Join(paths.Outbox, entries[0].Name())) // #nosec G304 -- test path inside TempDir
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), fakeSecret) {
		t.Fatalf("secret leaked into outbox!")
	}
	if !strings.Contains(string(raw), `"kind": "subagent"`) {
		t.Fatalf("expected kind=subagent in outbox, got %s", string(raw))
	}

	// Verify 0600 ledger & silent second pass
	ledgerPath := filepath.Join(filepath.Dir(paths.State), subagentReturnLedgerName)
	fi, err := os.Lstat(ledgerPath)
	if err != nil {
		t.Fatalf("stat subagents-returned.json: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 ledger perms, got %o", fi.Mode().Perm())
	}
	res2 := QueueNewSubagents(paths, cfg, state, 1700000060)
	if len(res2.Queued) != 0 || len(res2.Held) != 0 {
		t.Fatalf("expected silent second pass, got queued=%v held=%v", res2.Queued, res2.Held)
	}

	// Direct ProposalForSubagent refuses symlinked path
	_, pErr := ProposalForSubagent(store.OutsideAgent{
		Key:   "subagent:~/.claude/agents/sym-agent.md",
		Name:  "sym-agent",
		Shown: "~/.claude/agents/sym-agent.md",
		Home:  home,
		Path:  filepath.Join(claudeAgents, "sym-agent.md"),
		Kind:  kernel.HarnessClaudeCode,
		State: store.SubagentState{Kind: store.SubagentStateNew},
	})
	if pErr == nil {
		t.Fatalf("expected ProposalForSubagent to refuse symlinked path")
	}
}

func TestSSHInstallArgsAndErrorMessages(t *testing.T) {
	// ParseSSHTarget parity
	for _, ok := range []string{"laptop", "me@laptop", "me@laptop.tailnet.ts.net", "10.0.0.2"} {
		if _, err := ParseSSHTarget(ok); err != nil {
			t.Fatalf("expected valid SSH target %q, got %v", ok, err)
		}
	}
	for _, bad := range []string{"-oProxyCommand=x", "a;b", "a b", "me@", "@host", "me@h:22"} {
		_, err := ParseSSHTarget(bad)
		if err == nil || !strings.Contains(err.Error(), "isn't an SSH address") {
			t.Fatalf("expected \"isn't an SSH address\" for %q, got %v", bad, err)
		}
	}

	// Exact SSH arguments passed to ssh binary
	tmp := t.TempDir()
	argsFile := filepath.Join(tmp, "args.txt")
	fakeSSH := filepath.Join(tmp, "ssh")
	if err := os.WriteFile(fakeSSH, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \""+argsFile+"\"\n"), 0o755); err != nil { // #nosec G306 -- test executable
		t.Fatal(err)
	}
	target, err := ParseSSHTarget("verify@box")
	if err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if runErr := installOverSSHWith(context.Background(), fakeSSH, "http://127.0.0.1:41234", "code123", target, &out, &errBuf); runErr != nil {
		t.Fatalf("installOverSSHWith: %v", runErr)
	}
	raw, err := os.ReadFile(argsFile) // #nosec G304 -- test path inside TempDir
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	want := []string{
		"-o", "ConnectTimeout=10",
		"-o", "StrictHostKeyChecking=accept-new",
		"--", "verify@box",
		`sh -c 't=$(mktemp) || exit 1; curl -fsSL "$1/install" -o "$t" && sh "$t" "$2"; s=$?; rm -f "$t"; exit $s' sh 'http://127.0.0.1:41234' 'code123'`,
	}
	if len(lines) != len(want) {
		t.Fatalf("got %d args %q, want %d %q", len(lines), lines, len(want), want)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Fatalf("arg[%d] = %q, want %q", i, lines[i], want[i])
		}
	}

	// Exit 255 message
	fail255 := filepath.Join(tmp, "ssh255")
	if err := os.WriteFile(fail255, []byte("#!/bin/sh\nexit 255\n"), 0o755); err != nil { // #nosec G306 -- test executable
		t.Fatal(err)
	}
	if err := installOverSSHWith(context.Background(), fail255, "http://127.0.0.1:41234", "code123", target, &out, &errBuf); err == nil || !strings.Contains(err.Error(), "ssh to verify@box failed (exit 255)") {
		t.Fatalf("expected exit 255 message, got %v", err)
	}

	// Non-255 failure message
	fail7 := filepath.Join(tmp, "ssh7")
	if err := os.WriteFile(fail7, []byte("#!/bin/sh\nexit 7\n"), 0o755); err != nil { // #nosec G306 -- test executable
		t.Fatal(err)
	}
	if err := installOverSSHWith(context.Background(), fail7, "http://127.0.0.1:41234", "code123", target, &out, &errBuf); err == nil || !strings.Contains(err.Error(), "the install on verify@box failed") {
		t.Fatalf("expected install failed message, got %v", err)
	}
}

func TestHooksAndMCPReport(t *testing.T) {
	// Use /tmp explicitly with a short lowercase prefix: t.TempDir() embeds
	// CamelCase+digits and macOS's default $TMPDIR (/var/folders/<random>/T)
	// contains a high-entropy segment that trips secret redaction on absolute paths.
	home, err := os.MkdirTemp("/tmp", "mxtp-hm-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cErr := os.RemoveAll(home); cErr != nil {
			t.Errorf("cleanup: %v", cErr)
		}
	})
	sourcesDir := filepath.Join(home, "sources")
	if err := os.MkdirAll(filepath.Join(sourcesDir, "knowledge"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o750); err != nil {
		t.Fatal(err)
	}
	guardCmd := filepath.Join(home, ".local", "bin", "agent-signal-guard")
	omarchyCmd := filepath.Join(home, ".local", "share", "omarchy", "hook.sh")
	for _, p := range []string{guardCmd, omarchyCmd} {
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil { // #nosec G306 -- test executable
			t.Fatal(err)
		}
	}
	settingsJSON := `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"` + guardCmd + `","timeout":15},{"type":"command","command":"` + omarchyCmd + `","timeout":20}]}]}}`
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(settingsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	// Outside MCP stdio server with absolute $HOME/bin/local-mcp
	claudeJSON := `{"mcpServers":{"remote-local":{"command":"` + filepath.Join(home, "bin", "local-mcp") + `","args":["--root=` + filepath.Join(home, "work") + `"]}}}`
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(claudeJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	reports := BuildHarnessReports(home, sourcesDir, nil, MCPNotes{})
	var claudeRep *catalog.HarnessReport
	for i := range reports {
		if reports[i].Kind == kernel.HarnessClaudeCode {
			claudeRep = &reports[i]
			break
		}
	}
	if claudeRep == nil {
		t.Fatalf("missing claude-code report")
	}
	// Verify HooksOutside
	var foundGuard, foundOmarchy bool
	for _, h := range claudeRep.HooksOutside {
		if strings.Contains(h.Command, "agent-signal-guard") {
			foundGuard = true
			if h.ToolOwner != nil {
				t.Fatalf("expected agent-signal-guard ToolOwner=nil, got %q", *h.ToolOwner)
			}
			if h.Name != "agent-signal-guard" {
				t.Fatalf("expected Name=agent-signal-guard, got %q", h.Name)
			}
		}
		if strings.Contains(h.Command, "omarchy/hook.sh") {
			foundOmarchy = true
			if h.ToolOwner == nil || *h.ToolOwner != "omarchy" {
				t.Fatalf("expected omarchy hook ToolOwner=omarchy, got %v", h.ToolOwner)
			}
		}
	}
	if !foundGuard || !foundOmarchy {
		t.Fatalf("expected both guard and omarchy hooks in %+v", claudeRep.HooksOutside)
	}
	// Verify MCP home_relative command & args
	var foundMCP bool
	for _, m := range claudeRep.MCPOutside {
		if m.Name == "remote-local" {
			foundMCP = true
			if m.Command != "~/bin/local-mcp" {
				t.Fatalf("expected Command=~/bin/local-mcp, got %q", m.Command)
			}
			if len(m.Args) != 1 || m.Args[0] != "--root=~/work" {
				t.Fatalf("expected Args=[--root=~/work], got %v", m.Args)
			}
		}
	}
	if !foundMCP {
		t.Fatalf("expected remote-local MCP in %+v", claudeRep.MCPOutside)
	}
}

func TestArtifactsPullAndExportSecurityRegressions(t *testing.T) {
	hc := NewHubHTTPClient()
	tok := NewSecretString("tok")

	t.Run("runArtifactsPull refuses symlinked --out directory", func(t *testing.T) {
		tmp := t.TempDir()
		realTarget := filepath.Join(tmp, "outside")
		if err := os.MkdirAll(realTarget, 0o750); err != nil {
			t.Fatal(err)
		}
		linkOut := filepath.Join(tmp, "out-link")
		if err := os.Symlink(realTarget, linkOut); err != nil {
			t.Fatal(err)
		}

		var httpHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			httpHits.Add(1)
			http.NotFound(w, nil)
		}))
		defer srv.Close()

		var out, errBuf bytes.Buffer
		err := RunAdminNoun(context.Background(), hc, srv.URL, tok, "artifacts",
			[]string{"pull", "demo", "--version", "1", "--out", linkOut}, strings.NewReader(""), &out, &errBuf)
		if err == nil {
			t.Fatal("expected error for symlinked --out directory, got nil")
		}
		if httpHits.Load() != 0 {
			t.Fatalf("expected 0 HTTP requests for symlinked --out, got %d", httpHits.Load())
		}
	})

	t.Run("runArtifactsExport refuses dangling symlink --out", func(t *testing.T) {
		tmp := t.TempDir()
		danglingTarget := filepath.Join(tmp, "nonexistent-target.zip")
		danglingLink := filepath.Join(tmp, "export-link.zip")
		if err := os.Symlink(danglingTarget, danglingLink); err != nil {
			t.Fatal(err)
		}

		var httpHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			httpHits.Add(1)
			w.WriteHeader(http.StatusOK)
			if _, wErr := w.Write([]byte("PK\x03\x04fakezip")); wErr != nil {
				t.Errorf("write: %v", wErr)
			}
		}))
		defer srv.Close()

		var out, errBuf bytes.Buffer
		err := RunAdminNoun(context.Background(), hc, srv.URL, tok, "artifacts",
			[]string{"export", "demo", "--out", danglingLink}, strings.NewReader(""), &out, &errBuf)
		if err == nil {
			t.Fatal("expected error for dangling symlink --out, got nil")
		}
		if httpHits.Load() != 0 {
			t.Fatalf("expected 0 HTTP requests for dangling symlink --out, got %d", httpHits.Load())
		}
		if _, statErr := os.Lstat(danglingTarget); !os.IsNotExist(statErr) {
			t.Fatalf("expected dangling symlink target not to be created, err=%v", statErr)
		}
	})

	t.Run("runArtifactsPull refuses dot manifest path", func(t *testing.T) {
		tmp := t.TempDir()
		outDir := filepath.Join(tmp, "pulled")
		validHex := strings.Repeat("a", 64)
		var blobHits atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/artifacts/demo/v/1" {
				w.Header().Set("Content-Type", "application/json")
				if _, wErr := fmt.Fprintf(w, `{"files":{".":{"path":".","blob":%q}}}`, validHex); wErr != nil {
					t.Errorf("write: %v", wErr)
				}
				return
			}
			blobHits.Add(1)
			http.NotFound(w, r)
		}))
		defer srv.Close()

		var out, errBuf bytes.Buffer
		err := RunAdminNoun(context.Background(), hc, srv.URL, tok, "artifacts",
			[]string{"pull", "demo", "--version", "1", "--out", outDir}, strings.NewReader(""), &out, &errBuf)
		if err == nil || !strings.Contains(err.Error(), "unsafe path") {
			t.Fatalf("expected unsafe path error for '.' manifest entry, got %v", err)
		}
		if blobHits.Load() != 0 {
			t.Fatalf("expected 0 blob HTTP requests for '.' manifest path, got %d", blobHits.Load())
		}
	})

	t.Run("runArtifactsPull refuses 64-byte non-hex blobHex before any blob HTTP call", func(t *testing.T) {
		badHashes := []string{
			"../admin/secrets?x=" + strings.Repeat("a", 64-len("../admin/secrets?x=")),
			strings.Repeat("A", 64), // uppercase hex must be rejected
			strings.Repeat("g", 64), // non-hex ASCII
		}
		for _, badHex := range badHashes {
			if len(badHex) != 64 {
				t.Fatalf("test setup: expected 64-byte string, got %d", len(badHex))
			}
			tmp := t.TempDir()
			outDir := filepath.Join(tmp, "pulled")
			var blobHits atomic.Int32

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/artifacts/demo/v/1" {
					w.Header().Set("Content-Type", "application/json")
					if _, wErr := fmt.Fprintf(w, `{"files":{"index.html":{"path":"index.html","blob":%q}}}`, badHex); wErr != nil {
						t.Errorf("write: %v", wErr)
					}
					return
				}
				blobHits.Add(1)
				http.NotFound(w, r)
			}))

			var out, errBuf bytes.Buffer
			err := RunAdminNoun(context.Background(), hc, srv.URL, tok, "artifacts",
				[]string{"pull", "demo", "--version", "1", "--out", outDir}, strings.NewReader(""), &out, &errBuf)
			srv.Close()

			if err == nil || !strings.Contains(err.Error(), "invalid blob hash") {
				t.Fatalf("blobHex=%q: expected invalid blob hash error, got %v", badHex, err)
			}
			if blobHits.Load() != 0 {
				t.Fatalf("blobHex=%q: expected 0 blob HTTP calls, got %d", badHex, blobHits.Load())
			}
		}
	})

	t.Run("runArtifactsPull refuses file count exceeding MaxFilesPerVersion", func(t *testing.T) {
		tmp := t.TempDir()
		outDir := filepath.Join(tmp, "pulled")
		validHex := strings.Repeat("b", 64)
		var blobHits atomic.Int32

		files := make(map[string]map[string]any, artifacts.MaxFilesPerVersion+1)
		for i := range artifacts.MaxFilesPerVersion + 1 {
			name := fmt.Sprintf("f%05d.txt", i)
			files[name] = map[string]any{"path": name, "blob": validHex}
		}
		manifestBody, mErr := json.Marshal(map[string]any{"files": files})
		if mErr != nil {
			t.Fatal(mErr)
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/artifacts/demo/v/1" {
				w.Header().Set("Content-Type", "application/json")
				if _, wErr := w.Write(manifestBody); wErr != nil {
					t.Errorf("write: %v", wErr)
				}
				return
			}
			blobHits.Add(1)
			http.NotFound(w, r)
		}))
		defer srv.Close()

		var out, errBuf bytes.Buffer
		err := RunAdminNoun(context.Background(), hc, srv.URL, tok, "artifacts",
			[]string{"pull", "demo", "--version", "1", "--out", outDir}, strings.NewReader(""), &out, &errBuf)
		if err == nil || !strings.Contains(err.Error(), "at most") {
			t.Fatalf("expected file count cap error, got %v", err)
		}
		if blobHits.Load() != 0 {
			t.Fatalf("expected 0 blob HTTP calls when file count exceeds cap, got %d", blobHits.Load())
		}
	})

	t.Run("runArtifactsPull refuses aggregate byte count exceeding MaxVersionBytes", func(t *testing.T) {
		if artifacts.MaxVersionBytes != 100<<20 {
			t.Fatalf("artifacts.MaxVersionBytes = %d, want %d", artifacts.MaxVersionBytes, 100<<20)
		}
		origCap := artifactPullMaxVersionBytes
		if origCap != int64(artifacts.MaxVersionBytes) {
			t.Fatalf("artifactPullMaxVersionBytes = %d, want %d", origCap, artifacts.MaxVersionBytes)
		}
		artifactPullMaxVersionBytes = 64 << 10
		t.Cleanup(func() { artifactPullMaxVersionBytes = origCap })

		// 5 files x 16 KiB = 80 KiB > 64 KiB cap, with no declared sizes in manifest.
		chunk := bytes.Repeat([]byte("z"), 16<<10)
		sum := sha256.Sum256(chunk)
		chunkHex := hex.EncodeToString(sum[:])

		tmp := t.TempDir()
		outDir := filepath.Join(tmp, "pulled")
		var blobHits atomic.Int32

		files := map[string]map[string]any{
			"p1.bin": {"path": "p1.bin", "blob": chunkHex},
			"p2.bin": {"path": "p2.bin", "blob": chunkHex},
			"p3.bin": {"path": "p3.bin", "blob": chunkHex},
			"p4.bin": {"path": "p4.bin", "blob": chunkHex},
			"p5.bin": {"path": "p5.bin", "blob": chunkHex},
		}
		manifestBody, mErr := json.Marshal(map[string]any{"files": files})
		if mErr != nil {
			t.Fatal(mErr)
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/artifacts/demo/v/1":
				w.Header().Set("Content-Type", "application/json")
				if _, wErr := w.Write(manifestBody); wErr != nil {
					t.Errorf("write: %v", wErr)
				}
			case "/api/artifacts/blob/" + chunkHex:
				blobHits.Add(1)
				w.WriteHeader(http.StatusOK)
				if _, wErr := w.Write(chunk); wErr != nil {
					_ = wErr // client intentionally closes early on the 5th blob when limit=0
				}
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		var out, errBuf bytes.Buffer
		err := RunAdminNoun(context.Background(), hc, srv.URL, tok, "artifacts",
			[]string{"pull", "demo", "--version", "1", "--out", outDir}, strings.NewReader(""), &out, &errBuf)
		if err == nil || (!strings.Contains(err.Error(), "more than") && !strings.Contains(err.Error(), "maximum version size")) {
			t.Fatalf("expected byte limit error when aggregate downloaded bytes exceed MaxVersionBytes, got %v", err)
		}
		if blobHits.Load() != 5 {
			t.Fatalf("expected 5 blob hits (4x16KiB + 5th aborted on byte 1), got %d", blobHits.Load())
		}
	})

	t.Run("runArtifactsPull and runArtifactsExport happy path atomic writes", func(t *testing.T) {
		body := []byte("<h1>hello</h1>")
		sum := sha256.Sum256(body)
		bodyHex := hex.EncodeToString(sum[:])
		zipBytes := []byte("PK\x03\x04testzip")

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/artifacts/demo/v/1":
				w.Header().Set("Content-Type", "application/json")
				if _, wErr := fmt.Fprintf(w, `{"files":{"sub/index.html":{"path":"sub/index.html","blob":%q,"size":%d}}}`, bodyHex, len(body)); wErr != nil {
					t.Errorf("write: %v", wErr)
				}
			case "/api/artifacts/blob/" + bodyHex:
				w.WriteHeader(http.StatusOK)
				if _, wErr := w.Write(body); wErr != nil {
					t.Errorf("write: %v", wErr)
				}
			case "/api/artifacts/demo/export.zip":
				w.WriteHeader(http.StatusOK)
				if _, wErr := w.Write(zipBytes); wErr != nil {
					t.Errorf("write: %v", wErr)
				}
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		tmp := t.TempDir()
		pullDir := filepath.Join(tmp, "pulled")
		var out, errBuf bytes.Buffer
		if err := RunAdminNoun(context.Background(), hc, srv.URL, tok, "artifacts",
			[]string{"pull", "demo", "--version", "1", "--out", pullDir}, strings.NewReader(""), &out, &errBuf); err != nil {
			t.Fatalf("artifacts pull happy path: %v", err)
		}
		got, rErr := os.ReadFile(filepath.Join(pullDir, "sub", "index.html")) //nolint:gosec // test path inside TempDir
		if rErr != nil || !bytes.Equal(got, body) {
			t.Fatalf("pulled file mismatch: got=%q err=%v", got, rErr)
		}

		exportPath := filepath.Join(tmp, "demo.zip")
		out.Reset()
		if err := RunAdminNoun(context.Background(), hc, srv.URL, tok, "artifacts",
			[]string{"export", "demo", "--out", exportPath}, strings.NewReader(""), &out, &errBuf); err != nil {
			t.Fatalf("artifacts export happy path: %v", err)
		}
		gotZip, zErr := os.ReadFile(exportPath) //nolint:gosec // test path inside TempDir
		if zErr != nil || !bytes.Equal(gotZip, zipBytes) {
			t.Fatalf("exported zip mismatch: got=%q err=%v", gotZip, zErr)
		}
	})
}
