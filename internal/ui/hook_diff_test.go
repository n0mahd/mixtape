package ui

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/store"
)

func numberedLines(prefix string, count int) string {
	var b strings.Builder
	for i := 1; i <= count; i++ {
		fmt.Fprintf(&b, "%s_%04d()\n", prefix, i)
	}
	return b.String()
}

func TestSimpleLineDiffHunkInsertTopOf500LineScript(t *testing.T) {
	before := numberedLines("step", 500)
	after := "# new header comment\n" + before

	h := simpleLineDiffHunk("scripts/check.py", before, after)
	if h.Header != "scripts/check.py" {
		t.Fatalf("Header = %q, want scripts/check.py", h.Header)
	}
	if len(h.Lines) == 0 || len(h.Lines) >= 15 {
		t.Fatalf("got %d diff lines, want compact hunk (< 15 lines): %+v", len(h.Lines), h.Lines)
	}
	if !strings.HasPrefix(h.Lines[0].Text, "@@ -1,3 +1,4 @@") {
		t.Fatalf("first diff line = %q, want @@ -1,3 +1,4 @@", h.Lines[0].Text)
	}
	adds, dels := 0, 0
	for _, ln := range h.Lines {
		switch ln.Kind {
		case coreui.DiffLineAdd:
			adds++
		case coreui.DiffLineDel:
			dels++
		case coreui.DiffLineContext:
		}
	}
	if adds != 1 || dels != 0 {
		t.Fatalf("adds=%d dels=%d, want adds=1 dels=0", adds, dels)
	}
}

func TestSimpleLineDiffHunkUnchangedProducesEmpty(t *testing.T) {
	body := numberedLines("line", 100)
	h := simpleLineDiffHunk("hook.toml", body, body)
	if len(h.Lines) != 0 {
		t.Fatalf("unchanged file emitted %d diff lines, want 0", len(h.Lines))
	}
}

func TestSimpleLineDiffHunkEmptyInputs(t *testing.T) {
	t.Run("empty_to_nonempty", func(t *testing.T) {
		h := simpleLineDiffHunk("scripts/new.sh", "", "a\nb\n")
		if len(h.Lines) != 3 {
			t.Fatalf("got %d lines, want 3 (header + 2 adds): %+v", len(h.Lines), h.Lines)
		}
		if !strings.HasPrefix(h.Lines[0].Text, "@@ ") {
			t.Fatalf("first line = %q, want @@ header", h.Lines[0].Text)
		}
		if h.Lines[1].Kind != coreui.DiffLineAdd || h.Lines[1].Text != "a" ||
			h.Lines[2].Kind != coreui.DiffLineAdd || h.Lines[2].Text != "b" {
			t.Fatalf("unexpected diff lines: %+v", h.Lines)
		}
	})

	t.Run("nonempty_to_empty", func(t *testing.T) {
		h := simpleLineDiffHunk("scripts/old.sh", "a\nb\n", "")
		if len(h.Lines) != 3 {
			t.Fatalf("got %d lines, want 3 (header + 2 dels): %+v", len(h.Lines), h.Lines)
		}
		if !strings.HasPrefix(h.Lines[0].Text, "@@ ") {
			t.Fatalf("first line = %q, want @@ header", h.Lines[0].Text)
		}
		if h.Lines[1].Kind != coreui.DiffLineDel || h.Lines[1].Text != "a" ||
			h.Lines[2].Kind != coreui.DiffLineDel || h.Lines[2].Text != "b" {
			t.Fatalf("unexpected diff lines: %+v", h.Lines)
		}
	})

	t.Run("empty_to_empty", func(t *testing.T) {
		h := simpleLineDiffHunk("scripts/empty.sh", "", "")
		if len(h.Lines) != 0 {
			t.Fatalf("empty->empty emitted %d lines, want 0: %+v", len(h.Lines), h.Lines)
		}
		diff, ok := myersDiff(nil, nil)
		if !ok || len(diff) != 0 {
			t.Fatalf("myersDiff(nil, nil) = (%+v, %v), want (nil, true)", diff, ok)
		}
	})
}

func TestSimpleLineDiffHunkMultipleDisjointHunks(t *testing.T) {
	orig := strings.Split(strings.TrimSuffix(numberedLines("fn", 250), "\n"), "\n")
	mod := append([]string(nil), orig...)
	mod[4] = "fn_0005_updated()"
	mod[199] = "fn_0200_updated()"

	h := simpleLineDiffHunk("scripts/run.py", strings.Join(orig, "\n")+"\n", strings.Join(mod, "\n")+"\n")
	if len(h.Lines) >= 25 {
		t.Fatalf("expected 2 compact hunks (< 25 lines total), got %d lines", len(h.Lines))
	}
	headers := 0
	for _, ln := range h.Lines {
		if strings.HasPrefix(ln.Text, "@@ ") {
			headers++
		}
	}
	if headers != 2 {
		t.Fatalf("got %d hunk headers, want 2: %+v", headers, h.Lines)
	}
}

