package catalog

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

func strPtr(s string) *string { return &s }
func boolPtr(b bool) *bool    { return &b }
func u64Ptr(v uint64) *uint64 { return &v }

func TestSplitFrontmatter(t *testing.T) {
	fm, hasFM, body, err := SplitFrontmatter("---\nname: tidy\ndescription: Cleans up\n---\n# Body\n")
	if err != nil || !hasFM {
		t.Fatalf("expected frontmatter, hasFM=%v err=%v", hasFM, err)
	}
	if !strings.Contains(string(fm), "name: tidy") {
		t.Fatalf("unexpected raw: %q", string(fm))
	}
	if body != "# Body\n" {
		t.Fatalf("unexpected body %q", body)
	}

	_, hasFM2, body2, err2 := SplitFrontmatter("plain text\n")
	if err2 != nil || hasFM2 || body2 != "plain text\n" {
		t.Fatalf("unexpected plain result: hasFM=%v body=%q err=%v", hasFM2, body2, err2)
	}

	fm3, hasFM3, _, err3 := SplitFrontmatter("---\r\nname: \"quoted\"\r\n---\r\nbody")
	if err3 != nil || !hasFM3 {
		t.Fatalf("expected CRLF frontmatter: hasFM=%v err=%v", hasFM3, err3)
	}
	parsed3 := ParseSkillFrontmatter(fm3)
	if parsed3.Name == nil || *parsed3.Name != "quoted" {
		t.Fatalf("expected quoted name, got %+v", parsed3)
	}
}

func TestSkillFrontmatterAndRequires(t *testing.T) {
	src := `---
name: ship-it
description: Ships releases cleanly
homepage: https://example.com/ship
requires:
  - git
  - jq
---
# Ship It
`
	fm, hasFM, _, err := SplitFrontmatter(src)
	if err != nil || !hasFM {
		t.Fatalf("SplitFrontmatter: hasFM=%v err=%v", hasFM, err)
	}
	meta := ParseSkillFrontmatter(fm)
	if meta.Name == nil || *meta.Name != "ship-it" || meta.Description != "Ships releases cleanly" {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	hp, ok := meta.ResolvedHomepage()
	if !ok || hp != "https://example.com/ship" {
		t.Fatalf("unexpected homepage: %v %q", ok, hp)
	}
	reqs := meta.ResolvedRequires()
	if len(reqs) != 2 || reqs[0] != "git" || reqs[1] != "jq" {
		t.Fatalf("expected [git jq], got %+v", reqs)
	}

	// OpenClaw metadata fallback.
	openclaw := `---
name: oc-skill
description: OpenClaw fallback
metadata:
  openclaw:
    requires:
      bins: [rg, fd]
---
body
`
	fmOC, hasOC, _, errOC := SplitFrontmatter(openclaw)
	if errOC != nil || !hasOC {
		t.Fatalf("openclaw split: %v", errOC)
	}
	metaOC := ParseSkillFrontmatter(fmOC)
	reqsOC := metaOC.ResolvedRequires()
	if len(reqsOC) != 2 || reqsOC[0] != "rg" || reqsOC[1] != "fd" {
		t.Fatalf("expected openclaw resolved requires [rg fd], got %+v", reqsOC)
	}

	if u, ok := ValidHTTPSURL("https://example.com/a"); !ok || u != "https://example.com/a" {
		t.Fatalf("expected valid https url")
	}
	if _, ok := ValidHTTPSURL("http://example.com"); ok {
		t.Fatalf("http must be rejected")
	}
	if _, ok := ValidHTTPSURL("https://"); ok {
		t.Fatalf("empty host must be rejected")
	}
}

func TestMemoryWikiLinksAndPage(t *testing.T) {
	links := WikiLinks("See [[a]] and [[ b ]], again [[a]]. Broken [[c")
	if len(links) != 2 || links[0] != "a" || links[1] != "b" {
		t.Fatalf("unexpected links: %+v", links)
	}
	page := NewMemoryPage("index", "memory/index.md", MemoryFrontmatter{Name: strPtr("index")}, "See [[bar]]")
	page.File = "memory/index.md"
	if !page.InStore() {
		t.Fatalf("expected memory/index.md InStore")
	}
	nonMem := NewMemoryPage("agents", "AGENTS.md", MemoryFrontmatter{}, "rules")
	nonMem.File = "AGENTS.md"
	if nonMem.InStore() {
		t.Fatalf("AGENTS.md should not be InStore")
	}
}

func TestDefinitionRunsByItself(t *testing.T) {
	cmd := Definition{
		Body: "Run !`git status` right now.\n",
	}
	if got := cmd.RunsByItself(DefCommand); len(got) == 0 {
		t.Fatalf("expected command with !`...` to report runs-by-itself reason")
	}
	safe := Definition{
		Body: "Plain prompt without shell commands.\n",
	}
	if got := safe.RunsByItself(DefCommand); len(got) != 0 {
		t.Fatalf("expected safe command to have no runs-by-itself reasons, got %+v", got)
	}
}

func TestPrepareEdit(t *testing.T) {
	clean, err := PrepareEdit("# Rules\r\nBe neat.", true)
	if err != nil {
		t.Fatalf("PrepareEdit clean: %v", err)
	}
	if clean != "# Rules\nBe neat.\n" {
		t.Fatalf("unexpected normalized text %q", clean)
	}
	if _, err := PrepareEdit("---\nname: x\n", true); err == nil {
		t.Fatalf("expected unclosed frontmatter refusal")
	}
	if _, err := PrepareEdit("a\x00b", true); err == nil {
		t.Fatalf("expected NUL refusal")
	}
	if _, ok := (RepoProject{}).RequiredBranch(); !ok {
		t.Fatalf("RepoProject should require branch")
	}
	if !(RepoProject{}).MayPush(true) || (RepoKnowledge{}).MayPush(true) {
		t.Fatalf("MayPush mismatch")
	}
}

func TestHookManifestAndEvent(t *testing.T) {
	raw := `{"event":"pre-tool-use","matcher":"Bash","run":"run.sh","timeout":30}`
	var m HookManifest
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("unmarshal HookManifest: %v", err)
	}
	if m.Event != HookPreToolUse || m.Matcher == nil || *m.Matcher != "Bash" || m.Run != "run.sh" || m.Timeout == nil || *m.Timeout != 30 {
		t.Fatalf("unexpected HookManifest: %+v", m)
	}
	if AllHookEvents()[0] != HookSessionStart || !HookPreToolUse.TakesMatcher() || HookStop.TakesMatcher() {
		t.Fatalf("HookEvent metadata mismatch")
	}
	if m.EffectiveMode() != HookModeStandard || m.IsCustom() || !m.HasToolEvent() {
		t.Fatalf("standard HookManifest helpers mismatch: mode=%q custom=%v tool=%v", m.EffectiveMode(), m.IsCustom(), m.HasToolEvent())
	}
	if evs := m.EffectiveEvents(); len(evs) != 1 || evs[0] != HookPreToolUse {
		t.Fatalf("standard EffectiveEvents = %v", evs)
	}
}

