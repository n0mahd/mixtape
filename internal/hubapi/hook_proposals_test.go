package hubapi

import (
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/store"
)

func TestApproveProposalWithModeForHooks(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	cliAuth, ok := th.state.Writer.Tokens.Check(http.Header{"Authorization": {"Bearer " + th.cliToken}})
	if !ok {
		t.Fatalf("failed to verify CLI token")
	}
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

	// 1. Hook approved with ApproveModePaused writes `enabled = false` even if staged enabled.
	pausedProp, _, err := th.state.Writer.Proposals.SubmitAgent("workstation", catalog.NewProposal{
		Key:   "11111111111111111111111111111111",
		Kind:  catalog.ProposalHook,
		Name:  "paused-guard",
		Found: "Proposed via MCP propose_hook",
		Files: []catalog.ProposalFile{
			{
				Path:    "hook.toml",
				Content: b64("description = \"Pause me on approve\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"run.sh\"\ntimeout = 15\n"),
			},
			{
				Path:       "run.sh",
				Content:    b64("#!/bin/sh\nexit 0\n"),
				Executable: true,
			},
		},
	}, AgentStageMeta{}, 1_700_000_200)
	if err != nil {
		t.Fatalf("SubmitAgent paused-guard: %v", err)
	}

	// Invalid mode must be refused without touching disk or proposal state.
	if _, _, badErr := ApproveProposalWithMode(th.state, CLIActor(cliAuth), pausedProp.ID, HookApproveMode(99)); badErr == nil {
		t.Fatalf("expected invalid HookApproveMode to be refused")
	}
	if _, stErr := os.Stat(filepath.Join(th.knowledge, "hooks", "paused-guard", "hook.toml")); !os.IsNotExist(stErr) {
		t.Fatalf("invalid mode must not write hook.toml")
	}

	// Agent actor remains strictly forbidden for both modes.
	if _, _, aErr := ApproveProposalWithMode(th.state, AgentActor("workstation"), pausedProp.ID, ApproveModePaused); aErr == nil {
		t.Fatalf("agent must not approve paused hook proposal")
	}

	outcome, written, err := ApproveProposalWithMode(th.state, CLIActor(cliAuth), pausedProp.ID, ApproveModePaused)
	if err != nil || !outcome.Committed {
		t.Fatalf("ApproveProposalWithMode(paused) failed: outcome=%+v err=%v", outcome, err)
	}
	if len(written) != 2 {
		t.Fatalf("expected 2 written paths, got %v", written)
	}
	rawPaused, err := os.ReadFile(filepath.Join(th.knowledge, "hooks", "paused-guard", "hook.toml"))
	if err != nil {
		t.Fatalf("read paused hook.toml: %v", err)
	}
	if !strings.Contains(string(rawPaused), "enabled = false") {
		t.Fatalf("expected enabled = false in paused hook.toml, got:\n%s", rawPaused)
	}
	parsedPaused, err := store.ParseHookManifest(string(rawPaused))
	if err != nil {
		t.Fatalf("ParseHookManifest(paused): %v", err)
	}
	if parsedPaused.Enabled {
		t.Fatalf("expected parsedPaused.Enabled == false")
	}
	if decided, found := th.state.Writer.Proposals.Get(pausedProp.ID); !found || decided.State != catalog.ProposalApproved || decided.Note != "Approved paused" {
		t.Fatalf("unexpected decided proposal state: found=%v state=%v note=%q", found, decided.State, decided.Note)
	}

	// 2. Hook staged with `enabled = false` approved with ApproveModeEnable commits enabled.
	enableProp, _, err := th.state.Writer.Proposals.SubmitAgent("workstation", catalog.NewProposal{
		Key:   "22222222222222222222222222222222",
		Kind:  catalog.ProposalHook,
		Name:  "enabled-guard",
		Found: "Proposed via MCP propose_hook",
		Files: []catalog.ProposalFile{
			{
				Path:    "hook.toml",
				Content: b64("description = \"Enable me on approve\"\nevent = \"stop\"\nrun = \"run.sh\"\nenabled = false\n"),
			},
			{
				Path:       "run.sh",
				Content:    b64("#!/bin/sh\nexit 0\n"),
				Executable: false,
			},
		},
	}, AgentStageMeta{}, 1_700_000_201)
	if err != nil {
		t.Fatalf("SubmitAgent enabled-guard: %v", err)
	}
	outcome, _, err = ApproveProposalWithMode(th.state, CLIActor(cliAuth), enableProp.ID, ApproveModeEnable)
	if err != nil || !outcome.Committed {
		t.Fatalf("ApproveProposalWithMode(enable) failed: outcome=%+v err=%v", outcome, err)
	}
	rawEnabled, err := os.ReadFile(filepath.Join(th.knowledge, "hooks", "enabled-guard", "hook.toml"))
	if err != nil {
		t.Fatalf("read enabled hook.toml: %v", err)
	}
	if strings.Contains(string(rawEnabled), "enabled = false") {
		t.Fatalf("expected enabled hook.toml not to contain enabled = false, got:\n%s", rawEnabled)
	}
	parsedEnabled, err := store.ParseHookManifest(string(rawEnabled))
	if err != nil {
		t.Fatalf("ParseHookManifest(enabled): %v", err)
	}
	if !parsedEnabled.Enabled {
		t.Fatalf("expected parsedEnabled.Enabled == true")
	}
	info, err := os.Stat(filepath.Join(th.knowledge, "hooks", "enabled-guard", "run.sh"))
	if err != nil {
		t.Fatalf("stat run.sh: %v", err)
	}
	if info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("expected hook script to be executable, mode=%o", info.Mode().Perm())
	}

	// 3. Hook proposal with malformed hook.toml is refused at approval time.
	malformedProp, _, err := th.state.Writer.Proposals.SubmitAgent("workstation", catalog.NewProposal{
		Key:   "33333333333333333333333333333333",
		Kind:  catalog.ProposalHook,
		Name:  "broken-hook",
		Found: "Proposed via MCP propose_hook",
		Files: []catalog.ProposalFile{
			{
				Path:    "hook.toml",
				Content: b64("this is not valid toml = = =\n"),
			},
			{
				Path:       "run.sh",
				Content:    b64("#!/bin/sh\nexit 0\n"),
				Executable: true,
			},
		},
	}, AgentStageMeta{}, 1_700_000_202)
	if err != nil {
		t.Fatalf("SubmitAgent broken-hook: %v", err)
	}
	if _, _, badErr := ApproveProposalWithMode(th.state, CLIActor(cliAuth), malformedProp.ID, ApproveModeEnable); badErr == nil {
		t.Fatalf("expected malformed hook.toml to be refused on approval")
	}
}
