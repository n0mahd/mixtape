package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

func TestWithoutMCPKeyMasksAllServersAndEscapedSecrets(t *testing.T) {
	targetSec := `test"key\not-real-98765`
	otherEnvSec := strings.Join([]string{"sk", "live", "AbCdEfGhIjKlMnOpQrStUvWxYz123456"}, "_")
	otherHdrSec := strings.Join([]string{"ghp", "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8"}, "_")
	otherArgSec := "super-secret-arg-token-99"

	jsonCfg := `{
  "z_first": "keep&raw<value>",
  "mcpServers": {
    "target": {
      "command": "gh-mcp",
      "env": {
        "GITHUB_TOKEN": "test\"key\\not-real-98765",
        "MODE": "read"
      }
    },
    "other-env": {
      "command": "openai-mcp",
      "env": {
        "OPENAI_API_KEY": "` + otherEnvSec + `",
        "DB_PASSWORD": "hunter2-local-pass"
      }
    },
    "other-remote": {
      "url": "https://api.example.com/mcp",
      "headers": {
        "Authorization": "Bearer ` + otherHdrSec + `"
      }
    },
    "other-args": {
      "command": "cli-mcp",
      "args": ["--token", "` + otherArgSec + `"]
    }
  },
  "a_last": 1
}`

	redacted, changed, err := WithoutMCPKey(kernel.HarnessPi, ".pi/agent/mcp.json", []byte(jsonCfg), "target")
	if err != nil || !changed {
		t.Fatalf("WithoutMCPKey(JSON) = (changed=%v, err=%v)", changed, err)
	}
	got := string(redacted)
	for _, leaked := range []string{targetSec, `test\"key\\not-real-98765`, otherEnvSec, "hunter2-local-pass", otherHdrSec, otherArgSec} {
		if strings.Contains(got, leaked) {
			t.Fatalf("WithoutMCPKey(JSON) leaked %q:\n%s", leaked, got)
		}
	}
	if !strings.Contains(got, "moved to the Mixtape keystore as target") {
		t.Fatalf("WithoutMCPKey(JSON) missing moved note:\n%s", got)
	}
	if !strings.Contains(got, secret.Hidden) {
		t.Fatalf("WithoutMCPKey(JSON) did not mask sibling secrets with %q:\n%s", secret.Hidden, got)
	}
	if !strings.Contains(got, `"keep&raw<value>"`) {
		t.Fatalf("WithoutMCPKey(JSON) HTML-escaped characters:\n%s", got)
	}
	if strings.Index(got, `"z_first"`) > strings.Index(got, `"a_last"`) {
		t.Fatalf("WithoutMCPKey(JSON) did not preserve key order:\n%s", got)
	}

	// TOML config (Codex): masks ALL servers' env, headers, and args, plus TOML-escaped extracted secret.
	tomlCfg := `[mcp_servers.target]
command = "gh-mcp"
[mcp_servers.target.env]
GITHUB_TOKEN = "test\"key\\not-real-98765"
MODE = "read"

[mcp_servers.sibling]
command = "other-mcp"
args = ["--api-key", "` + otherArgSec + `"]
[mcp_servers.sibling.env]
OPENAI_API_KEY = "` + otherEnvSec + `"

[mcp_servers.remote_sib]
url = "https://api.example.com/mcp"
[mcp_servers.remote_sib.http_headers]
Authorization = "Bearer ` + otherHdrSec + `"
`
	redactedTOML, changedTOML, errTOML := WithoutMCPKey(kernel.HarnessCodex, ".codex/config.toml", []byte(tomlCfg), "target")
	if errTOML != nil || !changedTOML {
		t.Fatalf("WithoutMCPKey(TOML) = (changed=%v, err=%v)", changedTOML, errTOML)
	}
	gotTOML := string(redactedTOML)
	for _, leaked := range []string{targetSec, `test\"key\\not-real-98765`, otherEnvSec, otherHdrSec, otherArgSec} {
		if strings.Contains(gotTOML, leaked) {
			t.Fatalf("WithoutMCPKey(TOML) leaked %q:\n%s", leaked, gotTOML)
		}
	}
	if !strings.Contains(gotTOML, "moved to the Mixtape keystore as target") {
		t.Fatalf("WithoutMCPKey(TOML) missing moved note:\n%s", gotTOML)
	}
	if !strings.Contains(gotTOML, secret.Hidden) {
		t.Fatalf("WithoutMCPKey(TOML) did not mask sibling secrets:\n%s", gotTOML)
	}
}