func TestHookModeAndCustomManifest(t *testing.T) {
	if HookModeStandard.ID() != "standard" || HookModeCustom.ID() != "custom" || HookMode("other").ID() != "" {
		t.Fatalf("HookMode.ID mismatch")
	}
	for _, tc := range []struct {
		raw  string
		want HookMode
	}{
		{"standard", HookModeStandard},
		{"custom", HookModeCustom},
	} {
		got, err := ParseHookMode(tc.raw)
		if err != nil || got != tc.want {
			t.Fatalf("ParseHookMode(%q) = (%q, %v), want %q", tc.raw, got, err, tc.want)
		}
		var jm HookMode
		if err := json.Unmarshal([]byte(`"`+tc.raw+`"`), &jm); err != nil || jm != tc.want {
			t.Fatalf("HookMode.UnmarshalJSON(%q) = (%q, %v), want %q", tc.raw, jm, err, tc.want)
		}
	}
	for _, bad := range []string{"", "invalid", "CUSTOM"} {
		if _, err := ParseHookMode(bad); err == nil {
			t.Fatalf("ParseHookMode(%q) unexpectedly succeeded", bad)
		}
		var jm HookMode
		if err := json.Unmarshal([]byte(`"`+bad+`"`), &jm); err == nil {
			t.Fatalf("HookMode.UnmarshalJSON(%q) unexpectedly succeeded", bad)
		}
	}

	// Custom manifest decode and helpers.
	rawCustom := `{"description":"Track lifecycle","mode":"custom","events":["session-start","stop"],"run":"run.sh","enabled":true}`
	var cm HookManifest
	if err := json.Unmarshal([]byte(rawCustom), &cm); err != nil {
		t.Fatalf("unmarshal custom HookManifest: %v", err)
	}
	if cm.Mode != HookModeCustom || cm.EffectiveMode() != HookModeCustom || !cm.IsCustom() {
		t.Fatalf("unexpected custom mode state: %+v", cm)
	}
	if cm.Event != "" {
		t.Fatalf("expected empty single Event on custom manifest, got %q", cm.Event)
	}
	if cm.HasToolEvent() {
		t.Fatalf("expected HasToolEvent=false for session-start + stop")
	}
	evs := cm.EffectiveEvents()
	if len(evs) != 2 || evs[0] != HookSessionStart || evs[1] != HookStop {
		t.Fatalf("custom EffectiveEvents = %v", evs)
	}
	// Mutating EffectiveEvents must not alias cm.Events.
	evs[0] = HookPreToolUse
	if cm.Events[0] != HookSessionStart {
		t.Fatalf("EffectiveEvents aliased underlying slice")
	}

	// Custom manifest with a tool event reports HasToolEvent=true.
	cmTool := HookManifest{
		Mode:   HookModeCustom,
		Events: []HookEvent{HookSessionStart, HookPostToolUse, HookStop},
	}
	if !cmTool.HasToolEvent() {
		t.Fatalf("expected HasToolEvent=true when post-tool-use is present")
	}

	// Empty standard manifest returns nil EffectiveEvents and HasToolEvent=false.
	var empty HookManifest
	if empty.EffectiveMode() != HookModeStandard || empty.IsCustom() || empty.EffectiveEvents() != nil || empty.HasToolEvent() {
		t.Fatalf("unexpected empty HookManifest helpers: mode=%q custom=%v evs=%v tool=%v",
			empty.EffectiveMode(), empty.IsCustom(), empty.EffectiveEvents(), empty.HasToolEvent())
	}

	// UnmarshalJSON rejects invalid mode and unknown event in events.
	var badMode HookManifest
	if err := json.Unmarshal([]byte(`{"description":"x","mode":"bogus","run":"run.sh"}`), &badMode); err == nil {
		t.Fatalf("expected invalid mode rejection in HookManifest.UnmarshalJSON")
	}
	var badEv HookManifest
	if err := json.Unmarshal([]byte(`{"description":"x","mode":"custom","events":["session-start","nope"],"run":"run.sh"}`), &badEv); err == nil {
		t.Fatalf("expected invalid event rejection in HookManifest.UnmarshalJSON")
	}

	// Retired harness graceful dropping still works on custom manifests.
	var retired HookManifest
	if err := json.Unmarshal([]byte(`{"description":"x","mode":"custom","events":["stop"],"run":"run.sh","harnesses":["gemini"],"enabled":true}`), &retired); err != nil {
		t.Fatalf("unmarshal retired custom HookManifest: %v", err)
	}
	if retired.Mode != HookModeCustom || retired.Enabled || len(retired.Harnesses) != 0 {
		t.Fatalf("expected retired-only custom manifest disabled, got %+v", retired)
	}

	// Round-trip JSON marshal/unmarshal omits empty Mode and empty Event cleanly.
	b, err := json.Marshal(cm)
	if err != nil {
		t.Fatalf("marshal custom HookManifest: %v", err)
	}
	if strings.Contains(string(b), `"event":`) {
		t.Fatalf("marshaled custom HookManifest should omit empty event: %s", b)
	}
	var cmBack HookManifest
	if err := json.Unmarshal(b, &cmBack); err != nil {
		t.Fatalf("unmarshal round-trip custom HookManifest: %v", err)
	}
	if cmBack.Mode != HookModeCustom || len(cmBack.Events) != 2 || cmBack.Events[0] != HookSessionStart || cmBack.Events[1] != HookStop {
		t.Fatalf("round-trip custom HookManifest mismatch: %+v", cmBack)
	}
}