func TestSimpleLineDiffHunkPerFileCapAndHugeFallback(t *testing.T) {
	before := numberedLines("old_impl", 1000)
	after := numberedLines("new_impl", 1000)

	start := time.Now()
	h := simpleLineDiffHunk("scripts/big.py", before, after)
	elapsed := time.Since(start)

	if len(h.Lines) != maxDiffLinesPerFile {
		t.Fatalf("len(h.Lines) = %d, want capped %d", len(h.Lines), maxDiffLinesPerFile)
	}
	last := h.Lines[len(h.Lines)-1].Text
	if !strings.Contains(last, "more diff lines omitted") {
		t.Fatalf("last line = %q, want truncation notice", last)
	}
	if elapsed > 50*time.Millisecond {
		t.Fatalf("huge diff took %v, want < 50ms", elapsed)
	}
}

func TestMultiFile5x1000LineHookProposalBoundedAndFast(t *testing.T) {
	root := t.TempDir()
	knowledge := filepath.Join(root, "knowledge")
	hookDir := filepath.Join(knowledge, store.HooksDir, "big-hook")
	if err := os.MkdirAll(filepath.Join(hookDir, "scripts"), 0o700); err != nil {
		t.Fatalf("mkdir hookDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(hookDir, store.HookManifestName), []byte("name = \"big-hook\"\n"), 0o600); err != nil {
		t.Fatalf("write hook.toml: %v", err)
	}

	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	propFiles := []catalog.ProposalFile{
		{Path: store.HookManifestName, Content: b64("name = \"big-hook\"\ndescription = \"updated\"\n")},
	}
	for i := 1; i <= 5; i++ {
		rel := fmt.Sprintf("scripts/part_%d.py", i)
		oldBody := numberedLines(fmt.Sprintf("old_%d", i), 1000)
		newBody := numberedLines(fmt.Sprintf("new_%d", i), 1000)
		if err := os.WriteFile(filepath.Join(hookDir, rel), []byte(oldBody), 0o600); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
		propFiles = append(propFiles, catalog.ProposalFile{
			Path:    rel,
			Content: b64(newBody),
		})
	}

	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir stateDir: %v", err)
	}
	editTarget := hubapi.KnowledgeEditTarget()
	proposals := []hubapi.StoredProposal{
		{
			ID:         "p-big-edit",
			Machine:    "workstation",
			State:      catalog.ProposalWaiting,
			ReceivedAt: 1700000100,
			EditTarget: &editTarget,
			Proposal: catalog.NewProposal{
				Key:   "11111111111111111111111111111111",
				Kind:  catalog.ProposalHook,
				Name:  "big-hook",
				Files: propFiles,
			},
		},
	}
	rawProps, err := json.Marshal(proposals)
	if err != nil {
		t.Fatalf("marshal proposals: %v", err)
	}
	if wErr := os.WriteFile(filepath.Join(stateDir, hubapi.ProposalsFile), rawProps, 0o600); wErr != nil {
		t.Fatalf("write proposals.json: %v", wErr)
	}

	wr, err := hubapi.OpenWriter("https://hub.example.test", stateDir, 30*time.Minute)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	st := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", []string{"workstation"}, wr)
	t.Cleanup(st.Close)

	signedIn := coreui.AuthState{SignedIn: true, SyncState: coreui.SyncSynced, SyncLabel: "Synced"}
	start := time.Now()
	screen, err := BuildHubScreen(HubSource{
		State:    st,
		Snapshot: &hubapi.Snapshot{},
		Auth:     &signedIn,
		NowUnix:  1700000200,
	}, "/hooks", "")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("BuildHubScreen(/hooks): %v", err)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("BuildHubScreen(/hooks) for 5x1000-line proposal took %v, want < 500ms", elapsed)
	}

	var propRow *coreui.ListRow
	for _, sec := range screen.Sections {
		if sec.ID == "hook-proposals" && len(sec.Rows) > 0 {
			propRow = &sec.Rows[0]
			break
		}
	}
	if propRow == nil || propRow.Details == nil {
		t.Fatalf("missing hook-proposals row or details in screen: %+v", screen.Sections)
	}

	var diffSec, codeSec *coreui.Section
	for i := range propRow.Details.Sections {
		ds := &propRow.Details.Sections[i]
		switch {
		case strings.HasPrefix(ds.ID, "hook-prop-diff-"):
			diffSec = ds
		case strings.HasPrefix(ds.ID, "hook-prop-code-"):
			codeSec = ds
		}
	}
	if diffSec == nil {
		t.Fatalf("Edit proposal missing Changes against live hook diff section")
	}
	if diffSec.Collapsed {
		t.Fatalf("Changes against live hook section should not be collapsed")
	}

	totalDiffLines := 0
	sawOmitted := false
	for _, h := range diffSec.Diff {
		totalDiffLines += len(h.Lines)
		for _, ln := range h.Lines {
			if strings.Contains(ln.Text, "more diff lines omitted") {
				sawOmitted = true
			}
		}
	}
	if totalDiffLines > maxTotalDiffLines {
		t.Fatalf("total diff lines = %d, want <= %d", totalDiffLines, maxTotalDiffLines)
	}
	if !sawOmitted {
		t.Fatalf("expected truncation notice in capped multi-file diff")
	}

	if codeSec == nil {
		t.Fatalf("Edit proposal missing Proposed files section")
	}
	if !codeSec.Collapsible || !codeSec.Collapsed {
		t.Fatalf("Edit proposal Proposed files section: Collapsible=%v Collapsed=%v, want true/true",
			codeSec.Collapsible, codeSec.Collapsed)
	}
	codeJSON, mErr := json.Marshal(codeSec.Markdown)
	if mErr != nil {
		t.Fatalf("marshal Proposed files markdown: %v", mErr)
	}
	if !strings.Contains(string(codeJSON), "more lines") {
		t.Fatalf("expected bounded file preview truncation notice in Proposed files markdown")
	}
}

