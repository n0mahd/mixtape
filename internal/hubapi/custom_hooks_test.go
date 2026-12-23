package hubapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

func TestProposeHookSchemaAllowsCustomMode(t *testing.T) {
	defs := AllCoreMCPTools()
	var found *CoreMCPToolDef
	for i := range defs {
		if defs[i].Name == "propose_hook" {
			found = &defs[i]
			break
		}
	}
	if found == nil {
		t.Fatal("propose_hook tool def not found")
	}
	reqRaw, okReq := found.InputSchema["required"].([]string)
	if !okReq || !slices.Equal(reqRaw, []string{"name"}) {
		t.Fatalf("expected propose_hook required=[name], got %#v", found.InputSchema["required"])
	}
	props, okProps := found.InputSchema["properties"].(map[string]any)
	if !okProps {
		t.Fatalf("expected properties map, got %#v", found.InputSchema["properties"])
	}
	if _, ok := props["mode"]; !ok {
		t.Fatal("propose_hook schema missing mode property")
	}
	if _, ok := props["events"]; !ok {
		t.Fatal("propose_hook schema missing events property")
	}
}

func TestProposeHookCustomModeValidationAndApproval(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	cliAuth, ok := th.state.Writer.Tokens.Check(http.Header{"Authorization": {"Bearer " + th.cliToken}})
	if !ok {
		t.Fatal("failed to verify CLI token")
	}

	// Validation failure matrix.
	badCases := []struct {
		name string
		args map[string]any
		want string
	}{
		{
			name: "custom_with_event",
			args: map[string]any{"name": "bad-a", "mode": "custom", "event": "stop", "events": []any{"stop"}, "script": "#!/bin/sh\nexit 0\n"},
			want: "cannot set `event`",
		},
		{
			name: "custom_empty_events",
			args: map[string]any{"name": "bad-b", "mode": "custom", "events": []any{}, "script": "#!/bin/sh\nexit 0\n"},
			want: "`events` is required",
		},
		{
			name: "custom_dup_events",
			args: map[string]any{"name": "bad-c", "mode": "custom", "events": []any{"stop", "stop"}, "script": "#!/bin/sh\nexit 0\n"},
			want: "Duplicate event",
		},
		{
			name: "custom_matcher_without_tool_event",
			args: map[string]any{"name": "bad-d", "mode": "custom", "events": []any{"session-start", "stop"}, "matcher": "Bash", "script": "#!/bin/sh\nexit 0\n"},
			want: "requires at least one tool event",
		},
		{
			name: "standard_with_events",
			args: map[string]any{"name": "bad-e", "events": []any{"stop"}, "script": "#!/bin/sh\nexit 0\n"},
			want: `requires ` + "`mode: \"custom\"`",
		},
		{
			name: "standard_without_event",
			args: map[string]any{"name": "bad-f", "script": "#!/bin/sh\nexit 0\n"},
			want: "`event` is required",
		},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			out := th.state.toolProposeHook("laptop", tc.args)
			if out.OK {
				t.Fatalf("expected error for %s, got ok: %v", tc.name, out.Value)
			}
			if !strings.Contains(out.Message, tc.want) {
				t.Fatalf("expected error containing %q, got %q", tc.want, out.Message)
			}
		})
	}

	// Stage a valid pure-lifecycle custom hook (zero tool events, no matcher).
	stageOut := th.state.toolProposeHook("laptop", map[string]any{
		"name":        "session-tracker",
		"mode":        "custom",
		"events":      []any{"stop", "session-start", "user-prompt"},
		"description": "Track session lifecycle without tool hooks",
		"script":      "#!/bin/sh\ncase \"$MIXTAPE_HOOK_EVENT\" in\n  *) exit 0 ;;\nesac\n",
	})
	if !stageOut.OK {
		t.Fatalf("expected custom propose_hook to succeed, got %s: %s", stageOut.AuditReason, stageOut.Message)
	}
	stageMap, okStage := stageOut.Value.(map[string]any)
	if !okStage {
		t.Fatalf("unexpected stageOut.Value %#v", stageOut.Value)
	}
	propID, okID := stageMap["proposal_id"].(string)
	if !okID || propID == "" {
		t.Fatalf("missing proposal_id in %v", stageOut.Value)
	}

	// Stage a second custom hook with tool event + matcher and approve it paused.
	stagePaused := th.state.toolProposeHook("laptop", map[string]any{
		"name":        "guarded-flow",
		"mode":        "custom",
		"events":      []any{"session-start", "pre-tool-use"},
		"matcher":     "Bash",
		"description": "Custom hook with optional tool matcher",
		"timeout":     20,
		"script":      "#!/bin/sh\nexit 0\n",
	})
	if !stagePaused.OK {
		t.Fatalf("stage paused custom hook failed: %s: %s", stagePaused.AuditReason, stagePaused.Message)
	}
	pausedMap, okPaused := stagePaused.Value.(map[string]any)
	if !okPaused {
		t.Fatalf("unexpected stagePaused.Value %#v", stagePaused.Value)
	}
	pausedID, okPausedID := pausedMap["proposal_id"].(string)
	if !okPausedID || pausedID == "" {
		t.Fatalf("missing paused proposal_id in %v", stagePaused.Value)
	}

	if _, _, err := ApproveProposalWithMode(th.state, CLIActor(cliAuth), propID, ApproveModeEnable); err != nil {
		t.Fatalf("ApproveModeEnable custom hook: %v", err)
	}
	if _, _, err := ApproveProposalWithMode(th.state, CLIActor(cliAuth), pausedID, ApproveModePaused); err != nil {
		t.Fatalf("ApproveModePaused custom hook: %v", err)
	}

	// Verify on-disk manifests parsed cleanly with canonical event order.
	rawActive, err := safefs.ReadBoundedRegular(filepath.Join(th.knowledge, "hooks", "session-tracker", "hook.toml"), 64*1024)
	if err != nil {
		t.Fatal(err)
	}
	activeManifest, err := store.ParseHookManifest(string(rawActive))
	if err != nil {
		t.Fatalf("ParseHookManifest active: %v", err)
	}
	if !activeManifest.IsCustom() || !activeManifest.Enabled {
		t.Fatalf("expected enabled custom manifest, got %+v", activeManifest)
	}
	wantEvs := []catalog.HookEvent{catalog.HookSessionStart, catalog.HookUserPrompt, catalog.HookStop}
	if !slices.Equal(activeManifest.Events, wantEvs) {
		t.Fatalf("expected canonical events %v, got %v", wantEvs, activeManifest.Events)
	}

	rawPaused, err := safefs.ReadBoundedRegular(filepath.Join(th.knowledge, "hooks", "guarded-flow", "hook.toml"), 64*1024)
	if err != nil {
		t.Fatal(err)
	}
	pausedManifest, err := store.ParseHookManifest(string(rawPaused))
	if err != nil {
		t.Fatalf("ParseHookManifest paused: %v", err)
	}
	if !pausedManifest.IsCustom() || pausedManifest.Enabled || pausedManifest.Matcher == nil || *pausedManifest.Matcher != "Bash" {
		t.Fatalf("unexpected paused custom manifest: %+v", pausedManifest)
	}

	// Also add a standard hook and a custom hook via Admin PUT.
	putReq := func(name string, body map[string]any) *httptest.ResponseRecorder {
		raw, mErr := json.Marshal(body)
		if mErr != nil {
			t.Fatalf("json.Marshal: %v", mErr)
		}
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPut, "/api/admin/hooks/global/"+name, bytes.NewReader(raw))
		req.SetPathValue("scope", "global")
		req.SetPathValue("name", name)
		req.Header.Set("Authorization", "Bearer "+th.cliToken)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		th.state.HandleAdminHookPut(rec, req)
		return rec
	}

	if rec := putReq("std-one", map[string]any{
		"event":       "pre-tool-use",
		"description": "Standard check",
		"matcher":     "Bash",
		"script":      "#!/bin/sh\nexit 0\n",
	}); rec.Code != http.StatusOK {
		t.Fatalf("admin PUT standard hook failed: %d %s", rec.Code, rec.Body.String())
	}

	if rec := putReq("api-custom", map[string]any{
		"mode":        "custom",
		"events":      []string{"user-prompt", "stop"},
		"description": "Created via CLI API",
		"script":      "#!/bin/sh\nexit 0\n",
	}); rec.Code != http.StatusOK {
		t.Fatalf("admin PUT custom hook failed: %d %s", rec.Code, rec.Body.String())
	}

	// Admin PUT rejects custom hook with matcher and no tool event.
	if rec := putReq("bad-api-custom", map[string]any{
		"mode":        "custom",
		"events":      []string{"stop"},
		"matcher":     "Bash",
		"description": "Invalid matcher",
		"script":      "#!/bin/sh\nexit 0\n",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for custom PUT matcher without tool event, got %d %s", rec.Code, rec.Body.String())
	}

	// Check list_hooks returns mode + events for custom hooks and mode + event for standard hooks.
	th.state.Invalidate()
	listOut := th.state.toolListHooks(map[string]any{})
	if !listOut.OK {
		t.Fatalf("list_hooks error: %s: %s", listOut.AuditReason, listOut.Message)
	}
	listMap, okList := listOut.Value.(map[string]any)
	if !okList {
		t.Fatalf("unexpected listOut.Value %#v", listOut.Value)
	}
	hooksList, okHooks := listMap["hooks"].([]map[string]any)
	if !okHooks {
		t.Fatalf("unexpected hooks slice %#v", listMap["hooks"])
	}
	byName := make(map[string]map[string]any, len(hooksList))
	for _, h := range hooksList {
		if n, okN := h["name"].(string); okN {
			byName[n] = h
		}
	}

	if got := byName["session-tracker"]; got == nil || got["mode"] != "custom" {
		t.Fatalf("expected session-tracker mode=custom, got %#v", got)
	} else {
		evs, okEvs := got["events"].([]string)
		if !okEvs || !slices.Equal(evs, []string{"session-start", "user-prompt", "stop"}) {
			t.Fatalf("expected session-tracker events, got %#v", got["events"])
		}
		if _, hasSingle := got["event"]; hasSingle {
			t.Fatalf("custom hook should not set single event key: %#v", got)
		}
	}
	if got := byName["std-one"]; got == nil || got["mode"] != "standard" || got["event"] != "pre-tool-use" {
		t.Fatalf("expected std-one mode=standard event=pre-tool-use, got %#v", got)
	}

	// Check read_hook returns mode + events for custom and mode + event for standard.
	readCustom := th.state.toolReadHook(map[string]any{"name": "session-tracker"})
	if !readCustom.OK {
		t.Fatalf("read_hook custom error: %s: %s", readCustom.AuditReason, readCustom.Message)
	}
	rcMap, okRC := readCustom.Value.(map[string]any)
	if !okRC || rcMap["mode"] != "custom" {
		t.Fatalf("read_hook custom mode=%v", readCustom.Value)
	}
	if evs, okEvs := rcMap["events"].([]string); !okEvs || !slices.Equal(evs, []string{"session-start", "user-prompt", "stop"}) {
		t.Fatalf("read_hook custom events=%#v", rcMap["events"])
	}

	readStd := th.state.toolReadHook(map[string]any{"name": "std-one"})
	if !readStd.OK {
		t.Fatalf("read_hook std error: %s: %s", readStd.AuditReason, readStd.Message)
	}
	rsMap, okRS := readStd.Value.(map[string]any)
	if !okRS || rsMap["mode"] != "standard" || rsMap["event"] != "pre-tool-use" {
		t.Fatalf("read_hook std unexpected payload: %#v", readStd.Value)
	}
}
