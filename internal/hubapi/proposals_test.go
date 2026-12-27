package hubapi

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
)

func makeHookProposal(key, name, scriptBody string) catalog.NewProposal {
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	return catalog.NewProposal{
		Key:   key,
		Kind:  catalog.ProposalHook,
		Name:  name,
		Found: "Proposed via MCP propose_hook",
		Files: []catalog.ProposalFile{
			{
				Path:    "hook.toml",
				Content: b64("description = \"Hook " + name + "\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"run.sh\"\ntimeout = 15\n"),
			},
			{
				Path:       "run.sh",
				Content:    b64(scriptBody),
				Executable: true,
			},
		},
	}
}

func makeEditProposal(key, title, filePath, content string) catalog.NewProposal {
	return catalog.NewProposal{
		Key:   key,
		Kind:  catalog.ProposalEdit,
		Name:  title,
		Found: "Proposed via MCP propose_edit",
		Files: []catalog.ProposalFile{
			{
				Path:    filePath,
				Content: base64.StdEncoding.EncodeToString([]byte(content)),
			},
		},
	}
}

func TestSubmitAgentAutoSupersedesSameMachineHooks(t *testing.T) {
	ps := OpenProposals(t.TempDir())

	v1, created, err := ps.SubmitAgent("machine-a", makeHookProposal(
		"11111111111111111111111111111111", "coord-guard", "#!/bin/sh\necho v1\n",
	), AgentStageMeta{}, 1_700_000_100)
	if err != nil || !created {
		t.Fatalf("SubmitAgent v1: created=%v err=%v", created, err)
	}

	v2, created, err := ps.SubmitAgent("machine-a", makeHookProposal(
		"22222222222222222222222222222222", "coord-guard", "#!/bin/sh\necho v2\n",
	), AgentStageMeta{}, 1_700_000_200)
	if err != nil || !created {
		t.Fatalf("SubmitAgent v2: created=%v err=%v", created, err)
	}

	v3, created, err := ps.SubmitAgent("machine-a", makeHookProposal(
		"33333333333333333333333333333333", "coord-guard", "#!/bin/sh\necho v3\n",
	), AgentStageMeta{}, 1_700_000_300)
	if err != nil || !created {
		t.Fatalf("SubmitAgent v3: created=%v err=%v", created, err)
	}

	waiting := ps.Waiting()
	if len(waiting) != 1 || waiting[0].ID != v3.ID {
		t.Fatalf("Waiting() = %+v, want only v3 (%s)", waiting, v3.ID)
	}

	gotV1, ok1 := ps.Get(v1.ID)
	if !ok1 || gotV1.State != catalog.ProposalDeclined || !strings.Contains(gotV1.Note, "Superseded") || len(gotV1.Proposal.Files) != 0 {
		t.Fatalf("v1 = %+v, want declined/superseded with cleared files", gotV1)
	}
	gotV2, ok2 := ps.Get(v2.ID)
	if !ok2 || gotV2.State != catalog.ProposalDeclined || !strings.Contains(gotV2.Note, "Superseded") || len(gotV2.Proposal.Files) != 0 {
		t.Fatalf("v2 = %+v, want declined/superseded with cleared files", gotV2)
	}

	// Submitting for the same hook from machine-b must NOT supersede machine-a's v3.
	b1, created, err := ps.SubmitAgent("machine-b", makeHookProposal(
		"44444444444444444444444444444444", "coord-guard", "#!/bin/sh\necho from-b\n",
	), AgentStageMeta{}, 1_700_000_400)
	if err != nil || !created {
		t.Fatalf("SubmitAgent machine-b: created=%v err=%v", created, err)
	}

	waiting = ps.Waiting()
	if len(waiting) != 2 {
		t.Fatalf("Waiting() after machine-b = %d, want 2 (no cross-machine clobbering)", len(waiting))
	}
	gotV3, ok3 := ps.Get(v3.ID)
	if !ok3 || gotV3.State != catalog.ProposalWaiting {
		t.Fatalf("machine-a v3 must remain waiting after machine-b submit, got %+v", gotV3)
	}
	gotB1, okB := ps.Get(b1.ID)
	if !okB || gotB1.State != catalog.ProposalWaiting {
		t.Fatalf("machine-b b1 must be waiting, got %+v", gotB1)
	}
}

