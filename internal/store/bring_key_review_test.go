package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/keystore"
)

func TestBringKeyQuarantinesSecretIntoKeystoreNeverGit(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	stateDir := filepath.Join(tmp, "state")

	// Construct a realistic fake credential dynamically so static scanners don't flag literal tokens.
	fakeToken := strings.Join([]string{"ghp", "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8"}, "_")

	claudeCfg := filepath.Join(home, ".claude.json")
	mustWriteTestFile(t, claudeCfg, `{
  "mcpServers": {
    "github-tools": {
      "command": "npx",
      "args": ["-y", "@example/github-mcp"],
      "env": {
        "GITHUB_TOKEN": "`+fakeToken+`",
        "LOG_LEVEL": "info"
      }
    },
    "keep-me": {
      "command": "echo",
      "args": ["ok"]
    }
  }
}`)

	// PlanBringKey previews extraction without leaking the secret.
	// Claude Code's ~/.claude.json is intentionally never auto-edited (matches Rust bring_key.rs).
	plan, err := PlanBringKey(home, kernel.HarnessClaudeCode, ".claude.json", "github-tools", "github-token")
	if err != nil {
		t.Fatalf("PlanBringKey: %v", err)
	}
	if plan.EnvVar != "GITHUB_TOKEN" || plan.Editable || !strings.Contains(plan.Notice, "claude mcp remove") {
		t.Fatalf("unexpected BringKeyPlan: %+v", plan)
	}
	if !EditableMCPConfig(kernel.HarnessCodex, ".codex/config.toml") || !EditableMCPConfig(kernel.HarnessPi, ".pi/agent/mcp.json") {
		t.Fatalf("expected Codex and Pi MCP configs to be editable")
	}

	// SaveBroughtKey moves the secret directly into internal/keystore.
	ks, err := keystore.Open(stateDir)
	if err != nil {
		t.Fatalf("keystore.Open: %v", err)
	}
	if _, saveErr := SaveBroughtKey(ks, home, kernel.HarnessClaudeCode, ".claude.json", "github-tools", "github-token"); saveErr != nil {
		t.Fatalf("SaveBroughtKey: %v", saveErr)
	}
	stored, found, err := ks.Get("github-token")
	if err != nil || !found || stored == nil {
		t.Fatalf("keystore.Get failed: found=%v err=%v", found, err)
	}
	defer stored.Zero()
	if string(stored.Bytes()) != fakeToken {
		t.Fatalf("stored secret did not match extracted token")
	}

	// UpsertMCPServer with literal secret MUST be refused (zero secret bytes in mcp.toml).
	if _, upErr := UpsertMCPServer("", ServerInput{
		Name:    "github-tools",
		Kind:    catalog.MCPKindHub,
		Command: "npx",
		Args:    []string{"-y", "@example/github-mcp"},
		Env:     map[string]string{"GITHUB_TOKEN": fakeToken},
	}); upErr == nil {
		t.Fatalf("expected UpsertMCPServer to refuse literal secret")
	} else if strings.Contains(upErr.Error(), fakeToken) {
		t.Fatalf("UpsertMCPServer error leaked secret value!")
	}

	// UpsertMCPServer with {secret:github-token} reference succeeds and never contains the token.
	secretEnv := map[string]string{"GITHUB_TOKEN": "{secret:github-token}"} // #nosec G101 -- Mixtape secret placeholder reference, not a credential
	mcpText, err := UpsertMCPServer("", ServerInput{
		Name:    "github-tools",
		Kind:    catalog.MCPKindHub,
		Command: "npx",
		Args:    []string{"-y", "@example/github-mcp"},
		Env:     secretEnv,
	})
	if err != nil {
		t.Fatalf("UpsertMCPServer with secret ref: %v", err)
	}
	if strings.Contains(mcpText, fakeToken) {
		t.Fatalf("mcp.toml must never contain secret bytes")
	}
	parsed := ParseMCP(mcpText)
	if len(parsed.Gateway) != 1 || parsed.Gateway[0].Name.String() != "github-tools" {
		t.Fatalf("ParseMCP gateway = %+v", parsed)
	}

	// WithoutMCPKey strips the literal secret while keeping unrelated entries.
	rawCfg, err := os.ReadFile(claudeCfg) // #nosec G304 -- test path inside TempDir
	if err != nil {
		t.Fatal(err)
	}
	redacted, changed, err := WithoutMCPKey(kernel.HarnessClaudeCode, ".claude.json", rawCfg, "github-tools")
	if err != nil || !changed {
		t.Fatalf("WithoutMCPKey = (changed=%v, err=%v)", changed, err)
	}
	if strings.Contains(string(redacted), fakeToken) {
		t.Fatalf("WithoutMCPKey left secret in output")
	}
	if !strings.Contains(string(redacted), "keep-me") {
		t.Fatalf("WithoutMCPKey dropped unrelated server")
	}

	// WithoutMCPEntry removes only github-tools.
	stripped, changed, err := WithoutMCPEntry(kernel.HarnessClaudeCode, ".claude.json", rawCfg, "github-tools")
	if err != nil || !changed {
		t.Fatalf("WithoutMCPEntry = (changed=%v, err=%v)", changed, err)
	}
	if strings.Contains(string(stripped), "github-tools") || !strings.Contains(string(stripped), "keep-me") {
		t.Fatalf("WithoutMCPEntry unexpected output:\n%s", string(stripped))
	}

	// Symlinked outside config must be refused.
	symTarget := filepath.Join(tmp, "real-claude.json")
	mustWriteTestFile(t, symTarget, string(rawCfg))
	if err := os.Remove(claudeCfg); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(symTarget, claudeCfg); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanBringKey(home, kernel.HarnessClaudeCode, ".claude.json", "github-tools", "github-token"); err == nil {
		t.Fatalf("expected PlanBringKey to refuse symlinked config")
	}
}

