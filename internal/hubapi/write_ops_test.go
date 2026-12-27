package hubapi

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/dream"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
)

func TestWriteOpsRemoveAgentWorkspaceLocksRefusesSymlinkAndDeletesState(t *testing.T) {
	state, actor, knowledge := setupWriteTestState(t)

	// 1. Connect an agent workspace and seed persisted AgentStates.
	res, err := ConnectAgentWorkspace(context.Background(), state, actor, ConnectAgentWorkspaceRequest{
		Slug:        "ops-bot",
		Provider:    coreagents.ProviderOpenBot.ID(),
		DisplayName: "Ops Bot",
	})
	if err != nil {
		t.Fatalf("ConnectAgentWorkspace: %v", err)
	}
	if len(res.Connected) != 1 || res.Connected[0].Slug != "ops-bot" {
		t.Fatalf("unexpected connect result: %+v", res)
	}
	slug := kernel.Slug("ops-bot")
	if state.AgentStates == nil {
		t.Fatalf("expected AgentStates initialized on test hub")
	}
	if sErr := state.AgentStates.Save(coreagents.SyncState{Slug: slug, Provider: coreagents.ProviderOpenBot, LastSyncAt: 12345}); sErr != nil {
		t.Fatalf("AgentStates.Save: %v", sErr)
	}

	genBefore := state.UIEvents.Current()
	if remErr := RemoveAgentWorkspace(state, actor, slug); remErr != nil {
		t.Fatalf("RemoveAgentWorkspace: %v", remErr)
	}
	if _, stErr := os.Stat(filepath.Join(knowledge, coreagents.WorkspacesDir, string(slug))); !os.IsNotExist(stErr) {
		t.Fatalf("expected workspace directory removed, stat err=%v", stErr)
	}
	if _, found, gErr := state.AgentStates.Load(slug); gErr != nil || found {
		t.Fatalf("expected AgentStates deleted after RemoveAgentWorkspace, found=%v err=%v", found, gErr)
	}
	if state.UIEvents.Current() <= genBefore {
		t.Fatalf("expected UIEvents bumped on RemoveAgentWorkspace")
	}

	// 2. Removing a symlinked workspace must fail with 400 and leave target untouched.
	outside := t.TempDir()
	if wErr := os.WriteFile(filepath.Join(outside, "keep.txt"), []byte("safe"), 0o600); wErr != nil {
		t.Fatalf("write outside keep.txt: %v", wErr)
	}
	wsParent := filepath.Join(knowledge, coreagents.WorkspacesDir)
	if mkErr := os.MkdirAll(wsParent, 0o750); mkErr != nil {
		t.Fatalf("mkdir workspaces: %v", mkErr)
	}
	if symErr := os.Symlink(outside, filepath.Join(wsParent, "sym-bot")); symErr != nil {
		t.Fatalf("symlink sym-bot: %v", symErr)
	}
	assertWriteStatus(t, RemoveAgentWorkspace(state, actor, kernel.Slug("sym-bot")), http.StatusBadRequest)
	if _, stErr := os.Stat(filepath.Join(outside, "keep.txt")); stErr != nil {
		t.Fatalf("symlink target was damaged: %v", stErr)
	}
}

