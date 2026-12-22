package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/client"
)

func TestDispatchRouting(t *testing.T) {
	kind, sub := dispatch([]string{"status", "--json"})
	if kind != routeClient || len(sub) != 2 || sub[0] != "status" {
		t.Fatalf("unexpected client route: kind=%v sub=%v", kind, sub)
	}
	kind, sub = dispatch([]string{"hub", "serve"})
	if kind != routeHub || len(sub) != 1 || sub[0] != "serve" {
		t.Fatalf("unexpected hub route: kind=%v sub=%v", kind, sub)
	}
	kind, sub = dispatch([]string{"relay", "--domain", "hub.example.com"})
	if kind != routeRelay || len(sub) != 2 || sub[0] != "--domain" {
		t.Fatalf("unexpected relay route: kind=%v sub=%v", kind, sub)
	}
}

func TestVersionAndHubCommands(t *testing.T) {
	orig := client.Version
	client.Version = "0.1.4"
	t.Cleanup(func() { client.Version = orig })

	for _, flag := range []string{"--version", "-V", "version"} {
		var out, errOut bytes.Buffer
		code := run(context.Background(), []string{flag}, strings.NewReader(""), &out, &errOut)
		if code != 0 || strings.TrimSpace(out.String()) != "mxtp 0.1.4" {
			t.Fatalf("flag %s: code=%d out=%q err=%q", flag, code, out.String(), errOut.String())
		}
	}

	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"hub", "--help"}, strings.NewReader(""), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "mxtp hub init") || !strings.Contains(out.String(), "mxtp hub keystore") {
		t.Fatalf("expected hub help output, got code=%d out=%q err=%q", code, out.String(), errOut.String())
	}

	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	cfgPath := filepath.Join(tmp, "hub.toml")
	knowPath := filepath.Join(tmp, "Knowledge")
	statePath := filepath.Join(tmp, "state")
	t.Setenv("MIXTAPE_HUB_CONFIG", cfgPath)

	out.Reset()
	errOut.Reset()
	code = run(context.Background(), []string{
		"hub", "init", "--local",
		"--bind", "127.0.0.1:17443",
		"--config", cfgPath,
		"--knowledge", knowPath,
		"--state-dir", statePath,
	}, strings.NewReader(""), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "Initialized starter knowledge repository") {
		t.Fatalf("expected hub init success, got code=%d out=%q err=%q", code, out.String(), errOut.String())
	}

	out.Reset()
	errOut.Reset()
	code = run(context.Background(), []string{"hub", "keystore", "status"}, strings.NewReader(""), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "ML-KEM-768 + X25519") {
		t.Fatalf("expected post-quantum keystore status, got code=%d out=%q err=%q", code, out.String(), errOut.String())
	}

	out.Reset()
	errOut.Reset()
	code = run(context.Background(), []string{"artifacts", "nudge"}, strings.NewReader(`{"tool_input":{"file_path":"/tmp/report.html"}}`), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), `"hookSpecificOutput"`) || !strings.Contains(out.String(), "Mixtape Artifacts is on") {
		t.Fatalf("expected Claude artifacts nudge hookSpecificOutput, got code=%d out=%q", code, out.String())
	}

	out.Reset()
	errOut.Reset()
	code = run(context.Background(), []string{"artifacts", "nudge"}, strings.NewReader(`{"hookEventName":"PostToolUse","toolCall":{"name":"write_file","args":{"Path":"/tmp/report.html"}}}`), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), `"overwriteResult"`) || !strings.Contains(out.String(), "Mixtape Artifacts is on") {
		t.Fatalf("expected Antigravity artifacts nudge overwriteResult, got code=%d out=%q", code, out.String())
	}

	out.Reset()
	errOut.Reset()
	code = run(context.Background(), []string{"artifacts", "nudge"}, strings.NewReader(`{"hookEventName":"PostToolUse","toolCall":{"name":"write_file","args":{"Path":"/tmp/notes.md"}}}`), &out, &errOut)
	if code != 0 || strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("expected Antigravity non-HTML silent `{}`, got code=%d out=%q", code, out.String())
	}
}

func TestOfflineHelpAllTopLevelNouns(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	nouns := []string{
		"agents",
		"artifacts",
		"auth",
		"board",
		"cookies",
		"daemon",
		"dream",
		"gateway",
		"herdr-overlay",
		"hooks",
		"hub",
		"instructions",
		"login",
		"machines",
		"mcp",
		"mcp-proxy",
		"mcp-stdio",
		"memory",
		"pair",
		"pair-code",
		"preview",
		"projects",
		"proposals",
		"relay",
		"review",
		"routines",
		"run",
		"sandbox-paths",
		"settings",
		"skills",
		"status",
		"subagents",
		"sync",
		"t3-overlay",
		"themes",
		"ui",
		"wake",
	}

	for _, noun := range nouns {
		for _, flag := range []string{"--help", "-h"} {
			t.Run(noun+"/"+flag, func(t *testing.T) {
				var out, errOut bytes.Buffer
				code := run(context.Background(), []string{noun, flag}, strings.NewReader(""), &out, &errOut)
				if code != 0 {
					t.Fatalf("mxtp %s %s exited %d; out=%q err=%q", noun, flag, code, out.String(), errOut.String())
				}
				if strings.TrimSpace(out.String()) == "" {
					t.Fatalf("mxtp %s %s produced empty output", noun, flag)
				}
				if errOut.Len() != 0 {
					t.Fatalf("mxtp %s %s wrote unexpected stderr: %q", noun, flag, errOut.String())
				}
			})
		}
	}
}