const hookCommandShapes = `
python3 ~/.claude/hooks/no-worktrees-in-projects.py ⟹ by:~/.claude/hooks/no-worktrees-in-projects.py ; - ; ok
bash ~/.claude/hooks/app-store-compliance-guard.sh ⟹ by:~/.claude/hooks/app-store-compliance-guard.sh ; - ; ok
python3 "$HOME/.claude/hooks/a b.py" --flag='x' ⟹ by:~/.claude/hooks/a b.py ; - ; ok
python3 "${HOME}"/x.py ⟹ by:~/x.py ; - ; ok
~/.claude/hooks/guard.sh ⟹ run:~/.claude/hooks/guard.sh ; - ; ok
/home/u/bin/guard ⟹ run:/home/u/bin/guard ; - ; ok
FOO=1 python3 ~/x.py ⟹ by:~/x.py ; - ; ok
env FOO=1 BAR=2 python3 -u ~/x.py ⟹ by:~/x.py ; - ; ok
PYTHONPATH=~/lib python3 ~/x.py ⟹ by:~/x.py ; ~/lib ; ok
uv run ~/hooks/x.py ⟹ by:~/hooks/x.py ; - ; ok
uv run --script ~/hooks/x.py --verbose ⟹ by:~/hooks/x.py ; - ; ok
/usr/bin/python3 ~/x.py ⟹ by:~/x.py ; - ; ok
deno run -A ~/x.ts ⟹ by:~/x.ts ; - ; ok
bun run ~/x.ts ⟹ by:~/x.ts ; - ; ok
node ~/x.js 2>/dev/null ⟹ by:~/x.js ; - ; ok
python3 ~/x.py >/dev/null 2>&1 ⟹ by:~/x.py ; - ; ok
exec python3 ~/x.py ⟹ by:~/x.py ; - ; ok
python3 ~/x.py --config ~/.config/x.json ⟹ by:~/x.py ; ~/.config/x.json ; ok
python3 ~/x.py --config=$HOME/.config/x.json ⟹ by:~/x.py ; ~/.config/x.json ; ok
python3 ~/x.py --log /tmp/x.log ⟹ by:~/x.py ; /tmp/x.log ; ok
python3 ~/x.py --url https://example.com/a/b ⟹ by:~/x.py ; - ; ok
python3 ~/x.py --root "$HOME" ⟹ by:~/x.py ; ~ ; ok
python3 "$(dirname "$0")/x.py" ⟹ by:x.py ; - ; ok
echo done ⟹ - ; - ; ok
jq -r .tool_input.command ⟹ - ; - ; ok
echo '{"ok":true}' && exit 0 ⟹ - ; - ; ok
python3 -c 'print(1)' ⟹ - ; - ; ok
python3 ~/x.py | tee ~/log ⟹ by:~/x.py ; ~/log ; unclear
cd ~/proj && make ⟹ - ; ~/proj ; unclear
python3 ~/x.py; echo done ⟹ by:~/x.py ; - ; unclear
python3 x.py ⟹ - ; - ; unclear
./guard.sh ⟹ - ; - ; unclear
python3 "~/x.py" ⟹ - ; ~/x.py ; unclear
python3 ~/x.py --config=~/c.json ⟹ by:~/x.py ; ~/c.json ; unclear
python3 $HOOKS/x.py ⟹ - ; $…/x.py ; unclear
$CLAUDE_PROJECT_DIR/.claude/hooks/x.sh ⟹ - ; - ; unclear
python3 ~/hooks/*.py ⟹ - ; ~/hooks/*.py ; unclear
python3 ~/x.py $(cat ~/y) ⟹ by:~/x.py ; ~/y ; unclear
python3 ~/../etc/x.py ⟹ - ; ~/../etc/x.py ; unclear
sh -c "python3 ~/x.py" ⟹ - ; python3 ~/x.py ; unclear
python3 -X dev ~/x.py ⟹ by:~/x.py ; - ; ok
python3 -W ignore ~/.claude/hooks/x.py ⟹ by:~/.claude/hooks/x.py ; - ; ok
uv run --with requests ~/.claude/hooks/x.py ⟹ by:~/.claude/hooks/x.py ; - ; ok
timeout 10 python3 ~/.claude/hooks/x.py ⟹ by:~/.claude/hooks/x.py ; - ; ok
timeout -k 5 10s python3 ~/x.py ⟹ by:~/x.py ; - ; ok
timeout python3 ~/x.py ⟹ by:~/x.py ; - ; unclear
command python3 ~/.claude/hooks/x.py ⟹ by:~/.claude/hooks/x.py ; - ; ok
nohup nice -n 5 python3 ~/x.py ⟹ by:~/x.py ; - ; ok
python3 -Z ~/x.py ⟹ - ; ~/x.py ; unclear
jq -c . | python3 ~/.claude/hooks/x.py ⟹ by:~/.claude/hooks/x.py ; - ; unclear
python3 ~/a.py && python3 ~/b.py ⟹ by:~/a.py, by:~/b.py ; - ; unclear
cd ~/.claude/hooks && python3 x.py ⟹ - ; ~/.claude/hooks ; unclear
echo $é ⟹ - ; - ; ok
python3 ~/x.py "price: $€" ⟹ by:~/x.py ; - ; ok
/home/u/.venv/bin/python ~/x.py ⟹ by:~/x.py ; /home/u/.venv/bin/python ; ok
~/.venv/bin/python ~/x.py ⟹ by:~/x.py ; ~/.venv/bin/python ; ok
/usr/bin/jq -r . ⟹ - ; - ; ok
/opt/tool/bin/guard ⟹ - ; - ; ok
python3 ~/x.py >> ~/.claude/hook.log ⟹ by:~/x.py ; ~/.claude/hook.log ; ok
python3 "$(dirname "$0")/x.py" 2>>~/.claude/hook.err ⟹ by:x.py ; ~/.claude/hook.err ; ok
python3 ~/x.py < ~/.claude/in.json ⟹ by:~/x.py ; ~/.claude/in.json ; ok
python3 ~/x.py &>/dev/null ⟹ by:~/x.py ; - ; ok
python3 ~/x.py <<< '{}' ⟹ by:~/x.py ; - ; ok
python3 ~/x.py <<<~/in.json ⟹ by:~/x.py ; ~/in.json ; ok
python3 ~/x.py 2>&1 | tee ~/log ⟹ by:~/x.py ; ~/log ; unclear
python3 ~/x.py <<EOF ⟹ by:~/x.py ; - ; unclear
python3 'unclosed ⟹ - ; - ; unclear
`

