package web

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/hubapi"
)

func wbPostForm(t *testing.T, origin, path, cookie string, form url.Values, headers map[string]string) wbResp {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, origin+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("NewRequest POST %s: %v", path, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer func() { ignoreErr(resp.Body.Close()) }()
	var sb strings.Builder
	buf := make([]byte, 4096)
	for {
		n, rErr := resp.Body.Read(buf)
		if n > 0 {
			sb.Write(buf[:n])
		}
		if rErr != nil {
			break
		}
	}
	return wbResp{status: resp.StatusCode, header: resp.Header, body: sb.String()}
}

func wbCSRF(t *testing.T, origin, cookie string) string {
	t.Helper()
	resp := doWhiteBoxGet(t, origin, "/settings", cookie, "")
	if resp.status != http.StatusOK {
		t.Fatalf("GET /settings for CSRF: status=%d", resp.status)
	}
	m := csrfMetaRe.FindStringSubmatch(resp.body)
	if len(m) < 2 {
		t.Fatalf("no CSRF meta tag found in /settings")
	}
	return m[1]
}

func TestCookiesKeepRevokeSingleCookieAndNext(t *testing.T) {
	_, st, origin, cookie := newWhiteBoxTestServer(t)
	ch, err := hubapi.OpenCookieHub(st.Writer.StateDir, origin, st.UIEvents)
	if err != nil {
		t.Fatalf("OpenCookieHub: %v", err)
	}
	st.Cookies = ch
	ws := st.Writer.Settings()
	ws.Cookies = true
	if sErr := st.Writer.SaveSettings(ws); sErr != nil {
		t.Fatalf("SaveSettings: %v", sErr)
	}
	if oErr := ch.On(); oErr != nil {
		t.Fatalf("Cookies.On: %v", oErr)
	}
	if kErr := ch.Keep("linear.app", nil); kErr != nil {
		t.Fatalf("Keep linear.app: %v", kErr)
	}

	csrf := wbCSRF(t, origin, cookie)

	// Revoke a single cookie by name+path; domain itself must remain kept, and `next` must be honored.
	resp := wbPostForm(t, origin, "/browser-signins/revoke", cookie, url.Values{
		"csrf":   {csrf},
		"domain": {"linear.app"},
		"name":   {"sid"},
		"path":   {"/app"},
		"next":   {"/cookies?show=kept"},
	}, nil)
	if resp.status != http.StatusSeeOther {
		t.Fatalf("POST /browser-signins/revoke status=%d body=%q", resp.status, resp.body)
	}
	if got := resp.header.Get("Location"); got != "/cookies?show=kept" {
		t.Fatalf("revoke Location=%q want /cookies?show=kept", got)
	}

	idx, err := ch.Index()
	if err != nil {
		t.Fatalf("Index: %v", err)
	}
	if idx.Policy.DomainStatus("linear.app", nil) != cookies.StatusKept {
		t.Fatalf("single-cookie revoke wrongly revoked whole domain: status=%v", idx.Policy.DomainStatus("linear.app", nil))
	}
	wantKey := cookies.CookieKey{Domain: "linear.app", Name: "sid", Path: "/app"}
	foundRevoked := false
	for _, rk := range idx.Policy.Revoked {
		if rk == wantKey {
			foundRevoked = true
			break
		}
	}
	if !foundRevoked {
		t.Fatalf("expected single cookie %+v in Policy.Revoked, got %+v", wantKey, idx.Policy.Revoked)
	}

	// Re-allow that single cookie by name+path, and verify evil external `next` is rejected back to /cookies.
	respKeep := wbPostForm(t, origin, "/browser-signins/keep", cookie, url.Values{
		"csrf":   {csrf},
		"domain": {"linear.app"},
		"name":   {"sid"},
		"path":   {"/app"},
		"next":   {"https://evil.example/phish"},
	}, nil)
	if respKeep.status != http.StatusSeeOther {
		t.Fatalf("POST /browser-signins/keep status=%d body=%q", respKeep.status, respKeep.body)
	}
	if got := respKeep.header.Get("Location"); got != "/cookies" {
		t.Fatalf("keep external next Location=%q want /cookies", got)
	}
	idx, err = ch.Index()
	if err != nil {
		t.Fatalf("Index after keep: %v", err)
	}
	for _, rk := range idx.Policy.Revoked {
		if rk == wantKey {
			t.Fatalf("single cookie %+v still in Policy.Revoked after keep", wantKey)
		}
	}
}

func TestCookiesRoleFallbackCurrentAndBrowser(t *testing.T) {
	_, st, origin, cookie := newWhiteBoxTestServer(t)
	ch, err := hubapi.OpenCookieHub(st.Writer.StateDir, origin, st.UIEvents)
	if err != nil {
		t.Fatalf("OpenCookieHub: %v", err)
	}
	st.Cookies = ch
	ws := st.Writer.Settings()
	ws.Cookies = true
	if sErr := st.Writer.SaveSettings(ws); sErr != nil {
		t.Fatalf("SaveSettings: %v", sErr)
	}
	paired, err := st.Writer.Clients.Pair("laptop", "dev", "")
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}

	csrf := wbCSRF(t, origin, cookie)

	// Browser picker autosubmit omits `role`, sends `current=source` + `browser=chrome`.
	resp := wbPostForm(t, origin, "/browser-signins/machines/"+paired.ID+"/role", cookie, url.Values{
		"csrf":    {csrf},
		"current": {"source"},
		"browser": {"chrome"},
	}, nil)
	if resp.status != http.StatusSeeOther {
		t.Fatalf("POST role status=%d body=%q", resp.status, resp.body)
	}
	idx, err := ch.Index()
	if err != nil {
		t.Fatalf("Index: %v", err)
	}
	ms := idx.Machines[paired.ID]
	if ms.Role != cookies.RoleSource {
		t.Fatalf("Role=%q want source", ms.Role)
	}
	if ms.Browser == nil || *ms.Browser != cookies.BrowserChrome {
		t.Fatalf("Browser=%v want chrome", ms.Browser)
	}

	// Unknown browser slug is rejected with 400.
	respBad := wbPostForm(t, origin, "/browser-signins/machines/"+paired.ID+"/role", cookie, url.Values{
		"csrf":    {csrf},
		"role":    {"source"},
		"browser": {"netscape99"},
	}, nil)
	if respBad.status != http.StatusBadRequest {
		t.Fatalf("invalid browser status=%d want 400", respBad.status)
	}

	// Unknown client ID is rejected with 404 before mutating CookieHub.
	respUnknown := wbPostForm(t, origin, "/browser-signins/machines/nonexistent-client-id/role", cookie, url.Values{
		"csrf": {csrf},
		"role": {"source"},
	}, nil)
	if respUnknown.status != http.StatusNotFound {
		t.Fatalf("unknown client role status=%d want 404", respUnknown.status)
	}
}

