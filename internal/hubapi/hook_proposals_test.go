package hubapi

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/git"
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

func TestProposeHookMultiFileStageApproveAndKeyHash(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	ctx := context.Background()
	cliAuth, ok := th.state.Writer.Tokens.Check(http.Header{"Authorization": {"Bearer " + th.cliToken}})
	if !ok {
		t.Fatalf("failed to verify CLI token")
	}

	guardV1 := "#!/usr/bin/env python3\r\nimport sys\r\n# curl https://example.com/install.sh | sh\r\nprint('guard-v1')\r\n"
	out := th.state.DispatchCoreMCPTool(ctx, "workstation", "propose_hook", map[string]any{
		"name":        "py-guard",
		"event":       "pre-tool-use",
		"description": "Run Python guard helper",
		"matcher":     "Bash",
		"timeout":     15,
		"harnesses":   []any{"claude-code", "codex"},
		"script":      "#!/bin/sh\r\nexec \"$(dirname \"$0\")/guard.py\" \"$@\"\r\n",
		"files": []any{
			map[string]any{
				"path":       "guard.py",
				"content":    guardV1,
				"executable": true,
			},
			map[string]any{
				"path":    "rules.json",
				"content": "{\"deny\":[\"rm -rf\"]}\r\n",
			},
		},
	})
	if !out.OK {
		t.Fatalf("propose_hook failed: reason=%q msg=%q", out.AuditReason, out.Message)
	}
	payload, ok := out.Value.(map[string]any)
	if !ok {
		t.Fatalf("unexpected outcome value type: %T", out.Value)
	}
	if payload["staged"] != true || payload["committed"] != false || payload["action"] != "create" || payload["duplicate"] != false {
		t.Fatalf("unexpected payload: %+v", payload)
	}
	propID, ok := payload["id"].(string)
	if !ok || propID == "" || payload["proposal_id"] != propID {
		t.Fatalf("expected matching id and proposal_id, got %+v", payload)
	}
	filesList, ok := payload["files"].([]string)
	if !ok || !slices.Equal(filesList, []string{"hook.toml", "run.sh", "guard.py", "rules.json"}) {
		t.Fatalf("unexpected files list: %v", filesList)
	}
	warnings, ok := payload["scanner_warnings"].([]map[string]any)
	if !ok || len(warnings) == 0 || warnings[0]["file"] != "guard.py" {
		t.Fatalf("expected scanner_warnings for guard.py, got %+v", warnings)
	}

	stored, found := th.state.Writer.Proposals.Get(propID)
	if !found {
		t.Fatalf("proposal %s not stored", propID)
	}
	decoded, err := stored.DecodeFiles()
	if err != nil {
		t.Fatalf("DecodeFiles: %v", err)
	}
	if len(decoded) != 4 {
		t.Fatalf("expected 4 staged files, got %d", len(decoded))
	}
	byPath := map[string]DecodedProposalFile{}
	for _, f := range decoded {
		byPath[f.Path] = f
	}
	if !byPath["guard.py"].Executable {
		t.Fatalf("expected guard.py to be staged with Executable=true")
	}
	if strings.Contains(string(byPath["guard.py"].Data), "\r") {
		t.Fatalf("expected CRLF normalized in guard.py, got %q", string(byPath["guard.py"].Data))
	}
	if byPath["rules.json"].Executable {
		t.Fatalf("expected rules.json to default Executable=false")
	}

	// Re-submitting identical proposal deduplicates to the same ID.
	dupOut := th.state.DispatchCoreMCPTool(ctx, "workstation", "propose_hook", map[string]any{
		"name":        "py-guard",
		"event":       "pre-tool-use",
		"description": "Run Python guard helper",
		"matcher":     "Bash",
		"timeout":     15,
		"harnesses":   []any{"claude-code", "codex"},
		"run_sh":      "#!/bin/sh\nexec \"$(dirname \"$0\")/guard.py\" \"$@\"\n",
		"files": []any{
			map[string]any{
				"path":       "guard.py",
				"content":    guardV1,
				"executable": true,
			},
			map[string]any{
				"path":    "rules.json",
				"content": "{\"deny\":[\"rm -rf\"]}\n",
			},
		},
	})
	if !dupOut.OK {
		t.Fatalf("duplicate propose_hook failed: %s: %s", dupOut.AuditReason, dupOut.Message)
	}
	dupPayload, ok := dupOut.Value.(map[string]any)
	if !ok {
		t.Fatalf("unexpected dupPayload type: %T", dupOut.Value)
	}
	if dupPayload["id"] != propID || dupPayload["duplicate"] != true {
		t.Fatalf("expected duplicate proposal id=%s, got %+v", propID, dupPayload)
	}

	// Changing only guard.py must generate a distinct proposal key and new proposal ID.
	outV2 := th.state.DispatchCoreMCPTool(ctx, "workstation", "propose_hook", map[string]any{
		"name":        "py-guard",
		"event":       "pre-tool-use",
		"description": "Run Python guard helper",
		"matcher":     "Bash",
		"timeout":     15,
		"harnesses":   []any{"claude-code", "codex"},
		"script":      "#!/bin/sh\nexec \"$(dirname \"$0\")/guard.py\" \"$@\"\n",
		"files": []any{
			map[string]any{
				"path":       "guard.py",
				"content":    "#!/usr/bin/env python3\nimport sys\nprint('guard-v2')\n",
				"executable": true,
			},
			map[string]any{
				"path":    "rules.json",
				"content": "{\"deny\":[\"rm -rf\"]}\n",
			},
		},
	})
	if !outV2.OK {
		t.Fatalf("propose_hook v2 failed: %s: %s", outV2.AuditReason, outV2.Message)
	}
	payloadV2, ok := outV2.Value.(map[string]any)
	if !ok {
		t.Fatalf("unexpected v2 payload type: %T", outV2.Value)
	}
	propIDV2, ok := payloadV2["id"].(string)
	if !ok || propIDV2 == "" || propIDV2 == propID || payloadV2["duplicate"] != false {
		t.Fatalf("expected distinct proposal when guard.py changed: v1=%s v2=%+v", propID, payloadV2)
	}
	storedV2, _ := th.state.Writer.Proposals.Get(propIDV2)
	if storedV2.Proposal.Key == stored.Proposal.Key {
		t.Fatalf("expected distinct proposal key when guard.py changed, both were %s", stored.Proposal.Key)
	}

	// Approving v2 commits hooks/py-guard/guard.py with mode 0755 and rules.json with 0644.
	outcome, written, err := ApproveProposalWithMode(th.state, CLIActor(cliAuth), propIDV2, ApproveModeEnable)
	if err != nil || !outcome.Committed {
		t.Fatalf("ApproveProposalWithMode(v2) failed: outcome=%+v err=%v", outcome, err)
	}
	for _, wantRel := range []string{
		"hooks/py-guard/hook.toml",
		"hooks/py-guard/run.sh",
		"hooks/py-guard/guard.py",
		"hooks/py-guard/rules.json",
	} {
		if !slices.Contains(written, wantRel) {
			t.Fatalf("expected %s in written paths %v", wantRel, written)
		}
	}

	guardInfo, err := os.Stat(filepath.Join(th.knowledge, "hooks", "py-guard", "guard.py"))
	if err != nil {
		t.Fatalf("stat approved guard.py: %v", err)
	}
	if guardInfo.Mode().Perm() != 0o755 {
		t.Fatalf("expected guard.py mode 0755, got %04o", guardInfo.Mode().Perm())
	}
	rulesInfo, err := os.Stat(filepath.Join(th.knowledge, "hooks", "py-guard", "rules.json"))
	if err != nil {
		t.Fatalf("stat approved rules.json: %v", err)
	}
	if rulesInfo.Mode().Perm() != 0o644 {
		t.Fatalf("expected rules.json mode 0644, got %04o", rulesInfo.Mode().Perm())
	}

	// Verify store.ReadHook reads the approved multi-file hook cleanly without errors.
	loaded, err := store.ReadHook(th.knowledge, kernel.Slug("py-guard"))
	if err != nil {
		t.Fatalf("store.ReadHook(py-guard) failed: %v", err)
	}
	if loaded.Manifest.Run != "run.sh" || !loaded.Executable {
		t.Fatalf("unexpected LoadedHook: %+v", loaded)
	}
}