func TestHookCommandRealShapes(t *testing.T) {
	for _, row := range strings.Split(hookCommandShapes, "\n") {
		if row == "" {
			continue
		}
		command, wantRaw, ok := strings.Cut(row, " ⟹ ")
		if !ok {
			t.Fatalf("bad row %q", row)
		}
		want := strings.Split(wantRaw, " ; ")
		got := ReadHookCommand(command)
		script := "-"
		if len(got.Scripts) > 0 {
			parts := make([]string, 0, len(got.Scripts))
			for _, s := range got.Scripts {
				how := "run"
				if s.Interpreter {
					how = "by"
				}
				parts = append(parts, how+":"+s.Path.Shown())
			}
			script = strings.Join(parts, ", ")
		}
		also := "-"
		if len(got.Also) > 0 {
			also = strings.Join(got.Also, ", ")
		}
		unclear := "ok"
		if got.Unclear != nil {
			unclear = "unclear"
		}
		if script != want[0] || also != want[1] || unclear != want[2] {
			t.Errorf("%q:\n got  [%q, %q, %q] (unclear=%v)\n want [%q, %q, %q]",
				command, script, also, unclear, got.Unclear, want[0], want[1], want[2])
		}
	}
}

func TestHookCommandRewriteWrapperAndRedirects(t *testing.T) {
	out := ReadHookCommand("python3 ~/x.py >> ~/.claude/hook.log")
	if len(out.Scripts) != 1 || len(out.Also) != 1 || out.Also[0] != "~/.claude/hook.log" || len(out.AlsoAt) != 0 {
		t.Fatalf("unexpected >> result: %+v", out)
	}
	inp := ReadHookCommand("python3 ~/x.py < ~/.claude/in.json")
	if len(inp.AlsoAt) != 1 || inp.AlsoAt[0] != (PathAtHome{Rest: ".claude/in.json"}) {
		t.Fatalf("unexpected < result: %+v", inp)
	}
	doc := ReadHookCommand("python3 ~/x.py <<-'EOF'")
	if doc.Unclear == nil || !strings.Contains(*doc.Unclear, "here-document") {
		t.Fatalf("expected heredoc unclear, got %+v", doc)
	}

	c := `FOO=1 python3 "$HOME/.claude/hooks/a b.py" --x 2>/dev/null`
	rewritten, ok := ReadHookCommand(c).Rewrite(c, "a-b.py")
	if !ok || rewritten != `FOO=1 python3 "$(dirname "$0")/a-b.py" --x 2>/dev/null` {
		t.Fatalf("unexpected rewrite: ok=%v got=%q", ok, rewritten)
	}
	again := ReadHookCommand(rewritten)
	scriptAgain, okScript := again.SingleScript()
	if !okScript || scriptAgain.Path != (PathAtOwn{File: "a-b.py"}) || again.Unclear != nil || len(again.Also) != 0 {
		t.Fatalf("unexpected re-read: %+v", again)
	}
	if _, ok := ReadHookCommand(c).Rewrite(c, "../x"); ok {
		t.Fatalf("expected traversal rewrite refusal")
	}

	w := "#!/bin/sh\n# Brought into Mixtape from ~/.claude/settings.json (PreToolUse).\npython3 ~/.claude/hooks/x.py\n"
	if line, ok := WrapperLine(w); !ok || line != "python3 ~/.claude/hooks/x.py" {
		t.Fatalf("unexpected WrapperLine: %v %q", ok, line)
	}
	if _, ok := WrapperLine("#!/bin/sh\nset -e\nexit 0\n"); ok {
		t.Fatalf("multi-line wrapper should not match")
	}
	if _, ok := WrapperLine("#!/usr/bin/env python3\nprint(1)\n"); ok {
		t.Fatalf("python shebang should not match")
	}

	outside := ReadHookCommand("python3 ~/x.py --config ~/c.json").Outside()
	if len(outside) != 2 || outside[0] != "~/x.py" || outside[1] != "~/c.json" {
		t.Fatalf("unexpected Outside: %+v", outside)
	}
}

func TestLocalAndGatewayMCP(t *testing.T) {
	srv, err := NewLocalServer("my-tool", MCPServerDef{
		Kind:    MCPKindLocal,
		Command: "npx",
		Args:    []string{"-y", "@scope/tool"},
		Env:     map[string]string{"NODE_ENV": "production"},
	})
	if err != nil {
		t.Fatalf("NewLocalServer: %v", err)
	}
	if !srv.Wants(kernel.HarnessClaudeCode) {
		t.Fatalf("expected match all")
	}
	if _, errReserved := NewLocalServer(BuiltinServer, MCPServerDef{Kind: MCPKindLocal, Command: "npx"}); errReserved == nil {
		t.Fatalf("expected reserved server name error")
	}
	if _, errSecret := NewLocalServer("bad-secret", MCPServerDef{
		Kind:    MCPKindLocal,
		Command: "npx",
		Env:     map[string]string{"API_KEY": "sk-proj-0123456789abcdefABCDEF0123456789abcdefABCD"},
	}); errSecret == nil {
		t.Fatalf("expected secret refusal in local server env")
	}

	// Gateway remote with static key.
	gw, err := NewGatewayServer("linear", GatewayDef{
		Kind: MCPKindRemote,
		URL:  strPtr("https://mcp.linear.app/mcp"),
		Key:  strPtr("linear_api_key"),
	})
	if err != nil {
		t.Fatalf("NewGatewayServer remote: %v", err)
	}
	if _, ok := gw.Kind.(GatewayRemote); !ok {
		t.Fatalf("expected GatewayRemote, got %T", gw.Kind)
	}
	if len(gw.KeyNames()) != 1 || gw.KeyNames()[0] != "linear_api_key" {
		t.Fatalf("unexpected needed keys: %+v", gw.KeyNames())
	}

	// Gateway remote refuses non-HTTPS for non-loopback hosts, allows http://127.0.0.1.
	if _, errHTTP := NewGatewayServer("bad-http", GatewayDef{
		Kind: MCPKindRemote,
		URL:  strPtr("http://example.com/mcp"),
	}); errHTTP == nil {
		t.Fatalf("expected https refusal")
	}
	if _, errLoop := NewGatewayServer("ok-loopback", GatewayDef{
		Kind: MCPKindRemote,
		URL:  strPtr("http://127.0.0.1:8080/mcp"),
	}); errLoop != nil {
		t.Fatalf("expected local loopback http allowed: %v", errLoop)
	}

	// Gateway hub server with secret ref and loader env rejection.
	hubSrv, err := NewGatewayServer("github", GatewayDef{
		Kind:    MCPKindHub,
		Command: strPtr("github-mcp"),
		Env:     map[string]string{"SERVICE_REF": "{secret:gh_tok}"},
	})
	if err != nil {
		t.Fatalf("NewGatewayServer hub: %v", err)
	}
	if len(hubSrv.KeyNames()) != 1 || hubSrv.KeyNames()[0] != "gh_tok" {
		t.Fatalf("unexpected hub needed keys: %+v", hubSrv.KeyNames())
	}
	if _, errLD := NewGatewayServer("bad-ld", GatewayDef{
		Kind:    MCPKindHub,
		Command: strPtr("tool"),
		Env:     map[string]string{"LD_PRELOAD": "/tmp/evil.so"},
	}); errLD == nil {
		t.Fatalf("expected LD_PRELOAD refusal")
	}
}

