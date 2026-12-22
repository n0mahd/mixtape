package client

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestOfflineHelpForAllCLINouns(t *testing.T) {
	emptyHome := t.TempDir()
	emptyXDG := t.TempDir()
	t.Setenv("HOME", emptyHome)
	t.Setenv("XDG_CONFIG_HOME", emptyXDG)

	nouns := []string{
		"pair",
		"run",
		"sync",
		"preview",
		"daemon",
		"wake",
		"status",
		"mcp-stdio",
		"mcp-proxy",
		"sandbox-paths",
		"ui",
		"t3-overlay",
		"herdr-overlay",
		"themes",
		"dream",
		"board",
		"relay",
		"gateway",
		"login",
		"auth",
		"pair-code",
		"machines",
		"cookies",
		"skills",
		"instructions",
		"memory",
		"hooks",
		"mcp",
		"subagents",
		"artifacts",
		"agents",
		"routines",
		"review",
		"proposals",
		"projects",
		"settings",
		"hub",
		"version",
	}

	// Ensure every AdminNouns entry is covered in our list.
	for _, adminNoun := range AdminNouns {
		found := false
		for _, n := range nouns {
			if n == adminNoun {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("AdminNouns contains %q which is missing from TestOfflineHelpForAllCLINouns", adminNoun)
		}
	}

	for _, noun := range nouns {
		for _, flag := range []string{"--help", "-h", "help"} {
			t.Run(noun+"/"+flag, func(t *testing.T) {
				var out, errOut bytes.Buffer
				code := RunCLI(context.Background(), []string{noun, flag}, strings.NewReader(""), &out, &errOut)
				if code != 0 {
					t.Fatalf("mxtp %s %s exited %d; stdout=%q stderr=%q", noun, flag, code, out.String(), errOut.String())
				}
				if strings.TrimSpace(out.String()) == "" {
					t.Fatalf("mxtp %s %s produced empty usage output", noun, flag)
				}
				if errOut.Len() != 0 {
					t.Fatalf("mxtp %s %s wrote unexpected stderr: %q", noun, flag, errOut.String())
				}
				if strings.Contains(out.String(), "cli.toml") || strings.Contains(out.String(), "client.toml") {
					t.Fatalf("mxtp %s %s referenced config error instead of usage: %q", noun, flag, out.String())
				}
			})
		}

		t.Run("help/"+noun, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := RunCLI(context.Background(), []string{"help", noun}, strings.NewReader(""), &out, &errOut)
			if code != 0 || strings.TrimSpace(out.String()) == "" || errOut.Len() != 0 {
				t.Fatalf("mxtp help %s: code=%d out=%q err=%q", noun, code, out.String(), errOut.String())
			}
		})
	}

	// Subcommand-level help forms must also exit 0 offline without reading cli.toml.
	subcommandCases := [][]string{
		{"routines", "sync", "--help"},
		{"routines", "list", "-h"},
		{"routines", "show", "--help"},
		{"routines", "remove", "--help"},
		{"sync", "status", "--help"},
		{"sync", "pause", "-h"},
		{"sync", "lock", "--help"},
		{"skills", "propose", "--help"},
		{"hooks", "propose", "-h"},
		{"instructions", "propose", "--help"},
		{"memory", "propose", "--help"},
		{"mcp", "propose", "--help"},
		{"subagents", "propose", "--help"},
		{"cookies", "status", "--help"},
		{"board", "status", "--help"},
		{"artifacts", "publish", "--help"},
		{"machines", "add", "--help"},
	}
	for _, argv := range subcommandCases {
		t.Run(strings.Join(argv, "_"), func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := RunCLI(context.Background(), argv, strings.NewReader(""), &out, &errOut)
			if code != 0 || strings.TrimSpace(out.String()) == "" || errOut.Len() != 0 {
				t.Fatalf("mxtp %s: code=%d out=%q err=%q", strings.Join(argv, " "), code, out.String(), errOut.String())
			}
		})
	}

	// Nit #1: `<noun> propose --help` / `-h` must preserve the detailed multi-line *ProposeUsage offline.
	proposeUsages := map[string]string{
		"skills":       skillProposeUsage,
		"hooks":        hookProposeUsage,
		"instructions": instructionProposeUsage,
		"memory":       memoryProposeUsage,
		"mcp":          mcpProposeUsage,
		"subagents":    subagentProposeUsage,
	}
	for noun, want := range proposeUsages {
		for _, flag := range []string{"--help", "-h"} {
			t.Run("propose_detail/"+noun+"/"+flag, func(t *testing.T) {
				var out, errOut bytes.Buffer
				code := RunCLI(context.Background(), []string{noun, "propose", flag}, strings.NewReader(""), &out, &errOut)
				if code != 0 || errOut.Len() != 0 {
					t.Fatalf("mxtp %s propose %s: code=%d err=%q", noun, flag, code, errOut.String())
				}
				if strings.TrimSpace(out.String()) != strings.TrimSpace(want) {
					t.Fatalf("mxtp %s propose %s output mismatch:\ngot:\n%s\nwant:\n%s", noun, flag, out.String(), want)
				}
			})
		}
	}

	// Nit #2 & #3: `mxtp sync --help` and `AdminUsage` must include `sync lock`.
	t.Run("sync_includes_lock", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := RunCLI(context.Background(), []string{"sync", "--help"}, strings.NewReader(""), &out, &errOut)
		if code != 0 || errOut.Len() != 0 {
			t.Fatalf("mxtp sync --help: code=%d err=%q", code, errOut.String())
		}
		if !strings.Contains(out.String(), "mxtp sync lock") {
			t.Fatalf("mxtp sync --help missing sync lock:\n%s", out.String())
		}
		if !strings.Contains(AdminUsage, "mxtp sync status|pause|lock") {
			t.Fatalf("AdminUsage missing mxtp sync status|pause|lock:\n%s", AdminUsage)
		}
	})

	// Unknown nouns must still fail with non-zero exit code.
	for _, argv := range [][]string{{"no-such-noun", "--help"}, {"help", "no-such-noun"}} {
		var out, errOut bytes.Buffer
		code := RunCLI(context.Background(), argv, strings.NewReader(""), &out, &errOut)
		if code == 0 {
			t.Fatalf("expected non-zero exit code for %v, got 0 (out=%q)", argv, out.String())
		}
	}

	// Flags after `--` or consumed as a value flag argument must not hijack execution into help.
	if isHelpRequest([]string{"reply", "thr-1", "--", "--help"}) {
		t.Fatal("isHelpRequest must ignore --help after -- delimiter")
	}
	if isHelpRequest([]string{"add", "foo", "--message", "--help"}) {
		t.Fatal("isHelpRequest must ignore --help when consumed as value of --message")
	}
}