func TestNewHookProposalPreviewNotCollapsedAndBounded(t *testing.T) {
	root := t.TempDir()
	knowledge := filepath.Join(root, "knowledge")
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir stateDir: %v", err)
	}

	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	proposals := []hubapi.StoredProposal{
		{
			ID:         "p-new-hook",
			Machine:    "workstation",
			State:      catalog.ProposalWaiting,
			ReceivedAt: 1700000100,
			Proposal: catalog.NewProposal{
				Key:  "22222222222222222222222222222222",
				Kind: catalog.ProposalHook,
				Name: "brand-new-hook",
				Files: []catalog.ProposalFile{
					{Path: "scripts/main.py", Content: b64(numberedLines("stmt", 300))},
				},
			},
		},
	}
	rawProps, err := json.Marshal(proposals)
	if err != nil {
		t.Fatalf("marshal proposals: %v", err)
	}
	if wErr := os.WriteFile(filepath.Join(stateDir, hubapi.ProposalsFile), rawProps, 0o600); wErr != nil {
		t.Fatalf("write proposals.json: %v", wErr)
	}

	wr, err := hubapi.OpenWriter("https://hub.example.test", stateDir, 30*time.Minute)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	st := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", []string{"workstation"}, wr)
	t.Cleanup(st.Close)

	signedIn := coreui.AuthState{SignedIn: true, SyncState: coreui.SyncSynced, SyncLabel: "Synced"}
	screen, err := BuildHubScreen(HubSource{
		State:    st,
		Snapshot: &hubapi.Snapshot{},
		Auth:     &signedIn,
		NowUnix:  1700000200,
	}, "/hooks", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/hooks): %v", err)
	}

	var codeSec *coreui.Section
	for _, sec := range screen.Sections {
		if sec.ID == "hook-proposals" && len(sec.Rows) > 0 && sec.Rows[0].Details != nil {
			for i := range sec.Rows[0].Details.Sections {
				if strings.HasPrefix(sec.Rows[0].Details.Sections[i].ID, "hook-prop-code-") {
					codeSec = &sec.Rows[0].Details.Sections[i]
				}
			}
		}
	}
	if codeSec == nil {
		t.Fatalf("New hook proposal missing Proposed files section")
	}
	if codeSec.Collapsed {
		t.Fatalf("New hook proposal Proposed files should not be collapsed by default")
	}
	codeJSON, mErr := json.Marshal(codeSec.Markdown)
	if mErr != nil {
		t.Fatalf("marshal Proposed files markdown: %v", mErr)
	}
	if !strings.Contains(string(codeJSON), "... 180 more lines") {
		t.Fatalf("expected '... 180 more lines' in New hook proposal preview, got: %s", string(codeJSON))
	}
}