func TestPlacementsAndInstructionBridgeMatrix(t *testing.T) {
	if got, err := ValidateMachineName("dev-box-1"); err != nil || got != "dev-box-1" {
		t.Fatalf("valid machine name failed: %q %v", got, err)
	}
	if _, err := ValidateMachineName("bad/name"); err == nil {
		t.Fatalf("invalid machine name accepted")
	}

	var p Placements
	slug := kernel.Slug("tidy")
	pl := Placement{Off: []kernel.HarnessKind{kernel.HarnessClaudeCode}}
	p.Set(PrivateHome(), slug, pl)
	got := p.Of(PrivateHome(), slug)
	if len(got.Off) != 1 || got.Off[0] != kernel.HarnessClaudeCode {
		t.Fatalf("unexpected placement round-trip: %+v", got)
	}
	p.SetAutoUpdate(kernel.GlobalScope(), slug, boolPtr(true))
	if !p.AutoUpdatesSkill(kernel.GlobalScope(), slug) {
		t.Fatalf("expected auto-update enabled")
	}

	// BridgeForProjectInstruction matrix.
	bridge, ok := BridgeForProjectInstruction("AGENTS.md", kernel.HarnessClaudeCode)
	if !ok || bridge.OutputFile() != "CLAUDE.md" || bridge.SourceFile() != "AGENTS.md" {
		t.Fatalf("expected Claude bridge for AGENTS.md, got ok=%v %+v", ok, bridge)
	}
	if _, ok := BridgeForProjectInstruction("AGENTS.md", kernel.HarnessCodex); ok {
		t.Fatalf("Codex already reads AGENTS.md natively")
	}
	if _, ok := BridgeForProjectInstruction("CLAUDE.md", kernel.HarnessCodex); !ok {
		t.Fatalf("expected Codex bridge for CLAUDE.md")
	}
	if _, ok := BridgeForProjectInstruction("sub/AGENTS.md", kernel.HarnessClaudeCode); ok {
		t.Fatalf("nested path must not bridge")
	}
}

func TestProposals(t *testing.T) {
	if err := CheckProposalPath("guides/usage.md"); err != nil {
		t.Fatalf("valid path failed: %v", err)
	}
	for _, bad := range []string{"", "/abs.md", "../up.md", ".hidden.md", "a/.b.md", "a\\b.md"} {
		if err := CheckProposalPath(bad); err == nil {
			t.Errorf("expected path rejection for %q", bad)
		}
	}

	if !EditableProposalPath("skills/tidy/SKILL.md") || !EditableProposalPath("AGENTS.md") || !EditableProposalPath("memory/index.md") {
		t.Fatalf("expected editable knowledge paths")
	}
	if EditableProposalPath("hook.toml") || EditableProposalPath("SKILL.md") {
		t.Fatalf("root non-AGENTS path should not be editable")
	}

	if ProposalMaxOpenAgent != 20 {
		t.Fatalf("expected ProposalMaxOpenAgent=20")
	}
	body := "---\nname: tidy\ndescription: Tidy\n---\n# Tidy\n"
	p := NewProposal{
		Key:   strings.Repeat("a", 32),
		Kind:  ProposalSkill,
		Name:  "tidy",
		Files: []ProposalFile{{Path: "SKILL.md", Content: body}},
	}
	if err := CheckProposal(p, []int{len(body)}); err != nil {
		t.Fatalf("CheckProposal clean: %v", err)
	}
	if got := ProposalDestination(p); got != "skills/tidy" {
		t.Fatalf("unexpected destination %q", got)
	}

	pBadPath := NewProposal{
		Key:   "note:notes",
		Kind:  ProposalNote,
		Name:  "notes",
		Files: []ProposalFile{{Path: "../escape.md", Content: "hi"}},
	}
	if err := CheckProposal(pBadPath, []int{2}); err == nil {
		t.Fatalf("expected bad path refusal in proposal")
	}
}