func TestWriteOpsRemoveRoutineBackupRefusesSymlinkAndPrunesState(t *testing.T) {
	state, actor, knowledge := setupWriteTestState(t)

	slug := kernel.Slug("daily-check")
	rtDir := filepath.Join(knowledge, coreroutines.RoutinesDir, string(slug))
	if err := os.MkdirAll(rtDir, 0o750); err != nil {
		t.Fatalf("mkdir routine dir: %v", err)
	}
	cfg := coreroutines.RoutineConfig{
		Schema:     coreroutines.SchemaVersion,
		Slug:       slug,
		Source:     coreroutines.SourceT3,
		Machine:    "workstation",
		ExternalID: "sched-1",
		Title:      "Daily Check",
		Enabled:    true,
		Schedule:   coreroutines.ScheduleSpec{Type: coreroutines.ScheduleCron, Cron: "0 9 * * *"},
	}
	rawCfg, err := coreroutines.FormatRoutineConfig(cfg)
	if err != nil {
		t.Fatalf("FormatRoutineConfig: %v", err)
	}
	if err := os.WriteFile(filepath.Join(rtDir, coreroutines.ConfigFile), []byte(rawCfg), 0o600); err != nil {
		t.Fatalf("write routine.toml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(rtDir, coreroutines.PromptFile), []byte("Check status\n"), 0o600); err != nil {
		t.Fatalf("write PROMPT.md: %v", err)
	}
	runGitTest(t, knowledge, "add", "-A")
	runGitTest(t, knowledge, "commit", "-q", "-m", "seed routine")

	srcKey := RoutineSourceKey(coreroutines.SourceT3, "workstation")
	if err := state.RoutineStates.Save(coreroutines.SyncState{
		SourceKey: srcKey,
		Source:    coreroutines.SourceT3,
		Machine:   "workstation",
		Routines: map[kernel.Slug]coreroutines.RoutineSyncEntry{
			slug: {Slug: slug, ExternalID: "sched-1"},
		},
	}); err != nil {
		t.Fatalf("RoutineStates.Save: %v", err)
	}

	genBefore := state.UIEvents.Current()
	if err := RemoveRoutineBackup(state, actor, slug); err != nil {
		t.Fatalf("RemoveRoutineBackup: %v", err)
	}
	if _, stErr := os.Stat(rtDir); !os.IsNotExist(stErr) {
		t.Fatalf("expected routine dir removed, stat err=%v", stErr)
	}
	st, found, gErr := state.RoutineStates.Load(srcKey)
	if gErr != nil {
		t.Fatalf("RoutineStates.Get: %v", gErr)
	}
	if found {
		if _, stillThere := st.Routines[slug]; stillThere {
			t.Fatalf("expected slug pruned from RoutineStates, still present: %+v", st.Routines)
		}
	}
	if state.UIEvents.Current() <= genBefore {
		t.Fatalf("expected UIEvents bumped on RemoveRoutineBackup")
	}

	// Symlinked routine dir refused with 400.
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(knowledge, coreroutines.RoutinesDir, "sym-routine")); err != nil {
		t.Fatalf("symlink sym-routine: %v", err)
	}
	assertWriteStatus(t, RemoveRoutineBackup(state, actor, kernel.Slug("sym-routine")), http.StatusBadRequest)
}

func TestWriteOpsUpdateDreamConfigValidatesPairedMachineAndOneClickDisable(t *testing.T) {
	state, actor, knowledge := setupWriteTestState(t)

	if _, err := state.Writer.Clients.Pair("WorkStation-1", "dev", ""); err != nil {
		t.Fatalf("Clients.Pair: %v", err)
	}

	// 1. Unpaired machine is rejected with 400.
	enTrue := true
	_, err := UpdateDreamConfig(state, actor, DreamUpdateRequest{
		Enabled:     &enTrue,
		MachineSet:  true,
		Machine:     "unknown-box",
		MemoryScope: "suggest",
	})
	assertWriteStatus(t, err, http.StatusBadRequest)

	// 2. Paired machine matches case-insensitively and saves canonical name + deep_interval_days.
	deepDays := uint32(14)
	thresh := uint32(25)
	saved, err := UpdateDreamConfig(state, actor, DreamUpdateRequest{
		Enabled:           &enTrue,
		Cadence:           "weekly",
		SessionThreshold:  &thresh,
		DeepIntervalDays:  &deepDays,
		MachineSet:        true,
		Machine:           "workstation-1",
		AgentSet:          true,
		Agent:             "claude",
		MemoryScope:       "suggest",
		InstructionsScope: "off",
		SkillsScope:       "off",
	})
	if err != nil {
		t.Fatalf("UpdateDreamConfig valid: %v", err)
	}
	if !saved.Enabled || saved.Machine == nil || *saved.Machine != "WorkStation-1" {
		t.Fatalf("expected canonical paired machine WorkStation-1, got %+v", saved)
	}
	if saved.DeepIntervalDays != 14 || saved.SessionThreshold != 25 || saved.Agent == nil || *saved.Agent != dream.AgentClaudeCode {
		t.Fatalf("unexpected saved dream config: %+v", saved)
	}

	// 3. 1-click disable sets Enabled=false while preserving saved machine, cadence, and scopes.
	enFalse := false
	disabled, err := UpdateDreamConfig(state, actor, DreamUpdateRequest{
		Enabled: &enFalse,
		Machine: "ignored-during-disable",
	})
	if err != nil {
		t.Fatalf("UpdateDreamConfig disable: %v", err)
	}
	if disabled.Enabled {
		t.Fatalf("expected Enabled=false after 1-click disable")
	}
	reloaded := ReadDreamConfig(knowledge)
	if reloaded.Enabled || reloaded.Machine == nil || *reloaded.Machine != "WorkStation-1" || reloaded.DeepIntervalDays != 14 {
		t.Fatalf("1-click disable must preserve saved settings, got %+v", reloaded)
	}
}

