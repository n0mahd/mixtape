package client

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/cookies"
)

func TestParseCookiesLaunchArgsHeadlessAndArdia(t *testing.T) {
	got, err := parseCookiesLaunchArgs([]string{"--browser", "ardia", "--port=9350", "--headless", "--url", "https://example.com"})
	if err != nil {
		t.Fatalf("parseCookiesLaunchArgs: %v", err)
	}
	if got.preferred == nil || *got.preferred != cookies.BrowserArdia {
		t.Fatalf("preferred = %v, want ardia", got.preferred)
	}
	if got.port != 9350 || !got.headless || got.noSandbox || got.startURL != "https://example.com" {
		t.Fatalf("unexpected parsed launch flags: %+v", got)
	}

	gotNoSandbox, err := parseCookiesLaunchArgs([]string{"--headless", "--no-sandbox", "--json"})
	if err != nil {
		t.Fatalf("parseCookiesLaunchArgs(--no-sandbox): %v", err)
	}
	if !gotNoSandbox.headless || !gotNoSandbox.noSandbox || !gotNoSandbox.asJSON {
		t.Fatalf("unexpected parsed no-sandbox flags: %+v", gotNoSandbox)
	}

	if _, err := parseCookiesLaunchArgs([]string{"--unknown-flag"}); err == nil {
		t.Fatal("expected unknown launch flag error")
	}
}

func TestParseBrowserMCPConfigDefaultsAndOverrides(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)
	if err := os.MkdirAll(filepath.Dir(paths.Config), 0o700); err != nil {
		t.Fatal(err)
	}
	cfgText := "hub = \"https://hub.example.test:8443\"\nclient_id = \"cid-1\"\ntoken = \"tok\"\nmachine = \"test-box\"\n\n[cookies]\ncdp-port = 9444\n"
	if err := os.WriteFile(paths.Config, []byte(cfgText), 0o600); err != nil {
		t.Fatal(err)
	}

	// Defaults inherit cdp-port, cookies.json state path, and hub host from client.toml.
	cfg, err := parseBrowserMCPConfig(paths, nil)
	if err != nil {
		t.Fatalf("parseBrowserMCPConfig defaults: %v", err)
	}
	if cfg.CDPPort != 9444 {
		t.Fatalf("CDPPort = %d, want 9444", cfg.CDPPort)
	}
	if cfg.StateFile != paths.CookiesState {
		t.Fatalf("StateFile = %q, want %q", cfg.StateFile, paths.CookiesState)
	}
	if cfg.HubHost != "hub.example.test" {
		t.Fatalf("HubHost = %q, want hub.example.test", cfg.HubHost)
	}

	// Explicit flags override defaults.
	customState := filepath.Join(home, "custom.json")
	customTok := filepath.Join(home, "auth.tok")
	cfg2, err := parseBrowserMCPConfig(paths, []string{
		"--cdp-port", "9555",
		"--state-file=" + customState,
		"--listen", "127.0.0.1:9225",
		"--auth-token-file", customTok,
		"--hub-host=other-hub.example.test",
	})
	if err != nil {
		t.Fatalf("parseBrowserMCPConfig overrides: %v", err)
	}
	if cfg2.CDPPort != 9555 || cfg2.StateFile != customState || cfg2.ListenAddr != "127.0.0.1:9225" || cfg2.AuthTokenFile != customTok || cfg2.HubHost != "other-hub.example.test" {
		t.Fatalf("unexpected override config: %+v", cfg2)
	}
}

func TestCookiesCLIBrowserMCPStdioAndOfflineHelp(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))

	// Subcommand help works offline.
	for _, argv := range [][]string{
		{"cookies", "launch", "--help"},
		{"cookies", "browser-mcp", "--help"},
	} {
		var out, errOut bytes.Buffer
		code := RunCLI(context.Background(), argv, strings.NewReader(""), &out, &errOut)
		if code != 0 || errOut.Len() != 0 {
			t.Fatalf("mxtp %s failed: code=%d stderr=%q", strings.Join(argv, " "), code, errOut.String())
		}
		if argv[1] == "launch" && (!strings.Contains(out.String(), "--headless") || !strings.Contains(out.String(), "--no-sandbox")) {
			t.Fatalf("cookies launch --help missing headless flags:\n%s", out.String())
		}
		if argv[1] == "browser-mcp" && !strings.Contains(out.String(), "--auth-token-file") {
			t.Fatalf("cookies browser-mcp --help missing --auth-token-file:\n%s", out.String())
		}
	}

	// Stdio MCP over RunCLI handles initialize + tools/list without needing cli.toml.
	stdin := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n"
	var out, errOut bytes.Buffer
	code := RunCLI(context.Background(), []string{"cookies", "browser-mcp"}, strings.NewReader(stdin), &out, &errOut)
	if code != 0 || errOut.Len() != 0 {
		t.Fatalf("mxtp cookies browser-mcp stdio failed: code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 JSON-RPC responses, got %d:\n%s", len(lines), out.String())
	}
	var listResp struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	if len(listResp.Result.Tools) != 8 {
		t.Fatalf("expected 8 MCP tools from CLI stdio, got %d", len(listResp.Result.Tools))
	}
}