func TestBringKeyAmpMCPServersAndOrderedNoHTMLEscapeWithoutEntry(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	fakeTok := strings.Join([]string{"ghp", "Z9y8X7w6V5u4T3s2R1q0P9o8N7m6L5k4J3i2"}, "_")

	ampCfg := `{
  "z_setting": "a&b<c>d",
  "amp.mcpServers": {
    "github": {
      "command": "gh-mcp",
      "env": {
        "GITHUB_TOKEN": "` + fakeTok + `"
      }
    },
    "keep-amp": {
      "url": "https://example.com/mcp?a=1&b=2"
    }
  },
  "a_setting": true
}`
	mustWriteTestFile(t, filepath.Join(home, ".config", "amp", "settings.json"), ampCfg)

	plan, sec, err := TakeBringKey(home, kernel.HarnessAmp, ".config/amp/settings.json", "github")
	if err != nil {
		t.Fatalf("TakeBringKey(Amp): %v", err)
	}
	defer sec.Zero()
	if plan.EnvVar != "GITHUB_TOKEN" || string(sec.Bytes()) != fakeTok {
		t.Fatalf("unexpected Amp extraction: plan=%+v", plan)
	}

	stripped, changed, err := WithoutMCPEntry(kernel.HarnessAmp, ".config/amp/settings.json", []byte(ampCfg), "github")
	if err != nil || !changed {
		t.Fatalf("WithoutMCPEntry(Amp) = (changed=%v, err=%v)", changed, err)
	}
	got := string(stripped)
	if strings.Contains(got, `"github"`) || strings.Contains(got, fakeTok) {
		t.Fatalf("WithoutMCPEntry(Amp) did not remove github:\n%s", got)
	}
	if !strings.Contains(got, `"keep-amp"`) {
		t.Fatalf("WithoutMCPEntry(Amp) dropped keep-amp:\n%s", got)
	}
	// HTML escaping MUST be disabled and key order MUST be preserved.
	if strings.Contains(got, `\u0026`) || strings.Contains(got, `\u003c`) || strings.Contains(got, `\u003e`) {
		t.Fatalf("WithoutMCPEntry HTML-escaped characters:\n%s", got)
	}
	if !strings.Contains(got, `"a&b<c>d"`) || !strings.Contains(got, `"https://example.com/mcp?a=1&b=2"`) {
		t.Fatalf("WithoutMCPEntry altered &, <, or > characters:\n%s", got)
	}
	if strings.Index(got, `"z_setting"`) > strings.Index(got, `"amp.mcpServers"`) ||
		strings.Index(got, `"amp.mcpServers"`) > strings.Index(got, `"a_setting"`) {
		t.Fatalf("WithoutMCPEntry did not preserve key order:\n%s", got)
	}
}

