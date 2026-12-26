package webviews

import (
	"bytes"
	"fmt"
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

func TestBuildBoardPageHubProxyBaseAndRemoteCards(t *testing.T) {
	t.Parallel()

	if !IsValidBase(OverlayHubBoardBase) || NormalizeBase(OverlayHubBoardBase) != OverlayHubBoardBase {
		t.Fatalf("OverlayHubBoardBase must be accepted by IsValidBase/NormalizeBase")
	}
	if IsValidBase("/__mixtape__/hub-board/extra") || NormalizeBase("/__mixtape__/hub-board/extra") != "" {
		t.Fatalf("subpaths beneath OverlayHubBoardBase must be rejected")
	}

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	localEnv := "env-local"
	remoteEnv := "env-remote"
	localRep := board.MachineReport{
		SchemaVersion:        board.SchemaVersion,
		MachineID:            "laptop",
		MachineName:          "laptop",
		EnvironmentID:        &localEnv,
		CollectedAt:          uint64(now.Unix()), // #nosec G115 -- fixed timestamp
		RemoteActionsEnabled: false,
		Projects:             []board.Project{{ProjectID: "p1", Title: "Mixtape", RepoName: "mixtape"}},
		Threads:              []board.Thread{{ThreadID: "thr-local", ProjectID: "p1", Title: "Local task", Status: board.ThreadWaitingOnYou, UpdatedAt: "1m ago"}},
		WaitingOnYou: []board.NeedItem{{
			ID:             "need-local",
			MachineID:      "laptop",
			MachineName:    "laptop",
			ProjectTitle:   "Mixtape",
			ThreadID:       "thr-local",
			Headline:       "Approve local change?",
			ContextSnippet: "Local prompt.",
			Kind:           board.BlockerAssistantQuestion,
			CanReplyViaCLI: true,
			UpdatedAt:      "1m ago",
			SourcePriority: 10,
		}},
	}
	remoteRep := board.MachineReport{
		SchemaVersion:        board.SchemaVersion,
		MachineID:            "studio-mac",
		MachineName:          "studio-mac",
		EnvironmentID:        &remoteEnv,
		CollectedAt:          uint64(now.Unix()), // #nosec G115 -- fixed timestamp
		RemoteActionsEnabled: true,
		Projects:             []board.Project{{ProjectID: "p1", Title: "Mixtape", RepoName: "mixtape"}},
		Threads:              []board.Thread{{ThreadID: "thr-remote", ProjectID: "p1", Title: "Remote task", Status: board.ThreadWaitingOnYou, UpdatedAt: "2m ago"}},
		WaitingOnYou: []board.NeedItem{{
			ID:             "need-remote",
			MachineID:      "studio-mac",
			MachineName:    "studio-mac",
			ProjectTitle:   "Mixtape",
			ThreadID:       "thr-remote",
			Headline:       "Approve remote deploy?",
			ContextSnippet: "Remote prompt.",
			Kind:           board.BlockerAssistantQuestion,
			CanReplyViaCLI: true,
			UpdatedAt:      "2m ago",
			SourcePriority: 20,
		}},
	}

	// 1. Remote card hydrated with valid HubBoardOrigin renders Open in Mixtape Hub link, zero passkey form.
	bpRemote := BuildBoardPage(BuildBoardPageInput{
		Page: Page{
			Title:   "Work Board",
			Section: "/board",
			Base:    OverlayHubBoardBase,
		},
		Reports:        []board.MachineReport{localRep, remoteRep},
		RequestedNeed:  "need-remote",
		ThisMachineID:  "laptop",
		BoardEmbed:     true,
		EmbedTheme:     "dark",
		HubBoardOrigin: "https://hub.example.test/",
		Now:            now,
	})
	var bufRemote bytes.Buffer
	if err := DefaultEngine().RenderPage(&bufRemote, "board.html", bpRemote); err != nil {
		t.Fatalf("RenderPage(remote): %v", err)
	}
	remoteHTML := bufRemote.String()
	for _, want := range []string{
		`data-base="/__mixtape__/hub-board"`,
		`/__mixtape__/hub-board/static/`,
		`action="/__mixtape__/hub-board/board"`,
		`data-board-remote-hub-link`,
		`href="https://hub.example.test/board?need=need-remote"`,
		`target="_blank" rel="noopener noreferrer"`,
		`Open in Mixtape Hub ↗`,
	} {
		if !strings.Contains(remoteHTML, want) {
			t.Errorf("remote embedded board HTML missing %q", want)
		}
	}
	for _, forbid := range []string{`action="/board/action"`, `/signin?next=/board`, `data-board-open-thread`, `style=`} {
		if strings.Contains(remoteHTML, forbid) {
			t.Errorf("remote embedded board HTML must not contain %q", forbid)
		}
	}

	// 2. Invalid HubBoardOrigin falls back to subtle note with zero link.
	bpNoOrigin := BuildBoardPage(BuildBoardPageInput{
		Page:           Page{Title: "Work Board", Section: "/board", Base: OverlayHubBoardBase},
		Reports:        []board.MachineReport{remoteRep},
		RequestedNeed:  "need-remote",
		ThisMachineID:  "laptop",
		BoardEmbed:     true,
		HubBoardOrigin: "javascript:alert(1)",
		Now:            now,
	})
	if bpNoOrigin.HubBoardOrigin != "" {
		t.Fatalf("invalid HubBoardOrigin must normalize to empty, got %q", bpNoOrigin.HubBoardOrigin)
	}
	var bufNoOrigin bytes.Buffer
	if err := DefaultEngine().RenderPage(&bufNoOrigin, "board.html", bpNoOrigin); err != nil {
		t.Fatalf("RenderPage(no origin): %v", err)
	}
	if !strings.Contains(bufNoOrigin.String(), "Open Mixtape Hub to reply.") {
		t.Errorf("expected fallback note when HubBoardOrigin is empty/invalid")
	}
	if strings.Contains(bufNoOrigin.String(), "javascript:") || strings.Contains(bufNoOrigin.String(), "Open in Mixtape Hub") {
		t.Errorf("invalid HubBoardOrigin must not emit a link")
	}

	// 3. Local card keeps full inline Quote & Cite + Reply composer even when SignedIn=false & RemoteActionsEnabled=false.
	bpLocal := BuildBoardPage(BuildBoardPageInput{
		Page:           Page{Title: "Work Board", Section: "/board", Base: OverlayHubBoardBase},
		Reports:        []board.MachineReport{localRep, remoteRep},
		RequestedNeed:  "need-local",
		ThisMachineID:  "laptop",
		BoardEmbed:     true,
		HubBoardOrigin: "https://hub.example.test",
		Now:            now,
	})
	var bufLocal bytes.Buffer
	if err := DefaultEngine().RenderPage(&bufLocal, "board.html", bpLocal); err != nil {
		t.Fatalf("RenderPage(local): %v", err)
	}
	localHTML := bufLocal.String()
	for _, want := range []string{
		`data-is-this-machine="1"`,
		`data-board-open-thread`,
		`data-quote-prompt`,
		`form method="post" action="/board/action"`,
	} {
		if !strings.Contains(localHTML, want) {
			t.Errorf("local embedded board HTML missing %q", want)
		}
	}
	if strings.Contains(localHTML, `data-board-remote-hub-link`) {
		t.Errorf("local card must not render remote hub link")
	}
}

func TestBoardBuilderEmitsTimeDataTsUnixAndSSRText(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	updatedAt := now.Add(-2 * time.Minute).Format(time.RFC3339)
	completedAt := now.Add(-1 * time.Hour).Format(time.RFC3339)
	noteAt := now.Add(-5 * time.Minute).Format(time.RFC3339)
	turnAt := now.Add(-3 * time.Minute).Format(time.RFC3339)

	if got := ParseBoardTimestampUnix(updatedAt); got != now.Add(-2*time.Minute).Unix() {
		t.Fatalf("ParseBoardTimestampUnix(%q) = %d, want %d", updatedAt, got, now.Add(-2*time.Minute).Unix())
	}
	if got := ParseBoardTimestampUnix("2m ago"); got != 0 {
		t.Fatalf("ParseBoardTimestampUnix humanized = %d, want 0", got)
	}

	rep := board.MachineReport{
		MachineID:            "m-ts",
		MachineName:          "laptop",
		CollectedAt:          uint64(now.Add(-30 * time.Second).Unix()),
		RemoteActionsEnabled: true,
		Projects:             []board.Project{{ProjectID: "p1", Title: "Mixtape"}},
		Threads: []board.Thread{{
			ThreadID:  "t1",
			ProjectID: "p1",
			Title:     "Live thread",
			Status:    board.ThreadActive,
			UpdatedAt: updatedAt,
		}},
		WaitingOnYou: []board.NeedItem{{
			ID:           "need-ts",
			MachineID:    "m-ts",
			MachineName:  "laptop",
			ProjectTitle: "Mixtape",
			ThreadID:     "t1",
			Kind:         board.BlockerAssistantQuestion,
			Headline:     "Need timestamp check",
			UpdatedAt:    updatedAt,
		}},
		RecentDone: []board.DoneItem{{
			ID:          "done-1",
			ProjectID:   "p1",
			Title:       "Shipped item",
			CompletedAt: &completedAt,
		}},
		AgentNotes: []board.AgentNote{{
			ProjectID: "p1",
			Kind:      board.AgentNoteAnnounce,
			Topic:     "Tests",
			Message:   "All green",
			CreatedAt: noteAt,
		}},
	}

	bp := BuildBoardPage(BuildBoardPageInput{
		Page:    Page{Title: "Work Board", Section: "/board"},
		Reports: []board.MachineReport{rep},
		RecentResults: []board.ActionResult{{
			OK:         true,
			Message:    "Replied",
			FinishedAt: uint64(now.Add(-1 * time.Minute).Unix()),
		}},
		HydrateContext: func(string, *board.ThreadContextRef, string) HydratedBoardContext {
			return HydrateThreadContext(&board.ThreadContext{
				TotalTurns: 2,
				Messages: []board.ThreadContextMessage{
					{ID: "m1", Role: "user", CreatedAt: turnAt, Text: "Earlier turn"},
					{ID: "m2", Role: "assistant", CreatedAt: updatedAt, Text: "Latest turn"},
				},
			}, now)
		},
		Now: now,
	})

	var buf bytes.Buffer
	if err := DefaultEngine().RenderPage(&buf, "board.html", bp); err != nil {
		t.Fatalf("RenderPage: %v", err)
	}
	html := buf.String()
	for _, want := range []string{
		`data-updated-unix="` + fmt.Sprintf("%d", now.Add(-2*time.Minute).Unix()) + `"`,
		`<time class="board-meta-time" data-ts-unix="` + fmt.Sprintf("%d", now.Add(-2*time.Minute).Unix()) + `">2m ago</time>`,
		`<time class="board-earlier-time" data-ts-unix="` + fmt.Sprintf("%d", now.Add(-3*time.Minute).Unix()) + `">3m ago</time>`,
		`<time class="board-task-time" data-ts-unix="` + fmt.Sprintf("%d", now.Add(-2*time.Minute).Unix()) + `">2m ago</time>`,
		`<time class="board-task-time" data-ts-unix="` + fmt.Sprintf("%d", now.Add(-1*time.Hour).Unix()) + `">1h ago</time>`,
		`<time class="board-note-time" data-ts-unix="` + fmt.Sprintf("%d", now.Add(-5*time.Minute).Unix()) + `">5m ago</time>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("board.html missing %q", want)
		}
	}
}