func TestReviewUpdateDiffsHooksMCPBuildsAndBidiEscaping(t *testing.T) {
	tmp := t.TempDir()
	knowledge := filepath.Join(tmp, "knowledge")
	initTestRepo(t, knowledge)

	mustWriteTestFile(t, filepath.Join(knowledge, "AGENTS.md"), "# Rules v1\n")
	mustWriteTestFile(t, filepath.Join(knowledge, "mcp.toml"),
		"[servers.alpha]\ncommand = \"echo\"\nargs = [\"v1\"]\n")
	mustGit(t, knowledge, "add", ".")
	mustGit(t, knowledge, "commit", "-q", "-m", "Edit instructions in Mixtape")
	c1 := mustGit(t, knowledge, "rev-parse", "HEAD")
	t1 := mustGit(t, knowledge, "rev-parse", "HEAD^{tree}")

	mustWriteTestFile(t, filepath.Join(knowledge, "hooks", "guard", "hook.toml"),
		"description = \"Guard\"\nevent = \"pre-tool-use\"\nrun = \"run.sh\"\n")
	mustWriteTestFile(t, filepath.Join(knowledge, "hooks", "guard", "run.sh"),
		"#!/bin/sh\necho check\n")
	mustWriteTestFile(t, filepath.Join(knowledge, "mcp.toml"),
		"[servers.alpha]\ncommand = \"echo\"\nargs = [\"v2\"]\n")
	mustWriteTestFile(t, filepath.Join(knowledge, "memory", "note.md"), "Updated note.\n")
	mustGit(t, knowledge, "add", ".")
	mustGit(t, knowledge, "commit", "-q", "-m", "Manual outside edit")
	c2 := mustGit(t, knowledge, "rev-parse", "HEAD")
	t2 := mustGit(t, knowledge, "rev-parse", "HEAD^{tree}")

	cid1, err := kernel.NewCommitID(c1)
	if err != nil {
		t.Fatal(err)
	}
	th1, err := kernel.NewTreeHash(t1)
	if err != nil {
		t.Fatal(err)
	}
	cid2, err := kernel.NewCommitID(c2)
	if err != nil {
		t.Fatal(err)
	}
	th2, err := kernel.NewTreeHash(t2)
	if err != nil {
		t.Fatal(err)
	}

	prev := catalog.Manifest{
		Format: 1,
		Number: 1,
		Hub:    "https://hub.test",
		Sources: []catalog.Source{
			{ID: kernel.KnowledgeSourceID(), Commit: cid1, Tree: th1},
		},
		ClientBuilds: map[string]catalog.ClientBuild{
			"linux-x86_64": {SHA256: strings.Repeat("a", 64)},
		},
	}
	next := catalog.Manifest{
		Format: 1,
		Number: 2,
		Hub:    "https://hub.test",
		Sources: []catalog.Source{
			{ID: kernel.KnowledgeSourceID(), Commit: cid2, Tree: th2},
		},
		ClientBuilds: map[string]catalog.ClientBuild{
			"linux-x86_64":  {SHA256: strings.Repeat("b", 64)},
			"linux-aarch64": {SHA256: strings.Repeat("c", 64)},
		},
	}

	rev := ReviewUpdate(Sources{Home: tmp, Knowledge: knowledge}, &prev, next)
	if !rev.NeedsLook() {
		t.Fatalf("expected NeedsLook() == true")
	}
	if len(rev.Hooks) != 1 || rev.Hooks[0].Name != "guard" {
		t.Fatalf("expected guard hook change, got %+v", rev.Hooks)
	}
	if len(rev.MCP) != 1 || rev.MCP[0].Name != "alpha" || rev.MCP[0].Action != "changed" {
		t.Fatalf("expected alpha MCP change, got %+v", rev.MCP)
	}
	if len(rev.Builds) != 2 {
		t.Fatalf("expected 2 build changes, got %+v", rev.Builds)
	}
	if !rev.Others.Outside {
		t.Fatalf("expected manual commit to mark Others.Outside = true")
	}
	if line := rev.Others.Line(); !strings.Contains(line, "1 note") || !strings.Contains(line, "outside Mixtape") {
		t.Fatalf("unexpected Others.Line(): %q", line)
	}

	// Trojan Source bidi control runes must be escaped visibly.
	bidi := "safe\u202Eevil"
	escaped := Escaped(bidi)
	if !strings.Contains(escaped, `\u{202E}`) {
		t.Fatalf("Escaped did not escape bidi rune: %q", escaped)
	}
}

