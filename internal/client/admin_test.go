package client

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdminInstructionsClaudeFlagSendsFileNotClaudeBool(t *testing.T) {
	var seenQueries []string
	var seenBodies []map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenQueries = append(seenQueries, r.Method+" "+r.URL.RequestURI())
		if r.Body != nil && r.Method == http.MethodPut {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode PUT body: %v", err)
			}
			seenBodies = append(seenBodies, body)
		}
		w.Header().Set("Content-Type", "application/json")
		if encErr := json.NewEncoder(w).Encode(map[string]any{"content": "hello", "message": "saved"}); encErr != nil {
			t.Errorf("encode response: %v", encErr)
		}
	}))
	defer srv.Close()

	hc := NewHubHTTPClientWith(srv.Client())
	tok := NewSecretString("tok")
	ctx := context.Background()

	var out, errOut bytes.Buffer
	if err := RunAdminNoun(ctx, hc, srv.URL, tok, "instructions", []string{"show", "global", "--claude"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("instructions show --claude: %v", err)
	}
	if err := RunAdminNoun(ctx, hc, srv.URL, tok, "instructions", []string{"show", "global"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("instructions show default: %v", err)
	}
	if err := RunAdminNoun(ctx, hc, srv.URL, tok, "instructions", []string{"set", "global", "--file", "-", "--claude"}, strings.NewReader("claude rules"), &out, &errOut); err != nil {
		t.Fatalf("instructions set --claude: %v", err)
	}
	if err := RunAdminNoun(ctx, hc, srv.URL, tok, "instructions", []string{"set", "global", "--file", "-"}, strings.NewReader("agents rules"), &out, &errOut); err != nil {
		t.Fatalf("instructions set default: %v", err)
	}

	wantQueries := []string{
		"GET /api/admin/instructions/global?file=CLAUDE.md",
		"GET /api/admin/instructions/global?file=AGENTS.md",
		"PUT /api/admin/instructions/global",
		"PUT /api/admin/instructions/global",
	}
	if len(seenQueries) != len(wantQueries) {
		t.Fatalf("queries=%v want=%v", seenQueries, wantQueries)
	}
	for i := range wantQueries {
		if seenQueries[i] != wantQueries[i] {
			t.Fatalf("query[%d] = %q, want %q", i, seenQueries[i], wantQueries[i])
		}
	}
	if len(seenBodies) != 2 {
		t.Fatalf("expected 2 PUT bodies, got %d", len(seenBodies))
	}
	if seenBodies[0]["file"] != "CLAUDE.md" {
		t.Fatalf("PUT --claude file=%v, want CLAUDE.md", seenBodies[0]["file"])
	}
	if _, hasClaude := seenBodies[0]["claude"]; hasClaude {
		t.Fatalf("PUT --claude must never send 'claude' bool key: %v", seenBodies[0])
	}
	if seenBodies[1]["file"] != "AGENTS.md" {
		t.Fatalf("PUT default file=%v, want AGENTS.md", seenBodies[1]["file"])
	}
	if _, hasClaude := seenBodies[1]["claude"]; hasClaude {
		t.Fatalf("PUT default must never send 'claude' bool key: %v", seenBodies[1])
	}
}

func TestAdminSkillsHomeResolutionAndMachinesMatrix(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/admin/skills":
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"skills": []map[string]any{
					{"name": "pub-skill", "scope": "public"},
					{"name": "proj-skill", "scope": "myproj"},
					{"name": "dup-skill", "scope": "private"},
					{"name": "dup-skill", "scope": "public"},
				},
			}); encErr != nil {
				t.Errorf("encode skills: %v", encErr)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/admin/skills/public/pub-skill/machines":
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"machines": []map[string]any{
					{"name": "laptop", "active": true, "hub": false, "subtitle": "auto"},
					{"name": "mini", "active": false, "hub": true, "subtitle": "off by override"},
				},
			}); encErr != nil {
				t.Errorf("encode machines: %v", encErr)
			}
		default:
			if encErr := json.NewEncoder(w).Encode(map[string]any{"message": "ok"}); encErr != nil {
				t.Errorf("encode ok: %v", encErr)
			}
		}
	}))
	defer srv.Close()

	hc := NewHubHTTPClientWith(srv.Client())
	tok := NewSecretString("tok")
	ctx := context.Background()

	// 1. `skills machines pub-skill` resolves public home via GET /api/admin/skills,
	// calls GET /api/admin/skills/public/pub-skill/machines, and renders matrix.
	var out, errOut bytes.Buffer
	if err := RunAdminNoun(ctx, hc, srv.URL, tok, "skills", []string{"machines", "pub-skill"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("skills machines pub-skill: %v", err)
	}
	if !strings.Contains(out.String(), "laptop  on  (auto)") || !strings.Contains(out.String(), "mini [Hub]  off  (off by override)") {
		t.Fatalf("unexpected skills machines output:\n%s", out.String())
	}

	// 2. `skills machines pub-skill --public --json` skips list lookup and outputs JSON.
	out.Reset()
	if err := RunAdminNoun(ctx, hc, srv.URL, tok, "skills", []string{"machines", "pub-skill", "--public", "--json"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("skills machines --public --json: %v", err)
	}
	if !strings.Contains(out.String(), `"machines"`) {
		t.Fatalf("expected JSON machines payload, got:\n%s", out.String())
	}

	// 3. `skills edit`, `toggle`, `scope`, `remove` auto-resolve home and honor --public.
	tmpFile := filepath.Join(t.TempDir(), "SKILL.md")
	if err := os.WriteFile(tmpFile, []byte("# Skill\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls = nil
	if err := RunAdminNoun(ctx, hc, srv.URL, tok, "skills", []string{"edit", "pub-skill", "--file", tmpFile}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("skills edit auto-resolve: %v", err)
	}
	if err := RunAdminNoun(ctx, hc, srv.URL, tok, "skills", []string{"toggle", "proj-skill", "--agent", "codex", "--off"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("skills toggle auto-resolve: %v", err)
	}
	if err := RunAdminNoun(ctx, hc, srv.URL, tok, "skills", []string{"scope", "pub-skill", "--global"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("skills scope auto-resolve: %v", err)
	}
	if err := RunAdminNoun(ctx, hc, srv.URL, tok, "skills", []string{"scope", "dup-skill", "--public", "--global"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("skills scope --public: %v", err)
	}
	if err := RunAdminNoun(ctx, hc, srv.URL, tok, "skills", []string{"remove", "pub-skill"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("skills remove auto-resolve: %v", err)
	}

	wantCalls := []string{
		"GET /api/admin/skills",
		"PUT /api/admin/skills/public/pub-skill",
		"GET /api/admin/skills",
		"POST /api/admin/skills/myproj/proj-skill/agents",
		"GET /api/admin/skills",
		"POST /api/admin/skills/public/pub-skill/scope",
		"POST /api/admin/skills/public/dup-skill/scope",
		"GET /api/admin/skills",
		"DELETE /api/admin/skills/public/pub-skill",
	}
	if len(calls) != len(wantCalls) {
		t.Fatalf("calls=%v want=%v", calls, wantCalls)
	}
	for i := range wantCalls {
		if calls[i] != wantCalls[i] {
			t.Fatalf("call[%d] = %q, want %q", i, calls[i], wantCalls[i])
		}
	}

	// 4. Ambiguous skill across multiple scopes without --project/--public MUST fail.
	if err := RunAdminNoun(ctx, hc, srv.URL, tok, "skills", []string{"remove", "dup-skill"}, strings.NewReader(""), &out, &errOut); err == nil || !strings.Contains(err.Error(), "private and public") {
		t.Fatalf("expected ambiguity error for dup-skill, got %v", err)
	}
}

func TestAdminMCPActivityCookiesListOutsideMachineAndBareCookies(t *testing.T) {
	var seenURIs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenURIs = append(seenURIs, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/admin/mcp/activity":
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"entries": []map[string]any{
					{
						"call_ref":    "c-1",
						"machine":     "laptop",
						"server":      "github",
						"tool":        "list_issues",
						"verdict":     "allowed",
						"duration_ms": 42,
					},
				},
			}); encErr != nil {
				t.Errorf("encode activity: %v", encErr)
			}
		case "/api/admin/cookies":
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"enabled":      true,
				"mode":         "allowlist",
				"domains_kept": 2,
				"cookies_kept": 3,
				"domains": []map[string]any{
					{"domain": "example.com", "status": "kept", "cookies": 2, "names": []string{"sid", "pref"}},
					{"domain": "other.org", "status": "kept", "cookies": 1, "names": []string{"tok"}},
				},
				"machines": []map[string]any{
					{"name": "laptop", "role": "source", "consent_source": true, "consent_sink": false},
				},
			}); encErr != nil {
				t.Errorf("encode cookies: %v", encErr)
			}
		default:
			if encErr := json.NewEncoder(w).Encode(map[string]any{"message": "ok"}); encErr != nil {
				t.Errorf("encode default: %v", encErr)
			}
		}
	}))
	defer srv.Close()

	hc := NewHubHTTPClientWith(srv.Client())
	tok := NewSecretString("tok")
	ctx := context.Background()

	// 1. mcp activity forwards --q, --server, --machine, --verdict and renders human table.
	var out, errOut bytes.Buffer
	if err := RunAdminNoun(ctx, hc, srv.URL, tok, "mcp", []string{
		"activity", "--q", "search term", "--server", "github", "--machine", "laptop", "--verdict", "allowed",
	}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("mcp activity: %v", err)
	}
	parsed, err := url.Parse(strings.TrimPrefix(seenURIs[0], "GET "))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Query().Get("q") != "search term" || parsed.Query().Get("server") != "github" ||
		parsed.Query().Get("machine") != "laptop" || parsed.Query().Get("verdict") != "allowed" {
		t.Fatalf("mcp activity query params not forwarded: %s", seenURIs[0])
	}
	if !strings.Contains(out.String(), "c-1\tlaptop\tgithub.list_issues\tallowed (42ms)") {
		t.Fatalf("unexpected mcp activity rendering:\n%s", out.String())
	}

	// 2. cookies list filters --domain and renders human-readable output.
	out.Reset()
	if err := RunAdminNoun(ctx, hc, srv.URL, tok, "cookies", []string{"list", "--domain", "example.com"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("cookies list --domain: %v", err)
	}
	gotCookies := out.String()
	if !strings.Contains(gotCookies, "Cookie sync: on, allowlist (2 domains kept, 3 cookies).") {
		t.Fatalf("missing cookies summary header:\n%s", gotCookies)
	}
	if !strings.Contains(gotCookies, "example.com: kept, 2 cookies (sid, pref)") {
		t.Fatalf("missing filtered domain line:\n%s", gotCookies)
	}
	if strings.Contains(gotCookies, "other.org") {
		t.Fatalf("cookies list --domain did not filter out other.org:\n%s", gotCookies)
	}
	if !strings.Contains(gotCookies, "machine laptop: source, source consent") {
		t.Fatalf("missing machine consent line:\n%s", gotCookies)
	}

	// 3. instructions/memory/subagents outside forward --machine.
	seenURIs = nil
	for _, noun := range []string{"instructions", "memory", "subagents"} {
		if err := RunAdminNoun(ctx, hc, srv.URL, tok, noun, []string{"outside", "--machine", "box-a"}, strings.NewReader(""), &out, &errOut); err != nil {
			t.Fatalf("%s outside --machine: %v", noun, err)
		}
	}
	wantOutside := []string{
		"GET /api/admin/instructions/outside?machine=box-a",
		"GET /api/admin/memory/outside?machine=box-a",
		"GET /api/admin/subagents/outside?machine=box-a",
	}
	for i, want := range wantOutside {
		if seenURIs[i] != want {
			t.Fatalf("outside[%d] = %q, want %q", i, seenURIs[i], want)
		}
	}

	// 4. Bare `mxtp cookies` (0 args) routes to local `status`.
	if !isLocalCookieSubcmd(nil) || !isLocalCookieSubcmd([]string{}) {
		t.Fatal("isLocalCookieSubcmd must return true for empty args")
	}
	home := t.TempDir()
	paths := NewPaths(home)
	if err := (Config{
		Hub:      srv.URL,
		ClientID: "c1",
		Token:    NewSecretString("tok"),
		Machine:  "box-1",
	}).Save(paths.Config); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runLocalCookiesCLI(ctx, paths, nil, &out); err != nil {
		t.Fatalf("runLocalCookiesCLI(nil): %v", err)
	}
	if !strings.Contains(out.String(), "This machine: source consent off") {
		t.Fatalf("expected local cookie status output for bare `mxtp cookies`, got:\n%s", out.String())
	}
}
