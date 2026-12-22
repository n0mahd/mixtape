package hubapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/webauth"
)

func strPtr(s string) *string { return &s }

func mintReadOnlyOAuthToken(t *testing.T, th *testHub) string {
	t.Helper()
	redirectURI := "http://127.0.0.1:49153/cb"
	regBody := mustMarshalJSON(t, map[string]any{
		"client_name":                "ReadOnly Board Test",
		"redirect_uris":              []string{redirectURI},
		"token_endpoint_auth_method": "none",
	})
	regRec := th.do(newReq(http.MethodPost, "/oauth/register", bytes.NewReader(regBody)))
	if regRec.Code != http.StatusCreated {
		t.Fatalf("POST /oauth/register status=%d body=%s", regRec.Code, regRec.Body.String())
	}
	var regResp map[string]any
	if err := json.Unmarshal(regRec.Body.Bytes(), &regResp); err != nil {
		t.Fatalf("decode register: %v", err)
	}
	clientID := mustString(t, regResp["client_id"], "client_id")

	verifier := "board-mcp-read-only-pkce-verifier-0123456789ABCDEF"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	authForm := url.Values{
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"requested_scope":       {OAuthScopeRead},
		"scope":                 {"read"},
		"decision":              {"allow"},
		"state":                 {"board-ro"},
		"resource":              {testOrigin + "/mcp"},
		"csrf":                  {webauth.MaskCSRF(th.csrf)},
	}
	authzPost := newReq(http.MethodPost, "/oauth/authorize", bytes.NewReader([]byte(authForm.Encode())))
	authzPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	authzPost.Header.Set("Cookie", th.session)
	authzPost.Header.Set("Origin", testOrigin)
	authzRec := th.do(authzPost)
	if authzRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /oauth/authorize status=%d body=%s", authzRec.Code, authzRec.Body.String())
	}
	redirParsed, err := url.Parse(authzRec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse redirect: %v", err)
	}
	code := redirParsed.Query().Get("code")

	tokForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {clientID},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
	}
	tokReq := newReq(http.MethodPost, "/oauth/token", bytes.NewReader([]byte(tokForm.Encode())))
	tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokRec := th.do(tokReq)
	if tokRec.Code != http.StatusOK {
		t.Fatalf("POST /oauth/token status=%d body=%s", tokRec.Code, tokRec.Body.String())
	}
	var tokResp map[string]any
	if err := json.Unmarshal(tokRec.Body.Bytes(), &tokResp); err != nil {
		t.Fatalf("decode token: %v", err)
	}
	return mustString(t, tokResp["access_token"], "access_token")
}

