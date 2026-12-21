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
	for _, badPath := range []string{"", "cookies", "//evil.example/a", "/a//b", "/a?b=1", "/a#b", "/a/..", "/a b"} {
		if _, err := HubPathURL(hub, badPath); err == nil {
			t.Errorf("HubPathURL(%q) succeeded, want error", badPath)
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
