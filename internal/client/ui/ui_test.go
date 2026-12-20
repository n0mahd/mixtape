package ui

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type fakeBackend struct {
	uiDir    string
	toggled  bool
	brought  string
	removed  string
	saved    string
	flushed  bool
	xssTitle string
}

func (f *fakeBackend) UIDir() string { return f.uiDir }
func (f *fakeBackend) MachineView(context.Context) MachineView {
	return MachineView{
		Machine:  "box-1",
		Hub:      "https://hub.example.ts.net",
		Headline: f.xssTitle,
		Agents:   []AgentRow{{Name: "Claude Code", Skills: "2 from Mixtape", Instructions: "imports"}},
		Found:    []FoundRow{{Kind: "skill", Name: "local-skill", Detail: "~/.claude/skills/local-skill", Key: "skill:abc"}},
	}
}
func (f *fakeBackend) NextPreview(context.Context) ([]string, string) {
	return []string{"would link alpha"}, ""
}
func (f *fakeBackend) BringOutside(_ context.Context, key string) (string, error) {
	f.brought = key
	return "sent", nil
}
func (f *fakeBackend) ListWaitingProposals() []OutboxRow {
	return []OutboxRow{{Key: "0123456789abcdef0123456789abcdef", Kind: "skill", Name: "local-skill", Found: "~/.claude/skills/local-skill"}}
}
func (f *fakeBackend) ListHubProposals(context.Context) ([]HubProposalRow, error) {
	return []HubProposalRow{{Kind: "skill", Name: "local-skill", State: "waiting"}}, nil
}
func (f *fakeBackend) FlushProposals(context.Context) (string, error) {
	f.flushed = true
	return "sent", nil
}
func (f *fakeBackend) RemoveProposal(key string) error {
	f.removed = key
	return nil
}
func (f *fakeBackend) ListSwitches() []SwitchItem {
	return []SwitchItem{{Kind: "skill", Name: "alpha", IsOff: false}}
}
func (f *fakeBackend) ToggleSwitch(_ string, _ string, off bool) error {
	f.toggled = off
	return nil
}
func (f *fakeBackend) ListProjects() (string, []ProjectCheckoutRow) {
	return "~/Projects", []ProjectCheckoutRow{
		{Name: "demo", Shown: "~/Projects/demo", Skills: []ProjectSkillRow{{Name: "deploy", Description: "Deploy helper", RelPath: ".agents/skills/deploy/SKILL.md"}}},
	}
}
func (f *fakeBackend) OpenProjectSkill(_, _ string) (string, string, string, error) {
	return "~/Projects/demo", ".agents/skills/deploy/SKILL.md", "# Deploy\n", nil
}
func (f *fakeBackend) SaveProjectSkill(_, _, content string) (string, bool, error) {
	f.saved = content
	return "deadbeef", false, nil
}

