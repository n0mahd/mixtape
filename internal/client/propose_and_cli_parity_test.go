package client

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
)

func TestAdminInstructionsAgentsAndSkillsUpdatesCLI(t *testing.T) {
	var calls []string
	var bodies []map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		var b map[string]any
		if r.Body != nil {
			if err := json.NewDecoder(r.Body).Decode(&b); err != nil && r.ContentLength > 0 {
				t.Errorf("decode request body: %v", err)
			}
		}
		bodies = append(bodies, b)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/admin/skills/updates/check":
			if err := json.NewEncoder(w).Encode(map[string]any{
				"checked": true,
				"updates": []map[string]any{
					{"name": "demo", "source": "acme/skills", "state": "Clean update", "can_apply": true, "can_overwrite": false},
				},
			}); err != nil {
				t.Errorf("encode updates check: %v", err)
			}
		default:
			if err := json.NewEncoder(w).Encode(map[string]any{"message": "ok"}); err != nil {
				t.Errorf("encode default: %v", err)
			}
		}
	}))
	defer srv.Close()

	hc := NewHubHTTPClientWith(srv.Client())
	tok := NewSecretString("cli-tok")
	ctx := context.Background()
	var out, errOut bytes.Buffer

	// 1. mxtp instructions agents global AGENTS.md --off codex --on claude,pi --clear cursor
	if err := RunAdminNoun(ctx, hc, srv.URL, tok, "instructions", []string{
		"agents", "global", "AGENTS.md", "--off", "codex", "--on=claude,pi", "--clear", "cursor",
	}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("instructions agents: %v", err)
	}
	if calls[0] != "POST /api/admin/instructions/global/AGENTS.md/agents" {
		t.Fatalf("unexpected call: %s", calls[0])
	}
	if got := jsonStrList(bodies[0]["on"]); len(got) != 2 || got[0] != "claude" || got[1] != "pi" {
		t.Fatalf("unexpected on list: %v", bodies[0]["on"])
	}
	if got := jsonStrList(bodies[0]["off"]); len(got) != 1 || got[0] != "codex" {
		t.Fatalf("unexpected off list: %v", bodies[0]["off"])
	}
	if got := jsonStrList(bodies[0]["clear"]); len(got) != 1 || got[0] != "cursor" {
		t.Fatalf("unexpected clear list: %v", bodies[0]["clear"])
	}

	// 2. mxtp skills updates [check] -> POST /api/admin/skills/updates/check
	out.Reset()
	if err := RunAdminNoun(ctx, hc, srv.URL, tok, "skills", []string{"updates"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("skills updates: %v", err)
	}
	if calls[1] != "POST /api/admin/skills/updates/check" {
		t.Fatalf("expected POST /api/admin/skills/updates/check, got %s", calls[1])
	}
	if !strings.Contains(out.String(), "demo") || !strings.Contains(out.String(), "can update") {
		t.Fatalf("unexpected updates check output:\n%s", out.String())
	}

	// 3. mxtp skills updates apply demo --overwrite-conflicts -> POST /api/admin/skills/updates/apply
	if err := RunAdminNoun(ctx, hc, srv.URL, tok, "skills", []string{"updates", "apply", "demo", "--overwrite-conflicts"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("skills updates apply: %v", err)
	}
	if calls[2] != "POST /api/admin/skills/updates/apply" {
		t.Fatalf("expected POST /api/admin/skills/updates/apply, got %s", calls[2])
	}
	if gotNames := jsonStrList(bodies[2]["names"]); len(gotNames) != 1 || gotNames[0] != "demo" {
		t.Fatalf("expected names=[demo], got %v", bodies[2]["names"])
	}
	if bodies[2]["overwrite_conflicts"] != true {
		t.Fatalf("expected overwrite_conflicts=true, got %v", bodies[2])
	}
}

func TestLocalProposeCLIsHooksInstructionsMemoryMCP(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)

	var proposed []catalog.NewProposal
	var reported []catalog.Report
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/proposals":
			var p catalog.NewProposal
			if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			proposed = append(proposed, p)
			if err := json.NewEncoder(w).Encode(catalog.ProposalStatus{Key: p.Key, State: catalog.ProposalWaiting}); err != nil {
				t.Errorf("encode proposal status: %v", err)
			}
		case "/api/report":
			var rep catalog.Report
			if err := json.NewDecoder(r.Body).Decode(&rep); err != nil {
				t.Errorf("decode report: %v", err)
			}
			reported = append(reported, rep)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Seed paired client.toml, state.json (applied=1), and knowledge folder.
	cfg := Config{
		Hub:      srv.URL,
		ClientID: "client-1",
		Token:    NewSecretString("client-token-123"),
		Machine:  "devbox",
	}
	if err := cfg.Save(paths.Config); err != nil {
		t.Fatal(err)
	}
	applied := uint64(1)
	st := State{LastApplied: &applied}
	if err := st.Save(paths.State); err != nil {
		t.Fatal(err)
	}
	knowledge := filepath.Join(paths.Sources, "knowledge")
	if err := os.MkdirAll(filepath.Join(knowledge, "mixtape"), 0o750); err != nil {
		t.Fatal(err)
	}

	// 1. Seed outside user hook + secret hook in ~/.claude/settings.json.
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o750); err != nil {
		t.Fatal(err)
	}
	hookSecret := "ghp_1234567890abcdefghijklmnopqrstuvwxyz"
	claudeSettings := `{"hooks":{"PostToolUse":[{"matcher":"Edit","hooks":[{"type":"command","command":"echo clean-hook"}]},{"matcher":"Bash","hooks":[{"type":"command","command":"TOKEN=` + hookSecret + ` echo bad"}]}]}}`
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(claudeSettings), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Seed outside Codex instruction file.
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex", "AGENTS.md"), []byte("# Local Codex rule\nBe concise.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Seed outside stray Claude memory note.
	strayDir := filepath.Join(home, ".claude", "projects", "-tmp-demo", "memory")
	if err := os.MkdirAll(strayDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(strayDir, "notes.md"), []byte("# Notes\nUse go test.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 4. Seed outside MCP server with a secret in ~/.claude.json.
	mcpSecret := "sk-ant-" + "api03-never-leak-this-secret-value-1234567890"
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"mcpServers":{"my-api":{"command":"npx","args":["-y","my-api"],"env":{"API_KEY":"`+mcpSecret+`"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	hc := NewHubHTTPClientWith(srv.Client())
	ctx := context.Background()
	var out, errOut bytes.Buffer

	// Test hooks propose --all: stages clean hook, skips secret hook without leaking secret!
	if err := runHooksProposeWith(ctx, paths, hc, []string{"--all", "--json"}, &out, &errOut); err != nil {
		t.Fatalf("hooks propose --all: %v", err)
	}
	if strings.Contains(out.String()+errOut.String(), hookSecret) {
		t.Fatalf("hooks propose leaked secret!")
	}
	if len(proposed) != 1 || proposed[0].Kind != catalog.ProposalHook {
		t.Fatalf("expected 1 hook proposal, got %+v", proposed)
	}

	// Test instructions propose --all.
	out.Reset()
	errOut.Reset()
	if err := runInstructionsProposeWith(ctx, paths, hc, []string{"--all", "--json"}, &out, &errOut); err != nil {
		t.Fatalf("instructions propose --all: %v", err)
	}
	if len(proposed) != 2 || proposed[1].Kind != catalog.ProposalInstruction {
		t.Fatalf("expected instruction proposal, got %+v", proposed)
	}

	// Test memory propose --all.
	out.Reset()
	errOut.Reset()
	if err := runMemoryProposeWith(ctx, paths, hc, []string{"--all", "--json"}, &out, &errOut); err != nil {
		t.Fatalf("memory propose --all: %v", err)
	}
	if len(proposed) != 3 || proposed[2].Kind != catalog.ProposalNote {
		t.Fatalf("expected memory note proposal, got %+v", proposed)
	}

	// Test mcp propose --all: reports secret-free metadata, NEVER sends secret value!
	out.Reset()
	errOut.Reset()
	reported = nil
	if err := runMCPProposeWith(ctx, paths, hc, []string{"--all", "--json"}, &out, &errOut); err != nil {
		t.Fatalf("mcp propose --all: %v", err)
	}
	if strings.Contains(out.String(), mcpSecret) {
		t.Fatalf("mcp propose output leaked secret!")
	}
	if len(reported) != 1 {
		t.Fatalf("expected 1 report sent by mcp propose, got %d", len(reported))
	}
	rawRep, mErr := json.Marshal(reported[0])
	if mErr != nil {
		t.Fatal(mErr)
	}
	if strings.Contains(string(rawRep), mcpSecret) {
		t.Fatalf("mcp propose report leaked secret value!")
	}

	// Test cookies doctor --json --browser firefox and cookies launch invalid URL.
	out.Reset()
	if err := runLocalCookiesCLI(ctx, paths, []string{"doctor", "--json", "--browser", "firefox"}, &out); err != nil {
		t.Fatalf("cookies doctor --json --browser firefox: %v", err)
	}
	if !strings.Contains(out.String(), `"cdp_port"`) {
		t.Fatalf("unexpected cookies doctor json:\n%s", out.String())
	}
	if err := runLocalCookiesCLI(ctx, paths, []string{"launch", "--url", "javascript:alert(1)"}, &out); err == nil {
		t.Fatalf("expected error for invalid --url on cookies launch")
	}
}