func TestBringKeyT3CodeAndCodexEnvGuidance(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	fakeTok := strings.Join([]string{"ghp", "B1c2D3e4F5g6H7i8J9k0L1m2N3o4P5q6R7s8"}, "_")

	t3Cfg := `{
  "mcpServers": {
    "plain-t3": {
      "enabled": true,
      "transport": {
        "type": "stdio",
        "command": "gh-mcp",
        "args": ["stdio"],
        "env": [
          {"name": "GITHUB_TOKEN", "value": "` + fakeTok + `", "sensitive": true},
          {"name": "MODE", "value": "read", "sensitive": false}
        ]
      }
    },
    "redacted-t3": {
      "enabled": true,
      "transport": {
        "type": "stdio",
        "command": "gh-mcp",
        "env": [
          {"name": "GITHUB_TOKEN", "valueRedacted": true}
        ]
      }
    },
    "keychain-t3": {
      "enabled": true,
      "transport": {
        "type": "stdio",
        "command": "gh-mcp",
        "env": [
          {"name": "GITHUB_TOKEN", "storedAs": "keychain:gh"}
        ]
      }
    }
  }
}`
	mustWriteTestFile(t, filepath.Join(home, ".t3", "userdata", "settings.json"), t3Cfg)

	plan, sec, err := TakeBringKey(home, kernel.HarnessT3, ".t3/userdata/settings.json", "plain-t3")
	if err != nil {
		t.Fatalf("TakeBringKey(T3 plain): %v", err)
	}
	defer sec.Zero()
	if plan.EnvVar != "GITHUB_TOKEN" || string(sec.Bytes()) != fakeTok {
		t.Fatalf("unexpected T3 extraction: plan=%+v", plan)
	}

	for _, name := range []string{"redacted-t3", "keychain-t3"} {
		_, rErr := PlanBringKey(home, kernel.HarnessT3, ".t3/userdata/settings.json", name, "gh")
		if rErr == nil {
			t.Fatalf("expected PlanBringKey(T3 %s) to refuse", name)
		}
		var refused *RefusedError
		if !errors.As(rErr, &refused) || !strings.Contains(strings.ToLower(rErr.Error()), "keychain") {
			t.Fatalf("expected keychain guidance RefusedError for %s, got: %v", name, rErr)
		}
	}

	codexCfg := `[mcp_servers.env-bearer]
url = "https://mcp.example.com/mcp"
bearer_token_env_var = "MY_API_TOKEN"

[mcp_servers.env-hdr]
url = "https://mcp.example.com/mcp"
env_http_headers = { Authorization = "MY_API_TOKEN" }
`
	mustWriteTestFile(t, filepath.Join(home, ".codex", "config.toml"), codexCfg)
	for _, name := range []string{"env-bearer", "env-hdr"} {
		_, rErr := PlanBringKey(home, kernel.HarnessCodex, ".codex/config.toml", name, "api-key")
		if rErr == nil {
			t.Fatalf("expected PlanBringKey(Codex %s) to refuse", name)
		}
		var refused *RefusedError
		if !errors.As(rErr, &refused) || !strings.Contains(strings.ToLower(rErr.Error()), "environment") {
			t.Fatalf("expected environment guidance RefusedError for %s, got: %v", name, rErr)
		}
	}
}

func TestBringKeyRefusesNonBearerMultiHeaderAndCommandArgsSecrets(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	fakeTok := strings.Join([]string{"ghp", "C1d2E3f4G5h6I7j8K9l0M1n2O3p4Q5r6S7t8"}, "_")

	piCfg := `{
  "mcpServers": {
    "basic-auth": {
      "url": "https://api.example.com/mcp",
      "headers": {
        "Authorization": "Basic dXNlcjpwYXNz"
      }
    },
    "multi-hdr": {
      "url": "https://api.example.com/mcp",
      "headers": {
        "Authorization": "Bearer ` + fakeTok + `",
        "X-Tenant": "acme"
      }
    },
    "arg-secret": {
      "command": "my-mcp",
      "args": ["--api-key", "super-secret-value-123"],
      "env": {
        "GITHUB_TOKEN": "` + fakeTok + `"
      }
    },
    "cmd-secret": {
      "command": "my-mcp --token ` + fakeTok + `",
      "env": {
        "GITHUB_TOKEN": "` + fakeTok + `"
      }
    },
    "good-bearer": {
      "url": "https://api.example.com/mcp",
      "headers": {
        "Authorization": "Bearer ` + fakeTok + `"
      }
    }
  }
}`
	mustWriteTestFile(t, filepath.Join(home, ".pi", "agent", "mcp.json"), piCfg)

	for _, tc := range []struct {
		name string
		want string
	}{
		{name: "basic-auth", want: "Bearer"},
		{name: "multi-hdr", want: "other headers"},
		{name: "arg-secret", want: "command line"},
		{name: "cmd-secret", want: "command line"},
	} {
		_, err := PlanBringKey(home, kernel.HarnessPi, ".pi/agent/mcp.json", tc.name, "k")
		if err == nil {
			t.Fatalf("expected PlanBringKey(%s) to refuse", tc.name)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("PlanBringKey(%s) error = %q, want substring %q", tc.name, err.Error(), tc.want)
		}
	}

	goodPlan, goodSec, err := TakeBringKey(home, kernel.HarnessPi, ".pi/agent/mcp.json", "good-bearer")
	if err != nil {
		t.Fatalf("TakeBringKey(good-bearer): %v", err)
	}
	defer goodSec.Zero()
	if !goodPlan.IsHeader || goodPlan.HeaderName != "bearer" || string(goodSec.Bytes()) != fakeTok {
		t.Fatalf("unexpected good-bearer plan: %+v", goodPlan)
	}

	// Codex TOML secret-bearing args must also be refused.
	mustWriteTestFile(t, filepath.Join(home, ".codex", "config.toml"),
		"[mcp_servers.codex-arg]\ncommand = \"my-mcp\"\nargs = [\"--token\", \"secret-arg-val\"]\n[mcp_servers.codex-arg.env]\nGITHUB_TOKEN = \""+fakeTok+"\"\n")
	if _, err := PlanBringKey(home, kernel.HarnessCodex, ".codex/config.toml", "codex-arg", "k"); err == nil {
		t.Fatalf("expected Codex secret-bearing args to be refused")
	}
}

