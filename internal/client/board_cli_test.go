package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreboard "github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/store"
)

func strPtrTest(s string) *string { return &s }

type boardCLITestWorld struct {
	server     *httptest.Server
	hc         *HubHTTPClient
	cliToken   SecretString
	state      *hubapi.State
	enabledTok string
	ctxSHA     string
	pngBytes   []byte
}

func newBoardCLITestWorld(t *testing.T) *boardCLITestWorld {
	t.Helper()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	knowledge := filepath.Join(dir, "knowledge")
	stateDir := filepath.Join(dir, "state")
	for _, p := range []string{home, knowledge, stateDir} {
		if err := os.MkdirAll(p, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
	}

	writer, err := hubapi.OpenWriter("http://localhost:17443", stateDir, 15*time.Minute)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	st := hubapi.NewState(store.Sources{Home: home, Knowledge: knowledge}, "cli-test-hub", nil, writer)
	t.Cleanup(func() { st.Close() })

	_, cliSecret, err := writer.Tokens.Create("board-cli")
	if err != nil {
		t.Fatalf("create cli token: %v", err)
	}
	clEnabled, err := writer.Clients.Pair("workstation", "dev", "")
	if err != nil {
		t.Fatalf("pair workstation: %v", err)
	}
	clDisabled, err := writer.Clients.Pair("laptop", "dev", "")
	if err != nil {
		t.Fatalf("pair laptop: %v", err)
	}

	srv := httptest.NewServer(hubapi.NewRouter(st, hubapi.PasskeyOnlyAccess()))
	t.Cleanup(srv.Close)

	nowSec := time.Now().Unix()
	if nowSec < 0 {
		nowSec = 0
	}
	now := uint64(nowSec) // #nosec G115 -- non-negative checked above
	pngBytes := []byte("\x89PNG\r\n\x1a\nboard-preview-data")
	pngSum := sha256.Sum256(pngBytes)
	pngSHA := hex.EncodeToString(pngSum[:])

	ctxObj := coreboard.ThreadContext{
		ThreadID: "thr-1",
		Messages: []coreboard.ThreadContextMessage{
			{ID: "m1", Role: "user", Text: "Please check build status", CreatedAt: "2026-06-01T10:00:00Z"},
			{ID: "m2", Role: "assistant", Text: "Ready to deploy?", CreatedAt: "2026-06-01T10:01:00Z"},
		},
		TotalTurns: 2,
	}
	ctxBytes, err := json.Marshal(ctxObj)
	if err != nil {
		t.Fatalf("marshal ctx: %v", err)
	}
	ctxSum := sha256.Sum256(ctxBytes)
	ctxSHA := hex.EncodeToString(ctxSum[:])

	postJSON := func(method, path, tok string, body []byte) {
		req, rErr := http.NewRequestWithContext(context.Background(), method, srv.URL+path, bytes.NewReader(body))
		if rErr != nil {
			t.Fatalf("new req: %v", rErr)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, dErr := srv.Client().Do(req)
		if dErr != nil {
			t.Fatalf("%s %s: %v", method, path, dErr)
		}
		defer func() {
			if closeErr := resp.Body.Close(); closeErr != nil {
				t.Errorf("close body: %v", closeErr)
			}
		}()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s status=%d", method, path, resp.StatusCode)
		}
	}

	repEnabled, err := json.Marshal(coreboard.MachineReport{
		SchemaVersion:        coreboard.SchemaVersion,
		MachineID:            "workstation",
		MachineName:          "workstation",
		CollectedAt:          now,
		RemoteActionsEnabled: true,
		Projects: []coreboard.Project{
			{ProjectID: "p-mixtape", Title: "mixtape", RepoName: "mixtape", HasBoardMd: true},
		},
		Threads: []coreboard.Thread{
			{
				ThreadID:  "thr-1",
				ProjectID: "p-mixtape",
				Title:     "Board CLI parity",
				Status:    coreboard.ThreadWaitingOnYou,
				UpdatedAt: "2026-06-01T10:01:00Z",
				Previews: []coreboard.PreviewRef{{
					AttachmentID: "shot_1",
					Kind:         coreboard.PreviewImage,
					Title:        "Board Screenshot",
					MIMEType:     strPtrTest("image/png"),
					SHA256:       &pngSHA,
				}},
				Blockers: []coreboard.Blocker{{
					Kind:             coreboard.BlockerWorkflowWait,
					Headline:         "Confirm deploy",
					WorkflowRunID:    strPtrTest("wf-1"),
					WorkflowWaitName: strPtrTest("deploy-wait"),
				}},
				ContextRef: &coreboard.ThreadContextRef{
					SHA256:       ctxSHA,
					MessageCount: 2,
					ByteLen:      len(ctxBytes),
				},
			},
			{
				ThreadID:  "thr-dup",
				ProjectID: "p-mixtape",
				Title:     "Duplicate thread on workstation",
				Status:    coreboard.ThreadActive,
				UpdatedAt: "2026-06-01T10:02:00Z",
			},
		},
		WaitingOnYou: []coreboard.NeedItem{{
			ID:               "need-1",
			MachineID:        "workstation",
			MachineName:      "workstation",
			ProjectTitle:     "mixtape",
			ThreadID:         "thr-1",
			Headline:         "Confirm deploy",
			ContextSnippet:   "Waiting for approval",
			Kind:             coreboard.BlockerWorkflowWait,
			Choices:          []string{"yes", "no"},
			CanReplyViaCLI:   true,
			WorkflowRunID:    strPtrTest("wf-1"),
			WorkflowWaitName: strPtrTest("deploy-wait"),
			Previews: []coreboard.PreviewRef{{
				AttachmentID: "shot_1",
				Kind:         coreboard.PreviewImage,
				Title:        "Board Screenshot",
				MIMEType:     strPtrTest("image/png"),
				SHA256:       &pngSHA,
			}},
			ContextRef: &coreboard.ThreadContextRef{
				SHA256:       ctxSHA,
				MessageCount: 2,
				ByteLen:      len(ctxBytes),
			},
			UpdatedAt: "2026-06-01T10:01:00Z",
		}},
		Workstreams: []coreboard.Workstream{},
		RecentDone:  []coreboard.DoneItem{},
	})
	if err != nil {
		t.Fatalf("marshal repEnabled: %v", err)
	}
	postJSON(http.MethodPost, "/api/board/report", clEnabled.Token, repEnabled)
	postJSON(http.MethodPut, "/api/board/contexts/"+ctxSHA, clEnabled.Token, ctxBytes)
	postJSON(http.MethodPut, "/api/board/previews/shot_1.png", clEnabled.Token, pngBytes)

	repDisabled, err := json.Marshal(coreboard.MachineReport{
		SchemaVersion:        coreboard.SchemaVersion,
		MachineID:            "laptop",
		MachineName:          "laptop",
		CollectedAt:          now,
		RemoteActionsEnabled: false,
		Projects: []coreboard.Project{
			{ProjectID: "p-other", Title: "other", RepoName: "other"},
		},
		Threads: []coreboard.Thread{
			{
				ThreadID:  "thr-disabled",
				ProjectID: "p-other",
				Title:     "Disabled remote actions thread",
				Status:    coreboard.ThreadIdle,
				UpdatedAt: "2026-06-01T10:03:00Z",
			},
			{
				ThreadID:  "thr-dup",
				ProjectID: "p-other",
				Title:     "Duplicate thread on laptop",
				Status:    coreboard.ThreadActive,
				UpdatedAt: "2026-06-01T10:03:00Z",
			},
		},
		WaitingOnYou: []coreboard.NeedItem{},
		Workstreams:  []coreboard.Workstream{},
		RecentDone:   []coreboard.DoneItem{},
	})
	if err != nil {
		t.Fatalf("marshal repDisabled: %v", err)
	}
	postJSON(http.MethodPost, "/api/board/report", clDisabled.Token, repDisabled)

	return &boardCLITestWorld{
		server:     srv,
		hc:         NewHubHTTPClientWith(srv.Client()),
		cliToken:   NewSecretString(cliSecret.Expose()),
		state:      st,
		enabledTok: clEnabled.Token,
		ctxSHA:     ctxSHA,
		pngBytes:   pngBytes,
	}
}

func (w *boardCLITestWorld) runBoard(args ...string) (string, error) {
	var out, errOut bytes.Buffer
	err := RunAdminNoun(context.Background(), w.hc, w.server.URL, w.cliToken, "board", args, strings.NewReader(""), &out, &errOut)
	return out.String(), err
}

func TestBoardCLIReplyWorkflowContextPreviewsActionsE2E(t *testing.T) {
	w := newBoardCLITestWorld(t)

	// 1. Help output covers all subcommands.
	helpOut, err := w.runBoard("--help")
	if err != nil {
		t.Fatalf("board --help: %v", err)
	}
	for _, want := range []string{"status", "reply", "signal", "resume", "withdraw", "context", "previews list", "previews fetch", "actions", "remote-actions", "sync"} {
		if !strings.Contains(helpOut, want) {
			t.Fatalf("board --help missing %q:\n%s", want, helpOut)
		}
	}

	// 2. status --json with --machine and --project filtering.
	statusOut, err := w.runBoard("status", "--machine", "workstation", "--project", "mixtape", "--json")
	if err != nil {
		t.Fatalf("board status --json: %v", err)
	}
	var snap coreboard.AdminSnapshot
	if uErr := json.Unmarshal([]byte(statusOut), &snap); uErr != nil {
		t.Fatalf("decode status json: %v\n%s", uErr, statusOut)
	}
	if len(snap.Machines) != 1 || snap.Machines[0].MachineID != "workstation" || len(snap.Reports) != 1 {
		t.Fatalf("unexpected filtered status: %+v", snap)
	}

	// 3. `mxtp board reply` (verifying 404 bug fixed!) auto-resolves machine and enqueues on POST /api/admin/board/action.
	replyOut, err := w.runBoard("reply", "thr-1", "Go ahead and deploy", "--json")
	if err != nil {
		t.Fatalf("board reply failed (regression on 404 bug?): %v", err)
	}
	var replyResp coreboard.ActionEnqueueResponse
	if uErr := json.Unmarshal([]byte(replyOut), &replyResp); uErr != nil {
		t.Fatalf("decode reply resp: %v", uErr)
	}
	if !replyResp.OK || replyResp.TargetMachineID != "workstation" || replyResp.ID == "" {
		t.Fatalf("unexpected reply response: %+v", replyResp)
	}

	// Reply error cases: disabled machine, ambiguous thread without --machine, unknown thread.
	if _, rErr := w.runBoard("reply", "thr-disabled", "hi"); rErr == nil || !strings.Contains(rErr.Error(), "disabled") {
		t.Fatalf("expected disabled remote actions error, got: %v", rErr)
	}
	if _, rErr := w.runBoard("reply", "thr-dup", "hi"); rErr == nil || !strings.Contains(rErr.Error(), "multiple machines") {
		t.Fatalf("expected ambiguous machine error, got: %v", rErr)
	}
	if _, rErr := w.runBoard("reply", "thr-nonexistent", "hi"); rErr == nil || !strings.Contains(rErr.Error(), "not found") {
		t.Fatalf("expected not found error, got: %v", rErr)
	}
	// Disambiguating with --machine succeeds on workstation.
	if _, rErr := w.runBoard("reply", "thr-dup", "disambiguated", "--machine", "workstation", "--json"); rErr != nil {
		t.Fatalf("disambiguated reply failed: %v", rErr)
	}

	// 4. `mxtp board signal` with --value JSON and --message text.
	sigOut, err := w.runBoard("signal", "wf-1", "deploy-wait", "--value", `{"approved":true}`, "--json")
	if err != nil {
		t.Fatalf("board signal --value: %v", err)
	}
	var sigResp coreboard.ActionEnqueueResponse
	if uErr := json.Unmarshal([]byte(sigOut), &sigResp); uErr != nil || !sigResp.OK {
		t.Fatalf("unexpected signal response: %s (%v)", sigOut, uErr)
	}
	if _, rErr := w.runBoard("signal", "wf-1", "deploy-wait", "--message", "approve now", "--json"); rErr != nil {
		t.Fatalf("board signal --message: %v", rErr)
	}
	if _, rErr := w.runBoard("signal", "wf-1", "deploy-wait", "--value", "{bad-json"); rErr == nil {
		t.Fatalf("expected invalid JSON error for board signal")
	}

	// 5. `mxtp board resume` enqueues ActionResumeWorkflow and rejects --message.
	resOut, err := w.runBoard("resume", "wf-1", "--json")
	if err != nil {
		t.Fatalf("board resume: %v", err)
	}
	var resResp coreboard.ActionEnqueueResponse
	if uErr := json.Unmarshal([]byte(resOut), &resResp); uErr != nil || !resResp.OK {
		t.Fatalf("unexpected resume response: %s (%v)", resOut, uErr)
	}
	if _, rErr := w.runBoard("resume", "wf-1", "--message", "not-supported"); rErr == nil {
		t.Fatalf("expected error when passing --message to board resume")
	}

	// 6. `mxtp board withdraw` with auto-resolved wait_name and explicit wait_name + --reason.
	wdOut, err := w.runBoard("withdraw", "wf-1", "--reason", "Rolling back", "--json")
	if err != nil {
		t.Fatalf("board withdraw auto-wait: %v", err)
	}
	var wdResp coreboard.ActionEnqueueResponse
	if uErr := json.Unmarshal([]byte(wdOut), &wdResp); uErr != nil || !wdResp.OK {
		t.Fatalf("unexpected withdraw response: %s (%v)", wdOut, uErr)
	}
	if _, rErr := w.runBoard("withdraw", "wf-1", "deploy-wait", "--reason", "Explicit wait", "--machine", "workstation", "--json"); rErr != nil {
		t.Fatalf("board withdraw explicit wait: %v", rErr)
	}

	// 7. `mxtp board context` by thread_id and by sha256.
	ctxOut, err := w.runBoard("context", "thr-1", "--json")
	if err != nil {
		t.Fatalf("board context by thread_id: %v", err)
	}
	var gotCtx coreboard.ThreadContext
	if uErr := json.Unmarshal([]byte(ctxOut), &gotCtx); uErr != nil {
		t.Fatalf("decode context: %v", uErr)
	}
	if gotCtx.ThreadID != "thr-1" || len(gotCtx.Messages) != 2 {
		t.Fatalf("unexpected context: %+v", gotCtx)
	}
	ctxBySHAOut, err := w.runBoard("context", w.ctxSHA, "--json")
	if err != nil {
		t.Fatalf("board context by sha256: %v", err)
	}
	if !strings.Contains(ctxBySHAOut, `"thr-1"`) {
		t.Fatalf("unexpected context by sha256 output: %s", ctxBySHAOut)
	}

	// 8. `mxtp board previews list` & `fetch` (including --out safe write and symlink refusal).
	listOut, err := w.runBoard("previews", "list", "--thread", "thr-1", "--json")
	if err != nil {
		t.Fatalf("board previews list: %v", err)
	}
	var listResp struct {
		Count    int                 `json:"count"`
		Previews []boardPreviewEntry `json:"previews"`
	}
	if uErr := json.Unmarshal([]byte(listOut), &listResp); uErr != nil {
		t.Fatalf("decode previews list: %v", uErr)
	}
	if listResp.Count != 1 || listResp.Previews[0].File != "shot_1.png" {
		t.Fatalf("unexpected previews list: %+v", listResp)
	}

	// Fetch to --out regular file.
	outDir := t.TempDir()
	outFile := filepath.Join(outDir, "preview.png")
	fetchOut, err := w.runBoard("previews", "fetch", "workstation", "shot_1.png", "--out", outFile, "--json")
	if err != nil {
		t.Fatalf("board previews fetch --out: %v", err)
	}
	if !strings.Contains(fetchOut, `"ok": true`) {
		t.Fatalf("unexpected fetch --out json: %s", fetchOut)
	}
	savedBytes, err := os.ReadFile(outFile) // #nosec G304 -- test reads temp output file
	if err != nil || !bytes.Equal(savedBytes, w.pngBytes) {
		t.Fatalf("saved preview mismatch: err=%v got=%q want=%q", err, savedBytes, w.pngBytes)
	}

	// Fetch via --thread convenience + --json base64 (no --out).
	fetchThreadOut, err := w.runBoard("previews", "fetch", "--thread", "thr-1", "--index", "0", "--json")
	if err != nil {
		t.Fatalf("board previews fetch --thread: %v", err)
	}
	var fetchB64 struct {
		Base64 string `json:"base64"`
	}
	if uErr := json.Unmarshal([]byte(fetchThreadOut), &fetchB64); uErr != nil {
		t.Fatalf("decode fetch base64: %v", uErr)
	}
	decoded, err := base64.StdEncoding.DecodeString(fetchB64.Base64)
	if err != nil || !bytes.Equal(decoded, w.pngBytes) {
		t.Fatalf("base64 preview mismatch: err=%v got=%q", err, decoded)
	}

	// Invalid preview filename rejected.
	if _, rErr := w.runBoard("previews", "fetch", "workstation", "../secret.png"); rErr == nil {
		t.Fatalf("expected invalid preview filename error")
	}

	// Symlink --out target MUST be refused without clobbering target!
	victim := filepath.Join(outDir, "victim.txt")
	if wErr := os.WriteFile(victim, []byte("untouched"), 0o600); wErr != nil {
		t.Fatalf("write victim: %v", wErr)
	}
	linkOut := filepath.Join(outDir, "link.png")
	if sErr := os.Symlink(victim, linkOut); sErr != nil {
		t.Fatalf("symlink: %v", sErr)
	}
	if _, rErr := w.runBoard("previews", "fetch", "workstation", "shot_1.png", "--out", linkOut); rErr == nil {
		t.Fatalf("SECURITY VIOLATION: previews fetch allowed writing to symlink --out")
	}
	gotVictim, readVictimErr := os.ReadFile(victim) // #nosec G304 -- test reads temp file
	if readVictimErr != nil || string(gotVictim) != "untouched" {
		t.Fatalf("symlink target was modified: err=%v got=%q", readVictimErr, string(gotVictim))
	}

	// 9. `mxtp board actions --json` lists all 7 queued actions on workstation.
	actOut, err := w.runBoard("actions", "--machine", "workstation", "--json")
	if err != nil {
		t.Fatalf("board actions --json: %v", err)
	}
	var actSnap coreboard.ActionsSnapshot
	if uErr := json.Unmarshal([]byte(actOut), &actSnap); uErr != nil {
		t.Fatalf("decode actions json: %v", uErr)
	}
	if len(actSnap.Pending) != 7 {
		t.Fatalf("expected 7 pending actions, got %d: %+v", len(actSnap.Pending), actSnap.Pending)
	}
}

func TestBoardCLILocalRemoteActionsAndStatusJSON(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)
	if err := os.MkdirAll(filepath.Dir(paths.Config), 0o700); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	cfgContent := "hub = \"https://hub.example.test\"\nclient_id = \"cid-local\"\ntoken = \"tok\"\nmachine = \"local-box\"\n"
	if err := os.WriteFile(paths.Config, []byte(cfgContent), 0o600); err != nil {
		t.Fatalf("write client.toml: %v", err)
	}

	var out, errOut bytes.Buffer
	if err := runBoardCLI(context.Background(), paths, []string{"remote-actions", "enable", "--json"}, &out, &errOut); err != nil {
		t.Fatalf("remote-actions enable --json: %v", err)
	}
	if !strings.Contains(out.String(), `"remote_actions_enabled": true`) {
		t.Fatalf("unexpected enable json: %s", out.String())
	}

	out.Reset()
	if err := runBoardCLI(context.Background(), paths, []string{"remote-actions", "status", "--json"}, &out, &errOut); err != nil {
		t.Fatalf("remote-actions status --json: %v", err)
	}
	if !strings.Contains(out.String(), `"remote_actions_enabled": true`) {
		t.Fatalf("unexpected status json: %s", out.String())
	}

	out.Reset()
	if err := runBoardCLI(context.Background(), paths, []string{"remote-actions", "disable", "--json"}, &out, &errOut); err != nil {
		t.Fatalf("remote-actions disable --json: %v", err)
	}
	if !strings.Contains(out.String(), `"remote_actions_enabled": false`) {
		t.Fatalf("unexpected disable json: %s", out.String())
	}

	out.Reset()
	if err := runBoardCLI(context.Background(), paths, []string{"status", "--local", "--json"}, &out, &errOut); err != nil {
		t.Fatalf("status --local --json: %v", err)
	}
	var rep coreboard.MachineReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("decode local status json: %v\n%s", err, out.String())
	}
	if rep.MachineName != "local-box" {
		t.Fatalf("expected machine_name=local-box, got %q", rep.MachineName)
	}
}