func TestSubmitAgentAutoSupersedesSameMachineEdits(t *testing.T) {
	ps := OpenProposals(t.TempDir())
	kn := KnowledgeEditTarget()
	pub := PublicSkillsEditTarget()
	proj := ProjectEditTarget(kernel.Slug("demo"))

	// Memory edit v1 -> v2 -> v3 on machine-a collapses to v3.
	m1, _, err := ps.SubmitAgent("machine-a", makeEditProposal(
		"11111111111111111111111111111111", "Update prefs v1", "memory/prefs.md", "# Prefs v1\n",
	), AgentStageMeta{EditTarget: &kn}, 1_700_000_100)
	if err != nil {
		t.Fatalf("m1: %v", err)
	}
	m2, _, err := ps.SubmitAgent("machine-a", makeEditProposal(
		"22222222222222222222222222222222", "Update prefs v2", "memory/prefs.md", "# Prefs v2\n",
	), AgentStageMeta{EditTarget: &kn}, 1_700_000_200)
	if err != nil {
		t.Fatalf("m2: %v", err)
	}
	// Nil EditTarget normalizes to knowledge, so v3 supersedes v2.
	m3, _, err := ps.SubmitAgent("machine-a", makeEditProposal(
		"33333333333333333333333333333333", "Update prefs v3", "memory/prefs.md", "# Prefs v3\n",
	), AgentStageMeta{}, 1_700_000_300)
	if err != nil {
		t.Fatalf("m3: %v", err)
	}

	// Same file from machine-b stays separate.
	mb, _, err := ps.SubmitAgent("machine-b", makeEditProposal(
		"44444444444444444444444444444444", "Prefs from B", "memory/prefs.md", "# Prefs B\n",
	), AgentStageMeta{EditTarget: &kn}, 1_700_000_350)
	if err != nil {
		t.Fatalf("mb: %v", err)
	}

	// Different file on machine-a stays separate.
	otherFile, _, err := ps.SubmitAgent("machine-a", makeEditProposal(
		"55555555555555555555555555555555", "Update notes", "memory/other.md", "# Other\n",
	), AgentStageMeta{EditTarget: &kn}, 1_700_000_400)
	if err != nil {
		t.Fatalf("otherFile: %v", err)
	}

	// Skill edits across knowledge, public-skills, and project scopes stay separate.
	skKn, _, err := ps.SubmitAgent("machine-a", makeEditProposal(
		"66666666666666666666666666666666", "Skill kn", "skills/deploy/SKILL.md", "# kn\n",
	), AgentStageMeta{EditTarget: &kn}, 1_700_000_500)
	if err != nil {
		t.Fatalf("skKn: %v", err)
	}
	skPub, _, err := ps.SubmitAgent("machine-a", makeEditProposal(
		"77777777777777777777777777777777", "Skill pub", "skills/deploy/SKILL.md", "# pub\n",
	), AgentStageMeta{EditTarget: &pub}, 1_700_000_600)
	if err != nil {
		t.Fatalf("skPub: %v", err)
	}
	skProj, _, err := ps.SubmitAgent("machine-a", makeEditProposal(
		"88888888888888888888888888888888", "Skill proj", "skills/deploy/SKILL.md", "# proj\n",
	), AgentStageMeta{EditTarget: &proj}, 1_700_000_700)
	if err != nil {
		t.Fatalf("skProj: %v", err)
	}
	// Updating skill in public-skills supersedes only skPub.
	skPubV2, _, err := ps.SubmitAgent("machine-a", makeEditProposal(
		"99999999999999999999999999999999", "Skill pub v2", "skills/deploy/SKILL.md", "# pub v2\n",
	), AgentStageMeta{EditTarget: &pub}, 1_700_000_800)
	if err != nil {
		t.Fatalf("skPubV2: %v", err)
	}

	waiting := ps.Waiting()
	if len(waiting) != 6 {
		t.Fatalf("Waiting() = %d, want 6 (m3, mb, otherFile, skKn, skProj, skPubV2)", len(waiting))
	}
	for _, gone := range []string{m1.ID, m2.ID, skPub.ID} {
		sp, ok := ps.Get(gone)
		if !ok || sp.State != catalog.ProposalDeclined || !strings.Contains(sp.Note, "Superseded") {
			t.Fatalf("expected %s to be superseded, got %+v", gone, sp)
		}
	}
	for _, keep := range []string{m3.ID, mb.ID, otherFile.ID, skKn.ID, skProj.ID, skPubV2.ID} {
		sp, ok := ps.Get(keep)
		if !ok || sp.State != catalog.ProposalWaiting {
			t.Fatalf("expected %s to remain waiting, got %+v", keep, sp)
		}
	}
}