func seedBoardFixtures(t *testing.T, th *testHub) (enabledTok, disabledTok, gwTok, ctxSHA string) {
	t.Helper()

	clEnabled, err := th.state.Writer.Clients.Pair("box-enabled", "dev", "")
	if err != nil {
		t.Fatalf("pair box-enabled: %v", err)
	}
	clDisabled, err := th.state.Writer.Clients.Pair("box-disabled", "dev", "")
	if err != nil {
		t.Fatalf("pair box-disabled: %v", err)
	}
	gwTok, err = th.state.Gateway.Tokens.Issue(clEnabled.ID, clEnabled.Machine, "dev")
	if err != nil {
		t.Fatalf("issue gateway token: %v", err)
	}

	syntheticGH := "ghp_" + strings.Repeat("a", 36)

	// Build a context blob whose raw text includes a token that will be redacted.
	ctxObj := board.ThreadContext{
		ThreadID: "thr-alpha",
		Messages: []board.ThreadContextMessage{
			{ID: "msg-1", Role: "user", Text: "Deploy with token " + syntheticGH, CreatedAt: "2026-06-01T10:00:00Z"},
			{ID: "msg-2", Role: "assistant", Text: "Should I ship the release?", CreatedAt: "2026-06-01T10:01:00Z"},
		},
		TotalTurns: 2,
	}
	ctxObj.Sanitize()
	ctxBytes := mustMarshalJSON(t, ctxObj)
	sum := sha256.Sum256(ctxBytes)
	ctxSHA = hex.EncodeToString(sum[:])

	postReport := func(tok string, rep board.MachineReport) {
		req := newReq(http.MethodPost, "/api/board/report", bytes.NewReader(mustMarshalJSON(t, rep)))
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := th.do(req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/board/report status=%d body=%s", rec.Code, rec.Body.String())
		}
	}

	postReport(clEnabled.Token, board.MachineReport{
		SchemaVersion:        board.SchemaVersion,
		MachineID:            "box-enabled",
		MachineName:          "box-enabled",
		CollectedAt:          nowUnix(),
		RemoteActionsEnabled: true,
		Projects: []board.Project{
			{ProjectID: "proj-mixtape", Title: "mixtape", RepoName: "mixtape", HasBoardMd: true},
		},
		Threads: []board.Thread{
			{
				ThreadID:  "thr-alpha",
				ProjectID: "proj-mixtape",
				Title:     "Ship T-142 with " + syntheticGH,
				Status:    board.ThreadWaitingOnYou,
				UpdatedAt: "2026-06-01T10:01:00Z",
				PullRequests: []board.PR{{
					Repository:  "n0mahd/mixtape",
					Number:      222,
					URL:         "https://github.com/n0mahd/mixtape/pull/222",
					Title:       "feat(board): CLI & MCP parity",
					State:       board.PrOpen,
					ChecksState: board.ChecksPassing,
				}},
				Blockers: []board.Blocker{{
					Kind:             board.BlockerWorkflowWait,
					Headline:         "Approve production rollout",
					Choices:          []string{"approve", "reject"},
					CanReplyViaCLI:   true,
					WorkflowRunID:    strPtr("wf-run-1"),
					WorkflowWaitName: strPtr("prod-gate"),
				}},
				ContextRef: &board.ThreadContextRef{
					SHA256:       ctxSHA,
					MessageCount: 2,
					ByteLen:      len(ctxBytes),
				},
			},
			{
				ThreadID:  "thr-shared",
				ProjectID: "proj-mixtape",
				Title:     "Shared thread id on enabled",
				Status:    board.ThreadActive,
				UpdatedAt: "2026-06-01T10:02:00Z",
			},
		},
		WaitingOnYou: []board.NeedItem{{
			ID:               "need-1",
			MachineID:        "box-enabled",
			MachineName:      "box-enabled",
			ProjectTitle:     "mixtape",
			ThreadID:         "thr-alpha",
			Headline:         "Approve production rollout",
			ContextSnippet:   "Waiting on prod-gate",
			Kind:             board.BlockerWorkflowWait,
			Choices:          []string{"approve", "reject"},
			CanReplyViaCLI:   true,
			WorkflowRunID:    strPtr("wf-run-1"),
			WorkflowWaitName: strPtr("prod-gate"),
			ContextRef: &board.ThreadContextRef{
				SHA256:       ctxSHA,
				MessageCount: 2,
				ByteLen:      len(ctxBytes),
			},
			UpdatedAt: "2026-06-01T10:01:00Z",
		}},
		Workstreams: []board.Workstream{{
			ID:        "ws-1",
			ProjectID: "proj-mixtape",
			Title:     "Board parity",
			Phase:     board.WorkstreamWorking,
		}},
		RecentDone: []board.DoneItem{{
			ID:        "done-1",
			ProjectID: "proj-mixtape",
			Title:     "T-141",
		}},
	})

	putCtx := newReq(http.MethodPut, "/api/board/contexts/"+ctxSHA, bytes.NewReader(ctxBytes))
	putCtx.Header.Set("Authorization", "Bearer "+clEnabled.Token)
	if rec := th.do(putCtx); rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/board/contexts status=%d body=%s", rec.Code, rec.Body.String())
	}

	postReport(clDisabled.Token, board.MachineReport{
		SchemaVersion:        board.SchemaVersion,
		MachineID:            "box-disabled",
		MachineName:          "box-disabled",
		CollectedAt:          nowUnix(),
		RemoteActionsEnabled: false,
		Projects: []board.Project{
			{ProjectID: "proj-other", Title: "other-app", RepoName: "other-app"},
		},
		Threads: []board.Thread{
			{
				ThreadID:  "thr-beta",
				ProjectID: "proj-other",
				Title:     "Read-only box thread",
				Status:    board.ThreadIdle,
				UpdatedAt: "2026-06-01T10:03:00Z",
				Blockers: []board.Blocker{{
					Kind:             board.BlockerWorkflowWait,
					Headline:         "Disabled box wait",
					WorkflowRunID:    strPtr("wf-run-disabled"),
					WorkflowWaitName: strPtr("gate-b"),
				}},
			},
			{
				ThreadID:  "thr-shared",
				ProjectID: "proj-other",
				Title:     "Shared thread id on disabled",
				Status:    board.ThreadActive,
				UpdatedAt: "2026-06-01T10:03:00Z",
			},
		},
		WaitingOnYou: []board.NeedItem{},
		Workstreams:  []board.Workstream{},
		RecentDone:   []board.DoneItem{},
	})

	return clEnabled.Token, clDisabled.Token, gwTok, ctxSHA
}