func TestReleaseManifestAndHelpers(t *testing.T) {
	m := Manifest{
		Format:    ReleaseFormat,
		Number:    2,
		Created:   1_700_000_000,
		Hub:       "hub-1",
		OwnerKeys: []OwnerKey{{CredentialID: "k1", Name: "YubiKey", Alg: "ES256", PublicKey: "abc"}},
		Sources: []Source{{
			ID:     kernel.KnowledgeSourceID(),
			Commit: kernel.CommitID("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"),
			Tree:   kernel.TreeHash("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"),
		}},
		ClientBuilds: map[string]ClientBuild{
			"linux-x86_64": {SHA256: strings.Repeat("a", 64), Version: strPtr("1.0.0")},
		},
	}
	if err := m.Check("hub-1", u64Ptr(1)); err != nil {
		t.Fatalf("Manifest.Check valid: %v", err)
	}
	if err := m.Check("hub-1", u64Ptr(2)); err == nil {
		t.Fatalf("expected NotNewer error")
	}
	if err := m.Check("other-hub", nil); err == nil {
		t.Fatalf("expected WrongHub error")
	}

	// Delegation JSON rejects unknown fields.
	badDel := `{"format":1,"hub":"h","id":"d","alg":"ed25519","public_key":"k","issued":1,"expires":2,"scope":"content_only","extra":1}`
	var d Delegation
	if err := json.Unmarshal([]byte(badDel), &d); err == nil {
		t.Fatalf("expected unknown field rejection on Delegation")
	}

	// Delegation JSON rejects omitted or null required fields and trailing tokens.
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"missing_format", `{"hub":"https://hub.example","delegate_public_key":"k","issued_at":100,"scope":"full"}`},
		{"null_format", `{"format":null,"hub":"https://hub.example","delegate_public_key":"k","issued_at":100,"scope":"full"}`},
		{"missing_hub", `{"format":1,"delegate_public_key":"k","issued_at":100,"scope":"full"}`},
		{"null_hub", `{"format":1,"hub":null,"delegate_public_key":"k","issued_at":100,"scope":"full"}`},
		{"missing_delegate_public_key", `{"format":1,"hub":"https://hub.example","issued_at":100,"scope":"full"}`},
		{"null_delegate_public_key", `{"format":1,"hub":"https://hub.example","delegate_public_key":null,"issued_at":100,"scope":"full"}`},
		{"missing_issued_at", `{"format":1,"hub":"https://hub.example","delegate_public_key":"k","scope":"full"}`},
		{"null_issued_at", `{"format":1,"hub":"https://hub.example","delegate_public_key":"k","issued_at":null,"scope":"full"}`},
		{"missing_scope", `{"format":1,"hub":"https://hub.example","delegate_public_key":"k","issued_at":100}`},
		{"null_scope", `{"format":1,"hub":"https://hub.example","delegate_public_key":"k","issued_at":100,"scope":null}`},
		{"top_null", `null`},
		{"trailing_tokens", `{"format":1,"hub":"https://hub.example","delegate_public_key":"k","issued_at":100,"scope":"full"} {}`},
	} {
		var bad Delegation
		if err := bad.UnmarshalJSON([]byte(tc.raw)); err == nil {
			t.Errorf("Delegation.UnmarshalJSON(%s) expected error, got %+v", tc.name, bad)
		}
	}

	// Valid Delegation round-trip + canonical JSON keeps <, >, & unescaped.
	validDel := Delegation{
		Format:            ReleaseFormat,
		Hub:               "https://hub.example/?a=1&b=<2>",
		DelegatePublicKey: "pubkey-abc",
		IssuedAt:          1_700_000_000,
		Scope:             DelegationScopeFull,
	}
	delCanon, err := validDel.MarshalCanonicalJSON()
	if err != nil {
		t.Fatalf("Delegation.MarshalCanonicalJSON: %v", err)
	}
	if strings.HasSuffix(string(delCanon), "\n") {
		t.Fatalf("Delegation.MarshalCanonicalJSON must not include trailing newline: %q", delCanon)
	}
	if !strings.Contains(string(delCanon), `"https://hub.example/?a=1&b=<2>"`) ||
		strings.Contains(string(delCanon), `\u003c`) ||
		strings.Contains(string(delCanon), `\u003e`) ||
		strings.Contains(string(delCanon), `\u0026`) {
		t.Fatalf("Delegation.MarshalCanonicalJSON escaped HTML chars: %s", delCanon)
	}
	var delBack Delegation
	if err = delBack.UnmarshalJSON(delCanon); err != nil {
		t.Fatalf("Delegation round-trip failed: %v", err)
	}
	if delBack != validDel {
		t.Fatalf("Delegation round-trip mismatch: got %+v want %+v", delBack, validDel)
	}

	// Manifest canonical JSON normalizes nil Sources/OwnerKeys to [] and keeps <, >, & unescaped.
	nilSliceManifest := Manifest{
		Format:    ReleaseFormat,
		Number:    1,
		Created:   100,
		Hub:       "https://hub.example/?x=1&y=<tag>",
		Sources:   nil,
		OwnerKeys: nil,
	}
	canonBytes, err := nilSliceManifest.MarshalCanonicalJSON()
	if err != nil {
		t.Fatalf("Manifest.MarshalCanonicalJSON: %v", err)
	}
	canonStr := string(canonBytes)
	if strings.HasSuffix(canonStr, "\n") {
		t.Fatalf("Manifest.MarshalCanonicalJSON must not include trailing newline: %q", canonStr)
	}
	if !strings.Contains(canonStr, `"sources":[]`) || !strings.Contains(canonStr, `"owner_keys":[]`) {
		t.Fatalf("Manifest.MarshalCanonicalJSON must normalize nil slices to []: %s", canonStr)
	}
	if !strings.Contains(canonStr, `"https://hub.example/?x=1&y=<tag>"`) ||
		strings.Contains(canonStr, `\u003c`) ||
		strings.Contains(canonStr, `\u003e`) ||
		strings.Contains(canonStr, `\u0026`) {
		t.Fatalf("Manifest.MarshalCanonicalJSON escaped HTML chars: %s", canonStr)
	}
	// Standard json.Marshal also normalizes nil Sources/OwnerKeys to [] (not null).
	stdBytes, err := json.Marshal(nilSliceManifest)
	if err != nil {
		t.Fatalf("json.Marshal(Manifest): %v", err)
	}
	if !strings.Contains(string(stdBytes), `"sources":[]`) || !strings.Contains(string(stdBytes), `"owner_keys":[]`) {
		t.Fatalf("json.Marshal(Manifest) must normalize nil slices to []: %s", stdBytes)
	}

	if got, ok := WithoutCredentials("https://user:pass@github.com/o/r.git"); ok || got != "" {
		t.Fatalf("expected credential drop, got %v %q", ok, got)
	}
	if got, ok := WithoutCredentials("https://token@github.com/o/r.git"); !ok || got != "https://github.com/o/r.git" {
		t.Fatalf("expected user-only strip on https, got %v %q", ok, got)
	}
	if got, ok := WithoutCredentials("ssh://git@github.com/o/r.git"); !ok || got != "ssh://git@github.com/o/r.git" {
		t.Fatalf("expected ssh user preserved, got %v %q", ok, got)
	}
	for _, r := range []string{"git@github.com:Org/Repo.git", "ssh://git@github.com/Org/Repo", "https://GITHUB.COM/Org/Repo/"} {
		if got := RemoteKey(r); got != "github.com/Org/Repo" {
			t.Errorf("RemoteKey(%q) = %q", r, got)
		}
	}
	if got := CheckCode([]byte{0x4f, 0x2a, 0x9c, 0x1b, 0xff}); got != "4F2A 9C1B" {
		t.Fatalf("CheckCode = %q", got)
	}
}