func TestWithoutMCPKeyMixedTypeArraysSecretNamedArraysAndTOMLCommand(t *testing.T) {
	targetTok := strings.Join([]string{"ghp", "D1e2F3g4H5i6J7k8L9m0N1o2P3q4R5s6T7u8"}, "_")

	// JSON: mixed-type args arrays (numeric port preserved, numeric/string secrets masked),
	// plus secret-named arrays whose elements don't look like secrets on their own.
	jsonCfg := `{
  "mcpServers": {
    "target": {
      "command": "gh-mcp",
      "env": {
        "GITHUB_TOKEN": "` + targetTok + `"
      }
    },
    "mixed-args": {
      "command": "cli-mcp",
      "args": ["--port", 8080, "--tls", true, "--password", "hunter2"]
    },
    "num-pass": {
      "command": "cli-mcp",
      "args": ["--password", 48213977]
    },
    "secret-arrays": {
      "command": "cli-mcp",
      "api_keys": ["plain-secret"],
      "passwords": ["hunter2-arr", 99887766]
    }
  }
}`
	redactedJSON, changed, err := WithoutMCPKey(kernel.HarnessPi, ".pi/agent/mcp.json", []byte(jsonCfg), "target")
	if err != nil || !changed {
		t.Fatalf("WithoutMCPKey(JSON) = (changed=%v, err=%v)", changed, err)
	}
	gotJSON := string(redactedJSON)
	for _, leaked := range []string{targetTok, "hunter2", "48213977", "plain-secret", "hunter2-arr", "99887766"} {
		if strings.Contains(gotJSON, leaked) {
			t.Fatalf("WithoutMCPKey(JSON) leaked %q:\n%s", leaked, gotJSON)
		}
	}
	if !strings.Contains(gotJSON, "8080") {
		t.Fatalf("WithoutMCPKey(JSON) unexpectedly altered non-secret port 8080:\n%s", gotJSON)
	}

	// TOML (Codex): secret-named arrays, mixed-type args, sibling command with inline password,
	// and single-quoted literal string when serverName contains an apostrophe.
	tomlCfg := `[mcp_servers."bob's-server"]
command = "gh-mcp"
[mcp_servers."bob's-server".env]
GITHUB_TOKEN = '` + targetTok + `'

[mcp_servers.sib-cmd]
command = "my-mcp --password hunter2-cmd"

[mcp_servers.sib-arrays]
command = "cli-mcp"
args = ["--port", 8080, "--password", 48213977]
passwords = ["hunter2-toml"]
api_keys = ["plain-toml-secret"]
`
	redactedTOML, changedTOML, errTOML := WithoutMCPKey(kernel.HarnessCodex, ".codex/config.toml", []byte(tomlCfg), "bob's-server")
	if errTOML != nil || !changedTOML {
		t.Fatalf("WithoutMCPKey(TOML) = (changed=%v, err=%v)", changedTOML, errTOML)
	}
	gotTOML := string(redactedTOML)
	for _, leaked := range []string{targetTok, "hunter2-cmd", "48213977", "hunter2-toml", "plain-toml-secret"} {
		if strings.Contains(gotTOML, leaked) {
			t.Fatalf("WithoutMCPKey(TOML) leaked %q:\n%s", leaked, gotTOML)
		}
	}
	if !strings.Contains(gotTOML, "8080") {
		t.Fatalf("WithoutMCPKey(TOML) unexpectedly altered non-secret port 8080:\n%s", gotTOML)
	}
	if _, parseErr := parseTOML(gotTOML); parseErr != nil {
		t.Fatalf("WithoutMCPKey(TOML) produced invalid TOML: %v\n%s", parseErr, gotTOML)
	}

	// movedSecretNote must strip single quotes alongside double quotes, backslashes, CR, and LF.
	note := movedSecretNote("a'b\"c\\d\ne\rf")
	if strings.ContainsAny(note, "'\"\\\n\r") {
		t.Fatalf("movedSecretNote retained unsafe char: %q", note)
	}
	if note != "(moved to the Mixtape keystore as abcdef)" {
		t.Fatalf("movedSecretNote = %q, want %q", note, "(moved to the Mixtape keystore as abcdef)")
	}
}