func TestWriteOpsCookiesAndSettingsInvalidateAndPropagateErrors(t *testing.T) {
	state, actor, knowledge := setupWriteTestState(t)

	ch, err := OpenCookieHub(state.Writer.StateDir, state.Writer.Origin, state.UIEvents)
	if err != nil {
		t.Fatalf("OpenCookieHub: %v", err)
	}
	state.Cookies = ch

	// 1. ToggleCookies enables cookies, persists settings, and bumps UIEvents.
	genBefore := state.UIEvents.Current()
	if err := ToggleCookies(state, true); err != nil {
		t.Fatalf("ToggleCookies(true): %v", err)
	}
	if !state.Writer.Settings().Cookies {
		t.Fatalf("expected Settings.Cookies == true")
	}
	if state.UIEvents.Current() <= genBefore {
		t.Fatalf("expected UIEvents bumped on ToggleCookies")
	}

	// 2. Cookie mutations invalidate & bump UIEvents.
	genBefore = state.UIEvents.Current()
	if err := KeepCookieSite(state, "example.com", nil); err != nil {
		t.Fatalf("KeepCookieSite: %v", err)
	}
	if state.UIEvents.Current() <= genBefore {
		t.Fatalf("expected UIEvents bumped on KeepCookieSite")
	}
	if _, err := SetCookiesMode(state, "invalid-mode"); err == nil {
		t.Fatalf("expected error on invalid cookie mode")
	}
	if mode, err := SetCookiesMode(state, string(cookies.ModeBlocklist)); err != nil || mode != cookies.ModeBlocklist {
		t.Fatalf("SetCookiesMode(blocklist): mode=%q err=%v", mode, err)
	}

	// 3. SaveHubSettings commits artifacts.toml and invalidates UIEvents.
	artOn := true
	pushOn := true
	genBefore = state.UIEvents.Current()
	if err := SaveHubSettings(state, actor, HubSettingsRequest{
		PushAfterSave: &pushOn,
		Artifacts:     &artOn,
	}); err != nil {
		t.Fatalf("SaveHubSettings: %v", err)
	}
	if !state.Writer.Settings().PushAfterSave {
		t.Fatalf("expected PushAfterSave == true")
	}
	if state.UIEvents.Current() <= genBefore {
		t.Fatalf("expected UIEvents bumped on SaveHubSettings")
	}
	artRaw, rErr := os.ReadFile(filepath.Join(knowledge, filepath.FromSlash(artifacts.ArtifactsFile))) // #nosec G304 -- test dir
	if rErr != nil || !strings.Contains(string(artRaw), "enabled = true") {
		t.Fatalf("expected artifacts.toml enabled = true, err=%v raw=%q", rErr, string(artRaw))
	}

	// 4. SaveHubSettings refuses symlinked mixtape/artifacts.toml.
	artPath := filepath.Join(knowledge, filepath.FromSlash(artifacts.ArtifactsFile))
	if err := os.Remove(artPath); err != nil {
		t.Fatalf("remove artifacts.toml: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "victim.toml")
	if err := os.Symlink(outside, artPath); err != nil {
		t.Fatalf("symlink artifacts.toml: %v", err)
	}
	artOff := false
	if err := SaveHubSettings(state, actor, HubSettingsRequest{Artifacts: &artOff}); err == nil {
		t.Fatalf("expected SaveHubSettings to refuse symlinked artifacts.toml")
	}
	if _, stErr := os.Stat(outside); !os.IsNotExist(stErr) {
		t.Fatalf("symlink target should not have been created")
	}

	// 5. ToggleCookies propagates Cookies.On/Off error when cookie state dir becomes unwritable.
	cookieDir := filepath.Join(state.Writer.StateDir, "cookies")
	if err := os.RemoveAll(cookieDir); err != nil {
		t.Fatalf("remove cookie dir: %v", err)
	}
	// Replace cookies dir with a regular file so Cookies.Off() fails to save state.
	if err := os.WriteFile(cookieDir, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatalf("write blocker file: %v", err)
	}
	if err := ToggleCookies(state, false); err == nil {
		t.Fatalf("expected ToggleCookies(false) to propagate Cookies.Off() error")
	}
	if !state.Writer.Settings().Cookies {
		t.Fatalf("expected Settings.Cookies unchanged when Cookies.Off() fails")
	}
}

func TestWriteOpsBuildBoardActionAndMachinesAndTokens(t *testing.T) {
	// 1. BuildBoardAction covers all 4 action types cleanly.
	actReply := BuildBoardAction(BoardActionInput{Target: "thr-1", Message: "hello"})
	if v, ok := actReply.Value.(board.ActionReplyThread); !ok || v.ThreadID != "thr-1" || v.Message != "hello" {
		t.Fatalf("unexpected reply action: %#v", actReply.Value)
	}
	actSig := BuildBoardAction(BoardActionInput{ActionType: "signal_workflow", Target: "run-9", WaitName: "gate", Message: "go"})
	if v, ok := actSig.Value.(board.ActionSignalWorkflow); !ok || v.RunID != "run-9" || v.WaitName != "gate" || v.ValueJSON != `"go"` {
		t.Fatalf("unexpected signal action: %#v", actSig.Value)
	}
	actRes := BuildBoardAction(BoardActionInput{ActionType: "resume_workflow", RunID: "run-9"})
	if v, ok := actRes.Value.(board.ActionResumeWorkflow); !ok || v.RunID != "run-9" {
		t.Fatalf("unexpected resume action: %#v", actRes.Value)
	}
	actW := BuildBoardAction(BoardActionInput{ActionType: "withdraw_workflow", RunID: "run-9", WaitName: "gate", Reason: "cancel"})
	if v, ok := actW.Value.(board.ActionWithdrawWorkflow); !ok || v.RunID != "run-9" || v.Reason == nil || *v.Reason != "cancel" {
		t.Fatalf("unexpected withdraw action: %#v", actW.Value)
	}

	// 2. ForgetMachine refuses hub machine; UnpairMachineClient & CLI tokens bump UIEvents.
	state, _, _ := setupWriteTestState(t)
	state.HubName = "hub-box"
	assertWriteStatus(t, ForgetMachine(state, "HUB-BOX"), http.StatusBadRequest)

	cl, err := state.Writer.Clients.Pair("remote-box", "dev", "")
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}
	genBefore := state.UIEvents.Current()
	if uErr := UnpairMachineClient(state, cl.ID); uErr != nil {
		t.Fatalf("UnpairMachineClient: %v", uErr)
	}
	if state.Writer.Clients.Knows(cl.ID) {
		t.Fatalf("expected client unpaired")
	}
	if state.UIEvents.Current() <= genBefore {
		t.Fatalf("expected UIEvents bumped on UnpairMachineClient")
	}

	rec, rawTok, err := CreateCLIToken(state, "ci-token")
	if err != nil || rec.ID == "" || strings.TrimSpace(rawTok.Expose()) == "" {
		t.Fatalf("CreateCLIToken: rec=%+v err=%v", rec, err)
	}
	genBefore = state.UIEvents.Current()
	if err := RevokeCLIToken(state, rec.ID); err != nil {
		t.Fatalf("RevokeCLIToken: %v", err)
	}
	if state.UIEvents.Current() <= genBefore {
		t.Fatalf("expected UIEvents bumped on RevokeCLIToken")
	}
}