func seedLegacyProposals(t *testing.T, stateDir string, list []StoredProposal) *Proposals {
	t.Helper()
	raw, err := json.Marshal(list)
	if err != nil {
		t.Fatalf("marshal legacy proposals: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, ProposalsFile), raw, 0o600); err != nil {
		t.Fatalf("write legacy proposals.json: %v", err)
	}
	return OpenProposals(stateDir)
}

func TestLegacyStackedHooksCascadeClearOnApproveAndDecline(t *testing.T) {
	for _, tc := range []struct {
		name   string
		action string // "approve-enable", "approve-paused", "decline"
	}{
		{name: "approve_enable", action: "approve-enable"},
		{name: "approve_paused", action: "approve-paused"},
		{name: "decline", action: "decline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			th := newTestHub(t, PasskeyOnlyAccess())
			cliAuth, ok := th.state.Writer.Tokens.Check(http.Header{"Authorization": {"Bearer " + th.cliToken}})
			if !ok {
				t.Fatalf("failed to verify CLI token")
			}

			legacy := []StoredProposal{
				{
					ID:            "legacy-a-v1",
					ClientID:      AgentClientPrefix + "machine-a",
					Machine:       "machine-a",
					User:          "agent",
					ReceivedAt:    1_700_000_100,
					State:         catalog.ProposalWaiting,
					AgentProposed: true,
					Proposal:      makeHookProposal("11111111111111111111111111111111", "coord-guard", "#!/bin/sh\necho v1\n"),
				},
				{
					ID:            "legacy-a-v2",
					ClientID:      AgentClientPrefix + "machine-a",
					Machine:       "machine-a",
					User:          "agent",
					ReceivedAt:    1_700_000_200,
					State:         catalog.ProposalWaiting,
					AgentProposed: true,
					Proposal:      makeHookProposal("22222222222222222222222222222222", "coord-guard", "#!/bin/sh\necho v2\n"),
				},
				{
					ID:            "legacy-a-v3",
					ClientID:      AgentClientPrefix + "machine-a",
					Machine:       "machine-a",
					User:          "agent",
					ReceivedAt:    1_700_000_300,
					State:         catalog.ProposalWaiting,
					AgentProposed: true,
					Proposal:      makeHookProposal("33333333333333333333333333333333", "coord-guard", "#!/bin/sh\necho v3\n"),
				},
				{
					ID:            "legacy-b-v1",
					ClientID:      AgentClientPrefix + "machine-b",
					Machine:       "machine-b",
					User:          "agent",
					ReceivedAt:    1_700_000_150,
					State:         catalog.ProposalWaiting,
					AgentProposed: true,
					Proposal:      makeHookProposal("44444444444444444444444444444444", "coord-guard", "#!/bin/sh\necho from-b\n"),
				},
			}
			th.state.Writer.Proposals = seedLegacyProposals(t, th.state.Writer.StateDir, legacy)

			switch tc.action {
			case "approve-enable":
				if _, _, err := ApproveProposalWithMode(th.state, CLIActor(cliAuth), "legacy-a-v3", ApproveModeEnable); err != nil {
					t.Fatalf("ApproveProposalWithMode(enable): %v", err)
				}
			case "approve-paused":
				if _, _, err := ApproveProposalWithMode(th.state, CLIActor(cliAuth), "legacy-a-v3", ApproveModePaused); err != nil {
					t.Fatalf("ApproveProposalWithMode(paused): %v", err)
				}
			case "decline":
				if err := DeclineProposal(th.state, CLIActor(cliAuth), "legacy-a-v3", "No thanks"); err != nil {
					t.Fatalf("DeclineProposal: %v", err)
				}
			}

			// Only machine-b's proposal may remain waiting; machine-a's v1 & v2 must never resurface.
			waiting := th.state.Writer.Proposals.Waiting()
			if len(waiting) != 1 || waiting[0].ID != "legacy-b-v1" {
				t.Fatalf("Waiting() = %+v, want only legacy-b-v1", waiting)
			}
			for _, id := range []string{"legacy-a-v1", "legacy-a-v2"} {
				sp, found := th.state.Writer.Proposals.Get(id)
				if !found || sp.State != catalog.ProposalDeclined || !strings.Contains(sp.Note, "Superseded") {
					t.Fatalf("expected %s cascade-superseded, got %+v", id, sp)
				}
			}
		})
	}
}