func TestWithoutTOMLMCPEntryInlineDottedAndFallback(t *testing.T) {
	sec := strings.Join([]string{"ghp", "E1f2G3h4I5j6K7l8M9n0O1p2Q3r4S5t6U7v8"}, "_")

	cases := []struct {
		name  string
		input string
	}{
		{
			name: "inline table under [mcp_servers]",
			input: `model = "o3"

[mcp_servers]
foo = { command = "gh-mcp", env = { GITHUB_TOKEN = "` + sec + `" } }
bar = { command = "other-mcp" }
`,
		},
		{
			name: "top-level dotted keys",
			input: `model = "o3"
mcp_servers.foo.command = "gh-mcp"
mcp_servers.foo.env.GITHUB_TOKEN = "` + sec + `"
mcp_servers.bar.command = "other-mcp"
`,
		},
		{
			name: "top-level inline mcp_servers table",
			input: `model = "o3"
mcp_servers = { foo = { command = "gh-mcp", env = { GITHUB_TOKEN = "` + sec + `" } }, bar = { command = "other-mcp" } }
`,
		},
		{
			name: "multiline dotted array forces structural fallback",
			input: `model = "o3"
mcp_servers.foo.command = "gh-mcp"
mcp_servers.foo.args = [
  "--token",
  "` + sec + `",
]
mcp_servers.bar.command = "other-mcp"
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, changed, err := WithoutMCPEntry(kernel.HarnessCodex, ".codex/config.toml", []byte(tc.input), "foo")
			if err != nil || !changed {
				t.Fatalf("WithoutMCPEntry = (changed=%v, err=%v)", changed, err)
			}
			got := string(out)
			if strings.Contains(got, sec) {
				t.Fatalf("WithoutMCPEntry leaked secret %q:\n%s", sec, got)
			}
			root, pErr := parseTOML(got)
			if pErr != nil {
				t.Fatalf("WithoutMCPEntry produced invalid TOML: %v\n%s", pErr, got)
			}
			if mv, ok := root.get("model"); !ok || mv.str != "o3" {
				t.Fatalf("WithoutMCPEntry dropped model setting:\n%s", got)
			}
			sv, ok := root.get("mcp_servers")
			if !ok {
				t.Fatalf("WithoutMCPEntry dropped mcp_servers table:\n%s", got)
			}
			srvs, ok := sv.asTable()
			if !ok {
				t.Fatalf("mcp_servers is not a table:\n%s", got)
			}
			if srvs.has("foo") {
				t.Fatalf("WithoutMCPEntry left foo in mcp_servers:\n%s", got)
			}
			if !srvs.has("bar") {
				t.Fatalf("WithoutMCPEntry dropped sibling bar:\n%s", got)
			}
		})
	}
}
