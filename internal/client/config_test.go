package client

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestParseConfigTOMLMultilineArraysAndTrailingHeaderComments(t *testing.T) {
	raw := `
hub = "https://hub.example.test"
client_id = "c-1"
token = "tok-1"
machine = "workstation"

project_roots = [
  "~/Projects", # primary checkout root
  "~/Work#2",
]

adopt = [
  "~/Knowledge/skills",
  '~/Legacy/skills', # literal string
]

[cookies] # cookie sync settings
source = true
sink = false
cdp-port = 9333
browsers = [
  "chrome:Default",
  "firefox:work", # profile comment
]

[artifacts] # mirror settings
mirror = false
max_mb = 512
`
	cfg, err := ParseConfigTOML(raw)
	if err != nil {
		t.Fatalf("ParseConfigTOML: %v", err)
	}
	wantRoots := []string{"~/Projects", "~/Work#2"}
	if !slices.Equal(cfg.ProjectRoots, wantRoots) {
		t.Fatalf("ProjectRoots = %v, want %v", cfg.ProjectRoots, wantRoots)
	}
	wantAdopt := []string{"~/Knowledge/skills", "~/Legacy/skills"}
	if !slices.Equal(cfg.Adopt, wantAdopt) {
		t.Fatalf("Adopt = %v, want %v", cfg.Adopt, wantAdopt)
	}
	if !cfg.Cookies.Source || cfg.Cookies.Sink || cfg.Cookies.CDPPort != 9333 {
		t.Fatalf("Cookies = %+v", cfg.Cookies)
	}
	wantBrowsers := []string{"chrome:Default", "firefox:work"}
	if !slices.Equal(cfg.Cookies.Browsers, wantBrowsers) {
		t.Fatalf("Cookies.Browsers = %v, want %v", cfg.Cookies.Browsers, wantBrowsers)
	}
	if cfg.Artifacts.Mirror || cfg.Artifacts.MaxMB != 512 {
		t.Fatalf("Artifacts = %+v", cfg.Artifacts)
	}
}

func TestLoadOverridesMultilineAndRejectsMalformedTOML(t *testing.T) {
	dir := t.TempDir()

	// 1. Valid multi-line arrays in overrides.toml.
	goodPath := filepath.Join(dir, "overrides-good.toml")
	goodTOML := `
# machine overrides
skills_off = [
  "beta-skill",
  "alpha-skill", # disabled locally
]
hooks_off = [
  "noisy-hook",
]
`
	if err := os.WriteFile(goodPath, []byte(goodTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	ov, err := LoadOverrides(goodPath)
	if err != nil {
		t.Fatalf("LoadOverrides(good): %v", err)
	}
	if !slices.Equal(ov.SkillsOff, []string{"alpha-skill", "beta-skill"}) {
		t.Fatalf("SkillsOff = %v", ov.SkillsOff)
	}
	if !slices.Equal(ov.HooksOff, []string{"noisy-hook"}) {
		t.Fatalf("HooksOff = %v", ov.HooksOff)
	}

	// 2. Malformed overrides.toml MUST return an error (never silently empty).
	malformedCases := map[string]string{
		"unterminated-array": "skills_off = [\n  \"alpha\"\n",
		"garbage-line":       "not valid toml at all\n",
		"non-array-value":    "skills_off = \"alpha\"\n",
		"missing-comma":      "skills_off = [\"a\" \"b\"]\n",
		"bad-header":         "[unclosed\nskills_off = [\"a\"]\n",
		"unterminated-str":   "hooks_off = [\"unclosed]\n",
	}
	for name, content := range malformedCases {
		p := filepath.Join(dir, name+".toml")
		if wErr := os.WriteFile(p, []byte(content), 0o600); wErr != nil {
			t.Fatal(wErr)
		}
		if _, lErr := LoadOverrides(p); lErr == nil {
			t.Fatalf("LoadOverrides(%s) must return syntax error for:\n%s", name, content)
		}
	}
}

func TestValidateTOMLQuotedStringEscapes(t *testing.T) {
	valid := []string{
		`"plain"`,
		`"a\"b\\c\nd\te\bf\fg\rh"`,
		`"\u0041\U0001F600"`,
		`'literal \q \x41 no escapes'`,
	}
	for _, s := range valid {
		if err := validateTOMLQuotedString(s); err != nil {
			t.Fatalf("validateTOMLQuotedString(%s) unexpectedly failed: %v", s, err)
		}
	}

	invalid := []string{
		`"\q"`,
		`"\x41"`,
		`"\a"`,
		`"\v"`,
		`"\u123"`,
		`"\uZZZZ"`,
		`"\uD800"`,
		`"\U00110000"`,
		`"unterminated\`,
		"\"raw\nnewline\"",
	}
	for _, s := range invalid {
		if err := validateTOMLQuotedString(s); err == nil {
			t.Fatalf("validateTOMLQuotedString(%s) must reject invalid escape", s)
		}
	}

	// Ensure LoadOverrides rejects invalid escapes inside array elements rather than falling back.
	dir := t.TempDir()
	badPath := filepath.Join(dir, "bad-escape.toml")
	if err := os.WriteFile(badPath, []byte("skills_off = [\"bad\\qescape\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOverrides(badPath); err == nil {
		t.Fatal("LoadOverrides must reject invalid TOML string escape")
	}
}