func TestBoardAdminContextAndActionsEndpoints(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	enabledTok, _, _, ctxSHA := seedBoardFixtures(t, th)

	// 1. GET /api/admin/board/contexts/{machine}/{sha}: requires CLI auth.
	unauth := th.do(newReq(http.MethodGet, "/api/admin/board/contexts/box-enabled/"+ctxSHA, nil))
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without CLI auth, got %d", unauth.Code)
	}

	// 2. Invalid params -> 400.
	for _, badPath := range []string{
		"/api/admin/board/contexts/box-enabled/not-a-sha",
		"/api/admin/board/contexts/-bad/" + ctxSHA,
	} {
		req := newReq(http.MethodGet, badPath, nil)
		req.Header.Set("Authorization", "Bearer "+th.cliToken)
		if rec := th.do(req); rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s: expected 400, got %d body=%s", badPath, rec.Code, rec.Body.String())
		}
	}

	// 3. Absent context -> 404.
	missingSHA := strings.Repeat("a", 64)
	missReq := newReq(http.MethodGet, "/api/admin/board/contexts/box-enabled/"+missingSHA, nil)
	missReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(missReq); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for absent context, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 4. Present context -> 200 OK with redacted ThreadContext JSON.
	okReq := newReq(http.MethodGet, "/api/admin/board/contexts/box-enabled/"+ctxSHA, nil)
	okReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	okRec := th.do(okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("GET context status=%d body=%s", okRec.Code, okRec.Body.String())
	}
	if strings.Contains(okRec.Body.String(), "ghp_"+strings.Repeat("a", 10)) {
		t.Fatalf("SECURITY VIOLATION: unredacted secret returned in context JSON")
	}
	var gotCtx board.ThreadContext
	if err := json.Unmarshal(okRec.Body.Bytes(), &gotCtx); err != nil {
		t.Fatalf("decode context: %v", err)
	}
	if gotCtx.ThreadID != "thr-alpha" || len(gotCtx.Messages) != 2 || !strings.Contains(gotCtx.Messages[0].Text, secret.Hidden) {
		t.Fatalf("unexpected context payload: %+v", gotCtx)
	}

	// 5. GET /api/admin/board/actions: requires CLI auth, validates ?machine=, prunes expired,
	//    and returns pending + claimed + recent_results accurately.
	if rec := th.do(newReq(http.MethodGet, "/api/admin/board/actions", nil)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without CLI auth on /api/admin/board/actions, got %d", rec.Code)
	}
	badMachReq := newReq(http.MethodGet, "/api/admin/board/actions?machine=../evil", nil)
	badMachReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(badMachReq); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid machine query, got %d", rec.Code)
	}

	// Enqueue an already-expired action directly into the store to prove pruning.
	if err := th.state.Board.EnqueueAction(board.ActionRequest{
		ID:              "act-expired",
		TargetMachineID: "box-enabled",
		Action:          board.Action{Value: board.ActionResumeWorkflow{RunID: "wf-old"}},
		CreatedAt:       100,
		ExpiresAt:       200,
	}); err != nil {
		t.Fatalf("enqueue expired action: %v", err)
	}

	// Enqueue 3 live actions: 1 will finish (recent_result), 1 stays claimed, 1 stays pending.
	enqueue := func(act board.Action) string {
		body := mustMarshalJSON(t, board.ActionEnqueueRequest{
			TargetMachineID: "box-enabled",
			Action:          act,
		})
		req := newReq(http.MethodPost, "/api/admin/board/action", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+th.cliToken)
		rec := th.do(req)
		if rec.Code != http.StatusOK {
			t.Fatalf("enqueue failed: %d %s", rec.Code, rec.Body.String())
		}
		var resp board.ActionEnqueueResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode enqueue: %v", err)
		}
		return resp.ID
	}
	idDone := enqueue(board.Action{Value: board.ActionReplyThread{ThreadID: "thr-alpha", Message: "first"}})
	idClaimed := enqueue(board.Action{Value: board.ActionResumeWorkflow{RunID: "wf-run-1"}})

	// Claim both via paired machine endpoint.
	claimReq := newReq(http.MethodGet, "/api/board/actions", nil)
	claimReq.Header.Set("Authorization", "Bearer "+enabledTok)
	if rec := th.do(claimReq); rec.Code != http.StatusOK {
		t.Fatalf("claim failed: %d", rec.Code)
	}
	// Complete idDone.
	resBody := mustMarshalJSON(t, board.ActionResult{ID: idDone, OK: true, Message: "Delivered"})
	resReq := newReq(http.MethodPost, "/api/board/actions/"+idDone+"/result", bytes.NewReader(resBody))
	resReq.Header.Set("Authorization", "Bearer "+enabledTok)
	if rec := th.do(resReq); rec.Code != http.StatusOK {
		t.Fatalf("record result failed: %d %s", rec.Code, rec.Body.String())
	}
	// Enqueue a third action that stays pending.
	idPending := enqueue(board.Action{Value: board.ActionSignalWorkflow{RunID: "wf-run-1", WaitName: "prod-gate", ValueJSON: `{"ok":true}`}})

	actReq := newReq(http.MethodGet, "/api/admin/board/actions?machine=box-enabled", nil)
	actReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	actRec := th.do(actReq)
	if actRec.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/board/actions status=%d body=%s", actRec.Code, actRec.Body.String())
	}
	var snap board.ActionsSnapshot
	if err := json.Unmarshal(actRec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode actions snapshot: %v", err)
	}
	if len(snap.Pending) != 1 || snap.Pending[0].ID != idPending {
		t.Fatalf("expected 1 pending (%s), got %+v", idPending, snap.Pending)
	}
	if len(snap.Claimed) != 1 || snap.Claimed[0].ID != idClaimed {
		t.Fatalf("expected 1 claimed (%s), got %+v", idClaimed, snap.Claimed)
	}
	if len(snap.RecentResults) != 1 || snap.RecentResults[0].ID != idDone {
		t.Fatalf("expected 1 recent result (%s), got %+v", idDone, snap.RecentResults)
	}

	// Filter to another machine returns empty slices.
	otherReq := newReq(http.MethodGet, "/api/admin/board/actions?machine=box-disabled", nil)
	otherReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	otherRec := th.do(otherReq)
	if otherRec.Code != http.StatusOK {
		t.Fatalf("GET actions box-disabled status=%d", otherRec.Code)
	}
	var otherSnap board.ActionsSnapshot
	if err := json.Unmarshal(otherRec.Body.Bytes(), &otherSnap); err != nil {
		t.Fatalf("decode other actions: %v", err)
	}
	if len(otherSnap.Pending) != 0 || len(otherSnap.Claimed) != 0 || len(otherSnap.RecentResults) != 0 {
		t.Fatalf("expected empty actions for box-disabled, got %+v", otherSnap)
	}
}