func TestDistributionScriptPathsRedactionAndProblems(t *testing.T) {
	for _, yes := range []string{"scripts/run.txt", "Scripts/foo", "BIN/tool", "run.sh", "tool.PY", "run.mjs"} {
		if !IsScriptPath(yes) {
			t.Errorf("expected IsScriptPath(%q) = true", yes)
		}
	}
	for _, no := range []string{"SKILL.md", "references/guide.md", "notes/scripts-guide.md"} {
		if IsScriptPath(no) {
			t.Errorf("expected IsScriptPath(%q) = false", no)
		}
	}

	cmd := "TOKEN=ghp_0123456789abcdefABCDEF0123456789abcd curl -H 'Authorization: Bearer mysecretvalue12345' https://api.example.com"
	if !CommandHoldsSecret(cmd) {
		t.Fatalf("expected CommandHoldsSecret = true")
	}
	redacted := RedactHookCommand(cmd)
	if strings.Contains(redacted, "ghp_0123") || !strings.Contains(redacted, secret.Hidden) {
		t.Fatalf("unexpected RedactHookCommand: %q", redacted)
	}

	ru := RedactMCPURL("https://user:pass@mcp.example.com/v1?token=secret#frag")
	if ru.URL == nil || *ru.URL != "https://mcp.example.com/v1" || !ru.HadSecret || !ru.HadQuery {
		t.Fatalf("unexpected RedactMCPURL: %+v", ru)
	}

	raw := `[{"kind":"disk-full","text":"a","bytes":3},{"kind":"hub-unreachable","cause":"carrier-pigeon","text":"b"},{"kind":"notes-to-bring-in","count":-1,"folders":1,"text":"c"},{"text":"no kind"}]`
	var lp LenientProblems
	if err := json.Unmarshal([]byte(raw), &lp); err != nil {
		t.Fatalf("LenientProblems unmarshal: %v", err)
	}
	if len(lp) != 2 {
		t.Fatalf("expected 2 valid problems, got %+v", lp)
	}
	if _, ok := lp[0].Kind.(ProblemOther); !ok {
		t.Fatalf("expected ProblemOther, got %T", lp[0].Kind)
	}
	if hu, ok := lp[1].Kind.(ProblemHubUnreachable); !ok || hu.Cause != NetErrOther {
		t.Fatalf("expected ProblemHubUnreachable{Other}, got %+v", lp[1].Kind)
	}

	if !IsBenignRequiresSkip("skill tidy skipped here: requires xcodebuild") {
		t.Fatalf("expected benign skill requires skip")
	}
	if !IsBenignRequiresSkip("MCP server local-db isn't set up on this machine: a path it requires is missing") {
		t.Fatalf("expected benign MCP requires skip")
	}
	if IsBenignRequiresSkip("skill tidy skipped: permission denied") {
		t.Fatalf("unexpected benign requires skip")
	}

	rep := Report{
		Release: u64Ptr(5),
		At:      1_700_000_000,
		CookieDomainsDiscovered: []cookies.DiscoveredCookieDomain{{
			Domain:   "example.com",
			Browsers: []cookies.Browser{cookies.BrowserChrome},
		}},
		AgentsDiscovered: []agents.DiscoveredAgent{{
			Provider:      agents.ProviderOpenBot,
			ExternalID:    "ag-1",
			DisplayName:   "Alfred",
			SuggestedSlug: "alfred",
			NotesCount:    4,
			RoutinesCount: 2,
			MCPCount:      1,
			CanPush:       false,
		}},
	}
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("marshal Report: %v", err)
	}
	var repBack Report
	if err := json.Unmarshal(b, &repBack); err != nil {
		t.Fatalf("unmarshal Report: %v", err)
	}
	if repBack.Release == nil || *repBack.Release != 5 || len(repBack.CookieDomainsDiscovered) != 1 || len(repBack.AgentsDiscovered) != 1 {
		t.Fatalf("unexpected Report round-trip: %+v", repBack)
	}
	if repBack.AgentsDiscovered[0].SuggestedSlug != "alfred" || repBack.AgentsDiscovered[0].NotesCount != 4 {
		t.Fatalf("unexpected AgentsDiscovered round-trip: %+v", repBack.AgentsDiscovered[0])
	}
}

func TestMachineStatusAndLed(t *testing.T) {
	if DisplayHost("https://hub.example.com:8443/path") != "hub.example.com" {
		t.Fatalf("DisplayHost mismatch: %q", DisplayHost("https://hub.example.com:8443/path"))
	}
	if !IsFault("Failed to write settings.json") || IsFault("skill tidy skipped: needs os darwin") {
		t.Fatalf("IsFault mismatch")
	}

	if got := ComputeLed(true, false, nil, u64Ptr(3), false); got != LedSynced {
		t.Fatalf("expected LedSynced, got %v", got)
	}
	if got := Headline(LedSynced, u64Ptr(3)); !strings.Contains(got, "3") {
		t.Fatalf("unexpected Headline: %q", got)
	}
	if got := Tooltip("Synced", strPtr("box"), strPtr("hub.example.com")); !strings.Contains(got, "box") {
		t.Fatalf("unexpected Tooltip: %q", got)
	}
	if got := ComputeLed(false, false, nil, nil, false); got != LedNotPaired {
		t.Fatalf("expected LedNotPaired when unpaired, got %v", got)
	}
	faultProbs := BuildProblems(nil, nil, []string{"Disk full"})
	if got := ComputeLed(true, false, faultProbs, u64Ptr(3), false); got != LedAttention {
		t.Fatalf("expected LedAttention with fault, got %v", got)
	}

	// MachineStatus JSON round-trip.
	ms := MachineStatus{
		Paired:        true,
		MachineName:   strPtr("box"),
		AppliedUpdate: u64Ptr(3),
		Led:           LedSynced,
		Headline:      Headline(LedSynced, u64Ptr(3)),
	}
	b, err := json.Marshal(ms)
	if err != nil {
		t.Fatalf("marshal MachineStatus: %v", err)
	}
	var msBack MachineStatus
	if err := json.Unmarshal(b, &msBack); err != nil {
		t.Fatalf("unmarshal MachineStatus: %v", err)
	}
	if !msBack.Paired || msBack.Led != LedSynced {
		t.Fatalf("unexpected MachineStatus round-trip: %+v", msBack)
	}
}