func TestBoardCLISecretRefusalCollisionMachineAndNits(t *testing.T) {
	w := newBoardCLITestWorld(t)

	// 1. CLI secret refusal (reply, signal raw, signal unicode-escaped, withdraw reason).
	syntheticGH := "ghp_" + strings.Repeat("b", 36)
	unicodeGH := `{"tok":"\u0067hp_` + strings.Repeat("b", 36) + `"}`
	if _, err := w.runBoard("reply", "thr-1", "token "+syntheticGH, "--machine", "workstation"); err == nil || !strings.Contains(err.Error(), "secret") {
		t.Fatalf("expected CLI reply secret refusal, got: %v", err)
	}
	if _, err := w.runBoard("signal", "wf-1", "deploy-wait", "--value", `{"tok":"`+syntheticGH+`"}`, "--machine", "workstation"); err == nil || !strings.Contains(err.Error(), "secret") {
		t.Fatalf("expected CLI signal raw secret refusal, got: %v", err)
	}
	if _, err := w.runBoard("signal", "wf-1", "deploy-wait", "--value", unicodeGH, "--machine", "workstation"); err == nil || !strings.Contains(err.Error(), "secret") {
		t.Fatalf("expected CLI signal unicode secret refusal, got: %v", err)
	}
	if _, err := w.runBoard("withdraw", "wf-1", "deploy-wait", "--reason", "leak "+syntheticGH, "--machine", "workstation"); err == nil || !strings.Contains(err.Error(), "secret") {
		t.Fatalf("expected CLI withdraw secret refusal, got: %v", err)
	}

	// 2. Nit 4: validateSafeOutPath rejects non-regular existing targets (e.g. /dev/null).
	if err := validateSafeOutPath("/dev/null"); err == nil || !strings.Contains(err.Error(), "non-regular") {
		t.Fatalf("expected non-regular file rejection for /dev/null, got: %v", err)
	}

	// 3. Nit 1: --machine matching a MachineName whose canonical MachineID has a collision suffix.
	clA, err := w.state.Writer.Clients.Pair("macbook", "user-a", "")
	if err != nil {
		t.Fatalf("pair macbook A: %v", err)
	}
	if _, pairErr := w.state.Writer.Clients.Pair("macbook", "user-b", ""); pairErr != nil {
		t.Fatalf("pair macbook B: %v", pairErr)
	}
	canonicalID := hubapi.CanonicalMachineID(w.state.Writer.Clients.List(), hubapi.Client{ID: clA.ID, Machine: clA.Machine})
	if canonicalID == "macbook" {
		t.Fatalf("expected collision suffix on canonical ID, got %q", canonicalID)
	}
	ctxObj := coreboard.ThreadContext{
		ThreadID:   "thr-mac",
		Messages:   []coreboard.ThreadContextMessage{{ID: "m1", Role: "user", Text: "hello mac", CreatedAt: "2026-06-01T10:00:00Z"}},
		TotalTurns: 1,
	}
	ctxBytes, err := json.Marshal(ctxObj)
	if err != nil {
		t.Fatalf("marshal ctx: %v", err)
	}
	ctxSum := sha256.Sum256(ctxBytes)
	ctxSHA := hex.EncodeToString(ctxSum[:])
	repBytes, err := json.Marshal(coreboard.MachineReport{
		SchemaVersion:        coreboard.SchemaVersion,
		MachineID:            "macbook",
		MachineName:          "macbook",
		CollectedAt:          uint64(time.Now().Unix()), // #nosec G115 -- current time is positive
		RemoteActionsEnabled: true,
		Threads: []coreboard.Thread{{
			ThreadID:  "thr-mac",
			ProjectID: "p-mac",
			Title:     "Mac thread",
			Status:    coreboard.ThreadWaitingOnYou,
			UpdatedAt: "2026-06-01T10:00:00Z",
			Blockers: []coreboard.Blocker{{
				Kind:             coreboard.BlockerWorkflowWait,
				Headline:         "Wait on mac",
				WorkflowRunID:    strPtrTest("wf-mac"),
				WorkflowWaitName: strPtrTest("wait-mac"),
			}},
			ContextRef: &coreboard.ThreadContextRef{SHA256: ctxSHA, MessageCount: 1, ByteLen: len(ctxBytes)},
		}},
	})
	if err != nil {
		t.Fatalf("marshal mac report: %v", err)
	}
	postAuth := func(method, path string, body []byte) {
		req, rErr := http.NewRequestWithContext(context.Background(), method, w.server.URL+path, bytes.NewReader(body))
		if rErr != nil {
			t.Fatalf("req: %v", rErr)
		}
		req.Header.Set("Authorization", "Bearer "+clA.Token)
		resp, dErr := w.server.Client().Do(req)
		if dErr != nil {
			t.Fatalf("%s %s: %v", method, path, dErr)
		}
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Errorf("close body: %v", closeErr)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s status=%d", method, path, resp.StatusCode)
		}
	}
	postAuth(http.MethodPost, "/api/board/report", repBytes)
	postAuth(http.MethodPut, "/api/board/contexts/"+ctxSHA, ctxBytes)

	// Passing --machine macbook (MachineName) resolves to canonicalID across reply/signal/resume/withdraw/context/actions.
	for _, args := range [][]string{
		{"reply", "thr-mac", "hi mac", "--machine", "macbook", "--json"},
		{"signal", "wf-mac", "wait-mac", "--value", `true`, "--machine", "macbook", "--json"},
		{"resume", "wf-mac", "--machine", "macbook", "--json"},
		{"withdraw", "wf-mac", "wait-mac", "--machine", "macbook", "--json"},
	} {
		out, rErr := w.runBoard(args...)
		if rErr != nil {
			t.Fatalf("mxtp board %v failed: %v", args, rErr)
		}
		var resp coreboard.ActionEnqueueResponse
		if uErr := json.Unmarshal([]byte(out), &resp); uErr != nil || resp.TargetMachineID != canonicalID {
			t.Fatalf("mxtp board %v: want target_machine_id=%q, got %s (err=%v)", args, canonicalID, out, uErr)
		}
	}
	if ctxOut, rErr := w.runBoard("context", ctxSHA, "--machine", "macbook", "--json"); rErr != nil || !strings.Contains(ctxOut, `"thr-mac"`) {
		t.Fatalf("context with colliding --machine failed: err=%v out=%s", rErr, ctxOut)
	}
	actOut, rErr := w.runBoard("actions", "--machine", "macbook", "--json")
	if rErr != nil {
		t.Fatalf("actions with colliding --machine failed: %v", rErr)
	}
	var actSnap coreboard.ActionsSnapshot
	if uErr := json.Unmarshal([]byte(actOut), &actSnap); uErr != nil || len(actSnap.Pending) != 4 {
		t.Fatalf("expected 4 pending actions for canonical %q, got %d (err=%v)", canonicalID, len(actSnap.Pending), uErr)
	}

	// 4. Nit 3: multiple context digests on a single machine suggest passing <sha256> directly.
	sha1 := strings.Repeat("a", 64)
	sha2 := strings.Repeat("b", 64)
	multiRepBytes, err := json.Marshal(coreboard.MachineReport{
		SchemaVersion:        coreboard.SchemaVersion,
		MachineID:            "macbook",
		MachineName:          "macbook",
		CollectedAt:          uint64(time.Now().Unix()), // #nosec G115 -- current time is positive
		RemoteActionsEnabled: true,
		Threads: []coreboard.Thread{{
			ThreadID:   "thr-multi",
			ProjectID:  "p-mac",
			Title:      "Multi digest",
			Status:     coreboard.ThreadWaitingOnYou,
			UpdatedAt:  "2026-06-01T10:01:00Z",
			ContextRef: &coreboard.ThreadContextRef{SHA256: sha1, MessageCount: 1, ByteLen: 16},
		}},
		WaitingOnYou: []coreboard.NeedItem{{
			ID:           "need-m",
			MachineID:    canonicalID,
			MachineName:  "macbook",
			ProjectTitle: "mac",
			ThreadID:     "thr-multi",
			Headline:     "Check",
			Kind:         coreboard.BlockerWorkflowWait,
			ContextRef:   &coreboard.ThreadContextRef{SHA256: sha2, MessageCount: 2, ByteLen: 32},
			UpdatedAt:    "2026-06-01T10:01:00Z",
		}},
	})
	if err != nil {
		t.Fatalf("marshal multi digest report: %v", err)
	}
	postAuth(http.MethodPost, "/api/board/report", multiRepBytes)
	if _, rErr := w.runBoard("context", "thr-multi"); rErr == nil || !strings.Contains(rErr.Error(), "pass <sha256>") {
		t.Fatalf("expected <sha256> disambiguation hint, got: %v", rErr)
	}
}