func TestBoardMCPToolsScopesRedactionAndGuards(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	_, _, gwTok, ctxSHA := seedBoardFixtures(t, th)
	roTok := mintReadOnlyOAuthToken(t, th)

	// 1. OAuth mixtape:read exposes the 3 read-only board tools and hides the 2 write tools.
	_, roList := th.mcpCall("/mcp", roTok, "tools/list", map[string]any{})
	roTools := mustSlice(t, mustMap(t, roList["result"], "ro list")["tools"], "ro tools")
	roNames := map[string]bool{}
	for _, it := range roTools {
		roNames[mustString(t, mustMap(t, it, "tool")["name"], "name")] = true
	}
	for _, want := range []string{"board_status", "board_read_context", "board_actions"} {
		if !roNames[want] {
			t.Fatalf("expected read-only tool %q under mixtape:read", want)
		}
	}
	for _, forbid := range []string{"board_reply", "board_workflow_action"} {
		if roNames[forbid] {
			t.Fatalf("write tool %q must not appear under mixtape:read", forbid)
		}
	}

	// 2. OAuth mixtape:read allows board_status, board_read_context, board_actions.
	_, statusResp := th.mcpCall("/mcp", roTok, "tools/call", map[string]any{
		"name":      "board_status",
		"arguments": map[string]any{"machine": "box-enabled", "project": "mixtape"},
	})
	statusPayload := extractToolJSON(t, statusResp)
	statusRaw := string(mustMarshalJSON(t, statusPayload))
	if strings.Contains(statusRaw, "ghp_"+strings.Repeat("a", 10)) {
		t.Fatalf("SECURITY VIOLATION: secret leaked in board_status")
	}
	if len(mustSlice(t, statusPayload["machines"], "machines")) != 1 {
		t.Fatalf("expected 1 filtered machine, got %+v", statusPayload["machines"])
	}
	if len(mustSlice(t, statusPayload["waiting_on_you"], "waiting_on_you")) != 1 {
		t.Fatalf("expected 1 waiting_on_you item, got %+v", statusPayload["waiting_on_you"])
	}

	_, ctxByThread := th.mcpCall("/mcp", roTok, "tools/call", map[string]any{
		"name":      "board_read_context",
		"arguments": map[string]any{"thread_id": "thr-alpha"},
	})
	ctxPayload := extractToolJSON(t, ctxByThread)
	if ctxPayload["sha256"] != ctxSHA || ctxPayload["machine_id"] != "box-enabled" {
		t.Fatalf("unexpected board_read_context payload: %+v", ctxPayload)
	}
	if strings.Contains(string(mustMarshalJSON(t, ctxPayload)), "ghp_"+strings.Repeat("a", 10)) {
		t.Fatalf("SECURITY VIOLATION: secret leaked in board_read_context")
	}

	_, ctxBySHA := th.mcpCall("/mcp", roTok, "tools/call", map[string]any{
		"name":      "board_read_context",
		"arguments": map[string]any{"sha256": ctxSHA},
	})
	if extractToolJSON(t, ctxBySHA)["thread_id"] != "thr-alpha" {
		t.Fatalf("expected thread_id thr-alpha by sha256")
	}

	_, actRO := th.mcpCall("/mcp", roTok, "tools/call", map[string]any{
		"name":      "board_actions",
		"arguments": map[string]any{},
	})
	_ = extractToolJSON(t, actRO)

	// 3. OAuth mixtape:read MUST REFUSE board_reply and board_workflow_action.
	for _, call := range []struct {
		name string
		args map[string]any
	}{
		{"board_reply", map[string]any{"thread_id": "thr-alpha", "message": "ship it"}},
		{"board_workflow_action", map[string]any{"action": "resume_workflow", "workflow_run_id": "wf-run-1"}},
	} {
		_, resp := th.mcpCall("/mcp", roTok, "tools/call", map[string]any{
			"name":      call.name,
			"arguments": call.args,
		})
		res := mustMap(t, resp["result"], call.name+" ro result")
		if res["isError"] != true {
			t.Fatalf("SECURITY VIOLATION: %s succeeded under mixtape:read: %+v", call.name, resp)
		}
	}

	// 4. Write tools over /gateway/mixtape: strict validation, secret refusal, disabled-machine refusal.
	expectToolErr := func(label, tool string, args map[string]any) {
		t.Helper()
		_, resp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
			"name":      tool,
			"arguments": args,
		})
		res := mustMap(t, resp["result"], label)
		if res["isError"] != true {
			t.Fatalf("%s: expected isError=true, got %+v", label, resp)
		}
	}

	// Unknown extra argument refused (strict additionalProperties: false).
	expectToolErr("unknown arg", "board_status", map[string]any{"bogus": "x"})
	// Invalid sha256 / machine_id / thread_id refused.
	expectToolErr("bad sha", "board_read_context", map[string]any{"sha256": "../../etc/passwd"})
	expectToolErr("bad machine", "board_actions", map[string]any{"machine_id": "../evil"})
	expectToolErr("bad thread_id", "board_reply", map[string]any{"thread_id": "../bad", "message": "hi"})
	// Secret in board_reply refused.
	syntheticGH := "ghp_" + strings.Repeat("a", 36)
	syntheticKey := "sk_" + "live_" + strings.Repeat("b", 28)
	expectToolErr("secret in reply", "board_reply", map[string]any{
		"thread_id": "thr-alpha",
		"message":   "Use " + syntheticGH,
	})
	// Secret in board_workflow_action refused (including unicode-escaped JSON).
	expectToolErr("secret in signal", "board_workflow_action", map[string]any{
		"action":          "signal_workflow",
		"workflow_run_id": "wf-run-1",
		"wait_name":       "prod-gate",
		"message":         "API_KEY = \"" + syntheticKey + "\"",
	})
	unicodeEscapedGH := `{"tok":"\u0067hp_` + strings.Repeat("a", 36) + `"}`
	expectToolErr("unicode secret in signal value_json", "board_workflow_action", map[string]any{
		"action":          "signal_workflow",
		"workflow_run_id": "wf-run-1",
		"wait_name":       "prod-gate",
		"value_json":      unicodeEscapedGH,
	})
	// Ambiguous thread across two machines without machine_id refused.
	expectToolErr("ambiguous thread", "board_reply", map[string]any{
		"thread_id": "thr-shared",
		"message":   "hello",
	})
	// Disabled machine refused for both board_reply and board_workflow_action.
	expectToolErr("disabled reply", "board_reply", map[string]any{
		"thread_id": "thr-beta",
		"message":   "hello",
	})
	expectToolErr("disabled workflow", "board_workflow_action", map[string]any{
		"action":          "resume_workflow",
		"workflow_run_id": "wf-run-disabled",
	})
	// Malformed JSON for signal_workflow refused.
	expectToolErr("invalid value_json", "board_workflow_action", map[string]any{
		"action":          "signal_workflow",
		"workflow_run_id": "wf-run-1",
		"wait_name":       "prod-gate",
		"value_json":      "{not-json",
	})

	// 5. Valid board_reply & board_workflow_action (signal, resume, withdraw) succeed and show up in board_actions.
	_, repResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "board_reply",
		"arguments": map[string]any{
			"thread_id": "thr-alpha",
			"message":   "Ship it!",
		},
	})
	repPayload := extractToolJSON(t, repResp)
	if repPayload["ok"] != true || repPayload["target_machine_id"] != "box-enabled" {
		t.Fatalf("unexpected board_reply payload: %+v", repPayload)
	}

	_, sigResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "board_workflow_action",
		"arguments": map[string]any{
			"action":          "signal_workflow",
			"workflow_run_id": "wf-run-1",
			"wait_name":       "prod-gate",
			"value_json":      `{"approved":true}`,
		},
	})
	if extractToolJSON(t, sigResp)["ok"] != true {
		t.Fatalf("signal_workflow failed")
	}

	_, resResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "board_workflow_action",
		"arguments": map[string]any{
			"action":          "resume_workflow",
			"workflow_run_id": "wf-run-1",
		},
	})
	if extractToolJSON(t, resResp)["ok"] != true {
		t.Fatalf("resume_workflow failed")
	}

	// Withdraw with auto-resolved wait_name ("prod-gate") and reason.
	_, wdResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name": "board_workflow_action",
		"arguments": map[string]any{
			"action":          "withdraw_workflow",
			"workflow_run_id": "wf-run-1",
			"reason":          "Superseded by v2",
		},
	})
	if extractToolJSON(t, wdResp)["ok"] != true {
		t.Fatalf("withdraw_workflow failed")
	}

	_, listActResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name":      "board_actions",
		"arguments": map[string]any{"machine_id": "box-enabled"},
	})
	actPayload := extractToolJSON(t, listActResp)
	pending := mustSlice(t, actPayload["pending"], "pending")
	if len(pending) != 4 {
		t.Fatalf("expected 4 pending actions, got %d: %+v", len(pending), pending)
	}

	// 6. Gateway audit log assertions: allowed, mixtape:read-denied, and secret-refused calls.
	entries := th.state.Gateway.Log.Recent(200)
	var sawAllowed, sawReadOnlyDenied, sawSecretRefused bool
	for _, e := range entries {
		if e.Tool == "board_reply" && e.Allowed && e.Reason == "" {
			sawAllowed = true
		}
		if e.Tool == "board_reply" && !e.Allowed && e.Reason == "read-only scope" {
			sawReadOnlyDenied = true
		}
		if e.Tool == "board_workflow_action" && !e.Allowed && e.Reason == "secret refused" {
			sawSecretRefused = true
		}
	}
	if !sawAllowed || !sawReadOnlyDenied || !sawSecretRefused {
		t.Fatalf("expected gateway audit entries for allowed=%v read_only_denied=%v secret_refused=%v; entries=%+v",
			sawAllowed, sawReadOnlyDenied, sawSecretRefused, entries)
	}
}

