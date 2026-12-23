package web_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

func TestCustomHookWebFormPreviewCreateEditAndProposal(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	// 1. GET /hooks/new renders Standard / Custom (code) toggle and event checkboxes.
	resp, body := env.do(http.MethodGet, "/hooks/new", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /hooks/new: status=%d", resp.StatusCode)
	}
	for _, want := range []string{
		`name="hook_mode" value="standard"`,
		`name="hook_mode" value="custom"`,
		`Custom (code)`,
		`name="events" value="session-start"`,
		`Session start`,
		`name="events" value="user-prompt"`,
		`User prompt`,
		`name="events" value="stop"`,
		`MIXTAPE_HOOK_EVENT`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /hooks/new missing %q", want)
		}
	}

	postHTML := func(path string, vals url.Values) (testResp, string) {
		vals.Set("csrf", env.csrf)
		return env.do(http.MethodPost, path, strings.NewReader(vals.Encode()), map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"Origin":       env.origin,
			"Accept":       "text/html",
		})
	}

	// 2. Preview Custom hook with zero tool events succeeds and preserves hook_mode + events.
	prevResp, prevBody := postHTML("/hooks/new", url.Values{
		"intent":      {"preview"},
		"name":        {"session-log"},
		"description": {"Log session start, prompt, and stop"},
		"hook_mode":   {"custom"},
		"events":      {"session-start", "user-prompt", "stop"},
		"run":         {"run.sh"},
		"mode":        {"all"},
		"script":      {"#!/bin/sh\ncase \"$MIXTAPE_HOOK_EVENT\" in\n  *) exit 0 ;;\nesac\n"},
	})
	if prevResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /hooks/new preview: status=%d", prevResp.StatusCode)
	}
	for _, want := range []string{
		`data-check="clean"`,
		`mode = &#34;custom&#34;`,
		`data-hook-mode="custom"`,
		`value="session-start" checked`,
		`value="user-prompt" checked`,
		`value="stop" checked`,
	} {
		if !strings.Contains(prevBody, want) {
			t.Errorf("preview response missing %q", want)
		}
	}

	// 3. Custom hook with matcher and ZERO tool events fails validation cleanly and preserves state.
	badResp, badBody := postHTML("/hooks/new", url.Values{
		"name":        {"bad-matcher"},
		"description": {"Has matcher without tool event"},
		"hook_mode":   {"custom"},
		"events":      {"session-start", "stop"},
		"matcher":     {"Bash"},
		"run":         {"run.sh"},
		"mode":        {"all"},
		"script":      {"#!/bin/sh\nexit 0\n"},
	})
	if badResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 for custom matcher without tool event, got %d", badResp.StatusCode)
	}
	for _, want := range []string{
		`A matcher only applies when a custom hook includes a tool event`,
		`data-hook-mode="custom"`,
		`data-matcher-error="1"`,
		`value="session-start" checked`,
		`value="stop" checked`,
	} {
		if !strings.Contains(badBody, want) {
			t.Errorf("validation error response missing %q", want)
		}
	}

	// 4. Create the Custom hook and verify on-disk hook.toml and /hooks listing.
	createResp, createBody := postHTML("/hooks/new", url.Values{
		"name":        {"session-log"},
		"description": {"Log session start, prompt, and stop"},
		"hook_mode":   {"custom"},
		"events":      {"session-start", "user-prompt", "stop"},
		"run":         {"run.sh"},
		"mode":        {"all"},
		"script":      {"#!/bin/sh\ncase \"$MIXTAPE_HOOK_EVENT\" in\n  *) exit 0 ;;\nesac\n"},
	})
	if createResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /hooks/new create: status=%d body=%s", createResp.StatusCode, createBody)
	}
	rawManifest, err := safefs.ReadBoundedRegular(filepath.Join(env.state.Sources.Knowledge, "hooks", "session-log", "hook.toml"), 64*1024)
	if err != nil {
		t.Fatalf("read created hook.toml: %v", err)
	}
	parsed, err := store.ParseHookManifest(string(rawManifest))
	if err != nil || !parsed.IsCustom() || len(parsed.Events) != 3 {
		t.Fatalf("unexpected created manifest: parsed=%+v err=%v raw=\n%s", parsed, err, rawManifest)
	}

	// Also stage a Custom hook proposal to check _hook_proposal_row rendering.
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	if _, _, subErr := env.state.Writer.Proposals.SubmitAgent("laptop", catalog.NewProposal{
		Key:   "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Kind:  catalog.ProposalHook,
		Name:  "proposed-custom",
		Found: "Proposed via MCP propose_hook",
		Files: []catalog.ProposalFile{
			{
				Path:    "hook.toml",
				Content: b64("description = \"Proposed code-backed lifecycle hook\"\nmode = \"custom\"\nevents = [\"session-start\", \"stop\"]\nrun = \"run.sh\"\n"),
			},
			{
				Path:       "run.sh",
				Content:    b64("#!/bin/sh\nexit 0\n"),
				Executable: true,
			},
		},
	}, hubapi.AgentStageMeta{}, 1_700_000_500); subErr != nil {
		t.Fatalf("SubmitAgent custom proposal: %v", subErr)
	}
	env.state.Invalidate()

	// 5. GET /hooks displays Custom badge + plain-English When labels on both row & proposal.
	listResp, listBody := env.do(http.MethodGet, "/hooks", nil, nil)
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /hooks: status=%d", listResp.StatusCode)
	}
	for _, want := range []string{
		`session-log`,
		`<span class="badge badge-muted">Custom</span>`,
		`session start, user prompt, agent stops`,
		`proposed-custom`,
		`session start, agent stops`,
		`(session-start, stop)`,
	} {
		if !strings.Contains(listBody, want) {
			t.Errorf("GET /hooks missing %q", want)
		}
	}

	// 6. GET /hooks/global/session-log/edit preserves custom mode & events, and POST saves edit.
	editResp, editBody := env.do(http.MethodGet, "/hooks/global/session-log/edit", nil, nil)
	if editResp.StatusCode != http.StatusOK {
		t.Fatalf("GET edit: status=%d", editResp.StatusCode)
	}
	if !strings.Contains(editBody, `data-hook-mode="custom"`) || !strings.Contains(editBody, `value="user-prompt" checked`) {
		t.Fatalf("edit form did not preserve custom mode and events")
	}
	loaded, err := store.ReadHook(env.state.Sources.Knowledge, "session-log")
	if err != nil {
		t.Fatalf("ReadHook: %v", err)
	}
	saveResp, saveBody := postHTML("/hooks/global/session-log/edit", url.Values{
		"base":        {loaded.Base},
		"description": {"Updated custom hook with tool matcher"},
		"hook_mode":   {"custom"},
		"events":      {"session-start", "pre-tool-use"},
		"matcher":     {"Bash"},
		"has_enabled": {"1"},
		"enabled":     {"1"},
		"mode":        {"all"},
		"script":      {"#!/bin/sh\nexit 0\n"},
	})
	if saveResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST edit custom hook: status=%d body=%s", saveResp.StatusCode, saveBody)
	}
	after, err := store.ReadHook(env.state.Sources.Knowledge, "session-log")
	if err != nil {
		t.Fatalf("ReadHook after save: %v", err)
	}
	if !after.Manifest.IsCustom() || len(after.Manifest.Events) != 2 || after.Manifest.Matcher == nil || *after.Manifest.Matcher != "Bash" {
		t.Fatalf("unexpected saved custom manifest: %+v", after.Manifest)
	}
}

