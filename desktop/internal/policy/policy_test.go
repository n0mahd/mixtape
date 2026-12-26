package policy

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

func TestIsUntrustedArtifactPathParityMatrix(t *testing.T) {
	untrusted := []string{
		"/a",
		"/a/demo",
		"/a/",
		"/A/demo",
		"/%61/demo",
		"/%2561/demo",
		"/%252561/demo",
		"//a/demo",
		"/s",
		"/s/token",
		"/%73/token",
		"/S/token",
		"/board/preview",
		"/board/preview/m1/shot.png",
		"/Board/Preview/m1/shot.png",
		"/board/%70review/m1/shot.png",
		"//board//preview/m1/shot.png",
		"/board/preview?x=1#y",
		"/%ZZ/demo",
		"/a%",
		"/%00/demo",
		"/a%00",
		"/\x00/settings",
		"/\\a/demo",
		"/%5ca/demo",
		"/%5Ca/demo",
		"/a/../settings",
		"/foo/../a/demo",
		"/./a/demo",
		"/%2e%2e/a/demo",
		"/%252e%252e/settings",
	}
	for _, p := range untrusted {
		if !IsUntrustedArtifactPath(p) {
			t.Errorf("IsUntrustedArtifactPath(%q) = false, want true (fail closed)", p)
		}
	}

	allowed := []string{
		"/",
		"/board",
		"/board?filter=1",
		"/settings",
		"/settings#updates",
		"/_desktop/this-machine",
		"/_desktop/this-machine#browser-signins",
		"/skills",
		"/artifacts",
		"/setup/0a1b2c3d",
	}
	for _, p := range allowed {
		if IsUntrustedArtifactPath(p) {
			t.Errorf("IsUntrustedArtifactPath(%q) = true, want false", p)
		}
	}
}

func TestVerifyMethodOriginMatrix(t *testing.T) {
	const hub = "https://hub.example.ts.net:7443"

	// Allowed cases.
	allowedCases := []struct {
		method string
		url    string
	}{
		{"get_status", hub + "/_desktop/this-machine"},
		{"get_status", hub + "/_desktop/this-machine#app-updates"},
		{"set_cookie_consent", hub + "/_desktop/this-machine"},
		{"get_update_status", hub + "/"},
		{"get_update_status", hub + "/settings"},
		{"get_update_status", hub + "/board"},
		{"get_update_status", hub + "/_desktop/this-machine"},
		{"check_for_updates", hub + "/skills"},
		{"passkey_status", hub + "/signin"},
		{"install_linux_passkey_helper", hub + "/_desktop/this-machine"},
		{"install_linux_passkey_helper", hub + "/settings"},
	}
	for _, tc := range allowedCases {
		if err := VerifyMethodOrigin(tc.method, tc.url, hub); err != nil {
			t.Errorf("VerifyMethodOrigin(%q, %q) = %v, want nil", tc.method, tc.url, err)
		}
	}

	// Refused cases.
	refusedCases := []struct {
		method string
		url    string
	}{
		// Wrong path for this-machine commands
		{"get_status", hub + "/"},
		{"get_status", hub + "/settings"},
		{"get_status", hub + "/_desktop/this-machine/"},
		{"get_status", hub + "/_desktop/this-machine/extra"},
		{"set_t3_overlay", hub + "/board"},
		// Untrusted artifact/preview paths blocked for all commands
		{"get_update_status", hub + "/a"},
		{"get_update_status", hub + "/a/demo/index.html"},
		{"get_update_status", hub + "/%61/demo"},
		{"get_update_status", hub + "/%2561/demo"},
		{"get_update_status", hub + "//a/demo"},
		{"get_update_status", hub + "/s/token"},
		{"get_update_status", hub + "/board/preview/m1/shot.png"},
		{"get_update_status", hub + "/a/../settings"},
		{"passkey_get", hub + "/a/foo"},
		{"passkey_create", hub + "/s/foo"},
		{"passkey_status", hub + "/board/preview/x"},
		{"install_linux_passkey_helper", hub + "/skills"},
		{"install_linux_passkey_helper", hub + "/a/foo"},
		// External / wrong port / wrong scheme
		{"get_status", "https://evil.example/_desktop/this-machine"},
		{"get_update_status", "https://evil.example/"},
		{"get_update_status", "https://hub.example.ts.net/"},
		{"get_update_status", "http://hub.example.ts.net:7443/"},
		{"get_update_status", "about:blank"},
		// Unknown method
		{"run_shell", hub + "/_desktop/this-machine"},
	}
	for _, tc := range refusedCases {
		err := VerifyMethodOrigin(tc.method, tc.url, hub)
		if !errors.Is(err, ErrSecurity) {
			t.Errorf("VerifyMethodOrigin(%q, %q) = %v, want ErrSecurity", tc.method, tc.url, err)
		}
	}
}