func TestCookiesPageNewSinksDefaultShowAndDrawerSeenLine(t *testing.T) {
	_, st, origin, cookie := newWhiteBoxTestServer(t)
	ch, err := hubapi.OpenCookieHub(st.Writer.StateDir, origin, st.UIEvents)
	if err != nil {
		t.Fatalf("OpenCookieHub: %v", err)
	}
	st.Cookies = ch
	ws := st.Writer.Settings()
	ws.Cookies = true
	if sErr := st.Writer.SaveSettings(ws); sErr != nil {
		t.Fatalf("SaveSettings: %v", sErr)
	}
	if oErr := ch.On(); oErr != nil {
		t.Fatalf("Cookies.On: %v", oErr)
	}
	srcClient, err := st.Writer.Clients.Pair("laptop", "dev", "")
	if err != nil {
		t.Fatalf("Pair src: %v", err)
	}
	sinkClient, err := st.Writer.Clients.Pair("agent-box", "dev", "")
	if err != nil {
		t.Fatalf("Pair sink: %v", err)
	}
	if err := ch.SetRole(srcClient.ID, cookies.RoleSource, nil); err != nil {
		t.Fatalf("SetRole src: %v", err)
	}
	if err := ch.SetRole(sinkClient.ID, cookies.RoleSink, nil); err != nil {
		t.Fatalf("SetRole sink: %v", err)
	}
	if err := ch.Keep("github.com", nil); err != nil {
		t.Fatalf("Keep github.com: %v", err)
	}
	if err := ch.Revoke("bank.example", nil); err != nil {
		t.Fatalf("Revoke bank.example: %v", err)
	}

	// Default show (no ?show=, no ?q=, keptCount > 0) must default to "kept" showing github.com
	// with sink "agent-box" and hiding revoked bank.example.
	respKept := doWhiteBoxGet(t, origin, "/cookies", cookie, "")
	if respKept.status != http.StatusOK {
		t.Fatalf("GET /cookies status=%d", respKept.status)
	}
	if !strings.Contains(respKept.body, "github.com") {
		t.Fatalf("GET /cookies missing kept domain github.com")
	}
	if !strings.Contains(respKept.body, "→ agent-box") {
		t.Fatalf("GET /cookies missing sink machine agent-box on kept row")
	}
	if strings.Contains(respKept.body, "data-row=\"cd-bank_example\"") {
		t.Fatalf("GET /cookies default show=kept should not render revoked bank.example")
	}

	// Switch to blocklist and report seen cookies on a new domain to verify New badge and drawer SeenLine.
	if err := ch.SetMode(cookies.ModeBlocklist); err != nil {
		t.Fatalf("SetMode blocklist: %v", err)
	}
	if _, err := ch.Sync(srcClient.ID, true, cookies.SyncRequest{
		Protocol: cookies.Protocol,
		Consent:  cookies.Consent{Source: true},
		Seen:     []cookies.SeenDomain{{Domain: "fresh.example", Cookies: 3}},
	}); err != nil {
		t.Fatalf("Sync seen: %v", err)
	}
	respAll := doWhiteBoxGet(t, origin, "/cookies?show=all", cookie, "")
	if respAll.status != http.StatusOK {
		t.Fatalf("GET /cookies?show=all status=%d", respAll.status)
	}
	if !strings.Contains(respAll.body, "fresh.example") {
		t.Fatalf("GET /cookies?show=all missing seen domain fresh.example")
	}

	// Drawer for fresh.example (in idx.Seen, not in vault) must render SeenLine.
	respDrawer := doWhiteBoxGet(t, origin, "/browser-signins/d/fresh.example/drawer", cookie, "")
	if respDrawer.status != http.StatusOK {
		t.Fatalf("GET drawer status=%d body=%q", respDrawer.status, respDrawer.body)
	}
	if !strings.Contains(respDrawer.body, "3 cookies seen on laptop") {
		t.Fatalf("drawer missing SeenLine '3 cookies seen on laptop', got: %s", respDrawer.body)
	}
}