func TestLocalUIRoutesSecurityHeadersCSRFHostAndXSS(t *testing.T) {
	gate, err := NewGate(45123)
	if err != nil {
		t.Fatalf("NewGate: %v", err)
	}
	backend := &fakeBackend{
		uiDir:    t.TempDir(),
		xssTitle: `<script>alert(1)</script>`,
	}
	srv, err := NewServer(gate, backend)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	doReq := func(method, host, path string, form url.Values, origin, secFetch string) *httptest.ResponseRecorder {
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req := httptest.NewRequestWithContext(context.Background(), method, "http://"+host+path, body)
		req.Host = host
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if secFetch != "" {
			req.Header.Set("Sec-Fetch-Site", secFetch)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. Wrong Host or wrong secret must return bare 404.
	if rec := doReq("GET", "evil.example:45123", gate.Base(), nil, "", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for wrong Host, got %d", rec.Code)
	}
	if rec := doReq("GET", gate.Host(), "/wrong-secret/", nil, "", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for wrong secret, got %d", rec.Code)
	}

	// 2. GET all read routes and verify strict CSP/security headers + XSS escaping + zero innerHTML.
	for _, sub := range []string{"", "next", "proposals", "proposals/hub", "off", "projects", "projects/demo/deploy", "alive", "static/local.css", "static/local.js"} {
		rec := doReq("GET", gate.Host(), gate.Base()+sub, nil, "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s returned %d: %s", sub, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Content-Security-Policy") != CSPHeader {
			t.Fatalf("GET %s missing strict CSP: %q", sub, rec.Header().Get("Content-Security-Policy"))
		}
		if rec.Header().Get("X-Frame-Options") != "DENY" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("GET %s missing frame/nosniff headers", sub)
		}
		if sub == "" && strings.Contains(rec.Body.String(), "<script>alert(1)</script>") {
			t.Fatal("XSS payload was not HTML-escaped!")
		}
		if sub == "static/local.js" && strings.Contains(rec.Body.String(), "innerHTML") {
			t.Fatal("local.js must never use innerHTML")
		}
		if sub == "alive" && rec.Body.String() != AliveSentinel {
			t.Fatalf("unexpected /alive body: %q", rec.Body.String())
		}
	}

	// 3. Cross-origin POST must be rejected with 403.
	if rec := doReq("POST", gate.Host(), gate.Base()+"off", url.Values{"csrf": {gate.CSRF()}, "kind": {"skill"}, "name": {"alpha"}, "off": {"1"}}, "https://evil.example", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin POST, got %d", rec.Code)
	}

	// 4. Same-origin POST with wrong CSRF must be rejected with 403.
	if rec := doReq("POST", gate.Host(), gate.Base()+"off", url.Values{"csrf": {"wrong"}, "kind": {"skill"}, "name": {"alpha"}, "off": {"1"}}, gate.Origin(), ""); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bad CSRF, got %d", rec.Code)
	}

	// 5. Valid same-origin POSTs with valid CSRF succeed on all mutation routes.
	if rec := doReq("POST", gate.Host(), gate.Base()+"bring", url.Values{"csrf": {gate.CSRF()}, "key": {"skill:abc"}}, gate.Origin(), ""); rec.Code != http.StatusSeeOther || backend.brought != "skill:abc" {
		t.Fatalf("POST /bring failed: code=%d brought=%q", rec.Code, backend.brought)
	}
	if rec := doReq("POST", gate.Host(), gate.Base()+"proposals/send", url.Values{"csrf": {gate.CSRF()}}, "", "same-origin"); rec.Code != http.StatusSeeOther || !backend.flushed {
		t.Fatalf("POST /proposals/send failed: code=%d flushed=%v", rec.Code, backend.flushed)
	}
	if rec := doReq("POST", gate.Host(), gate.Base()+"proposals/remove", url.Values{"csrf": {gate.CSRF()}, "key": {"0123456789abcdef0123456789abcdef"}}, gate.Origin(), ""); rec.Code != http.StatusSeeOther || backend.removed != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("POST /proposals/remove failed: code=%d removed=%q", rec.Code, backend.removed)
	}
	if rec := doReq("POST", gate.Host(), gate.Base()+"off", url.Values{"csrf": {gate.CSRF()}, "kind": {"skill"}, "name": {"alpha"}, "off": {"1"}}, gate.Origin(), ""); rec.Code != http.StatusSeeOther || !backend.toggled {
		t.Fatalf("POST /off failed: code=%d toggled=%v", rec.Code, backend.toggled)
	}
	if rec := doReq("POST", gate.Host(), gate.Base()+"projects/demo/deploy", url.Values{"csrf": {gate.CSRF()}, "content": {"# Updated\n"}}, gate.Origin(), ""); rec.Code != http.StatusSeeOther || backend.saved != "# Updated\n" {
		t.Fatalf("POST /projects/demo/deploy failed: code=%d saved=%q", rec.Code, backend.saved)
	}

	// 6. WellFormedLocalAddress validator.
	if !WellFormedLocalAddress(gate.Address()) {
		t.Fatalf("expected valid gate address: %s", gate.Address())
	}
	if WellFormedLocalAddress("http://evil.example:45123/" + strings.Repeat("a", 64) + "/") {
		t.Fatal("expected non-loopback address to be rejected")
	}
}
