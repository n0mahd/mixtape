package webviews

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/core/board"
)

func TestBuildBoardPageEmbedAndOverlayBase(t *testing.T) {
	t.Parallel()

	envID := "env-local-1"
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	rep := board.MachineReport{
		SchemaVersion: board.SchemaVersion,
		MachineID:     "devbox",
		MachineName:   "devbox",
		EnvironmentID: &envID,
		CollectedAt:   uint64(now.Unix()), // #nosec G115 -- fixed 2026 timestamp > 0
		Projects: []board.Project{
			{ProjectID: "p1", Title: "Mixtape", RepoName: "mixtape", HasBoardMd: true},
		},
		Threads: []board.Thread{
			{
				ThreadID:  "thr-need-1",
				ProjectID: "p1",
				Title:     "Approve embedded board rollout?",
				Status:    board.ThreadWaitingOnYou,
				UpdatedAt: "1m ago",
			},
		},
		WaitingOnYou: []board.NeedItem{
			{
				ID:             "need-1",
				MachineID:      "devbox",
				MachineName:    "devbox",
				ProjectTitle:   "Mixtape",
				ThreadID:       "thr-need-1",
				EnvironmentID:  &envID,
				Headline:       "Approve **embedded** board rollout?",
				ContextSnippet: "Ready to ship the unified Work Board.",
				Kind:           board.BlockerAssistantQuestion,
				Choices:        []string{"Ship it"},
				CanReplyViaCLI: true,
				UpdatedAt:      "1m ago",
				SourcePriority: 10,
			},
		},
	}

	bp := BuildBoardPage(BuildBoardPageInput{
		Page: Page{
			Title:   "Work Board",
			Section: "/board",
			Base:    OverlayBase,
		},
		Reports:        []board.MachineReport{rep},
		ThisMachineID:  "devbox",
		BoardEmbed:     true,
		EmbedTheme:     "DARK",
		BoardEventsURL: "/__mixtape__/board/events",
		Now:            now,
	})

	if !bp.BoardEmbed || !bp.Page.Embed {
		t.Fatalf("expected BoardEmbed and Page.Embed true")
	}
	if bp.EmbedTheme != "dark" || bp.Page.EmbedTheme != "dark" {
		t.Fatalf("EmbedTheme = (%q, %q), want dark", bp.EmbedTheme, bp.Page.EmbedTheme)
	}
	if NormalizeEmbedTheme("evil;color:red") != "" {
		t.Fatalf("invalid theme must normalize to empty")
	}
	if !IsValidBase(OverlayBase) || NormalizeBase(OverlayBase) != OverlayBase {
		t.Fatalf("OverlayBase must be accepted by IsValidBase/NormalizeBase")
	}

	var buf bytes.Buffer
	if err := DefaultEngine().RenderPage(&buf, "board.html", bp); err != nil {
		t.Fatalf("RenderPage(board.html): %v", err)
	}
	html := buf.String()

	for _, want := range []string{
		`<html lang="en" class="board-embed" data-theme="dark">`,
		`data-board-embed="1"`,
		`data-board-events-url="/__mixtape__/board/events"`,
		`/__mixtape__/static/`,
		`data-board-new-chat`,
		`data-board-open-thread`,
		`data-is-this-machine="1"`,
		`data-quote-prompt`,
		`data-quote-list`,
		`form method="post" action="/board/action"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("embedded board HTML missing %q", want)
		}
	}
	for _, forbid := range []string{`id="nav-rail"`, `class="mobile-bar"`, `style=`} {
		if strings.Contains(html, forbid) {
			t.Errorf("embedded board HTML must not contain %q", forbid)
		}
	}
}