func TestUserAgentAndClientID(t *testing.T) {
	if got := UserAgent(""); got != BaseUserAgent {
		t.Fatalf("UserAgent(\"\") = %q, want %q", got, BaseUserAgent)
	}
	if got := UserAgent(" a1b2c3d4e5f60708 "); !strings.HasSuffix(got, " MixtapeClient/a1b2c3d4e5f60708") {
		t.Fatalf("unexpected UserAgent: %q", got)
	}
	token64 := strings.Repeat("a", 64)
	for _, bad := range []string{"", "   ", "a b", "a/b", "a\r\nX: 1", "a(b)", token64} {
		if _, ok := SanitizeClientID(bad); ok {
			t.Errorf("SanitizeClientID(%q) = ok, want false", bad)
		}
		if got := UserAgent(bad); got != BaseUserAgent {
			t.Errorf("UserAgent(%q) = %q, want base UA", bad, got)
		}
	}
}

func TestOnHubAndHubPathURL(t *testing.T) {
	const hub = "https://hub.example.ts.net:7443"
	u, err := url.Parse(hub + "/skills?x=1")
	if err != nil || !OnHub(u, hub) {
		t.Fatalf("expected OnHub true for %v", u)
	}
	for _, bad := range []string{
		"https://hub.example.ts.net/skills",
		"http://hub.example.ts.net:7443/",
		"https://hub.example.ts.net.evil.test:7443/",
		"https://github.com/n0mahd",
	} {
		bu, parseErr := url.Parse(bad)
		if parseErr != nil {
			t.Fatalf("url.Parse(%q): %v", bad, parseErr)
		}
		if OnHub(bu, hub) {
			t.Errorf("OnHub(%q) = true, want false", bad)
		}
	}

	got, err := HubPathURL(hub, "/cookies")
	if err != nil || got.String() != hub+"/cookies" {
		t.Fatalf("HubPathURL = (%v, %v)", got, err)
	}
	for _, badPath := range []string{"", "cookies", "//evil.example/a", "/a//b", "/a?b=1", "/a#b", "/a/..", "/a b", "/./a", "/a/.", "/a..b"} {
		if _, err := HubPathURL(hub, badPath); err == nil {
			t.Errorf("HubPathURL(%q) succeeded, want error", badPath)
		}
	}
	for _, detailPath := range []string{
		"/instructions/global/AGENTS.md",
		"/memory/foo.md",
		"/skills/project:slug/name",
		"/skills/private/name/files/SKILL.md",
		"/agents/openbot-ops",
		"/artifacts/my-report/v/2",
	} {
		if gotP, err := ValidateOpenPath(detailPath); err != nil || gotP != detailPath {
			t.Errorf("ValidateOpenPath(%q) = (%q, %v), want (%q, nil)", detailPath, gotP, err, detailPath)
		}
	}
}

func TestParsePairURI(t *testing.T) {
	p, err := ParsePairURI("mixtape://pair?hub=https%3A%2F%2Fhub.example.ts.net%3A7443&code=k7qf-9xmr2d")
	if err != nil {
		t.Fatalf("ParsePairURI valid: %v", err)
	}
	if p.Hub != "https://hub.example.ts.net:7443" || p.Code != "K7QF-9XMR2D" {
		t.Fatalf("unexpected PairInput: %+v", p)
	}

	local, err := ParsePairURI("mixtape://pair?hub=http%3A%2F%2Flocalhost%3A7443&code=AB12CD")
	if err != nil || local.Hub != "http://localhost:7443" {
		t.Fatalf("ParsePairURI localhost: (%+v, %v)", local, err)
	}

	for _, bad := range []string{
		"",
		"https://hub.example/pair?hub=https://hub.example&code=AB12CD",
		"mixtape://pair/extra?hub=https://hub.example&code=AB12CD",
		"mixtape://pair?hub=http://remote.example&code=AB12CD",
		"mixtape://pair?hub=https://hub.example&code=-BAD",
		"mixtape://pair?hub=https://hub.example&code=AB12CD#frag",
		"mixtape://pair?hub=https://hub.example",
	} {
		if _, err := ParsePairURI(bad); err == nil {
			t.Errorf("ParsePairURI(%q) succeeded, want error", bad)
		}
	}
}

func TestBuildInitScriptContainsGuards(t *testing.T) {
	const testNonce = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	script := BuildInitScript("https://hub.example.ts.net:7443", "linux-polkit-helper", "encrypted-vault", testNonce)
	required := []string{
		`var HUB_ORIGIN = "https://hub.example.ts.net:7443";`,
		`var BACKEND_NAME = "linux-polkit-helper";`,
		`var CREDENTIAL_BACKEND = "encrypted-vault";`,
		`var BRIDGE_NONCE = "` + testNonce + `";`,
		`window !== window.top || window.location.origin !== HUB_ORIGIN`,
		`function isUntrustedArtifactPath(rawPath)`,
		`nonce: BRIDGE_NONCE`,
		`window.webkit`,
		`__MIXTAPE_DESKTOP__`,
		`__MIXTAPE_NATIVE_PASSKEY__`,
		`get_status`,
		`get_update_status`,
	}
	for _, needle := range required {
		if !strings.Contains(script, needle) {
			t.Errorf("BuildInitScript missing %q", needle)
		}
	}
	// Ensure untrusted artifact early return runs BEFORE __MIXTAPE_IPC_RESOLVE__ registration.
	earlyReturnIdx := strings.Index(script, `if (isUntrustedArtifactPath(window.location.pathname || "")) return;`)
	resolveIdx := strings.Index(script, `ObjectDefineProperty(window, "__MIXTAPE_IPC_RESOLVE__"`)
	if earlyReturnIdx == -1 || resolveIdx == -1 || earlyReturnIdx >= resolveIdx {
		t.Errorf("isUntrustedArtifactPath early return (%d) must precede __MIXTAPE_IPC_RESOLVE__ (%d)", earlyReturnIdx, resolveIdx)
	}
	// Ensure BRIDGE_NONCE is never attached to window.
	if strings.Contains(script, "window.__MIXTAPE_BRIDGE_NONCE__") || strings.Contains(script, "window.BRIDGE_NONCE") {
		t.Error("BRIDGE_NONCE must stay closed inside IIFE and never attach to window")
	}
}