func TestBringKeyRefusesCredentialInRemoteURL(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")

	// Construct fake credentials dynamically so static scanners don't flag literal tokens.
	querySecret := strings.Join([]string{"sk", "live", "AbCdEfGhIjKlMnOpQrStUvWxYz123456"}, "_")
	userToken := strings.Join([]string{"tok", "secret", "9876543210abcdef9876543210"}, "_")
	headerToken := strings.Join([]string{"ghp", "Z9y8X7w6V5u4T3s2R1q0P9o8N7m6L5k4J3i2"}, "_")

	cfgPath := filepath.Join(home, ".pi", "agent", "mcp.json")
	mustWriteTestFile(t, cfgPath, `{
  "mcpServers": {
    "query-secret": {
      "url": "https://api.example.com/mcp?api_key=`+querySecret+`",
      "headers": {
        "Authorization": "Bearer `+headerToken+`"
      }
    },
    "userinfo-secret": {
      "url": "https://user:`+userToken+`@api.example.com/mcp",
      "headers": {
        "Authorization": "Bearer `+headerToken+`"
      }
    },
    "clean-remote": {
      "url": "https://api.example.com/mcp",
      "headers": {
        "Authorization": "Bearer `+headerToken+`"
      }
    }
  }
}`)

	for _, tc := range []struct {
		name   string
		secret string
	}{
		{name: "query-secret", secret: querySecret},
		{name: "userinfo-secret", secret: userToken},
	} {
		plan, err := PlanBringKey(home, kernel.HarnessPi, ".pi/agent/mcp.json", tc.name, "remote-key")
		if err == nil || plan != nil {
			t.Fatalf("%s: expected PlanBringKey refusal, got plan=%+v err=%v", tc.name, plan, err)
		}
		var refused *RefusedError
		if !errors.As(err, &refused) {
			t.Fatalf("%s: expected *RefusedError, got %T: %v", tc.name, err, err)
		}
		if strings.Contains(err.Error(), tc.secret) {
			t.Fatalf("%s: refusal error leaked URL credential", tc.name)
		}

		takePlan, sec, takeErr := TakeBringKey(home, kernel.HarnessPi, ".pi/agent/mcp.json", tc.name)
		if takeErr == nil || takePlan != nil || sec != nil {
			if sec != nil {
				sec.Zero()
			}
			t.Fatalf("%s: expected TakeBringKey refusal, got plan=%+v err=%v", tc.name, takePlan, takeErr)
		}
	}

	// Clean remote URL with Bearer header continues to work.
	cleanPlan, err := PlanBringKey(home, kernel.HarnessPi, ".pi/agent/mcp.json", "clean-remote", "remote-key")
	if err != nil {
		t.Fatalf("clean-remote PlanBringKey: %v", err)
	}
	if cleanPlan.RemoteURL != "https://api.example.com/mcp" || !cleanPlan.IsHeader {
		t.Fatalf("unexpected clean-remote plan: %+v", cleanPlan)
	}
}

func TestWithoutTOMLMCPEntryHandlesCommentsAndQuotedKeys(t *testing.T) {
	input := strings.Join([]string{
		`[mcp_servers.foo] # trailing comment`,
		`command = "npx"`,
		`args = ["-y", "@example/foo"]`,
		``,
		`[mcp_servers."foo".env] # env subtable comment`,
		`API_KEY = "placeholder"`,
		``,
		`[mcp_servers.keep] # keep this section`,
		`command = "echo"`,
		`args = ["ok"]`,
		``,
	}, "\n")

	out, changed, err := withoutTOMLMCPEntry([]byte(input), "foo")
	if err != nil || !changed {
		t.Fatalf("withoutTOMLMCPEntry(foo) = (changed=%v, err=%v)", changed, err)
	}
	got := string(out)
	if strings.Contains(got, "mcp_servers.foo") || strings.Contains(got, `mcp_servers."foo"`) || strings.Contains(got, "API_KEY") {
		t.Fatalf("withoutTOMLMCPEntry did not strip foo entry:\n%s", got)
	}
	if !strings.Contains(got, "[mcp_servers.keep] # keep this section") || !strings.Contains(got, `command = "echo"`) {
		t.Fatalf("withoutTOMLMCPEntry dropped keep entry:\n%s", got)
	}

	quotedOnly := "[mcp_servers.\"bar\"]\ncommand = \"npx\"\n\n[mcp_servers.other]\ncommand = \"echo\"\n"
	out2, changed2, err2 := withoutTOMLMCPEntry([]byte(quotedOnly), "bar")
	if err2 != nil || !changed2 {
		t.Fatalf("withoutTOMLMCPEntry(bar) = (changed=%v, err=%v)", changed2, err2)
	}
	if strings.Contains(string(out2), "bar") || !strings.Contains(string(out2), "[mcp_servers.other]") {
		t.Fatalf("withoutTOMLMCPEntry(bar) unexpected output:\n%s", string(out2))
	}
}