func TestCustomHookNonToolMatcherVisibilityAndJSONValidation(t *testing.T) {
	cssBytes, err := os.ReadFile(filepath.Join("..", "webviews", "static", "mixtape.css"))
	if err != nil {
		t.Fatalf("read mixtape.css: %v", err)
	}
	wantRule := `.hook-form:has(input[name="hook_mode"][value="custom"]:checked):not(:has(input[name="events"][value$="tool-use"]:checked)) .matcher-field:not([data-matcher-error="1"]):has(input[name="matcher"]:placeholder-shown) { display: none; }`
	if !strings.Contains(string(cssBytes), wantRule) {
		t.Fatalf("mixtape.css missing non-empty matcher guard rule %q", wantRule)
	}

	env := newTestHub(t)
	env.enrolAndSignIn()

	vals := url.Values{
		"csrf":        {env.csrf},
		"name":        {"bad-json-matcher"},
		"description": {"Has matcher without tool event"},
		"hook_mode":   {"custom"},
		"events":      {"session-start", "stop"},
		"matcher":     {"Bash"},
		"run":         {"run.sh"},
		"mode":        {"all"},
		"script":      {"#!/bin/sh\nexit 0\n"},
	}
	resp, body := env.do(http.MethodPost, "/hooks/new", strings.NewReader(vals.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
		"Accept":       "application/json",
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 JSON for custom matcher without tool event, got %d body=%s", resp.StatusCode, body)
	}
	var payload struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("decode 409 JSON response: %v (body=%s)", err, body)
	}
	if !strings.Contains(strings.ToLower(payload.Error), "matcher") {
		t.Fatalf("expected JSON error referencing matcher, got %q", payload.Error)
	}
}