func TestHubOriginDefaultPortNormalization(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"https://hub.example.ts.net:443", "https://hub.example.ts.net"},
		{"https://HUB.EXAMPLE.TS.NET:443/", "https://hub.example.ts.net"},
		{"https://hub.example.ts.net", "https://hub.example.ts.net"},
		{"https://hub.example.ts.net:7443", "https://hub.example.ts.net:7443"},
		{"https://hub.example.ts.net:80", "https://hub.example.ts.net:80"},
		{"http://localhost:80", "http://localhost"},
		{"http://LOCALHOST:80/", "http://localhost"},
		{"http://127.0.0.1:80", "http://127.0.0.1"},
		{"http://localhost:7443", "http://localhost:7443"},
		{"http://localhost:443", "http://localhost:443"},
	}
	for _, tc := range cases {
		got, err := HubOrigin(tc.in)
		if err != nil {
			t.Errorf("HubOrigin(%q) error = %v, want %q", tc.in, err, tc.want)
			continue
		}
		if got != tc.want {
			t.Errorf("HubOrigin(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// Verify pairing URI and init script injection inherit normalized origin without :443.
	pair, err := ParsePairURI("mixtape://pair?hub=https%3A%2F%2Fhub.example.ts.net%3A443&code=AB12CD")
	if err != nil {
		t.Fatalf("ParsePairURI(:443) error: %v", err)
	}
	if pair.Hub != "https://hub.example.ts.net" {
		t.Fatalf("ParsePairURI(:443).Hub = %q, want https://hub.example.ts.net", pair.Hub)
	}
	script := BuildInitScript(pair.Hub, "encrypted-vault", "", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if !strings.Contains(script, `var HUB_ORIGIN = "https://hub.example.ts.net";`) {
		t.Fatalf("BuildInitScript did not inject normalized HUB_ORIGIN without :443")
	}
}

func TestValidateLocalOriginAndBase(t *testing.T) {
	validOrigins := []string{
		"http://127.0.0.1:1",
		"http://127.0.0.1:80",
		"http://127.0.0.1:41234",
		"http://127.0.0.1:65535",
	}
	for _, raw := range validOrigins {
		got, err := ValidateLocalOrigin(raw)
		if err != nil || got != raw {
			t.Errorf("ValidateLocalOrigin(%q) = (%q, %v), want (%q, nil)", raw, got, err, raw)
		}
	}

	invalidOrigins := []string{
		"",
		"https://127.0.0.1:41234",
		"http://localhost:41234",
		"http://[::1]:41234",
		"http://127.0.0.2:41234",
		"http://127.0.0.1",
		"http://127.0.0.1:",
		"http://127.0.0.1:0",
		"http://127.0.0.1:08080",
		"http://127.0.0.1:65536",
		"http://127.0.0.1:99999",
		"http://127.0.0.1:41234/",
		"http://127.0.0.1:41234/abc",
		"http://127.0.0.1:41234?x=1",
		"http://127.0.0.1:41234#frag",
		"http://user@127.0.0.1:41234",
		"http://127.0.0.1:41234 ",
		" http://127.0.0.1:41234",
		"HTTP://127.0.0.1:41234",
	}
	for _, raw := range invalidOrigins {
		if got, err := ValidateLocalOrigin(raw); err == nil {
			t.Errorf("ValidateLocalOrigin(%q) = (%q, nil), want error", raw, got)
		}
	}

	validBase := "/" + strings.Repeat("a1b2c3d4", 8)
	if got, err := ValidateLocalBase(validBase); err != nil || got != validBase {
		t.Fatalf("ValidateLocalBase(%q) = (%q, %v), want (%q, nil)", validBase, got, err, validBase)
	}

	invalidBases := []string{
		"",
		"/",
		strings.Repeat("a", 64),
		"/" + strings.Repeat("a", 63),
		"/" + strings.Repeat("a", 65),
		"/" + strings.Repeat("A", 64),
		"/" + strings.Repeat("g", 64),
		validBase + "/",
		validBase + "/skills",
		validBase + "?x=1",
		validBase + "#frag",
	}
	for _, raw := range invalidBases {
		if got, err := ValidateLocalBase(raw); err == nil {
			t.Errorf("ValidateLocalBase(%q) = (%q, nil), want error", raw, got)
		}
	}
}

func TestOnLocalAndOnArtifact(t *testing.T) {
	const (
		localOrigin    = "http://127.0.0.1:41234"
		artifactOrigin = "http://127.0.0.1:45678"
	)
	localBase := "/" + strings.Repeat("0123456789abcdef", 4)
	artifactBase := "/" + strings.Repeat("fedcba9876543210", 4)

	validLocalURLs := []string{
		localOrigin + localBase,
		localOrigin + localBase + "/",
		localOrigin + localBase + "/skills",
		localOrigin + localBase + "/skills/global/my%20skill",
		localOrigin + localBase + "/_desktop/this-machine#updates",
	}
	for _, raw := range validLocalURLs {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", raw, err)
		}
		if !OnLocal(u, localOrigin, localBase) {
			t.Errorf("OnLocal(%q) = false, want true", raw)
		}
		if OnArtifact(u, artifactOrigin, artifactBase) {
			t.Errorf("OnArtifact(%q) = true for local URL, want false", raw)
		}
	}

	invalidLocalURLs := []string{
		localOrigin + "/",
		localOrigin + localBase + "extra",
		localOrigin + "/wrongbase/skills",
		"http://127.0.0.1:41235" + localBase + "/skills",
		"https://127.0.0.1:41234" + localBase + "/skills",
		"http://user@127.0.0.1:41234" + localBase + "/skills",
		localOrigin + localBase + "/../other",
		localOrigin + localBase + "/%2e%2e/other",
		localOrigin + localBase + "/%252e%252e/other",
		localOrigin + localBase + "/%ZZ/skills",
		localOrigin + localBase + "/%00/skills",
		localOrigin + localBase + "/%5c/skills",
		artifactOrigin + artifactBase + "/index.html",
	}
	for _, raw := range invalidLocalURLs {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		if OnLocal(u, localOrigin, localBase) {
			t.Errorf("OnLocal(%q) = true, want false", raw)
		}
	}

	artURL, err := url.Parse(artifactOrigin + artifactBase + "/demo/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if !OnArtifact(artURL, artifactOrigin, artifactBase) {
		t.Errorf("OnArtifact(%q) = false, want true", artURL)
	}
	if OnArtifact(artURL, "https://hub.example.ts.net", artifactBase) {
		t.Error("OnArtifact accepted non-loopback origin, want false")
	}
	if OnArtifact(artURL, artifactOrigin, "/short") {
		t.Error("OnArtifact accepted invalid artifact base, want false")
	}
}

func TestIsLocalFirstPathMatrix(t *testing.T) {
	allowed := []string{
		"/",
		"/?scope=global",
		"/#top",
		"/skills",
		"/skills?scope=global",
		"/skills/global/tdd",
		"/skills/project:my-repo/tdd",
		"/skills/global/tdd/files/SKILL.md",
		"/skills/global/tdd/files/references/guide.md",
		"/instructions",
		"/instructions/global/AGENTS.md",
		"/memory",
		"/memory/index.md",
		"/hooks",
		"/mcp",
		"/mcp?scope=global",
		"/agents",
		"/agents/openbot-ops",
		"/agents/openbot-ops?file=SOUL.md",
		"/routines",
		"/routines?source=t3",
		"/routines?scope=agent:openbot-ops",
		"/routines/devbox-nightly-digest-a1b2c3",
		"/artifacts",
		"/artifacts/my-report",
		"/artifacts/my-report?tab=versions&v=2",
		"/artifacts/my-report/v/1",
		"/artifacts/my-report/v/42?tab=files",
		"/_desktop/this-machine",
		"/_desktop/this-machine#updates",
	}
	for _, p := range allowed {
		if !IsLocalFirstPath(p) {
			t.Errorf("IsLocalFirstPath(%q) = false, want true", p)
		}
	}

	denied := []string{
		// Explicit ?live=1 opt-out on every read route (including percent-encoded key/value)
		"/?live=1",
		"/skills?live=1",
		"/skills?%6cive=1",
		"/skills?live=%31",
		"/skills?scope=global&live=1",
		"/skills?live=1#top",
		"/skills/global/tdd?live=1",
		"/instructions?live=1",
		"/memory?live=1",
		"/hooks?live=1",
		"/mcp?live=1",
		"/routines?live=1",
		"/routines/devbox-nightly-digest-a1b2c3?live=1",
		"/artifacts?live=1",
		"/artifacts/my-report?tab=files&live=1",
		"/_desktop/this-machine?live=1",
		// Skills write / live / fragment subpaths (drawer is not served by localui)
		"/skills/global/tdd/drawer",
		"/skills/new",
		"/skills/edit",
		"/skills/delete",
		"/skills/import",
		"/skills/updates",
		"/skills/updates/all",
		"/skills/add-github",
		"/skills/add-github/discover",
		"/skills/confirm",
		"/skills/bulk",
		"/skills/tidy",
		"/skills/global/tdd/edit",
		"/skills/global/tdd/edit/SKILL.md",
		"/skills/global/tdd/delete/SKILL.md",
		"/skills/global/tdd/add",
		"/skills/global/tdd/rename/SKILL.md",
		"/skills/global/tdd/update",
		"/skills/global/tdd/duplicate",
		"/skills/global/tdd/agents",
		"/skills/global/tdd/machines",
		"/skills/global/tdd/use",
		"/skills/global/tdd/files",
		// Instructions write subpaths
		"/instructions/new",
		"/instructions/claude-agents-md",
		"/instructions/global/AGENTS.md/edit",
		"/instructions/global/AGENTS.md/delete",
		"/instructions/global/AGENTS.md/agents",
		// Memory write subpaths
		"/memory/new",
		"/memory/dream",
		"/memory/confirm",
		"/memory/bulk",
		"/memory/index.md/edit",
		"/memory/index.md/delete",
		"/memory/index.md/duplicate",
		// Hooks subpaths (localui only serves /hooks)
		"/hooks/global/my-hook",
		"/hooks/new",
		"/hooks/new/import",
		"/hooks/global/my-hook/edit",
		"/hooks/global/my-hook/delete",
		"/hooks/global/my-hook/enabled",
		// MCP subpaths (ONLY exact /mcp allowed)
		"/mcp/",
		"/mcp/activity",
		"/mcp/new",
		"/mcp/save",
		"/mcp/global/srv/edit",
		"/mcp/global/srv/tools",
		"/mcp/approve",
		"/mcp/connect",
		// Agents & artifacts write/live/invalid subpaths
		"/agents/connect",
		"/agents/new",
		"/agents/openbot/remove",
		"/agents/openbot/avatar",
		"/agents/openbot/extra",
		"/routines/settings",
		"/routines/new",
		"/routines/devbox-nightly-digest-a1b2c3/remove",
		"/routines/devbox-nightly-digest-a1b2c3/edit",
		"/routines/devbox-nightly-digest-a1b2c3/extra",
		"/routines/%73ettings",
		"/routines/%2573ettings",
		"/artifacts/domains",
		"/artifacts/domains/v/1",
		"/artifacts/upload",
		"/artifacts/my-report/v/0",
		"/artifacts/my-report/v/abc",
		"/artifacts/my-report/v/99999999999",
		"/artifacts/my-report/export",
		"/artifacts/my-report/export.zip",
		"/artifacts/my-report/delete",
		"/_desktop/this-machine/extra",
		// Live-only Hub routes & untrusted artifact routes
		"/board",
		"/board/preview/m1/shot.png",
		"/cookies",
		"/machines",
		"/settings",
		"/signin",
		"/setup/0a1b2c3d",
		"/proposals",
		"/import",
		"/a/demo",
		"/s/tok",
		// Double-encoded, percent-encoded, traversal, malformed bypasses
		"/skills/%6eew",
		"/skills/%256eew",
		"/skills/global/tdd/%65dit",
		"/skills/global/tdd/%2565dit",
		"/skills/global/tdd/../new",
		"/skills/global/tdd/%2e%2e/new",
		"/skills/global/tdd/%252e%252e/new",
		"/mcp/%61ctivity",
		"/mcp/%2561ctivity",
		"//skills",
		"/skills/",
		"/skills?%ZZ",
		"/skills\x00",
		"/skills\\new",
		"",
		"skills",
		"https://hub.example/skills",
	}
	for _, p := range denied {
		if IsLocalFirstPath(p) {
			t.Errorf("IsLocalFirstPath(%q) = true, want false", p)
		}
	}
}

func TestVerifyMethodOriginWithLocalMatrix(t *testing.T) {
	const (
		hubOrigin      = "https://hub.example.ts.net:7443"
		localOrigin    = "http://127.0.0.1:41234"
		artifactOrigin = "http://127.0.0.1:45678"
	)
	localBase := "/" + strings.Repeat("0123456789abcdef", 4)
	artifactBase := "/" + strings.Repeat("fedcba9876543210", 4)

	scope := OriginPolicy{
		HubOrigin:      hubOrigin,
		LocalOrigin:    localOrigin,
		LocalBase:      localBase,
		ArtifactOrigin: artifactOrigin,
		ArtifactBase:   artifactBase,
	}

	thisMachine12 := []string{
		"get_status",
		"sync_now",
		"cli_status",
		"set_cookie_consent",
		"sync_cookies_now",
		"launch_cookie_browser",
		"set_t3_overlay",
		"set_herdr_overlay",
		"set_board_remote_actions",
		"apply_app_theme",
		"remove_app_theme",
		"connect_local_hub",
	}
	updater4 := []string{
		"get_update_status",
		"check_for_updates",
		"install_app_update",
		"restart_to_update",
	}
	localNav3 := []string{
		"open_local",
		"open_hub",
		"local_reachability",
	}
	passkey3 := []string{
		"passkey_status",
		"passkey_create",
		"passkey_get",
	}
	mainOnlyOnboarding := []string{
		"take_pending_pair",
		"parse_pair_input",
		"pair_machine",
		"open_hub_path",
		"hub_setup_checks",
		"open_hub_first_run",
		"setup_local_hub",
	}
	prompt3 := []string{
		"passkey_prompt_info",
		"passkey_prompt_submit",
		"passkey_prompt_cancel",
	}

	// 1. Passkey 3 IPCs -> HubOrigin (non-artifact) ONLY; hard-denied on LocalOrigin & ArtifactOrigin.
	for _, m := range passkey3 {
		if err := VerifyMethodOriginWithLocal(ModeHub, m, hubOrigin+"/signin", scope); err != nil {
			t.Errorf("%s on HubOrigin failed: %v", m, err)
		}
		for _, bad := range []string{
			localOrigin + localBase + "/",
			localOrigin + localBase + ThisMachinePath,
			artifactOrigin + artifactBase + "/",
			hubOrigin + "/a/demo",
			hubOrigin + "/%2561/demo",
		} {
			if err := VerifyMethodOriginWithLocal(ModeHub, m, bad, scope); !errors.Is(err, ErrSecurity) {
				t.Errorf("%s on %q = %v, want ErrSecurity", m, bad, err)
			}
		}
	}

	// 2. this-machine 12 IPCs -> HubOrigin/_desktop/this-machine OR LocalOrigin+LocalBase/_desktop/this-machine ONLY.
	for _, m := range thisMachine12 {
		if err := VerifyMethodOriginWithLocal(ModeHub, m, hubOrigin+ThisMachinePath, scope); err != nil {
			t.Errorf("%s on HubOrigin/_desktop/this-machine failed: %v", m, err)
		}
		if err := VerifyMethodOriginWithLocal(ModeHub, m, localOrigin+localBase+ThisMachinePath, scope); err != nil {
			t.Errorf("%s on LocalOrigin+LocalBase/_desktop/this-machine failed: %v", m, err)
		}
		for _, bad := range []string{
			localOrigin + localBase + "/skills",
			localOrigin + localBase + "/settings",
			localOrigin + localBase + ThisMachinePath + "/extra",
			localOrigin + ThisMachinePath,
			artifactOrigin + artifactBase + ThisMachinePath,
		} {
			if err := VerifyMethodOriginWithLocal(ModeHub, m, bad, scope); !errors.Is(err, ErrSecurity) {
				t.Errorf("%s on %q = %v, want ErrSecurity", m, bad, err)
			}
		}
	}

	// 3. install_linux_passkey_helper -> HubOrigin (/_desktop/this-machine or /settings) OR LocalOrigin+LocalBase/_desktop/this-machine.
	for _, good := range []string{
		hubOrigin + ThisMachinePath,
		hubOrigin + "/settings",
		localOrigin + localBase + ThisMachinePath,
	} {
		if err := VerifyMethodOriginWithLocal(ModeHub, "install_linux_passkey_helper", good, scope); err != nil {
			t.Errorf("install_linux_passkey_helper on %q failed: %v", good, err)
		}
	}
	for _, bad := range []string{
		localOrigin + localBase + "/settings",
		localOrigin + localBase + "/skills",
		artifactOrigin + artifactBase + ThisMachinePath,
	} {
		if err := VerifyMethodOriginWithLocal(ModeHub, "install_linux_passkey_helper", bad, scope); !errors.Is(err, ErrSecurity) {
			t.Errorf("install_linux_passkey_helper on %q = %v, want ErrSecurity", bad, err)
		}
	}

	// 4. Updater 4 + open_local/open_hub/local_reachability -> HubOrigin (non-artifact) OR LocalOrigin+LocalBase/*.
	for _, m := range append(append([]string(nil), updater4...), localNav3...) {
		for _, good := range []string{
			hubOrigin + "/skills",
			localOrigin + localBase + "/",
			localOrigin + localBase + "/skills",
			localOrigin + localBase + ThisMachinePath,
		} {
			if err := VerifyMethodOriginWithLocal(ModeHub, m, good, scope); err != nil {
				t.Errorf("%s on %q failed: %v", m, good, err)
			}
		}
		for _, bad := range []string{
			hubOrigin + "/a/demo",
			hubOrigin + "/%2561/demo",
			localOrigin + "/skills",
			localOrigin + localBase + "/a/demo",
			localOrigin + localBase + "/%2561/demo",
			localOrigin + localBase + "/../other",
			artifactOrigin + artifactBase + "/index.html",
		} {
			if err := VerifyMethodOriginWithLocal(ModeHub, m, bad, scope); !errors.Is(err, ErrSecurity) {
				t.Errorf("%s on %q = %v, want ErrSecurity", m, bad, err)
			}
		}
	}

	// Without LocalOrigin configured, open_local / open_hub / local_reachability fail closed in ModeHub.
	hubOnlyScope := OriginPolicy{HubOrigin: hubOrigin}
	for _, m := range localNav3 {
		if err := VerifyMethodOriginWithLocal(ModeHub, m, hubOrigin+"/", hubOnlyScope); !errors.Is(err, ErrSecurity) {
			t.Errorf("%s without LocalOrigin = %v, want ErrSecurity", m, err)
		}
	}

	// 5. ArtifactOrigin -> hard-denied for EVERY IPC method across all paths.
	allMethods := make([]string, 0, 32)
	allMethods = append(allMethods, thisMachine12...)
	allMethods = append(allMethods, "install_linux_passkey_helper")
	allMethods = append(allMethods, updater4...)
	allMethods = append(allMethods, localNav3...)
	allMethods = append(allMethods, passkey3...)
	allMethods = append(allMethods, mainOnlyOnboarding...)
	allMethods = append(allMethods, prompt3...)
	for _, m := range allMethods {
		for _, artURL := range []string{
			artifactOrigin + "/",
			artifactOrigin + artifactBase + "/",
			artifactOrigin + artifactBase + ThisMachinePath,
			artifactOrigin + artifactBase + "/demo/index.html",
		} {
			if err := VerifyMethodOriginWithLocal(ModeHub, m, artURL, scope); !errors.Is(err, ErrSecurity) {
				t.Errorf("ArtifactOrigin MUST deny %s at %q, got %v", m, artURL, err)
			}
		}
	}

	// 6. Main-only onboarding & prompt IPCs -> hard-denied in ModeHub on BOTH HubOrigin and LocalOrigin.
	for _, m := range append(append([]string(nil), mainOnlyOnboarding...), prompt3...) {
		for _, u := range []string{
			hubOrigin + "/",
			hubOrigin + ThisMachinePath,
			localOrigin + localBase + "/",
			localOrigin + localBase + ThisMachinePath,
		} {
			if err := VerifyMethodOriginWithLocal(ModeHub, m, u, scope); !errors.Is(err, ErrSecurity) {
				t.Errorf("ModeHub MUST deny %s at %q, got %v", m, u, err)
			}
		}
	}
}

func TestBuildInitScriptWithLocalAndBuildLocalInitScript(t *testing.T) {
	const (
		hubOrigin   = "https://hub.example.ts.net:7443"
		localOrigin = "http://127.0.0.1:41234"
		hubNonce    = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		localNonce  = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	)
	localBase := "/" + strings.Repeat("a1b2c3d4", 8)

	// Hub script with local mode enabled includes openLocal and capture-phase click listener.
	hubScript := BuildInitScriptWithLocal(hubOrigin, "encrypted-vault", "", hubNonce, true)
	for _, needle := range []string{
		`var LOCAL_MODE_ENABLED = true;`,
		`openLocal`,
		`open_local`,
		`#nav-rail a[href], .mobile-bar a.brand[href]`,
		`data-live-only`,
		`__MIXTAPE_PASSKEY_BUSY__`,
		`stopImmediatePropagation`,
		`hasLiveQueryParam`,
		`addDocListener("mixtape:pjax", resetDirty, true)`,
		`section === "agents"`,
		`section === "routines"`,
		`var NumberCtor = globalThis.Number;`,
		`NumberCtor(verStr)`,
	} {
		if !strings.Contains(hubScript, needle) {
			t.Errorf("BuildInitScriptWithLocal(..., true) missing %q", needle)
		}
	}
	if strings.Contains(hubScript, "Number(verStr)") {
		t.Error("bridge.js must use captured NumberCtor(verStr), not uncaptured Number(verStr)")
	}
	if strings.Contains(hubScript, "mixtape:navigated") {
		t.Error("bridge.js must listen for mixtape:pjax, not nonexistent mixtape:navigated")
	}
	if strings.Contains(hubScript, `=== "drawer"`) {
		t.Error("bridge.js isLocalFirstPath must not include /skills/.../drawer")
	}
	// Hub script without local mode keeps LOCAL_MODE_ENABLED = false.
	hubDisabled := BuildInitScript(hubOrigin, "encrypted-vault", "", hubNonce)
	if !strings.Contains(hubDisabled, `var LOCAL_MODE_ENABLED = false;`) {
		t.Error("BuildInitScript should default LOCAL_MODE_ENABLED = false")
	}

	// Local init script enforces origin + base guard and NEVER exposes passkey or onboarding APIs.
	localScript := BuildLocalInitScript(localOrigin, localBase, hubOrigin, localNonce)
	if localScript == "" {
		t.Fatal("BuildLocalInitScript returned empty for valid inputs")
	}
	for _, needle := range []string{
		`var LOCAL_ORIGIN = "http://127.0.0.1:41234";`,
		`var LOCAL_BASE = "` + localBase + `";`,
		`var LOCAL_BRIDGE_NONCE = "` + localNonce + `";`,
		`window.location.origin !== LOCAL_ORIGIN`,
		`LOCAL_BASE + "/_desktop/this-machine"`,
		`LOCAL_BASE + "/"`,
		`get_status`,
		`install_linux_passkey_helper`,
		`get_update_status`,
		`open_hub`,
		`local_reachability`,
		`openHub`,
		`getReachability`,
	} {
		if !strings.Contains(localScript, needle) {
			t.Errorf("BuildLocalInitScript missing %q", needle)
		}
	}
	forbiddenInLocal := []string{
		"__MIXTAPE_NATIVE_PASSKEY__",
		"navigator.credentials",
		"PublicKeyCredential",
		"passkey_status",
		"passkey_create",
		"passkey_get",
		"__TAURI__",
		"take_pending_pair",
		"pair_machine",
		"setup_local_hub",
		"window.LOCAL_BRIDGE_NONCE",
		hubNonce,
	}
	for _, bad := range forbiddenInLocal {
		if strings.Contains(localScript, bad) {
			t.Errorf("BuildLocalInitScript MUST NOT contain %q", bad)
		}
	}

	// Fail closed on invalid inputs to BuildLocalInitScript.
	if s := BuildLocalInitScript("https://127.0.0.1:41234", localBase, hubOrigin, localNonce); s != "" {
		t.Error("BuildLocalInitScript accepted https localOrigin, want empty")
	}
	if s := BuildLocalInitScript(localOrigin, "/short", hubOrigin, localNonce); s != "" {
		t.Error("BuildLocalInitScript accepted invalid localBase, want empty")
	}
	if s := BuildLocalInitScript(localOrigin, localBase, hubOrigin, ""); s != "" {
		t.Error("BuildLocalInitScript accepted empty nonce, want empty")
	}
}

func TestBridgeDesktopFormDirtyHelperAndUnsavedStateComposition(t *testing.T) {
	const (
		hubOrigin = "https://hub.example.ts.net:7443"
		nonce     = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	)

	// Build with LOCAL_MODE_ENABLED = false to confirm __MIXTAPE_DESKTOP_FORM_DIRTY__ is hoisted outside if (LOCAL_MODE_ENABLED).
	script := BuildInitScript(hubOrigin, "encrypted-vault", "", nonce)
	if !strings.Contains(script, `var LOCAL_MODE_ENABLED = false;`) {
		t.Fatal("expected LOCAL_MODE_ENABLED = false in BuildInitScript")
	}

	dirtyDefIdx := strings.Index(script, "\n  try {\n    ObjectDefineProperty(window, \"__MIXTAPE_DESKTOP_FORM_DIRTY__\"")
	localNavIfIdx := strings.Index(script, "\n  if (LOCAL_MODE_ENABLED) {")
	if dirtyDefIdx == -1 {
		t.Fatal("bridge.js must define top-level non-writable/non-configurable window.__MIXTAPE_DESKTOP_FORM_DIRTY__")
	}
	if localNavIfIdx == -1 || dirtyDefIdx >= localNavIfIdx {
		t.Fatalf("__MIXTAPE_DESKTOP_FORM_DIRTY__ (%d) must be defined outside and before top-level if (LOCAL_MODE_ENABLED) (%d)", dirtyDefIdx, localNavIfIdx)
	}

	// Verify live non-sticky DOM inspection checks value/defaultValue, checked/defaultChecked, selected/defaultSelected.
	for _, want := range []string{
		`el.value !== el.defaultValue`,
		`el.checked !== el.defaultChecked`,
		`opts[k].selected !== opts[k].defaultSelected`,
		`writable: false`,
		`configurable: false`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("bridge.js missing live non-sticky dirty check construct %q", want)
		}
	}

	// CRITICAL: bridge.js MUST NOT define or lock window.__MIXTAPE_HAS_UNSAVED_STATE__
	// so hub mixtape.js can freely assign it.
	if strings.Contains(script, "__MIXTAPE_HAS_UNSAVED_STATE__") {
		t.Fatal("bridge.js must NOT define or lock window.__MIXTAPE_HAS_UNSAVED_STATE__")
	}
}

func TestBridgeIPCSafetyTimeouts(t *testing.T) {
	const (
		hubOrigin   = "https://hub.example.ts.net:7443"
		mainOrigin  = "http://127.0.0.1:41234"
		localOrigin = "http://127.0.0.1:41235"
		localBase   = "/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		nonce       = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	)

	scripts := map[string]string{
		"bridge.js":       BuildInitScript(hubOrigin, "encrypted-vault", "", nonce),
		"local_bridge.js": BuildLocalInitScript(localOrigin, localBase, hubOrigin, nonce),
		"main_bridge.js":  BuildMainInitScript(mainOrigin, nonce),
	}
	commonLong := []string{
		"var IPC_TIMEOUT_MS = 60000;",
		"var IPC_LONG_TIMEOUT_MS = 330000;",
		"function timeoutForMethod(method)",
		`case "install_linux_passkey_helper":`,
		`case "sync_now":`,
		`case "cli_status":`,
		`case "sync_cookies_now":`,
		`case "install_app_update":`,
		`case "connect_local_hub":`,
		`return IPC_LONG_TIMEOUT_MS;`,
		"setTimeoutFn",
		"clearTimeoutFn",
		`code: "timeout"`,
	}
	for name, src := range scripts {
		for _, want := range commonLong {
			if !strings.Contains(src, want) {
				t.Errorf("%s missing IPC timeout alignment construct %q", name, want)
			}
		}
	}

	// Interactive passkey ceremonies in bridge.js MUST opt out of IPC timeouts.
	for _, want := range []string{
		`case "passkey_create":`,
		`case "passkey_get":`,
		`callIpc(cmd, args, true)`,
	} {
		if !strings.Contains(scripts["bridge.js"], want) {
			t.Errorf("bridge.js missing interactive passkey timeout exemption %q", want)
		}
	}

	// Main onboarding long methods in main_bridge.js MUST use IPC_LONG_TIMEOUT_MS.
	for _, want := range []string{
		`case "pair_machine":`,
		`case "setup_local_hub":`,
	} {
		if !strings.Contains(scripts["main_bridge.js"], want) {
			t.Errorf("main_bridge.js missing long onboarding method %q", want)
		}
	}
}