func TestMachinesForgetConfirmAndDistinctFlashesAndAbsentDirs(t *testing.T) {
	_, st, origin, cookie := newWhiteBoxTestServer(t)

	// Create a Claude Code skills dir under home so hub machine has Dirs AND Absent harnesses.
	claudeSkills := filepath.Join(st.Sources.Home, ".claude", "skills")
	if err := os.MkdirAll(claudeSkills, 0o750); err != nil {
		t.Fatalf("mkdir claude skills: %v", err)
	}
	st.Invalidate()

	paired, err := st.Writer.Clients.Pair("workstation", "dev", "")
	if err != nil {
		t.Fatalf("Pair workstation: %v", err)
	}

	// GET /machines must populate Dirs (claudeSkills) and Absent ("Not set up here:").
	respMach := doWhiteBoxGet(t, origin, "/machines", cookie, "")
	if respMach.status != http.StatusOK {
		t.Fatalf("GET /machines status=%d", respMach.status)
	}
	if !strings.Contains(respMach.body, "Not set up here:") {
		t.Fatalf("GET /machines missing Machine.Absent line")
	}
	if !strings.Contains(respMach.body, ".claude/skills") {
		t.Fatalf("GET /machines missing HarnessLine.Dirs entry for ~/.claude/skills")
	}

	csrf := wbCSRF(t, origin, cookie)

	// Forget without confirm=1 must NOT remove machine or client; it renders ConfirmForget open.
	respUnconfirmed := wbPostForm(t, origin, "/machines/forget", cookie, url.Values{
		"csrf": {csrf},
		"name": {"workstation"},
	}, nil)
	if respUnconfirmed.status != http.StatusOK {
		t.Fatalf("unconfirmed forget status=%d want 200", respUnconfirmed.status)
	}
	if !strings.Contains(respUnconfirmed.body, `data-key="forget/workstation" open`) {
		t.Fatalf("expected ConfirmForget details open for workstation")
	}
	if len(st.Writer.Clients.List()) != 1 {
		t.Fatalf("unconfirmed forget must not remove paired client")
	}

	// Unpair client redirects to /machines?flash=unpaired.
	respUnpair := wbPostForm(t, origin, "/machines/"+paired.ID+"/remove", cookie, url.Values{
		"csrf": {csrf},
	}, nil)
	if respUnpair.status != http.StatusSeeOther || respUnpair.header.Get("Location") != "/machines?flash=unpaired" {
		t.Fatalf("unpair status=%d loc=%q want 303 /machines?flash=unpaired", respUnpair.status, respUnpair.header.Get("Location"))
	}
	respFlashUnpaired := doWhiteBoxGet(t, origin, "/machines?flash=unpaired", cookie, "")
	if !strings.Contains(respFlashUnpaired.body, "Machine unpaired.") {
		t.Fatalf("expected 'Machine unpaired.' flash message")
	}

	// Forget with confirm=1 removes machine and redirects to /machines?flash=forgotten.
	respForget := wbPostForm(t, origin, "/machines/forget", cookie, url.Values{
		"csrf":    {csrf},
		"name":    {"workstation"},
		"confirm": {"1"},
	}, nil)
	if respForget.status != http.StatusSeeOther || respForget.header.Get("Location") != "/machines?flash=forgotten" {
		t.Fatalf("confirmed forget status=%d loc=%q want 303 /machines?flash=forgotten", respForget.status, respForget.header.Get("Location"))
	}
	respFlashForgotten := doWhiteBoxGet(t, origin, "/machines?flash=forgotten", cookie, "")
	if !strings.Contains(respFlashForgotten.body, "Machine removed.") {
		t.Fatalf("expected 'Machine removed.' flash message")
	}
}

