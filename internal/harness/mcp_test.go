package harness

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func mcpTestEntry(name, command string, args []string, env [][2]string) MCPEntry {
	return MCPEntry{
		Name:    MustSlug(name),
		Command: command,
		Args:    args,
		Env:     stringsMap(env),
	}
}

func wantedMCPServers() []MCPEntry {
	return []MCPEntry{
		mcpTestEntry("cua-driver", "/home/u/.local/bin/cua-driver", []string{"mcp"}, [][2]string{{"CUA_TELEMETRY_ENABLED", "0"}}),
		mcpTestEntry("github", "/opt/mixtape/github-mcp", nil, nil),
		mcpTestEntry("notes", "notes-mcp", []string{"--root", "/home/u/notes"}, nil),
	}
}

func knownOfMCP(servers []MCPEntry) Known {
	k := make(Known, len(servers))
	for _, s := range servers {
		k[s.Name.String()] = stringSet(Fingerprint(s))
	}
	return k
}

type mcpGoldenCase struct {
	kind   Kind
	before string
	after  string
}

var mcpGoldenCases = []mcpGoldenCase{
	{HarnessCodex, "mcp/codex/config.before.toml", "mcp/codex/config.after.toml"},
	{HarnessOpenCode, "mcp/opencode/opencode.before.jsonc", "mcp/opencode/opencode.after.jsonc"},
	{HarnessPi, "mcp/pi/mcp.before.json", "mcp/pi/mcp.after.json"},
	{HarnessAntigravity, "mcp/antigravity/mcp_config.before.json", "mcp/antigravity/mcp_config.after.json"},
}

func TestMCPGoldenLifecycle(t *testing.T) {
	want := wantedMCPServers()
	for _, tc := range mcpGoldenCases {
		before := readFixtureBytes(t, tc.before)
		out, err := RenderMCP(tc.kind, before, want, nil)
		if err != nil {
			t.Fatalf("%v render err: %v", tc.kind, err)
		}
		if !slices.Equal(out.HandMade, []string{"github"}) {
			t.Fatalf("%v hand_made = %v", tc.kind, out.HandMade)
		}
		got := requireWrite(t, out.Change)
		assertGolden(t, tc.after, got)
		if gotM := ManagedServers(tc.kind, got); !slices.Equal(gotM, []string{"cua-driver", "notes"}) {
			t.Fatalf("%v managed = %v", tc.kind, gotM)
		}

		// Idempotent and full restore.
		after := readFixtureBytes(t, tc.after)
		again, err := RenderMCP(tc.kind, after, want, nil)
		if err != nil || again.Change.Kind != ChangeUnchanged {
			t.Fatalf("%v idempotent: ch=%v err=%v", tc.kind, again.Change.Kind, err)
		}
		back, err := RenderMCP(tc.kind, after, nil, nil)
		if err != nil {
			t.Fatalf("%v restore err: %v", tc.kind, err)
		}
		backBytes := requireWrite(t, back.Change)
		if !bytes.Equal(backBytes, before) {
			t.Fatalf("%v restore mismatch:\n--- WANT ---\n%s\n--- GOT ---\n%s", tc.kind, string(before), string(backBytes))
		}

		// Removing one server leaves the others.
		var keep []MCPEntry
		for _, s := range want {
			if s.Name.String() != "notes" {
				keep = append(keep, s)
			}
		}
		rmOne, err := RenderMCP(tc.kind, after, keep, nil)
		if err != nil {
			t.Fatalf("%v remove one err: %v", tc.kind, err)
		}
		rmOneBytes := requireWrite(t, rmOne.Change)
		if gotM := ManagedServers(tc.kind, rmOneBytes); !slices.Equal(gotM, []string{"cua-driver"}) {
			t.Fatalf("%v remove one managed = %v", tc.kind, gotM)
		}
		if !strings.Contains(string(rmOneBytes), "github-mcp") || strings.Contains(string(rmOneBytes), "notes-mcp") {
			t.Fatalf("%v remove one content:\n%s", tc.kind, string(rmOneBytes))
		}

		// Changed server updated in place.
		changed := slices.Clone(want)
		changed[0].Args = []string{"mcp", "--quiet"}
		upd, err := RenderMCP(tc.kind, after, changed, nil)
		if err != nil {
			t.Fatalf("%v update err: %v", tc.kind, err)
		}
		updBytes := requireWrite(t, upd.Change)
		if !strings.Contains(string(updBytes), "--quiet") {
			t.Fatalf("%v missing --quiet", tc.kind)
		}
		wantOrder := []string{"cua-driver", "notes"}
		if tc.kind == HarnessOpenCode {
			wantOrder = []string{"notes", "cua-driver"}
		}
		if gotM := ManagedServers(tc.kind, updBytes); !slices.Equal(gotM, wantOrder) {
			t.Fatalf("%v update order = %v, want %v", tc.kind, gotM, wantOrder)
		}
		if idle, errI := RenderMCP(tc.kind, updBytes, changed, nil); errI != nil || idle.Change.Kind != ChangeUnchanged {
			t.Fatalf("%v update not idempotent", tc.kind)
		}
		if tc.kind != HarnessOpenCode {
			rev, errRev := RenderMCP(tc.kind, updBytes, want, nil)
			if errRev != nil {
				t.Fatalf("%v revert err: %v", tc.kind, errRev)
			}
			if !bytes.Equal(requireWrite(t, rev.Change), after) {
				t.Fatalf("%v revert mismatch:\n%s", tc.kind, string(rev.Change.Bytes))
			}
		}

		// Broken definition in leave stays untouched.
		kept, err := RenderMCP(tc.kind, after, keep, stringSet("notes"))
		if err != nil || kept.Change.Kind != ChangeUnchanged {
			t.Fatalf("%v leave failed: ch=%v err=%v", tc.kind, kept.Change.Kind, err)
		}
	}
}