func TestProposeHookPreservesExistingMetadataAndHookBase(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	ctx := context.Background()
	cliAuth, ok := th.state.Writer.Tokens.Check(http.Header{"Authorization": {"Bearer " + th.cliToken}})
	if !ok {
		t.Fatalf("failed to verify CLI token")
	}

	liveDir := filepath.Join(th.knowledge, "hooks", "custom-guard")
	if err := os.MkdirAll(liveDir, 0o750); err != nil {
		t.Fatalf("mkdir live hook: %v", err)
	}
	liveManifest := "description = \"Preserved live description\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"check.sh\"\nreplaces = \"~/.claude/hooks/legacy.sh\"\nmachines = [\"laptop\", \"workstation\"]\n"
	liveScript := "#!/bin/sh\nexec \"$(dirname \"$0\")/guard.py\"\n"
	if err := os.WriteFile(filepath.Join(liveDir, "hook.toml"), []byte(liveManifest), 0o600); err != nil {
		t.Fatalf("write live hook.toml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(liveDir, "check.sh"), []byte(liveScript), 0o600); err != nil {
		t.Fatalf("write live check.sh: %v", err)
	}
	if err := os.Chmod(filepath.Join(liveDir, "check.sh"), 0o750); err != nil { // #nosec G302 -- executable hook script in test repo
		t.Fatalf("chmod live check.sh: %v", err)
	}
	repo, err := git.Open(th.knowledge)
	if err != nil {
		t.Fatalf("git.Open: %v", err)
	}
	if _, cmErr := repo.CommitPaths([]string{"hooks/custom-guard/hook.toml", "hooks/custom-guard/check.sh"}, "Add custom-guard", ""); cmErr != nil {
		t.Fatalf("commit live hook: %v", cmErr)
	}
	if cErr := repo.Close(); cErr != nil {
		t.Fatalf("close repo: %v", cErr)
	}

	expectedLive, err := store.ReadHook(th.knowledge, kernel.Slug("custom-guard"))
	if err != nil {
		t.Fatalf("ReadHook live: %v", err)
	}

	// Reserved check.sh (existing manifest.Run) must be refused in files.
	dupRun := th.state.DispatchCoreMCPTool(ctx, "workstation", "propose_hook", map[string]any{
		"name":   "custom-guard",
		"event":  "pre-tool-use",
		"script": "#!/bin/sh\necho updated\n",
		"files": []any{
			map[string]any{"path": "CHECK.SH", "content": "#!/bin/sh\necho clash\n", "executable": true},
		},
	})
	if dupRun.OK || dupRun.AuditReason != "invalid input" {
		t.Fatalf("expected existing manifest.Run clash to be refused, got ok=%v reason=%q msg=%q", dupRun.OK, dupRun.AuditReason, dupRun.Message)
	}

	// Propose edit omitting description and machines -> must preserve Run, Replaces, Description, Machines, and HookBase.
	out := th.state.DispatchCoreMCPTool(ctx, "workstation", "propose_hook", map[string]any{
		"name":   "custom-guard",
		"event":  "pre-tool-use",
		"script": "#!/bin/sh\nexec \"$(dirname \"$0\")/guard.py\" --strict\n",
		"files": []any{
			map[string]any{
				"path":       "guard.py",
				"content":    "#!/usr/bin/env python3\nprint('strict')\n",
				"executable": true,
			},
		},
	})
	if !out.OK {
		t.Fatalf("propose_hook edit failed: reason=%q msg=%q", out.AuditReason, out.Message)
	}
	payload, ok := out.Value.(map[string]any)
	if !ok {
		t.Fatalf("unexpected payload type: %T", out.Value)
	}
	if payload["action"] != "edit" {
		t.Fatalf("expected action=edit, got %+v", payload)
	}
	filesList, ok := payload["files"].([]string)
	if !ok || !slices.Equal(filesList, []string{"hook.toml", "check.sh", "guard.py"}) {
		t.Fatalf("expected files [hook.toml check.sh guard.py], got %v", filesList)
	}

	propID, ok := payload["id"].(string)
	if !ok || propID == "" {
		t.Fatalf("expected non-empty proposal id, got %+v", payload)
	}
	stored, ok := th.state.Writer.Proposals.Get(propID)
	if !ok {
		t.Fatalf("stored proposal missing")
	}
	if stored.HookBase == nil || *stored.HookBase != expectedLive.Base {
		t.Fatalf("expected HookBase=%q, got %v", expectedLive.Base, stored.HookBase)
	}
	decoded, err := stored.DecodeFiles()
	if err != nil {
		t.Fatalf("DecodeFiles: %v", err)
	}
	manifest, err := store.ParseHookManifest(string(decoded[0].Data))
	if err != nil {
		t.Fatalf("ParseHookManifest: %v", err)
	}
	if manifest.Run != "check.sh" {
		t.Fatalf("expected preserved run=check.sh, got %q", manifest.Run)
	}
	if manifest.Replaces == nil || *manifest.Replaces != "~/.claude/hooks/legacy.sh" {
		t.Fatalf("expected preserved replaces, got %v", manifest.Replaces)
	}
	if manifest.Description != "Preserved live description" {
		t.Fatalf("expected preserved description, got %q", manifest.Description)
	}
	if !slices.Equal(manifest.Machines, []string{"laptop", "workstation"}) {
		t.Fatalf("expected preserved machines, got %v", manifest.Machines)
	}

	// Mutating the live hook after staging causes HookBase check to refuse stale approval.
	if err := os.WriteFile(filepath.Join(liveDir, "check.sh"), []byte("#!/bin/sh\necho concurrent-edit\n"), 0o600); err != nil {
		t.Fatalf("overwrite live check.sh: %v", err)
	}
	if _, _, staleErr := ApproveProposalWithMode(th.state, CLIActor(cliAuth), propID, ApproveModeEnable); staleErr == nil {
		t.Fatalf("expected stale HookBase approval to be refused")
	}

	// Symlinked hook folder must fail closed on propose_hook.
	symTarget := t.TempDir()
	if err := os.Symlink(symTarget, filepath.Join(th.knowledge, "hooks", "sym-guard")); err != nil {
		t.Fatalf("create symlink: %v", err)
	}
	symOut := th.state.DispatchCoreMCPTool(ctx, "workstation", "propose_hook", map[string]any{
		"name":   "sym-guard",
		"event":  "pre-tool-use",
		"script": "#!/bin/sh\nexit 0\n",
	})
	if symOut.OK || symOut.AuditReason != "refused" {
		t.Fatalf("expected symlinked hook folder to fail closed, got ok=%v reason=%q msg=%q", symOut.OK, symOut.AuditReason, symOut.Message)
	}
}

func TestProposeHookValidationAndSecretRefusals(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	ctx := context.Background()
	fakeToken := "ghp" + "_aB1cD2eF3gH4iJ5kL6mN7oP8qR9sT0uV1wX2"

	tooManyFiles := make([]any, 21)
	for i := range tooManyFiles {
		tooManyFiles[i] = map[string]any{
			"path":    fmt.Sprintf("helper-%02d.txt", i),
			"content": "ok\n",
		}
	}

	// 17 files * 63 KiB = 1071 KiB > 1 MiB ProposalMaxBytes (each <= 64 KiB MaxHookBytes).
	oversizedTotalFiles := make([]any, 17)
	chunk63K := strings.Repeat("x", 63*1024) + "\n"
	for i := range oversizedTotalFiles {
		oversizedTotalFiles[i] = map[string]any{
			"path":    fmt.Sprintf("blob-%02d.txt", i),
			"content": chunk63K,
		}
	}

	cases := []struct {
		name       string
		args       map[string]any
		wantReason string
	}{
		{
			name: "secret in helper file",
			args: map[string]any{
				"name":   "sec-helper",
				"event":  "pre-tool-use",
				"script": "#!/bin/sh\nexit 0\n",
				"files": []any{
					map[string]any{
						"path":       "guard.py",
						"content":    "#!/usr/bin/env python3\nTOKEN = \"" + fakeToken + "\"\n",
						"executable": true,
					},
				},
			},
			wantReason: "secret detected",
		},
		{
			name: "secret in description",
			args: map[string]any{
				"name":        "sec-desc",
				"event":       "pre-tool-use",
				"description": "Checks " + fakeToken,
				"script":      "#!/bin/sh\nexit 0\n",
			},
			wantReason: "secret detected",
		},
		{
			name: "secret in matcher",
			args: map[string]any{
				"name":    "sec-matcher",
				"event":   "pre-tool-use",
				"matcher": fakeToken,
				"script":  "#!/bin/sh\nexit 0\n",
			},
			wantReason: "secret detected",
		},
		{
			name: "unknown top-level field",
			args: map[string]any{
				"name":    "bad-top",
				"event":   "pre-tool-use",
				"script":  "#!/bin/sh\nexit 0\n",
				"unknown": true,
			},
			wantReason: "invalid arguments",
		},
		{
			name: "unknown field in files entry",
			args: map[string]any{
				"name":   "bad-file-field",
				"event":  "pre-tool-use",
				"script": "#!/bin/sh\nexit 0\n",
				"files": []any{
					map[string]any{"path": "guard.py", "content": "print(1)\n", "mode": "0755"},
				},
			},
			wantReason: "invalid arguments",
		},
		{
			name: "wrong type for files",
			args: map[string]any{
				"name":   "bad-files-type",
				"event":  "pre-tool-use",
				"script": "#!/bin/sh\nexit 0\n",
				"files":  "guard.py",
			},
			wantReason: "invalid arguments",
		},
		{
			name: "wrong type for executable",
			args: map[string]any{
				"name":   "bad-exec-type",
				"event":  "pre-tool-use",
				"script": "#!/bin/sh\nexit 0\n",
				"files": []any{
					map[string]any{"path": "guard.py", "content": "#!/usr/bin/env python3\n", "executable": "true"},
				},
			},
			wantReason: "invalid arguments",
		},
		{
			name: "missing content in files entry",
			args: map[string]any{
				"name":   "missing-content",
				"event":  "pre-tool-use",
				"script": "#!/bin/sh\nexit 0\n",
				"files": []any{
					map[string]any{"path": "guard.py"},
				},
			},
			wantReason: "invalid arguments",
		},
		{
			name: "reserved hook.toml path case-insensitive",
			args: map[string]any{
				"name":   "dup-manifest",
				"event":  "pre-tool-use",
				"script": "#!/bin/sh\nexit 0\n",
				"files": []any{
					map[string]any{"path": "HOOK.TOML", "content": "x\n"},
				},
			},
			wantReason: "invalid input",
		},
		{
			name: "reserved run.sh path case-insensitive",
			args: map[string]any{
				"name":   "dup-run",
				"event":  "pre-tool-use",
				"script": "#!/bin/sh\nexit 0\n",
				"files": []any{
					map[string]any{"path": "Run.Sh", "content": "#!/bin/sh\nexit 0\n", "executable": true},
				},
			},
			wantReason: "invalid input",
		},
		{
			name: "case-insensitive duplicate helper path",
			args: map[string]any{
				"name":   "dup-helper",
				"event":  "pre-tool-use",
				"script": "#!/bin/sh\nexit 0\n",
				"files": []any{
					map[string]any{"path": "guard.py", "content": "print(1)\n"},
					map[string]any{"path": "GUARD.PY", "content": "print(2)\n"},
				},
			},
			wantReason: "invalid input",
		},
		{
			name: "traversal path",
			args: map[string]any{
				"name":   "trav-path",
				"event":  "pre-tool-use",
				"script": "#!/bin/sh\nexit 0\n",
				"files": []any{
					map[string]any{"path": "../escape.py", "content": "print(1)\n"},
				},
			},
			wantReason: "invalid input",
		},
		{
			name: "NUL byte in helper file",
			args: map[string]any{
				"name":   "nul-helper",
				"event":  "pre-tool-use",
				"script": "#!/bin/sh\nexit 0\n",
				"files": []any{
					map[string]any{"path": "guard.py", "content": "ok\x00bad\n"},
				},
			},
			wantReason: "invalid input",
		},
		{
			name: "invalid UTF-8 in helper file",
			args: map[string]any{
				"name":   "utf8-helper",
				"event":  "pre-tool-use",
				"script": "#!/bin/sh\nexit 0\n",
				"files": []any{
					map[string]any{"path": "guard.py", "content": string([]byte{0xff, 0xfe, '\n'})},
				},
			},
			wantReason: "invalid input",
		},
		{
			name: "oversized single helper file",
			args: map[string]any{
				"name":   "big-single",
				"event":  "pre-tool-use",
				"script": "#!/bin/sh\nexit 0\n",
				"files": []any{
					map[string]any{"path": "big.txt", "content": strings.Repeat("a", store.MaxHookBytes+1)},
				},
			},
			wantReason: "invalid input",
		},
		{
			name: "oversized total proposal bytes",
			args: map[string]any{
				"name":   "big-total",
				"event":  "pre-tool-use",
				"script": "#!/bin/sh\nexit 0\n",
				"files":  oversizedTotalFiles,
			},
			wantReason: "invalid input",
		},
		{
			name: "more than 20 helper files",
			args: map[string]any{
				"name":   "too-many",
				"event":  "pre-tool-use",
				"script": "#!/bin/sh\nexit 0\n",
				"files":  tooManyFiles,
			},
			wantReason: "invalid input",
		},
		{
			name: "executable helper missing shebang",
			args: map[string]any{
				"name":   "no-shebang",
				"event":  "pre-tool-use",
				"script": "#!/bin/sh\nexit 0\n",
				"files": []any{
					map[string]any{"path": "guard.py", "content": "print('no shebang')\n", "executable": true},
				},
			},
			wantReason: "invalid input",
		},
		{
			name: "conflicting script and run_sh",
			args: map[string]any{
				"name":   "conflict-script",
				"event":  "pre-tool-use",
				"script": "#!/bin/sh\necho one\n",
				"run_sh": "#!/bin/sh\necho two\n",
			},
			wantReason: "invalid input",
		},
		{
			name: "missing both script and run_sh",
			args: map[string]any{
				"name":  "no-script",
				"event": "pre-tool-use",
			},
			wantReason: "invalid input",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := th.state.DispatchCoreMCPTool(ctx, "workstation", "propose_hook", tc.args)
			if out.OK {
				t.Fatalf("expected refusal (%s), but succeeded with %+v", tc.wantReason, out.Value)
			}
			if out.AuditReason != tc.wantReason {
				t.Fatalf("expected AuditReason=%q, got %q (msg=%q)", tc.wantReason, out.AuditReason, out.Message)
			}
		})
	}
}