func TestSettingsPasskeyWindowLockAndCookiesToggleRedirects(t *testing.T) {
	_, st, origin, cookie := newWhiteBoxTestServer(t)
	ch, err := hubapi.OpenCookieHub(st.Writer.StateDir, origin, st.UIEvents)
	if err != nil {
		t.Fatalf("OpenCookieHub: %v", err)
	}
	st.Cookies = ch
	csrf := wbCSRF(t, origin, cookie)

	// Shortening/setting passkey window to 0 redirects to /settings?flash=window_saved#passkeys.
	respWin := wbPostForm(t, origin, "/settings/passkey-window", cookie, url.Values{
		"csrf":   {csrf},
		"window": {"0"},
	}, nil)
	if respWin.status != http.StatusSeeOther || respWin.header.Get("Location") != "/settings?flash=window_saved#passkeys" {
		t.Fatalf("passkey-window status=%d loc=%q", respWin.status, respWin.header.Get("Location"))
	}

	// Locking verification redirects to /settings?flash=locked#passkeys.
	respLock := wbPostForm(t, origin, "/settings/passkey-lock", cookie, url.Values{
		"csrf": {csrf},
	}, nil)
	if respLock.status != http.StatusSeeOther || respLock.header.Get("Location") != "/settings?flash=locked#passkeys" {
		t.Fatalf("passkey-lock status=%d loc=%q", respLock.status, respLock.header.Get("Location"))
	}

	// Toggling cookies off with no `next` redirects to /settings#browser-signins.
	respToggle := wbPostForm(t, origin, "/settings/browser-signins", cookie, url.Values{
		"csrf": {csrf},
		"on":   {"0"},
	}, nil)
	if respToggle.status != http.StatusSeeOther || respToggle.header.Get("Location") != "/settings#browser-signins" {
		t.Fatalf("cookies toggle default redirect status=%d loc=%q", respToggle.status, respToggle.header.Get("Location"))
	}
}