func TestMCPMissingEmptyAndNewOpenCode(t *testing.T) {
	one := []MCPEntry{mcpTestEntry("notes", "notes-mcp", nil, nil)}
	for _, kind := range []Kind{HarnessCodex, HarnessOpenCode, HarnessPi, HarnessAntigravity} {
		out, err := RenderMCP(kind, nil, nil, nil)
		if err != nil || out.Change.Kind != ChangeUnchanged {
			t.Fatalf("%v empty: ch=%v err=%v", kind, out.Change.Kind, err)
		}
		madeOut, err := RenderMCP(kind, nil, one, nil)
		if err != nil {
			t.Fatalf("%v create err: %v", kind, err)
		}
		made := requireWrite(t, madeOut.Change)
		if !slices.Equal(ManagedServers(kind, made), []string{"notes"}) {
			t.Fatalf("%v managed = %v", kind, ManagedServers(kind, made))
		}
		fromEmpty, err := RenderMCP(kind, []byte(""), one, nil)
		if err != nil {
			t.Fatalf("%v from empty err: %v", kind, err)
		}
		if !bytes.Equal(requireWrite(t, fromEmpty.Change), made) {
			t.Fatalf("%v from empty differed", kind)
		}
		if idle, errI := RenderMCP(kind, made, one, nil); errI != nil || idle.Change.Kind != ChangeUnchanged {
			t.Fatalf("%v create not idempotent", kind)
		}
		emptied, err := RenderMCP(kind, made, nil, nil)
		if err != nil {
			t.Fatalf("%v empty err: %v", kind, err)
		}
		if kind == HarnessOpenCode || kind == HarnessCodex {
			if emptied.Change.Kind != ChangeRemove {
				t.Fatalf("%v expected Remove, got %v", kind, emptied.Change.Kind)
			}
		} else {
			if string(requireWrite(t, emptied.Change)) != "{}\n" {
				t.Fatalf("%v expected {}\n, got %q", kind, string(emptied.Change.Bytes))
			}
		}
	}
	if out, err := RenderMCP(HarnessAntigravity, []byte(""), nil, nil); err != nil || out.Change.Kind != ChangeUnchanged {
		t.Fatalf("antigravity 0-byte file: %v %v", out.Change.Kind, err)
	}

	ocOut, err := RenderMCP(HarnessOpenCode, nil, []MCPEntry{mcpTestEntry("notes", "n", []string{"a"}, [][2]string{{"K", "v"}})}, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantOC := "// Mixtape made this file for the OpenCode settings it manages, and deletes it once nothing else is in it.\n{\n  \"$schema\": \"https://opencode.ai/config.json\",\n  \"mcp\": {\n    \"notes\": {\"type\":\"local\",\"command\":[\"n\",\"a\"],\"environment\":{\"K\":\"v\"},\"enabled\":true} // mixtape:notes\n  }\n}\n"
	if string(requireWrite(t, ocOut.Change)) != wantOC {
		t.Fatalf("new opencode mismatch:\nGOT:\n%s\nWANT:\n%s", string(ocOut.Change.Bytes), wantOC)
	}
}

func TestMCPUnmarkedBadShapesAndNoSecretLeakInErrors(t *testing.T) {
	codex := []byte("[mcp_servers.notes] # mixtape:other\ncommand = \"x\"\n")
	if out, err := RenderMCP(HarnessCodex, codex, nil, nil); err != nil || out.Change.Kind != ChangeUnchanged {
		t.Fatalf("codex unmarked: %v %v", out.Change.Kind, err)
	}
	pi := []byte(`{"mcpServers":{"notes":{"command":"x"}},"mixtape:mcpServers":["gone"]}`)
	out, err := RenderMCP(HarnessPi, pi, []MCPEntry{mcpTestEntry("notes", "y", nil, nil)}, nil)
	if err != nil || !slices.Equal(out.HandMade, []string{"notes"}) {
		t.Fatalf("pi unmarked: %+v %v", out, err)
	}
	got := string(requireWrite(t, out.Change))
	if strings.Contains(got, "mixtape:mcpServers") || !strings.Contains(got, `"x"`) {
		t.Fatalf("pi unmarked output:\n%s", got)
	}

	badShapes := []struct {
		name  string
		kind  Kind
		bytes []byte
	}{
		{"codex_non_table", HarnessCodex, []byte("mcp_servers = 3\n")},
		{"pi_array_servers", HarnessPi, []byte(`{"mcpServers": []}`)},
		{"antigravity_array_root", HarnessAntigravity, []byte("[]")},
		{"opencode_scalar_mcp", HarnessOpenCode, []byte(`{"mcp": 1}`)},
		{"pi_invalid_json", HarnessPi, []byte("{nope")},
		{"t3_array_root", HarnessT3, []byte("[]")},
		{"t3_array_servers", HarnessT3, []byte(`{"mcpServers": []}`)},
	}
	for _, tc := range badShapes {
		if _, err := RenderMCPKnown(tc.kind, tc.bytes, nil, nil, nil); err == nil {
			t.Fatalf("case %s expected error", tc.name)
		}
	}

	// Broken files report place, never secret content.
	fake := "ghp_000000000000000000000000000000000000"
	tomlBad := fmt.Sprintf("[mcp_servers.x]\nbearer_token = %s\n", fake)
	_, errT := RenderMCP(HarnessCodex, []byte(tomlBad), nil, nil)
	if errT == nil || !strings.HasPrefix(errT.Error(), "the file isn't valid TOML at line 2") || strings.Contains(errT.Error(), fake) {
		t.Fatalf("codex broken err: %v", errT)
	}
	jsonBad := fmt.Sprintf(`{"mcpServers": {"x": %s}}`, fake)
	for _, kind := range []Kind{HarnessPi, HarnessAntigravity} {
		_, errJ := RenderMCP(kind, []byte(jsonBad), nil, nil)
		if errJ == nil || !strings.HasPrefix(errJ.Error(), "the file isn't valid JSON at line 1") || strings.Contains(errJ.Error(), fake) {
			t.Fatalf("%v broken err: %v", kind, errJ)
		}
	}
	_, errOC := RenderMCP(HarnessOpenCode, []byte(jsonBad), nil, nil)
	if errOC == nil || strings.Contains(errOC.Error(), fake) {
		t.Fatalf("opencode broken err: %v", errOC)
	}
}

func TestMCPClaudePluginAndCodexKnownAndBuiltin(t *testing.T) {
	servers := wantedMCPServers()
	p, err := RenderClaudePlugin(nil, nil, servers)
	if err != nil || p.Kind != ClaudePluginWrite || p.Manifest == nil || p.Servers == nil {
		t.Fatalf("claude plugin create: %+v %v", p, err)
	}
	if !IsMixtapePlugin(p.Manifest) {
		t.Fatalf("expected IsMixtapePlugin")
	}
	wantMan := "{\n  \"name\": \"mixtape-mcp\",\n  \"description\": \"MCP servers from Mixtape\",\n  \"version\": \"1.0.0\"\n}\n"
	if string(p.Manifest) != wantMan {
		t.Fatalf("manifest mismatch:\n%s", string(p.Manifest))
	}
	mcpVal := mustParseJSON(t, p.Servers)
	mcpObj, _ := mcpVal.AsObject()
	ms, _ := mcpObj.Get("mcpServers").AsObject()
	wantCua := mustParseJSON(t, []byte(`{"type":"stdio","command":"/home/u/.local/bin/cua-driver","args":["mcp"],"env":{"CUA_TELEMETRY_ENABLED":"0"}}`))
	if !ms.Get("cua-driver").Equal(wantCua) {
		t.Fatalf("cua-driver mismatch:\n%s", ms.Get("cua-driver").EncodePretty())
	}
	if idle, errI := RenderClaudePlugin(p.Manifest, p.Servers, servers); errI != nil || idle.Kind != ClaudePluginUnchanged {
		t.Fatalf("claude plugin not idempotent")
	}
	if !slices.Equal(ManagedServers(HarnessClaudeCode, p.Servers), []string{"cua-driver", "github", "notes"}) {
		t.Fatalf("claude managed mismatch")
	}
	p2, err := RenderClaudePlugin(p.Manifest, p.Servers, servers[:1])
	if err != nil || p2.Kind != ClaudePluginWrite || !strings.Contains(string(p2.Manifest), `"2.0.0"`) {
		t.Fatalf("version bump failed: %+v %v", p2, err)
	}
	if rm, errR := RenderClaudePlugin(p.Manifest, p.Servers, nil); errR != nil || rm.Kind != ClaudePluginRemove {
		t.Fatalf("remove failed: %+v %v", rm, errR)
	}
	if noop, errN := RenderClaudePlugin(nil, nil, nil); errN != nil || noop.Kind != ClaudePluginUnchanged {
		t.Fatalf("empty noop failed")
	}
	if IsMixtapePlugin([]byte(`{"name":"mixtape-mcp"}`)) || IsMixtapePlugin([]byte("nope")) {
		t.Fatalf("unexpected IsMixtapePlugin true")
	}

	// Hand-made servers elsewhere.
	claudeJSON := []byte(`{"numStartups": 3, "mcpServers": {"github": {"command": "x"}}, "projects": {"/p": {"mcpServers": {"local": {}}}}}`)
	if got := ClaudeUserServers(claudeJSON); !stringSetsEqual(got, stringSet("github")) {
		t.Fatalf("ClaudeUserServers = %v", got)
	}
	if len(ClaudeUserServers([]byte("not json"))) != 0 {
		t.Fatalf("invalid claude json should be empty")
	}
	if got := OpenCodeServers([]byte("{\n  // mine\n  \"mcp\": {\"github\": {\"type\": \"local\"}},\n}\n")); !slices.Equal(got, []string{"github"}) {
		t.Fatalf("OpenCodeServers = %v", got)
	}

	// Codex rewritten file drops marks and Mixtape still recognizes via Known.
	notes := mcpTestEntry("notes", "notes-mcp", []string{"--root", "/home/u/notes"}, [][2]string{{"LEVEL", "info"}})
	rewritten := "[mcp_servers.notes]\ncommand = \"notes-mcp\"\nargs = [\"--root\", \"/home/u/notes\"]\n\n[mcp_servers.notes.env]\nLEVEL = \"info\"\n\n[mcp_servers.other]\ncommand = \"/bin/true\"\n"
	known := knownOfMCP([]MCPEntry{notes})
	outC, err := RenderMCPKnown(HarnessCodex, []byte(rewritten), []MCPEntry{notes}, nil, known)
	if err != nil || len(outC.HandMade) != 0 {
		t.Fatalf("codex known: %+v %v", outC, err)
	}
	gotC := requireWrite(t, outC.Change)
	if !strings.Contains(string(gotC), "[mcp_servers.notes] # mixtape:notes\n") || !strings.Contains(string(gotC), "[mcp_servers.other]\ncommand = \"/bin/true\"") {
		t.Fatalf("codex restored marks:\n%s", string(gotC))
	}
	if !slices.Equal(ManagedServers(HarnessCodex, gotC), []string{"notes"}) {
		t.Fatalf("codex managed after restore")
	}
	if idle, errI := RenderMCPKnown(HarnessCodex, gotC, []MCPEntry{notes}, nil, known); errI != nil || idle.Change.Kind != ChangeUnchanged {
		t.Fatalf("codex restored not idempotent")
	}
	if without, errW := RenderMCPKnown(HarnessCodex, []byte(rewritten), []MCPEntry{notes}, nil, nil); errW != nil || !slices.Equal(without.HandMade, []string{"notes"}) {
		t.Fatalf("without known should be hand_made")
	}
	disabled := strings.Replace(rewritten, "args = [\"--root\", \"/home/u/notes\"]\n", "args = [\"--root\", \"/home/u/notes\"]\nenabled = false\n", 1)
	if disOut, errD := RenderMCPKnown(HarnessCodex, []byte(disabled), []MCPEntry{notes}, nil, known); errD != nil || !slices.Equal(disOut.HandMade, []string{"notes"}) || disOut.Change.Kind != ChangeUnchanged {
		t.Fatalf("disabled codex entry should be hand_made and unchanged")
	}
	changed := strings.Replace(rewritten, "notes-mcp", "my-notes", 1)
	if chgOut, errCh := RenderMCPKnown(HarnessCodex, []byte(changed), []MCPEntry{notes}, nil, known); errCh != nil || !slices.Equal(chgOut.HandMade, []string{"notes"}) || chgOut.Change.Kind != ChangeUnchanged {
		t.Fatalf("owner-changed codex entry should be hand_made and unchanged")
	}

	// Builtin mixtape entry for Claude, OpenCode, Pi.
	builtin := BuiltinMixtapeMCPEntry(GatewayRef{ // #nosec G101 -- synthetic test file paths, not credentials
		URL:         "https://hub.example/gateway/mixtape",
		TokenFile:   "/home/u/.local/state/mixtape-client/gateway/token",
		AuthFile:    "/home/u/.local/state/mixtape-client/gateway/auth",
		HeadersFile: "/home/u/.local/state/mixtape-client/gateway/headers.json",
	})
	if builtin.Name.String() != "mixtape" {
		t.Fatalf("builtin name = %q", builtin.Name.String())
	}
	cp, err := RenderClaudePlugin(nil, nil, []MCPEntry{builtin})
	if err != nil || cp.Kind != ClaudePluginWrite || !strings.Contains(string(cp.Servers), "https://hub.example/gateway/mixtape") {
		t.Fatalf("builtin claude failed")
	}
	ocB, err := RenderMCP(HarnessOpenCode, nil, []MCPEntry{builtin}, nil)
	if err != nil || !strings.Contains(string(requireWrite(t, ocB.Change)), `"mixtape": {"type":"remote","url":"https://hub.example/gateway/mixtape"`) {
		t.Fatalf("builtin opencode failed: %s", string(ocB.Change.Bytes))
	}
	piB, err := RenderMCP(HarnessPi, nil, []MCPEntry{builtin}, nil)
	if err != nil || !strings.Contains(string(requireWrite(t, piB.Change)), "https://hub.example/gateway/mixtape") {
		t.Fatalf("builtin pi failed")
	}
}

func TestMCPT3GoldenLifecycleAndEdgeCases(t *testing.T) {
	before := readFixtureBytes(t, "mcp/t3/settings.before.json")
	servers := wantedMCPServers()
	out, err := RenderMCPKnown(HarnessT3, before, servers, nil, nil)
	if err != nil || !slices.Equal(out.HandMade, []string{"github"}) {
		t.Fatalf("t3 render: %+v %v", out, err)
	}
	got := requireWrite(t, out.Change)
	assertGolden(t, "mcp/t3/settings.after.json", got)
	if strings.Contains(string(got), "mixtape:mcpServers") {
		t.Fatalf("foreign key found in t3 settings")
	}

	var managed []MCPEntry
	for _, s := range servers {
		if s.Name.String() != "github" {
			managed = append(managed, s)
		}
	}
	known := knownOfMCP(managed)
	if !slices.Equal(ManagedServersKnown(HarnessT3, got, known), []string{"cua-driver", "notes"}) {
		t.Fatalf("t3 managed mismatch")
	}
	if again, errA := RenderMCPKnown(HarnessT3, got, servers, nil, known); errA != nil || again.Change.Kind != ChangeUnchanged || !slices.Equal(again.HandMade, []string{"github"}) {
		t.Fatalf("t3 idempotent failed")
	}

	// Sorted env array update.
	updated := slices.Clone(servers)
	updated[0].Env = map[string]string{
		"CUA_TELEMETRY_ENABLED": "0",
		"AAA_FIRST":             "1",
		"ZZZ_LAST":              "2",
	}
	updOut, err := RenderMCPKnown(HarnessT3, got, updated, nil, known)
	if err != nil {
		t.Fatal(err)
	}
	updObj, _ := mustParseJSON(t, requireWrite(t, updOut.Change)).AsObject()
	ms, _ := updObj.Get("mcpServers").AsObject()
	cua, _ := ms.Get("cua-driver").AsObject()
	tr, _ := cua.Get("transport").AsObject()
	wantEnv := mustParseJSON(t, []byte(`[
		{"name": "AAA_FIRST", "value": "1", "sensitive": false},
		{"name": "CUA_TELEMETRY_ENABLED", "value": "0", "sensitive": false},
		{"name": "ZZZ_LAST", "value": "2", "sensitive": false}
	]`))
	if !tr.Get("env").Equal(wantEnv) {
		t.Fatalf("t3 sorted env mismatch:\n%s", tr.Get("env").EncodePretty())
	}

	// Leave keeps broken server.
	var withoutNotes []MCPEntry
	for _, s := range servers {
		if s.Name.String() != "notes" {
			withoutNotes = append(withoutNotes, s)
		}
	}
	if kept, errK := RenderMCPKnown(HarnessT3, got, withoutNotes, stringSet("notes"), known); errK != nil || kept.Change.Kind != ChangeUnchanged {
		t.Fatalf("t3 leave failed")
	}

	// Full remove restores before.
	back, err := RenderMCPKnown(HarnessT3, got, nil, nil, known)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(requireWrite(t, back.Change), before) {
		t.Fatalf("t3 restore mismatch")
	}

	// Adoption, divergent protection, missing/empty.
	proxy := mcpTestEntry("mixtape", "/home/u/.local/bin/mxtp", []string{"mcp-proxy", "mixtape"}, nil)
	existingBytes := []byte("{\n  \"defaultTheme\": \"mixtape-dark\",\n  \"mcpServers\": {\n    \"mixtape\": {\n      \"enabled\": true,\n      \"transport\": {\n        \"type\": \"stdio\",\n        \"command\": \"/home/u/.local/bin/mxtp\",\n        \"args\": [\n          \"mcp-proxy\",\n          \"mixtape\"\n        ],\n        \"env\": []\n      }\n    }\n  }\n}\n")
	if ad, errAd := RenderMCPKnown(HarnessT3, existingBytes, []MCPEntry{proxy}, nil, nil); errAd != nil || len(ad.HandMade) != 0 || ad.Change.Kind != ChangeUnchanged {
		t.Fatalf("t3 adopt failed: %+v %v", ad, errAd)
	}
	proxyKnown := knownOfMCP([]MCPEntry{proxy})
	disabled := bytes.ReplaceAll(existingBytes, []byte(`"enabled": true`), []byte(`"enabled": false`))
	if dis, errD := RenderMCPKnown(HarnessT3, disabled, []MCPEntry{proxy}, nil, proxyKnown); errD != nil || !slices.Equal(dis.HandMade, []string{"mixtape"}) || dis.Change.Kind != ChangeUnchanged {
		t.Fatalf("t3 disabled protection failed")
	}
	if ch, errC := RenderMCPKnown(HarnessT3, nil, nil, nil, nil); errC != nil || ch.Change.Kind != ChangeUnchanged {
		t.Fatalf("t3 nil empty")
	}
	if ch, errC := RenderMCPKnown(HarnessT3, []byte(""), nil, nil, nil); errC != nil || ch.Change.Kind != ChangeUnchanged {
		t.Fatalf("t3 blank empty")
	}
	createdOut, err := RenderMCPKnown(HarnessT3, nil, []MCPEntry{proxy}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	created := requireWrite(t, createdOut.Change)
	if idle, errI := RenderMCPKnown(HarnessT3, created, []MCPEntry{proxy}, nil, proxyKnown); errI != nil || idle.Change.Kind != ChangeUnchanged {
		t.Fatalf("t3 created idempotent")
	}
	emptiedOut, err := RenderMCPKnown(HarnessT3, created, nil, nil, proxyKnown)
	if err != nil || string(requireWrite(t, emptiedOut.Change)) != "{}\n" {
		t.Fatalf("t3 emptied expected {}\n")
	}

	// Reserialized sensitive:false stays owned and idempotent; 2-key and legacy heal; sensitive/stored protected.
	cuaSrv := mcpTestEntry("cua-driver", "/home/u/.local/bin/cua-driver", []string{"mcp"}, [][2]string{{"CUA_TELEMETRY_ENABLED", "0"}, {"LOG_LEVEL", "warn"}})
	cuaKnown := knownOfMCP([]MCPEntry{cuaSrv})
	mkT3Settings := func(envJSON string) []byte {
		return []byte(fmt.Sprintf(`{
  "defaultTheme": "mixtape-dark",
  "mcpServers": {
    "cua-driver": {
      "enabled": true,
      "transport": {
        "type": "stdio",
        "command": "/home/u/.local/bin/cua-driver",
        "args": ["mcp"],
        "env": %s
      }
    }
  }
}
`, envJSON))
	}
	reserialized := mkT3Settings(`[{"sensitive": false, "value": "0", "name": "CUA_TELEMETRY_ENABLED"}, {"name": "LOG_LEVEL", "value": "warn", "sensitive": false}]`)
	if !slices.Equal(ManagedServersKnown(HarnessT3, reserialized, cuaKnown), []string{"cua-driver"}) {
		t.Fatalf("reserialized not managed")
	}
	if len(OutsideServersKnown(HarnessT3, ".t3/userdata/settings.json", reserialized, cuaKnown)) != 0 {
		t.Fatalf("reserialized appeared in outside")
	}
	if resOut, errR := RenderMCPKnown(HarnessT3, reserialized, []MCPEntry{cuaSrv}, nil, cuaKnown); errR != nil || len(resOut.HandMade) != 0 || resOut.Change.Kind != ChangeUnchanged {
		t.Fatalf("reserialized not unchanged: %+v %v", resOut, errR)
	}

	canonicalEnv := mustParseJSON(t, []byte(`[{"name":"CUA_TELEMETRY_ENABLED","value":"0","sensitive":false},{"name":"LOG_LEVEL","value":"warn","sensitive":false}]`))
	assertHeals := func(input []byte, recs []Known) {
		for _, rec := range recs {
			o, errO := RenderMCPKnown(HarnessT3, input, []MCPEntry{cuaSrv}, nil, rec)
			if errO != nil || len(o.HandMade) != 0 {
				t.Fatalf("heal failed: %+v %v", o, errO)
			}
			b := requireWrite(t, o.Change)
			pObj, _ := mustParseJSON(t, b).AsObject()
			pMS, _ := pObj.Get("mcpServers").AsObject()
			pCua, _ := pMS.Get("cua-driver").AsObject()
			pTr, _ := pCua.Get("transport").AsObject()
			if !pTr.Get("env").Equal(canonicalEnv) {
				t.Fatalf("healed env mismatch")
			}
			if idle, errI := RenderMCPKnown(HarnessT3, b, []MCPEntry{cuaSrv}, nil, cuaKnown); errI != nil || idle.Change.Kind != ChangeUnchanged {
				t.Fatalf("healed not idempotent")
			}
		}
	}
	handFixed := mkT3Settings(`[{"name":"CUA_TELEMETRY_ENABLED","value":"0"},{"name":"LOG_LEVEL","value":"warn"}]`)
	assertHeals(handFixed, []Known{nil, cuaKnown})

	legacyKey := mkT3Settings(`[{"key":"CUA_TELEMETRY_ENABLED","value":"0"},{"key":"LOG_LEVEL","value":"warn"}]`)
	if !slices.Equal(ManagedServersKnown(HarnessT3, legacyKey, cuaKnown), []string{"cua-driver"}) {
		t.Fatalf("legacy key not managed")
	}
	assertHeals(legacyKey, []Known{cuaKnown})

	protectedCases := []struct {
		name string
		env  string
	}{
		{"sensitive_true", `[{"name":"CUA_TELEMETRY_ENABLED","value":"0","sensitive":true},{"name":"LOG_LEVEL","value":"warn","sensitive":false}]`},
		{"value_redacted", `[{"name":"CUA_TELEMETRY_ENABLED","value":"0","valueRedacted":true},{"name":"LOG_LEVEL","value":"warn","sensitive":false}]`},
		{"stored_redacted", `[{"name":"CUA_TELEMETRY_ENABLED","value":"","sensitive":true,"valueRedacted":true,"storedAs":{"server":"cua-driver","variable":"CUA_TELEMETRY_ENABLED"}},{"name":"LOG_LEVEL","value":"warn","sensitive":false}]`},
		{"stored_plain", `[{"name":"CUA_TELEMETRY_ENABLED","value":"0","storedAs":{"server":"cua-driver","variable":"CUA_TELEMETRY_ENABLED"}},{"name":"LOG_LEVEL","value":"warn","sensitive":false}]`},
		{"extra_field", `[{"name":"CUA_TELEMETRY_ENABLED","value":"0","extra":"custom"},{"name":"LOG_LEVEL","value":"warn","sensitive":false}]`},
		{"legacy_key_with_extra", `[{"key":"CUA_TELEMETRY_ENABLED","value":"0","sensitive":false},{"key":"LOG_LEVEL","value":"warn"}]`},
	}
	for _, tc := range protectedCases {
		custom := mkT3Settings(tc.env)
		if len(ManagedServersKnown(HarnessT3, custom, cuaKnown)) != 0 {
			t.Fatalf("case %s should not be managed", tc.name)
		}
		if kOut, errK := RenderMCPKnown(HarnessT3, custom, []MCPEntry{cuaSrv}, nil, cuaKnown); errK != nil || !slices.Equal(kOut.HandMade, []string{"cua-driver"}) || kOut.Change.Kind != ChangeUnchanged {
			t.Fatalf("case %s should be hand_made and unchanged", tc.name)
		}
		if rOut, errR := RenderMCPKnown(HarnessT3, custom, nil, nil, cuaKnown); errR != nil || rOut.Change.Kind != ChangeUnchanged {
			t.Fatalf("case %s should not be removed", tc.name)
		}
	}
}

func TestMCPClaudeDesktopAndOutsideUnitSuites(t *testing.T) {
	// Claude Desktop unit suite.
	current := []byte(`{
  "preferences": { "quickEntryShortcut": "off" },
  "mcpServers": {
    "user-sqlite": {
      "command": "/usr/local/bin/sqlite-mcp",
      "args": ["--db", "/tmp/a.db"]
    }
  }
}`)
	mixtape := mcpTestEntry("mixtape", "/Users/u/.local/bin/mxtp", []string{"mcp-stdio"}, nil)
	local := mcpTestEntry("notes", "/Users/u/.local/bin/notes-mcp", []string{"--stdio"}, [][2]string{{"LOG_LEVEL", "info"}})
	out, err := RenderMCPKnown(HarnessClaudeDesktop, current, []MCPEntry{mixtape, local}, nil, nil)
	if err != nil || len(out.HandMade) != 0 {
		t.Fatalf("claude desktop render: %+v %v", out, err)
	}
	written := requireWrite(t, out.Change)
	docObj, _ := mustParseJSON(t, written).AsObject()
	if docObj.Has("mixtape:mcpServers") {
		t.Fatalf("foreign key in claude desktop config")
	}
	known := knownOfMCP([]MCPEntry{mixtape, local})
	if !slices.Equal(ManagedServersKnown(HarnessClaudeDesktop, written, known), []string{"mixtape", "notes"}) {
		t.Fatalf("claude desktop managed mismatch")
	}
	if again, errA := RenderMCPKnown(HarnessClaudeDesktop, written, []MCPEntry{mixtape, local}, nil, known); errA != nil || again.Change.Kind != ChangeUnchanged {
		t.Fatalf("claude desktop idempotent failed")
	}
	rmOut, err := RenderMCPKnown(HarnessClaudeDesktop, written, []MCPEntry{mixtape}, nil, known)
	if err != nil {
		t.Fatal(err)
	}
	rmObj, _ := mustParseJSON(t, requireWrite(t, rmOut.Change)).AsObject()
	rmMS, _ := rmObj.Get("mcpServers").AsObject()
	if rmMS.Has("notes") || !rmMS.Has("mixtape") || !rmMS.Has("user-sqlite") {
		t.Fatalf("claude desktop remove unexpected")
	}

	conflictCur := []byte(`{"mcpServers":{"mixtape":{"command":"/Users/u/.local/bin/mxtp","args":["mcp-stdio"]},"notes":{"command":"/custom/notes","args":[]}}}`)
	cOut, err := RenderMCPKnown(HarnessClaudeDesktop, conflictCur, []MCPEntry{mixtape, mcpTestEntry("notes", "/other/notes", []string{"--mcp"}, nil)}, nil, nil)
	if err != nil || !slices.Equal(cOut.HandMade, []string{"notes"}) || cOut.Change.Kind != ChangeUnchanged {
		t.Fatalf("claude desktop conflict/adopt: %+v %v", cOut, err)
	}

	// MCP paths in HARNESSES.md.
	doc := mustReadHarnessesDoc(t)
	for _, kind := range AllKinds {
		if p, ok := MCPConfig(kind); ok {
			if strings.HasPrefix(p, "/") || slices.Contains(strings.Split(p, "/"), "..") {
				t.Fatalf("bad mcp path %q", p)
			}
			// Check platform-agnostic path presence (on linux .config/Claude, on darwin Library/...)
			if !strings.Contains(doc, "`"+p+"`") {
				t.Fatalf("HARNESSES.md lacks %q", p)
			}
		}
	}

	// Outside servers tests (claude.json, key-like env name, codex, opencode, pi, amp, t3, claude desktop, cursor, shell-wrapped).
	fake := "ghp_000000000000000000000000000000000000"
	claudeTxt := fmt.Sprintf(`{"numStartups": 1, "mcpServers": {
  "browser": {"type": "stdio", "command": "npx", "args": ["@playwright/mcp"], "env": {"LEVEL": "info"}},
  "github": {"command": "gh-mcp", "env": {"GITHUB_TOKEN": "%s"}},
  "remote": {"type": "http", "url": "https://example.invalid/mcp", "headers": {"Authorization": "Bearer x"}}
}}`, fake)
	gotOut := OutsideServers(HarnessClaudeCode, ".claude.json", []byte(claudeTxt))
	if len(gotOut) != 3 || gotOut[0].Name != "browser" || gotOut[0].KeyHeld || gotOut[0].Shown != "npx @playwright/mcp" || gotOut[0].Env["LEVEL"] != "info" {
		t.Fatalf("outside claude[0]: %+v", gotOut)
	}
	if !gotOut[1].KeyHeld || gotOut[1].Env["GITHUB_TOKEN"] != "" || !gotOut[2].Remote || !gotOut[2].KeyHeld {
		t.Fatalf("outside claude[1..2]: %+v", gotOut)
	}
	if strings.Contains(fmt.Sprintf("%+v", gotOut), fake) {
		t.Fatalf("secret leaked in outside claude")
	}

	keyEnvTxt := fmt.Sprintf(`{"mcpServers": {"x": {"command": "x", "env": {"%s": "1"}}}}`, fake)
	gotKeyEnv := OutsideServers(HarnessClaudeCode, ".claude.json", []byte(keyEnvTxt))
	if len(gotKeyEnv) != 1 || !gotKeyEnv[0].KeyHeld || len(gotKeyEnv[0].Env) != 0 || strings.Contains(fmt.Sprintf("%+v", gotKeyEnv), fake) {
		t.Fatalf("key-like env name leaked: %+v", gotKeyEnv)
	}

	codexTxt := fmt.Sprintf("[mcp_servers.docs]\ncommand = \"docs-mcp\"\nargs = [\"--api-key\", \"%s\"]\n\n[mcp_servers.plain]\ncommand = \"plain\"\n\n[mcp_servers.ours] # mixtape:ours\ncommand = \"x\"\n\n[mcp_servers.web]\nurl = \"https://example.invalid\"\nbearer_token_env_var = \"WEB_TOKEN\"\n", fake)
	gotCodex := OutsideServers(HarnessCodex, ".codex/config.toml", []byte(codexTxt))
	var cNames []string
	for _, f := range gotCodex {
		cNames = append(cNames, f.Name)
	}
	if len(gotCodex) != 3 || !slices.Equal(cNames, []string{"docs", "plain", "web"}) || !gotCodex[0].KeyHeld || gotCodex[0].Shown != "docs-mcp" || gotCodex[1].KeyHeld || !gotCodex[2].Remote || !gotCodex[2].KeyHeld || strings.Contains(fmt.Sprintf("%+v", gotCodex), fake) {
		t.Fatalf("outside codex: %+v", gotCodex)
	}

	ocTxt := "{\n  // mine\n  \"mcp\": {\n    \"docs\": {\"type\": \"local\", \"command\": [\"docs-mcp\", \"--stdio\"]},\n    \"ours\": {\"type\":\"local\",\"command\":[\"x\"],\"enabled\":true}, // mixtape:ours\n  },\n}\n"
	gotOC := OutsideServers(HarnessOpenCode, "opencode.jsonc", []byte(ocTxt))
	if len(gotOC) != 1 || gotOC[0].Command != "docs-mcp" || !slices.Equal(gotOC[0].Args, []string{"--stdio"}) {
		t.Fatalf("outside opencode: %+v", gotOC)
	}
	piBytes := []byte(`{"mcpServers": {"a": {"command": "a"}, "b": {"command": "b"}}, "mixtape:mcpServers": ["b"]}`)
	if len(OutsideServers(HarnessPi, ".pi/agent/mcp.json", piBytes)) != 1 {
		t.Fatalf("outside pi")
	}
	ampBytes := []byte(`{"amp.mcpServers": {"x": {"command": "x", "env": {"API_KEY": "v"}}}}`)
	if gAmp := OutsideServers(HarnessAmp, "settings.json", ampBytes); len(gAmp) != 1 || !gAmp[0].KeyHeld {
		t.Fatalf("outside amp: %+v", gAmp)
	}
	if len(OutsideServers(HarnessPi, "x", []byte("not json"))) != 0 {
		t.Fatalf("invalid json outside")
	}

	// Outside T3.
	t3Txt := fmt.Sprintf(`{
  "defaultTheme": "mixtape-dark",
  "mcpServers": {
    "local": {"enabled": true, "transport": {"type": "stdio", "command": "/usr/bin/node", "args": ["server.js"], "env": [{"name": "NODE_ENV", "value": "production", "sensitive": false}]}},
    "secret-srv": {"enabled": true, "transport": {"type": "stdio", "command": "gh-mcp", "args": [], "env": [{"name": "GITHUB_TOKEN", "value": "%s"}]}},
    "keychain-srv": {"enabled": true, "transport": {"type": "stdio", "command": "custom-mcp", "args": [], "env": [{"name": "CUSTOM_SETTING", "value": "", "sensitive": true, "valueRedacted": true, "storedAs": {"server": "keychain-srv", "variable": "CUSTOM_SETTING"}}]}},
    "disabled-srv": {"enabled": false, "transport": {"type": "stdio", "command": "x", "args": [], "env": []}},
    "http-srv": {"enabled": true, "transport": {"type": "http", "url": "https://example.invalid/mcp"}},
    "managed": {"enabled": true, "transport": {"type": "stdio", "command": "/home/u/.local/bin/mxtp", "args": ["mcp-proxy", "mixtape"], "env": [{"name": "MIXTAPE_ENV", "value": "1", "sensitive": false}]}}
  }
}`, fake)
	t3Managed := mcpTestEntry("managed", "/home/u/.local/bin/mxtp", []string{"mcp-proxy", "mixtape"}, [][2]string{{"MIXTAPE_ENV", "1"}})
	gotT3 := OutsideServersKnown(HarnessT3, ".t3/userdata/settings.json", []byte(t3Txt), knownOfMCP([]MCPEntry{t3Managed}))
	var t3Names []string
	for _, f := range gotT3 {
		t3Names = append(t3Names, f.Name)
	}
	if len(gotT3) != 3 || !slices.Equal(t3Names, []string{"local", "secret-srv", "keychain-srv"}) || gotT3[0].KeyHeld || !gotT3[1].KeyHeld || !gotT3[2].KeyHeld || strings.Contains(fmt.Sprintf("%+v", gotT3), fake) {
		t.Fatalf("outside t3: %+v", gotT3)
	}

	// Outside Claude Desktop.
	cdTxt := fmt.Sprintf(`{"preferences":{"quickEntryShortcut":"off"},"mcpServers":{"mixtape":{"command":"/Users/u/.local/bin/mxtp","args":["mcp-stdio"]},"sqlite":{"command":"sqlite-mcp","args":["--db","a.db"]},"secret-srv":{"command":"gh-mcp","env":{"GITHUB_TOKEN":"%s"}}}}`, fake)
	gotCD := OutsideServersKnown(HarnessClaudeDesktop, ClaudeDesktopMCPConfig, []byte(cdTxt), knownOfMCP([]MCPEntry{mixtape}))
	if len(gotCD) != 2 || gotCD[0].Name != "sqlite" || gotCD[0].KeyHeld || gotCD[1].Name != "secret-srv" || !gotCD[1].KeyHeld || !slices.Equal(gotCD[1].SecretKeys, []string{"GITHUB_TOKEN"}) || strings.Contains(fmt.Sprintf("%+v", gotCD), fake) {
		t.Fatalf("outside claude desktop: %+v", gotCD)
	}

	// Cursor, remote URLs.
	cursorTxt := fmt.Sprintf(`{"mcpServers":{"docs-remote":{"type":"http","url":"https://mcp.example.com/mcp"},"events":{"type":"sse","url":"https://events.example.com/sse"},"secret-remote":{"url":"https://api.example.com/mcp?api_key=%s","headers":{"X-Api-Key":"%s"}}}}`, fake, fake)
	gotCur := OutsideServers(HarnessCursor, ".cursor/mcp.json", []byte(cursorTxt))
	if len(gotCur) != 3 || gotCur[0].Transport != TransportHTTP || gotCur[0].KeyHeld || gotCur[1].Transport != TransportSSE || !gotCur[2].KeyHeld || gotCur[2].URL != "https://api.example.com/mcp" || !slices.Equal(gotCur[2].SecretKeys, []string{"X-Api-Key"}) || strings.Contains(fmt.Sprintf("%+v", gotCur), fake) {
		t.Fatalf("outside cursor: %+v", gotCur)
	}
	gotAgHTTP := OutsideServers(HarnessAntigravity, ".gemini/config/mcp_config.json", []byte(`{"mcpServers":{"gdocs":{"httpUrl":"https://gdocs.example.com/mcp"}}}`))
	if len(gotAgHTTP) != 1 || !gotAgHTTP[0].Remote || gotAgHTTP[0].KeyHeld || gotAgHTTP[0].URL != "https://gdocs.example.com/mcp" {
		t.Fatalf("outside antigravity httpUrl: %+v", gotAgHTTP)
	}

	// Shell-wrapped & multiword secrets.
	wrapTxt := `{"mcpServers":{"wrapped":{"command":"sh","args":["-c","my-mcp --token hunter2pass"]},"multiword":{"command":"gh-mcp --token hunter2pass","args":[]}}}`
	gotWrap := OutsideServers(HarnessClaudeCode, ".claude.json", []byte(wrapTxt))
	if len(gotWrap) != 2 || !gotWrap[0].KeyHeld || gotWrap[0].Shown != "sh" || !gotWrap[1].KeyHeld || gotWrap[1].Shown != "gh-mcp" || strings.Contains(fmt.Sprintf("%+v", gotWrap), "hunter2pass") {
		t.Fatalf("outside wrapped: %+v", gotWrap)
	}
}

func TestCodexTOMLInlineTablesAndDottedKeys(t *testing.T) {
	// 1. Root inline table `mcp_servers = { ... }` and `skills = { ... }` are non-reopenable in TOML 1.0.
	if _, err := RenderMCP(HarnessCodex, []byte("mcp_servers = { foo = { command = \"x\" } }\n"), []MCPEntry{mcpTestEntry("bar", "bar-mcp", nil, nil)}, nil); err == nil {
		t.Fatal("expected shape error when mcp_servers is a root inline table")
	}
	if _, err := RenderSwitches(HarnessCodex, ReachHome, []byte("skills = { config = [] }\n"), []SwitchOff{{Name: "a"}}); err == nil {
		t.Fatal("expected shape error when skills is a root inline table")
	}

	// 2. `[mcp_servers]` child inline tables & dotted keys and root `mcp_servers.<name>.*` dotted keys
	//    are recognized as existing hand-made servers by RenderMCP (never duplicated!) and scanned by OutsideServers.
	fake := "ghp_000000000000000000000000000000000000"
	mixedTOML := fmt.Sprintf(`mcp_servers.rootdot.command = "root-mcp"
mcp_servers.rootdot.args = ["--flag"]
mcp_servers.rootdot.env.API_KEY = "%s"

[mcp_servers]
inline = { command = "inline-mcp", args = ["-v"] }
dotted.command = "dotted-mcp"
dotted.env.MODE = "fast"
`, fake)

	// RenderMCP must report rootdot, inline, and dotted as HandMade without appending duplicate tables.
	renderOut, err := RenderMCP(HarnessCodex, []byte(mixedTOML), []MCPEntry{
		mcpTestEntry("rootdot", "other", nil, nil),
		mcpTestEntry("inline", "other", nil, nil),
		mcpTestEntry("dotted", "other", nil, nil),
		mcpTestEntry("fresh", "fresh-mcp", nil, nil),
	}, nil)
	if err != nil {
		t.Fatalf("RenderMCP mixed TOML: %v", err)
	}
	if !slices.Equal(renderOut.HandMade, []string{"rootdot", "inline", "dotted"}) {
		t.Fatalf("HandMade = %v, want [rootdot inline dotted]", renderOut.HandMade)
	}
	written := string(requireWrite(t, renderOut.Change))
	if !strings.Contains(written, "[mcp_servers.fresh] # mixtape:fresh\n") {
		t.Fatalf("fresh server missing:\n%s", written)
	}
	for _, dup := range []string{"[mcp_servers.rootdot]", "[mcp_servers.inline]", "[mcp_servers.dotted]"} {
		if strings.Contains(written, dup) {
			t.Fatalf("duplicate table %s written:\n%s", dup, written)
		}
	}

	// OutsideServers must discover all 3 and redact rootdot's secret.
	gotOut := OutsideServers(HarnessCodex, ".codex/config.toml", []byte(mixedTOML))
	var names []string
	byName := make(map[string]FoundServer)
	for _, s := range gotOut {
		names = append(names, s.Name)
		byName[s.Name] = s
	}
	if !slices.Equal(names, []string{"rootdot", "inline", "dotted"}) {
		t.Fatalf("OutsideServers mixed TOML names = %v, want [rootdot inline dotted]", names)
	}
	if !byName["rootdot"].KeyHeld || strings.Contains(fmt.Sprintf("%+v", gotOut), fake) {
		t.Fatalf("rootdot secret handling failed: %+v", byName["rootdot"])
	}
	if byName["inline"].Command != "inline-mcp" || !slices.Equal(byName["inline"].Args, []string{"-v"}) {
		t.Fatalf("inline server mismatch: %+v", byName["inline"])
	}
	if byName["dotted"].Command != "dotted-mcp" || byName["dotted"].Env["MODE"] != "fast" {
		t.Fatalf("dotted server mismatch: %+v", byName["dotted"])
	}

	// Root inline table `mcp_servers = { ... }` is still readable by OutsideServers (read-only as_table_like).
	rootInline := `mcp_servers = { alpha = { command = "alpha-mcp", args = ["--stdio"] } }` + "\n"
	gotRootInline := OutsideServers(HarnessGrok, ".grok/config.toml", []byte(rootInline))
	if len(gotRootInline) != 1 || gotRootInline[0].Name != "alpha" || gotRootInline[0].Command != "alpha-mcp" {
		t.Fatalf("OutsideServers root inline table = %+v", gotRootInline)
	}

	// Known fingerprint matches an inline server under [mcp_servers] and removes it when dropped from wanted.
	inlineKnownEntry := mcpTestEntry("inline", "inline-mcp", []string{"-v"}, nil)
	known := knownOfMCP([]MCPEntry{inlineKnownEntry})
	if gotManaged := ManagedServersKnown(HarnessCodex, []byte(mixedTOML), known); !slices.Equal(gotManaged, []string{"inline"}) {
		t.Fatalf("ManagedServersKnown inline = %v, want [inline]", gotManaged)
	}
	if gotAfterKnown := OutsideServersKnown(HarnessCodex, ".codex/config.toml", []byte(mixedTOML), known); len(gotAfterKnown) != 2 {
		t.Fatalf("OutsideServersKnown should skip known inline server, got %+v", gotAfterKnown)
	}

	// Known root-dotted `mcp_servers.<name>.*` and `mcp_servers.<name> = { ... }` entries are removed from rootEntries/rootRaw.
	rootDottedTOML := `model = "o3"

mcp_servers.rootdot.command = "root-mcp"
mcp_servers.rootdot.args = ["--flag"]
mcp_servers.rootinline = { command = "rootinline-mcp", args = ["-q"] }

[features]
enabled = true
`
	rootKnown := knownOfMCP([]MCPEntry{
		mcpTestEntry("rootdot", "root-mcp", []string{"--flag"}, nil),
		mcpTestEntry("rootinline", "rootinline-mcp", []string{"-q"}, nil),
	})
	rmRootOut, err := RenderMCPKnown(HarnessCodex, []byte(rootDottedTOML), nil, nil, rootKnown)
	if err != nil {
		t.Fatalf("RenderMCPKnown remove root-dotted: %v", err)
	}
	gotAfterRm := string(requireWrite(t, rmRootOut.Change))
	wantAfterRm := "model = \"o3\"\n\n[features]\nenabled = true\n"
	if gotAfterRm != wantAfterRm {
		t.Fatalf("remove root-dotted mismatch:\nGOT:\n%q\nWANT:\n%q", gotAfterRm, wantAfterRm)
	}

	// Removing the ONLY root-dotted server removes the file cleanly (ChangeRemove).
	onlyRootDotted := "mcp_servers.rootdot.command = \"root-mcp\"\nmcp_servers.rootdot.args = [\"--flag\"]\n"
	rmOnlyOut, err := RenderMCPKnown(HarnessCodex, []byte(onlyRootDotted), nil, nil, rootKnown)
	if err != nil {
		t.Fatalf("RenderMCPKnown remove only root-dotted: %v", err)
	}
	if rmOnlyOut.Change.Kind != ChangeRemove {
		t.Fatalf("expected ChangeRemove when only root-dotted server is removed, got %+v", rmOnlyOut.Change)
	}
}