func TestLegacyStackedEditsCascadeClearOnApproveAndDecline(t *testing.T) {
	for _, approve := range []bool{true, false} {
		name := "decline"
		if approve {
			name = "approve"
		}
		t.Run(name, func(t *testing.T) {
			th := newTestHub(t, PasskeyOnlyAccess())
			cliAuth, ok := th.state.Writer.Tokens.Check(http.Header{"Authorization": {"Bearer " + th.cliToken}})
			if !ok {
				t.Fatalf("failed to verify CLI token")
			}
			kn := KnowledgeEditTarget()
			legacy := []StoredProposal{
				{
					ID:            "edit-a-v1",
					ClientID:      AgentClientPrefix + "machine-a",
					Machine:       "machine-a",
					User:          "agent",
					ReceivedAt:    1_700_000_100,
					State:         catalog.ProposalWaiting,
					AgentProposed: true,
					EditTarget:    &kn,
					Proposal:      makeEditProposal("11111111111111111111111111111111", "Prefs v1", "memory/prefs.md", "# v1\n"),
				},
				{
					ID:            "edit-a-v2",
					ClientID:      AgentClientPrefix + "machine-a",
					Machine:       "machine-a",
					User:          "agent",
					ReceivedAt:    1_700_000_200,
					State:         catalog.ProposalWaiting,
					AgentProposed: true,
					EditTarget:    &kn,
					Proposal:      makeEditProposal("22222222222222222222222222222222", "Prefs v2", "memory/prefs.md", "# v2\n"),
				},
				{
					ID:            "edit-a-v3",
					ClientID:      AgentClientPrefix + "machine-a",
					Machine:       "machine-a",
					User:          "agent",
					ReceivedAt:    1_700_000_300,
					State:         catalog.ProposalWaiting,
					AgentProposed: true,
					EditTarget:    &kn,
					Proposal:      makeEditProposal("33333333333333333333333333333333", "Prefs v3", "memory/prefs.md", "# v3\n"),
				},
			}
			th.state.Writer.Proposals = seedLegacyProposals(t, th.state.Writer.StateDir, legacy)

			if approve {
				if _, _, err := ApproveProposal(th.state, CLIActor(cliAuth), "edit-a-v3"); err != nil {
					t.Fatalf("ApproveProposal: %v", err)
				}
			} else {
				if err := DeclineProposal(th.state, CLIActor(cliAuth), "edit-a-v3", "Rejected"); err != nil {
					t.Fatalf("DeclineProposal: %v", err)
				}
			}

			if waiting := th.state.Writer.Proposals.Waiting(); len(waiting) != 0 {
				t.Fatalf("expected 0 waiting proposals after %s, got %+v", name, waiting)
			}
		})
	}
}

func TestSubmitClientAutoSupersedesSameClientOnly(t *testing.T) {
	ps := OpenProposals(t.TempDir())
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

	clientA := Client{ID: "client-a", Machine: "machine-a", User: "owner"}
	clientB := Client{ID: "client-b", Machine: "machine-b", User: "owner"}

	_, created, err := ps.Submit(clientA, catalog.NewProposal{
		Key:   "11111111111111111111111111111111",
		Kind:  catalog.ProposalNote,
		Name:  "prefs",
		Found: "~/.claude/projects/x/memory/prefs.md",
		Files: []catalog.ProposalFile{{Path: "prefs.md", Content: b64("# v1\n")}},
	}, 1_700_000_100)
	if err != nil || !created {
		t.Fatalf("Submit A v1: created=%v err=%v", created, err)
	}
	_, created, err = ps.Submit(clientA, catalog.NewProposal{
		Key:   "22222222222222222222222222222222",
		Kind:  catalog.ProposalNote,
		Name:  "prefs",
		Found: "~/.claude/projects/x/memory/prefs.md",
		Files: []catalog.ProposalFile{{Path: "prefs.md", Content: b64("# v2\n")}},
	}, 1_700_000_200)
	if err != nil || !created {
		t.Fatalf("Submit A v2: created=%v err=%v", created, err)
	}
	_, created, err = ps.Submit(clientB, catalog.NewProposal{
		Key:   "33333333333333333333333333333333",
		Kind:  catalog.ProposalNote,
		Name:  "prefs",
		Found: "~/.claude/projects/x/memory/prefs.md",
		Files: []catalog.ProposalFile{{Path: "prefs.md", Content: b64("# from B\n")}},
	}, 1_700_000_300)
	if err != nil || !created {
		t.Fatalf("Submit B v1: created=%v err=%v", created, err)
	}

	waiting := ps.Waiting()
	if len(waiting) != 2 {
		t.Fatalf("Waiting() = %d, want 2 (clientA v2 + clientB v1)", len(waiting))
	}
}