func TestReportUnmarshalAgentsDiscoveredSanitizationAndForwardCompat(t *testing.T) {
	fakeTok := "ghp_" + "0123456789abcdefghij" + "1234567890"
	fakeKey := "sk_" + "live_" + "0123456789abcdefghij" + "123456"

	// 1. Unknown providers are silently dropped, secrets scrubbed, control chars stripped, invalid slugs re-derived.
	raw := `{
		"release": 9,
		"at": 1700000123,
		"harnesses": [],
		"problems": [],
		"agents_discovered": [
			{"provider": "future-agent-v9", "display_name": "Future", "notes_count": "not-an-int"},
			{
				"provider": "openbot",
				"external_id": "ag-1",
				"display_name": "Alfred\u0000\nOps\tBot",
				"suggested_slug": "INVALID_SLUG\n",
				"role": "Bearer ` + fakeTok + `",
				"machine": "box-1\r\n",
				"endpoint": "https://user:pass@bad.example.com",
				"notes_count": -4,
				"skills_count": 3
			},
			{
				"provider": "grokbot",
				"external_id": "` + fakeKey + `",
				"display_name": "` + fakeTok + `",
				"suggested_slug": "` + fakeTok + `",
				"role": "Code\u001b[31m reviewer\nfast"
			}
		]
	}`

	var rep Report
	if err := json.Unmarshal([]byte(raw), &rep); err != nil {
		t.Fatalf("Report.UnmarshalJSON failed with unknown provider / dirty fields: %v", err)
	}
	if len(rep.AgentsDiscovered) != 2 {
		t.Fatalf("expected 2 sanitized discovered agents, got %d: %+v", len(rep.AgentsDiscovered), rep.AgentsDiscovered)
	}
	for _, a := range rep.AgentsDiscovered {
		combined := a.DisplayName + a.Role + a.ExternalID + a.Machine + a.Endpoint + string(a.SuggestedSlug)
		if strings.Contains(combined, fakeTok) || strings.Contains(combined, fakeKey) || strings.Contains(combined, "user:pass") {
			t.Fatalf("secret leaked into decoded Report.AgentsDiscovered: %+v", a)
		}
		if strings.ContainsAny(combined, "\x00\r\n\t\x1b") {
			t.Fatalf("control character remained in decoded Report.AgentsDiscovered: %+v", a)
		}
		if _, err := kernel.NewSlug(string(a.SuggestedSlug)); err != nil {
			t.Fatalf("invalid SuggestedSlug %q after Report.UnmarshalJSON: %v", a.SuggestedSlug, err)
		}
	}

	grok := rep.AgentsDiscovered[0]
	ob := rep.AgentsDiscovered[1]
	if grok.Provider != agents.ProviderGrokBot || grok.ExternalID != "" || grok.DisplayName != "GrokBot" {
		t.Fatalf("unexpected sanitized grokbot entry: %+v", grok)
	}
	if ob.Provider != agents.ProviderOpenBot || ob.DisplayName != "Alfred Ops Bot" || ob.Machine != "box-1" || ob.Role != "" || ob.Endpoint != "" || ob.NotesCount != 0 || ob.SkillsCount != 3 {
		t.Fatalf("unexpected sanitized openbot entry: %+v", ob)
	}

	// 2. More than MaxDiscoveredAgentsPerMachine (32) entries are capped at 32.
	var items []string
	for i := range agents.MaxDiscoveredAgentsPerMachine + 12 {
		items = append(items, `{"provider":"openbot","external_id":"ag-`+strconv.Itoa(i)+`","display_name":"Agent `+strconv.Itoa(i)+`","suggested_slug":"agent-`+strconv.Itoa(i)+`"}`)
	}
	manyRaw := `{"release":1,"at":1700000123,"harnesses":[],"problems":[],"agents_discovered":[` + strings.Join(items, ",") + `]}`
	var repMany Report
	if err := json.Unmarshal([]byte(manyRaw), &repMany); err != nil {
		t.Fatalf("Report.UnmarshalJSON (>32 entries): %v", err)
	}
	if len(repMany.AgentsDiscovered) != agents.MaxDiscoveredAgentsPerMachine {
		t.Fatalf("len(AgentsDiscovered) = %d, want cap %d", len(repMany.AgentsDiscovered), agents.MaxDiscoveredAgentsPerMachine)
	}
}

func TestRetiredSubagentsCompat(t *testing.T) {
	// 1. Keep.UnmarshalJSON silently drops legacy subagent:* and agent:* entries while keeping valid ones.
	var keep Keep
	if err := json.Unmarshal([]byte(`{"items":["subagent:~/.claude/agents/a.md","agent:~/.codex/agents/b.toml","skill:~/.claude/skills/keep-me"]}`), &keep); err != nil {
		t.Fatalf("Keep.UnmarshalJSON: %v", err)
	}
	if len(keep.Items) != 1 || keep.Items[0] != "skill:~/.claude/skills/keep-me" {
		t.Fatalf("Keep.Items = %v, want only skill:~/.claude/skills/keep-me", keep.Items)
	}

	// 2. ProposalKind.UnmarshalJSON rejects retired "subagent".
	var kind ProposalKind
	if err := json.Unmarshal([]byte(`"subagent"`), &kind); err == nil {
		t.Fatalf("ProposalKind.UnmarshalJSON accepted retired kind %q", kind)
	}

	// 3. Report.UnmarshalJSON silently ignores legacy agents_from_mixtape and subagents_outside.
	legacyReport := `{
		"release": 4,
		"at": 1700000123,
		"harnesses": [{
			"kind": "claude-code",
			"present": true,
			"skills_from_mixtape": 2,
			"skills_outside": 0,
			"broken": 0,
			"instructions": "linked",
			"agents_from_mixtape": 3,
			"subagents_outside": [{"key":"subagent:~/.claude/agents/r.md","name":"r","shown":"~/.claude/agents/r.md"}]
		}],
		"problems": []
	}`
	var rep Report
	if err := json.Unmarshal([]byte(legacyReport), &rep); err != nil {
		t.Fatalf("Report.UnmarshalJSON with legacy subagent fields: %v", err)
	}
	if len(rep.Harnesses) != 1 || rep.Harnesses[0].SkillsFromMixtape != 2 {
		t.Fatalf("unexpected decoded report: %+v", rep.Harnesses)
	}
	reEncoded, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	if strings.Contains(string(reEncoded), "subagents_outside") || strings.Contains(string(reEncoded), "agents_from_mixtape") {
		t.Fatalf("re-encoded report leaked retired subagent fields: %s", string(reEncoded))
	}
}