func TestStripInlineMarkdownBoundaries(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		want string
	}{
		{"preserves intraword glob", "foo*bar*baz", "foo*bar*baz"},
		{"preserves path glob", "skills/*/SKILL.md and hooks/*/run.sh", "skills/*/SKILL.md and hooks/*/run.sh"},
		{"preserves extension globs", "*.go and *.ts", "*.go and *.ts"},
		{"preserves mixed extension globs", "*.go and a*.ts", "*.go and a*.ts"},
		{"preserves multiplication", "2 * 3 * 4", "2 * 3 * 4"},
		{"strips italic at string bounds", "*Wait for CI*", "Wait for CI"},
		{"strips italic in prose", "See *important* note.", "See important note."},
		{"strips italic before sentence period", "See *important*.", "See important."},
		{"strips italic inside parens", "Use *careful* review (*please*)!", "Use careful review (please)!"},
		{"strips italic after glob", "*.go and *bold*", "*.go and bold"},
		{"strips bold, code, and links", "Check **PR #1** in `docs/guide.md` ([docs](https://example.com))", "Check PR #1 in docs/guide.md (docs)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := stripInlineMarkdown(tc.in); got != tc.want {
				t.Errorf("stripInlineMarkdown(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestExtractBacktickCommandScansAllSpans(t *testing.T) {
	t.Parallel()

	t.Run("extracts recovery command after quoted file path", func(t *testing.T) {
		t.Parallel()
		in := "An interrupted update left Mixtape's partial copy at `~/.local/share/mixtape/skills.partial`; run `chmod -R u+w ~/.local/share/mixtape/skills.partial && rm -rf ~/.local/share/mixtape/skills.partial` to recover"
		clean, cmd := extractBacktickCommand(in)
		wantCmd := "chmod -R u+w ~/.local/share/mixtape/skills.partial && rm -rf ~/.local/share/mixtape/skills.partial"
		if cmd != wantCmd {
			t.Fatalf("cmd = %q, want %q", cmd, wantCmd)
		}
		if strings.Contains(clean, "`") {
			t.Fatalf("clean text still contains backticks: %q", clean)
		}
		note := clientFaultNote(in, nil)
		if note.RecoveryCommand != wantCmd {
			t.Fatalf("clientFaultNote.RecoveryCommand = %q, want %q", note.RecoveryCommand, wantCmd)
		}
	})

	t.Run("extracts command from first span when present", func(t *testing.T) {
		t.Parallel()
		_, cmd := extractBacktickCommand("Run `mxtp status` to inspect")
		if cmd != "mxtp status" {
			t.Fatalf("cmd = %q, want %q", cmd, "mxtp status")
		}
	})

	t.Run("returns empty command when backticks only quote paths", func(t *testing.T) {
		t.Parallel()
		clean, cmd := extractBacktickCommand("Check `~/.config/mixtape` and `~/.local/share/mixtape`")
		if cmd != "" {
			t.Fatalf("expected empty cmd, got %q", cmd)
		}
		if clean != "Check ~/.config/mixtape and ~/.local/share/mixtape" {
			t.Fatalf("unexpected clean text: %q", clean)
		}
	})
}