func TestBoardSecretRefusalRedactionAndNits(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	enabledTok, _, gwTok, ctxSHA := seedBoardFixtures(t, th)
	syntheticGH := "ghp_" + strings.Repeat("z", 36)
	unicodeEscapedGH := `{"tok":"\u0067hp_` + strings.Repeat("z", 36) + `"}`

	// 1. POST /api/admin/board/action refuses secrets across all action variants.
	secretActions := []struct {
		name string
		act  board.Action
	}{
		{"reply", board.Action{Value: board.ActionReplyThread{ThreadID: "thr-alpha", Message: "token " + syntheticGH}}},
		{"signal raw", board.Action{Value: board.ActionSignalWorkflow{RunID: "wf-run-1", WaitName: "prod-gate", ValueJSON: `{"tok":"` + syntheticGH + `"}`}}},
		{"signal unicode", board.Action{Value: board.ActionSignalWorkflow{RunID: "wf-run-1", WaitName: "prod-gate", ValueJSON: unicodeEscapedGH}}},
		{"signal idempotency_key", board.Action{Value: board.ActionSignalWorkflow{RunID: "wf-run-1", WaitName: "prod-gate", ValueJSON: `true`, IdempotencyKey: strPtr(syntheticGH)}}},
		{"withdraw reason", board.Action{Value: board.ActionWithdrawWorkflow{RunID: "wf-run-1", WaitName: "prod-gate", Reason: strPtr("leak " + syntheticGH)}}},
		{"cancel reason", board.Action{Value: board.ActionCancelWorkflow{RunID: "wf-run-1", Reason: strPtr("leak " + syntheticGH)}}},
	}
	for _, tc := range secretActions {
		body := mustMarshalJSON(t, board.ActionEnqueueRequest{
			TargetMachineID: "box-enabled",
			Action:          tc.act,
		})
		req := newReq(http.MethodPost, "/api/admin/board/action", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+th.cliToken)
		rec := th.do(req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: expected 400 secret refusal, got %d body=%s", tc.name, rec.Code, rec.Body.String())
		}
	}

	// 2. Pre-existing raw secrets persisted directly in state.json (pending + claimed)
	//    are redacted on GET /api/admin/board/actions and MCP board_actions.
	now := nowUnix()
	if err := th.state.Board.EnqueueAction(board.ActionRequest{
		ID:              "act-legacy-claimed",
		TargetMachineID: "box-enabled",
		Action:          board.Action{Value: board.ActionReplyThread{ThreadID: "thr-alpha", Message: "legacy " + syntheticGH}},
		CreatedAt:       now,
		ExpiresAt:       now + 300,
	}); err != nil {
		t.Fatalf("seed legacy claimed action: %v", err)
	}
	claimReq := newReq(http.MethodGet, "/api/board/actions", nil)
	claimReq.Header.Set("Authorization", "Bearer "+enabledTok)
	if rec := th.do(claimReq); rec.Code != http.StatusOK {
		t.Fatalf("claim legacy action: %d", rec.Code)
	}
	if err := th.state.Board.EnqueueAction(board.ActionRequest{
		ID:              "act-legacy-pending",
		TargetMachineID: "box-enabled",
		Action:          board.Action{Value: board.ActionSignalWorkflow{RunID: "wf-run-1", WaitName: "prod-gate", ValueJSON: unicodeEscapedGH}},
		CreatedAt:       now,
		ExpiresAt:       now + 300,
	}); err != nil {
		t.Fatalf("seed legacy pending action: %v", err)
	}

	actReq := newReq(http.MethodGet, "/api/admin/board/actions?machine=box-enabled", nil)
	actReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	actRec := th.do(actReq)
	if actRec.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/board/actions status=%d", actRec.Code)
	}
	if strings.Contains(actRec.Body.String(), syntheticGH) || strings.Contains(actRec.Body.String(), `\u0067hp_`) {
		t.Fatalf("SECURITY VIOLATION: raw secret leaked in GET /api/admin/board/actions: %s", actRec.Body.String())
	}
	if !strings.Contains(actRec.Body.String(), secret.Hidden) {
		t.Fatalf("expected redacted marker in GET /api/admin/board/actions: %s", actRec.Body.String())
	}

	_, mcpActResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name":      "board_actions",
		"arguments": map[string]any{"machine_id": "box-enabled"},
	})
	mcpActRaw := string(mustMarshalJSON(t, extractToolJSON(t, mcpActResp)))
	if strings.Contains(mcpActRaw, syntheticGH) || strings.Contains(mcpActRaw, `\u0067hp_`) {
		t.Fatalf("SECURITY VIOLATION: raw secret leaked in MCP board_actions: %s", mcpActRaw)
	}
	if !strings.Contains(mcpActRaw, secret.Hidden) {
		t.Fatalf("expected redacted marker in MCP board_actions: %s", mcpActRaw)
	}

	// 3. Blocking #4: toolBoardReadContext sanitizes OS read errors (never leaks hub path).
	ctxFile := filepath.Join(th.stateDir, "board", "contexts", "box-enabled", ctxSHA+".json")
	if err := os.Remove(ctxFile); err != nil {
		t.Fatalf("remove ctx file: %v", err)
	}
	if err := os.Mkdir(ctxFile, 0o700); err != nil {
		t.Fatalf("replace ctx file with dir: %v", err)
	}
	_, badReadResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name":      "board_read_context",
		"arguments": map[string]any{"machine_id": "box-enabled", "sha256": ctxSHA},
	})
	badReadRaw := string(mustMarshalJSON(t, badReadResp))
	if strings.Contains(badReadRaw, th.stateDir) || strings.Contains(badReadRaw, "is a directory") {
		t.Fatalf("SECURITY VIOLATION: raw OS path/error leaked in board_read_context: %s", badReadRaw)
	}
	if !strings.Contains(badReadRaw, "Failed to read thread context.") {
		t.Fatalf("expected sanitized read error, got: %s", badReadRaw)
	}

	// 4. Nit 3: multiple context digests on a single machine suggest passing sha256.
	shaA := strings.Repeat("1", 64)
	shaB := strings.Repeat("2", 64)
	repMultiCtx := board.MachineReport{
		SchemaVersion:        board.SchemaVersion,
		MachineID:            "box-enabled",
		MachineName:          "box-enabled",
		CollectedAt:          nowUnix(),
		RemoteActionsEnabled: true,
		Threads: []board.Thread{{
			ThreadID:   "thr-multi-ctx",
			ProjectID:  "proj-mixtape",
			Title:      "Multi ctx",
			Status:     board.ThreadWaitingOnYou,
			UpdatedAt:  "2026-06-01T10:05:00Z",
			ContextRef: &board.ThreadContextRef{SHA256: shaA, MessageCount: 1, ByteLen: 32},
		}},
		WaitingOnYou: []board.NeedItem{{
			ID:           "need-multi",
			MachineID:    "box-enabled",
			MachineName:  "box-enabled",
			ProjectTitle: "mixtape",
			ThreadID:     "thr-multi-ctx",
			Headline:     "Check",
			Kind:         board.BlockerWorkflowWait,
			ContextRef:   &board.ThreadContextRef{SHA256: shaB, MessageCount: 2, ByteLen: 64},
			UpdatedAt:    "2026-06-01T10:05:00Z",
		}},
	}
	postRep := newReq(http.MethodPost, "/api/board/report", bytes.NewReader(mustMarshalJSON(t, repMultiCtx)))
	postRep.Header.Set("Authorization", "Bearer "+enabledTok)
	if rec := th.do(postRep); rec.Code != http.StatusOK {
		t.Fatalf("post multi-ctx report: %d %s", rec.Code, rec.Body.String())
	}
	_, ambigResp := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name":      "board_read_context",
		"arguments": map[string]any{"thread_id": "thr-multi-ctx"},
	})
	ambigRaw := string(mustMarshalJSON(t, ambigResp))
	if !strings.Contains(ambigRaw, "pass sha256") || strings.Contains(ambigRaw, "pass machine_id") {
		t.Fatalf("expected sha256 disambiguation hint for single-machine multi-digest, got: %s", ambigRaw)
	}

	// 5. Nit 2: board_status merges recent_results across multiple matched MachineIDs.
	clDup1, err := th.state.Writer.Clients.Pair("dup-node", "user-a", "")
	if err != nil {
		t.Fatalf("pair dup-node 1: %v", err)
	}
	clDup2, err := th.state.Writer.Clients.Pair("dup-node", "user-b", "")
	if err != nil {
		t.Fatalf("pair dup-node 2: %v", err)
	}
	for _, cl := range []Paired{clDup1, clDup2} {
		rep := board.MachineReport{
			SchemaVersion:        board.SchemaVersion,
			MachineID:            "dup-node",
			MachineName:          "dup-node",
			CollectedAt:          nowUnix(),
			RemoteActionsEnabled: true,
		}
		r := newReq(http.MethodPost, "/api/board/report", bytes.NewReader(mustMarshalJSON(t, rep)))
		r.Header.Set("Authorization", "Bearer "+cl.Token)
		if rec := th.do(r); rec.Code != http.StatusOK {
			t.Fatalf("report %s: %d", cl.ID, rec.Code)
		}
		cid := CanonicalMachineID(th.state.Writer.Clients.List(), Client{ID: cl.ID, Machine: cl.Machine})
		enqResp, _, enqErr := EnqueueBoardAction(th.state, cid, board.Action{Value: board.ActionResumeWorkflow{RunID: "wf-" + cl.ID[:6]}})
		if enqErr != nil {
			t.Fatalf("enqueue on %s: %v", cid, enqErr)
		}
		cr := newReq(http.MethodGet, "/api/board/actions", nil)
		cr.Header.Set("Authorization", "Bearer "+cl.Token)
		if rec := th.do(cr); rec.Code != http.StatusOK {
			t.Fatalf("claim on %s: %d", cid, rec.Code)
		}
		rr := newReq(http.MethodPost, "/api/board/actions/"+enqResp.ID+"/result", bytes.NewReader(mustMarshalJSON(t, board.ActionResult{
			ID:      enqResp.ID,
			OK:      true,
			Message: "done on " + cid,
		})))
		rr.Header.Set("Authorization", "Bearer "+cl.Token)
		if rec := th.do(rr); rec.Code != http.StatusOK {
			t.Fatalf("result on %s: %d", cid, rec.Code)
		}
	}
	_, dupStatus := th.mcpCall("/gateway/mixtape", gwTok, "tools/call", map[string]any{
		"name":      "board_status",
		"arguments": map[string]any{"machine": "dup-node"},
	})
	dupPayload := extractToolJSON(t, dupStatus)
	dupResults := mustSlice(t, dupPayload["recent_results"], "recent_results")
	if len(dupResults) != 2 {
		t.Fatalf("expected 2 merged recent_results across both dup-node machines, got %d: %+v", len(dupResults), dupResults)
	}
}
