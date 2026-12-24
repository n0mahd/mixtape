package web_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/web"
	"github.com/n0mahd/mixtape/internal/webviews"
)

func strPtr(s string) *string { return &s }

func TestBoardFullPageReaderAndActions(t *testing.T) {
	t.Parallel()
	env := newTestHub(t)
	env.enrolAndSignIn()

	ctxPayload := board.ThreadContext{
		ThreadID: "thr-reader-1",
		Messages: []board.ThreadContextMessage{
			{
				ID:        "msg-1",
				Role:      "user",
				Text:      "Check the cache invalidation options and show a table.",
				CreatedAt: "10m ago",
			},
			{
				ID:        "msg-2",
				Role:      "assistant",
				Text:      "### Recommendation\n\nUse **versioned epoch keys** (`v2`).\n\n| Strategy | p99 |\n| --- | --- |\n| Epoch | 14ms |\n\n<script>alert('xss')</script>\n![pixel](https://evil.example/pixel.png)\n[Design doc](https://example.com/design)",
				CreatedAt: "2m ago",
			},
		},
		TotalTurns: 5,
		Truncated:  true,
	}
	ctxBytes, err := json.Marshal(ctxPayload)
	if err != nil {
		t.Fatalf("marshal context: %v", err)
	}
	sum := sha256.Sum256(ctxBytes)
	ctxSHA := hex.EncodeToString(sum[:])

	runCtx := board.ThreadContext{
		ThreadID: "thr-running-1",
		Messages: []board.ThreadContextMessage{
			{ID: "rm-1", Role: "user", Text: "Run the search suite.", CreatedAt: "8m ago"},
			{ID: "rm-2", Role: "assistant", Text: "Running **18 E2E search tests** across desktop & phone.", CreatedAt: "1m ago"},
		},
		TotalTurns: 2,
	}
	runCtxBytes, err := json.Marshal(runCtx)
	if err != nil {
		t.Fatalf("marshal running context: %v", err)
	}
	runSum := sha256.Sum256(runCtxBytes)
	runCtxSHA := hex.EncodeToString(runSum[:])

	now := uint64(1_800_000_000)
	prNum := uint64(412)
	rep := board.MachineReport{
		SchemaVersion:        board.SchemaVersion,
		MachineID:            "studio-mac",
		MachineName:          "studio-mac",
		CollectedAt:          now,
		RemoteActionsEnabled: true,
		Projects: []board.Project{
			{ProjectID: "p-api", Title: "api-gateway", RepoName: "api-gateway", HasBoardMd: true},
			{ProjectID: "p-web", Title: "storefront-web", RepoName: "storefront-web", HasBoardMd: true},
		},
		Threads: []board.Thread{
			{
				ThreadID:  "thr-reader-1",
				ProjectID: "p-api",
				Title:     "Cache invalidation strategy",
				Status:    board.ThreadWaitingOnYou,
				Branch:    strPtr("perf/cache-invalidation"),
				UpdatedAt: "2m ago",
				SubagentCounts: board.SubagentCounts{
					Running: 1,
					Total:   2,
				},
				PullRequests: []board.PR{{
					Repository: "n0mahd/api-gateway",
					Number:     prNum,
					URL:        "https://github.com/n0mahd/api-gateway/pull/412",
					Title:      "perf: versioned epoch keys",
					State:      board.PrOpen,
				}},
				ContextRef: &board.ThreadContextRef{
					SHA256:       ctxSHA,
					MessageCount: len(ctxPayload.Messages),
					ByteLen:      len(ctxBytes),
				},
			},
			{
				ThreadID:  "thr-running-1",
				ProjectID: "p-web",
				Title:     "Indexing catalog synonyms",
				Status:    board.ThreadActive,
				Branch:    strPtr("feat/fuzzy-search"),
				UpdatedAt: "1m ago",
				ContextRef: &board.ThreadContextRef{
					SHA256:       runCtxSHA,
					MessageCount: len(runCtx.Messages),
					ByteLen:      len(runCtxBytes),
				},
			},
		},
		WaitingOnYou: []board.NeedItem{
			{
				ID:             "need-ctx-1",
				MachineID:      "studio-mac",
				MachineName:    "studio-mac",
				ProjectTitle:   "api-gateway",
				ThreadID:       "thr-reader-1",
				Headline:       "Choose cache invalidation strategy",
				ContextSnippet: "Fallback snippet",
				Kind:           board.BlockerAssistantQuestion,
				Choices:        []string{"Use versioned epoch keys", "Use pub/sub"},
				CanReplyViaCLI: true,
				ContextRef: &board.ThreadContextRef{
					SHA256:       ctxSHA,
					MessageCount: len(ctxPayload.Messages),
					ByteLen:      len(ctxBytes),
				},
				UpdatedAt:      "2m ago",
				SourcePriority: 10,
			},
			{
				ID:             "need-fallback-2",
				MachineID:      "studio-mac",
				MachineName:    "studio-mac",
				ProjectTitle:   "storefront-web",
				ThreadID:       "thr-legacy-2",
				Headline:       "Legacy client without context_ref",
				ContextSnippet: "Legacy **markdown** snippet fallback.",
				Kind:           board.BlockerUserInputRequest,
				CanReplyViaCLI: false,
				UpdatedAt:      "5m ago",
				SourcePriority: 20,
			},
		},
		Workstreams: []board.Workstream{
			{
				ID:        "T-99",
				ProjectID: "p-api",
				Title:     "Merged PR waiting live verification",
				Phase:     board.WorkstreamMergedAwaitingDeploy,
				PRNumber:  &prNum,
				PRURL:     strPtr("https://github.com/n0mahd/api-gateway/pull/412"),
			},
		},
		RecentDone: []board.DoneItem{
			{
				ID:          "T-90",
				ProjectID:   "p-web",
				Title:       "Completed Safari sticky header fix",
				PROrCommit:  strPtr("#409"),
				CompletedAt: strPtr("1h ago"),
			},
		},
	}

	if _, err := env.state.Board.UpsertReport(rep); err != nil {
		t.Fatalf("UpsertReport: %v", err)
	}
	if err := env.state.Board.StoreContext("studio-mac", ctxSHA, ctxBytes); err != nil {
		t.Fatalf("StoreContext need: %v", err)
	}
	if err := env.state.Board.StoreContext("studio-mac", runCtxSHA, runCtxBytes); err != nil {
		t.Fatalf("StoreContext running: %v", err)
	}

	// 1. Default GET /board hydrates active card 1 Markdown, strips XSS/external img, shows earlier fold,
	//    renders exactly one <h1>, and keeps non-active cards & reader sheets lazy until requested.
	res, body := env.do(http.MethodGet, "/board", nil, map[string]string{"Accept": "text/html"})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /board status = %d", res.StatusCode)
	}
	if h1s := strings.Count(body, "<h1"); h1s != 1 {
		t.Errorf("GET /board rendered %d <h1> elements, want exactly 1", h1s)
	}
	for _, want := range []string{
		`data-active-tab="needs"`,
		`<h3>Recommendation</h3>`,
		`<strong>versioned epoch keys</strong>`,
		`<div class="board-md-table-wrap"><table>`,
		`target="_blank" rel="noopener noreferrer">Design doc</a>`,
		`Earlier in thread (1 message)`,
		`Check the cache invalidation options and show a table.`,
		`data-need-id="need-fallback-2"`,
		`data-need-lazy="1"`,
		`perf/cache-invalidation`,
		`PR #412`,
		`1 running · 2 subagents`,
		`Ready to deploy`,
		`Completed Safari sticky header fix`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /board missing %q", want)
		}
	}
	// On-demand hydration of Card 2 (?need=need-fallback-2) and Running reader (?reader=thr:studio-mac:thr-running-1).
	resCard2, bodyCard2 := env.do(http.MethodGet, "/board?need=need-fallback-2", nil, map[string]string{"Accept": "text/html"})
	if resCard2.StatusCode != http.StatusOK {
		t.Fatalf("GET /board?need=need-fallback-2 status = %d", resCard2.StatusCode)
	}
	for _, want := range []string{
		`Legacy <strong>markdown</strong> snippet fallback.`,
		`Open in T3 Code on studio-mac to respond to this item.`,
	} {
		if !strings.Contains(bodyCard2, want) {
			t.Errorf("GET /board?need=need-fallback-2 missing %q", want)
		}
	}
	resRunReader, bodyRunReader := env.do(http.MethodGet, "/board?tab=running&reader=thr:studio-mac:thr-running-1", nil, map[string]string{"Accept": "text/html"})
	if resRunReader.StatusCode != http.StatusOK {
		t.Fatalf("GET /board running reader status = %d", resRunReader.StatusCode)
	}
	if !strings.Contains(bodyRunReader, `Running <strong>18 E2E search tests</strong> across desktop &amp; phone.`) {
		t.Errorf("GET /board running reader missing hydrated thread context")
	}
	for _, bad := range []string{
		"<script>alert('xss')</script>",
		"evil.example/pixel.png",
		`src="https://evil.example`,
		"Merged ≠ Done",
		"coord.db",
		"[ANNOUNCE]",
		"[NOTE]",
	} {
		if strings.Contains(body, bad) {
			t.Errorf("GET /board leaked forbidden content %q", bad)
		}
	}

	// 2. Query params ?tab=running&project=storefront-web filter cleanly.
	resTab, bodyTab := env.do(http.MethodGet, "/board?tab=running&project=storefront-web", nil, map[string]string{"Accept": "text/html"})
	if resTab.StatusCode != http.StatusOK {
		t.Fatalf("GET /board?tab=running status = %d", resTab.StatusCode)
	}
	if !strings.Contains(bodyTab, `data-active-tab="running"`) {
		t.Errorf("expected active tab running")
	}
	if strings.Contains(bodyTab, `data-need-id="need-ctx-1"`) {
		t.Errorf("project filter should have excluded api-gateway need card")
	}
	if !strings.Contains(bodyTab, `data-need-id="need-fallback-2"`) {
		t.Errorf("project filter should have retained storefront-web need card")
	}

	// 3. POST /board/action returns clean JSON with Accept: application/json or X-Requested-With.
	form := url.Values{
		"csrf":        {env.csrf},
		"machine":     {"studio-mac"},
		"action_type": {"reply_thread"},
		"thread_id":   {"thr-reader-1"},
		"message":     {"Use versioned epoch keys"},
	}
	jsonRes, jsonBody := env.do(http.MethodPost, "/board/action", strings.NewReader(form.Encode()), map[string]string{
		"Content-Type":     "application/x-www-form-urlencoded",
		"Origin":           env.origin,
		"X-Requested-With": "XMLHttpRequest",
	})
	if jsonRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /board/action XHR status = %d body=%s", jsonRes.StatusCode, jsonBody)
	}
	var enq board.ActionEnqueueResponse
	if err := json.Unmarshal([]byte(jsonBody), &enq); err != nil {
		t.Fatalf("unmarshal action JSON: %v body=%s", err, jsonBody)
	}
	if !enq.OK || enq.ID == "" || enq.TargetMachineID != "studio-mac" || enq.ExpiresAt == 0 {
		t.Fatalf("unexpected ActionEnqueueResponse: %+v", enq)
	}

	// 4. Plain HTML POST /board/action preserves 303 /board?queued=1 redirect.
	form2 := url.Values{
		"csrf":        {env.csrf},
		"machine":     {"studio-mac"},
		"action_type": {"reply_thread"},
		"thread_id":   {"thr-reader-1"},
		"message":     {"Plain POST reply"},
	}
	redirRes, _ := env.do(http.MethodPost, "/board/action", strings.NewReader(form2.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
		"Accept":       "text/html",
	})
	if redirRes.StatusCode != http.StatusSeeOther || redirRes.Header.Get("Location") != "/board?queued=1" {
		t.Fatalf("plain POST /board/action expected 303 /board?queued=1, got %d %q", redirRes.StatusCode, redirRes.Header.Get("Location"))
	}
}

func TestBoardWaitingOnSubagentsRendersAsRunning(t *testing.T) {
	t.Parallel()
	env := newTestHub(t)
	env.enrolAndSignIn()

	rep := board.MachineReport{
		SchemaVersion: board.SchemaVersion,
		MachineID:     "devbox-1",
		MachineName:   "devbox-1",
		CollectedAt:   1_800_000_000,
		Projects: []board.Project{
			{ProjectID: "p-1", Title: "mixtape", RepoName: "mixtape"},
		},
		Threads: []board.Thread{
			{
				ThreadID:       "thr-completed-subagents",
				ProjectID:      "p-1",
				Title:          "Coordinator Completed Turn With Subagents",
				Status:         board.ThreadCompleted,
				UpdatedAt:      "1m ago",
				SubagentCounts: board.SubagentCounts{Running: 2, Completed: 1, Total: 3},
			},
			{
				ThreadID:       "thr-idle-subagents",
				ProjectID:      "p-1",
				Title:          "Coordinator Idle With Subagents",
				Status:         board.ThreadIdle,
				UpdatedAt:      "2m ago",
				SubagentCounts: board.SubagentCounts{Running: 1, Total: 1},
			},
			{
				ThreadID:       "thr-human-waiting",
				ProjectID:      "p-1",
				Title:          "Thread Waiting On Human Blocker",
				Status:         board.ThreadWaitingOnYou,
				UpdatedAt:      "3m ago",
				SubagentCounts: board.SubagentCounts{Running: 1, Total: 1},
			},
			{
				ThreadID:       "thr-completed-clean",
				ProjectID:      "p-1",
				Title:          "Thread Completed Cleanly",
				Status:         board.ThreadCompleted,
				UpdatedAt:      "4m ago",
				SubagentCounts: board.SubagentCounts{Running: 0, Completed: 2, Total: 2},
			},
		},
	}
	if _, err := env.state.Board.UpsertReport(rep); err != nil {
		t.Fatalf("UpsertReport: %v", err)
	}

	res, body := env.do(http.MethodGet, "/board?tab=running", nil, map[string]string{"Accept": "text/html"})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /board?tab=running status = %d", res.StatusCode)
	}

	assertRow := func(threadID, wantClass, wantLED, wantLabel string) {
		t.Helper()
		marker := `data-thread-id="` + threadID + `"`
		idx := strings.Index(body, marker)
		if idx < 0 {
			t.Fatalf("missing thread row %q in /board HTML", threadID)
		}
		btnStart := strings.LastIndex(body[:idx], "<button")
		btnEnd := strings.Index(body[idx:], "</button>")
		if btnStart < 0 || btnEnd < 0 {
			t.Fatalf("could not isolate button markup for %q", threadID)
		}
		rowHTML := body[btnStart : idx+btnEnd]
		if !strings.Contains(rowHTML, `class="board-list-row `+wantClass+`"`) {
			t.Errorf("%s: expected row class %q in %s", threadID, wantClass, rowHTML)
		}
		if !strings.Contains(rowHTML, `class="board-led `+wantLED+`"`) {
			t.Errorf("%s: expected LED class %q in %s", threadID, wantLED, rowHTML)
		}
		if !strings.Contains(rowHTML, `>`+wantLabel+`</span>`) {
			t.Errorf("%s: expected status label %q in %s", threadID, wantLabel, rowHTML)
		}
	}

	assertRow("thr-completed-subagents", "working", "pulse", "Running")
	assertRow("thr-idle-subagents", "working", "pulse", "Running")
	assertRow("thr-human-waiting", "waiting", "warn", "Waiting on you")
	assertRow("thr-completed-clean", "completed", "live", "Completed")
}

func TestBoardV2CalmUXCoordinatedVsPlainProject(t *testing.T) {
	t.Parallel()
	env := newTestHub(t)
	env.enrolAndSignIn()

	futureExp := "2099-01-01T00:15:00Z"
	wsName := "Offline Sync"
	prNum := uint64(209)
	rep := board.MachineReport{
		SchemaVersion:        board.SchemaVersion,
		MachineID:            "studio-mac",
		MachineName:          "studio-mac",
		CollectedAt:          1_800_000_000,
		RemoteActionsEnabled: true,
		Projects: []board.Project{
			{ProjectID: "p-coord", Title: "Pulse Sync", RepoName: "pulse-sync", HasBoardMd: true},
			{ProjectID: "p-plain", Title: "Notes CLI", RepoName: "notes-cli", HasBoardMd: false},
		},
		Threads: []board.Thread{
			{ThreadID: "thr-plain-1", ProjectID: "p-plain", Title: "Shell autocomplete for nested tags", Status: board.ThreadActive, UpdatedAt: "4m ago"},
		},
		Workstreams: []board.Workstream{
			{ID: "T-141", ProjectID: "p-coord", WorkstreamName: &wsName, Title: "Smarter retry pauses", Phase: board.WorkstreamMergedAwaitingDeploy, Notes: strPtr("deploy & verify live")},
			{ID: "T-142", ProjectID: "p-coord", WorkstreamName: &wsName, Title: "Packaging Mac app update", Phase: board.WorkstreamWorking},
			{ID: "T-143", ProjectID: "p-coord", WorkstreamName: &wsName, Title: "Clean up old snapshots", Phase: board.WorkstreamBlocked, Notes: strPtr("Blocked by: T-142 · subtask (wave-4)")},
		},
		RecentDone: []board.DoneItem{
			{ID: "T-140", ProjectID: "p-coord", WorkstreamName: &wsName, Title: "Save edits locally while offline", PRNumber: &prNum, PRURL: strPtr("https://github.com/n0mahd/pulse-sync/pull/209"), Notes: strPtr("All 12 tests passed · Live (2026-12-21T10:00)"), CompletedAt: strPtr("2h ago")},
		},
		WorkstreamSummaries: []board.WorkstreamSummary{
			{ProjectID: "p-coord", Slug: "offline-sync", Title: "Offline Sync", Status: board.SummaryReadyToDeploy, DoneCount: 3, TotalCount: 5, MergedCount: 2},
			{ProjectID: "p-coord", Slug: "device-pairing", Title: "Device Pairing", Status: board.SummaryLive, DoneCount: 3, TotalCount: 3},
		},
		ActiveLocks: []board.ActiveLock{
			{ProjectID: "p-coord", Resource: "mac-build", Owner: "worker-1", TaskID: "T-142", TaskTitle: "signing the Mac app", ExpiresAt: futureExp},
		},
		AgentNotes: []board.AgentNote{
			{ProjectID: "p-coord", Kind: board.AgentNoteEntry, Author: "worker-1", Topic: "Tests", Message: "Log header scrubbed: ••••", CreatedAt: "5m ago", Redacted: true},
		},
	}
	if _, err := env.state.Board.UpsertReport(rep); err != nil {
		t.Fatalf("UpsertReport: %v", err)
	}

	// 1. Coordinated project shows Level 1 feature cards, Ready to deploy, Working now, collapsed Up next, Activity drawer with busy lock + redacted note, and ZERO internal jargon or inline styles.
	resCoord, bodyCoord := env.do(http.MethodGet, "/board?tab=running&project=Pulse+Sync", nil, map[string]string{"Accept": "text/html"})
	if resCoord.StatusCode != http.StatusOK {
		t.Fatalf("GET coordinated board status = %d", resCoord.StatusCode)
	}
	for _, want := range []string{
		`data-feature-grid`,
		`Offline Sync`,
		`3 of 5 done`,
		`Device Pairing`,
		`3 of 3 done`,
		`Ready to deploy`,
		`Working now`,
		`Up next`,
		`data-activity-trigger`,
		`Mac busy`,
		`Busy right now`,
		`Mac build machine`,
		`signing the Mac app`,
		`Agent notes`,
		`Hidden token`,
		`A sensitive token was automatically hidden.`,
		`Shipped &amp; live`,
	} {
		if !strings.Contains(bodyCoord, want) {
			t.Errorf("coordinated /board missing %q", want)
		}
	}
	// On-demand Done reader sheet hydrates "Verified before shipping".
	resDoneReader, bodyDoneReader := env.do(http.MethodGet, "/board?tab=done&project=Pulse+Sync&reader=done:studio-mac:0", nil, map[string]string{"Accept": "text/html"})
	if resDoneReader.StatusCode != http.StatusOK {
		t.Fatalf("GET coordinated done reader status = %d", resDoneReader.StatusCode)
	}
	if !strings.Contains(bodyDoneReader, `Verified before shipping`) {
		t.Errorf("coordinated /board done reader missing Verified before shipping")
	}
	for _, bad := range []string{
		"coord.db",
		"T-141",
		"T-142",
		"T-143",
		"wave-4",
		"Blackboard",
		"[ANNOUNCE]",
		"[NOTE]",
		"Merged ≠ Done",
		`style="`,
	} {
		if strings.Contains(bodyCoord, bad) {
			t.Errorf("coordinated /board leaked forbidden jargon/inline-style %q", bad)
		}
	}

	// 2. Plain non-coordinator project must emit ZERO feature cards, ZERO Activity button/drawer, ZERO Ready to deploy / Up next chrome!
	resPlain, bodyPlain := env.do(http.MethodGet, "/board?tab=running&project=Notes+CLI", nil, map[string]string{"Accept": "text/html"})
	if resPlain.StatusCode != http.StatusOK {
		t.Fatalf("GET plain board status = %d", resPlain.StatusCode)
	}
	if !strings.Contains(bodyPlain, "Shell autocomplete for nested tags") {
		t.Errorf("plain /board missing active thread")
	}
	for _, leaked := range []string{
		`data-feature-grid`,
		`data-activity-trigger`,
		`data-activity-drawer`,
		`data-ws-group="ready-to-deploy"`,
		`data-ws-group="up-next"`,
	} {
		if strings.Contains(bodyPlain, leaked) {
			t.Errorf("plain non-coordinator /board leaked coordinator chrome %q", leaked)
		}
	}

	// 3. ws-* prefixed workstream names normalize to bare feature slugs across cards, rows, and ?feature= links.
	wsPrefixed := "ws-offline-sync"
	wsOther := "ws-fast-search"
	repPrefixed := board.MachineReport{
		SchemaVersion: board.SchemaVersion,
		MachineID:     "studio-mac",
		MachineName:   "studio-mac",
		CollectedAt:   1_800_000_010,
		Projects: []board.Project{
			{ProjectID: "p-ws", Title: "Sync Engine", RepoName: "sync-engine", HasBoardMd: true},
		},
		Workstreams: []board.Workstream{
			{ID: "T-201", ProjectID: "p-ws", WorkstreamName: &wsPrefixed, Title: "Retry offline queue", Phase: board.WorkstreamWorking},
			{ID: "T-202", ProjectID: "p-ws", WorkstreamName: &wsOther, Title: "Warm search index", Phase: board.WorkstreamWorking},
		},
		WorkstreamSummaries: []board.WorkstreamSummary{
			{ProjectID: "p-ws", Slug: "ws-offline-sync", Title: "ws-offline-sync", Status: board.SummaryInProgress, DoneCount: 1, TotalCount: 2},
			{ProjectID: "p-ws", Slug: "ws-fast-search", Title: "ws-fast-search", Status: board.SummaryInProgress, DoneCount: 0, TotalCount: 1},
		},
	}
	if _, err := env.state.Board.UpsertReport(repPrefixed); err != nil {
		t.Fatalf("UpsertReport prefixed: %v", err)
	}
	resWS, bodyWS := env.do(http.MethodGet, "/board?tab=running&project=Sync+Engine&feature=offline-sync", nil, map[string]string{"Accept": "text/html"})
	if resWS.StatusCode != http.StatusOK {
		t.Fatalf("GET ws-prefixed board status = %d", resWS.StatusCode)
	}
	if !strings.Contains(bodyWS, `data-feature-card="offline-sync"`) ||
		!strings.Contains(bodyWS, `aria-pressed="true"`) ||
		!strings.Contains(bodyWS, `data-feature="offline-sync"`) ||
		!strings.Contains(bodyWS, `Retry offline queue`) ||
		!strings.Contains(bodyWS, `data-feature-filter-row="running">`) {
		t.Errorf("expected ?feature=offline-sync to select ws-offline-sync card and match row feature slug")
	}
	if !strings.Contains(bodyWS, `data-feature-card="fast-search"`) || !strings.Contains(bodyWS, `data-feature="fast-search"`) {
		t.Errorf("expected ws-fast-search card and row to normalize to fast-search")
	}
	if strings.Contains(bodyWS, `feature=ws-`) || strings.Contains(bodyWS, `data-feature-card="ws-`) || strings.Contains(bodyWS, `data-feature="ws-`) {
		t.Errorf("rendered HTML leaked ws- prefix into feature filter links/slugs")
	}
}

func TestBoardMarkdownStrippingSharedThreadDedupAndSingleH1(t *testing.T) {
	t.Parallel()
	env := newTestHub(t)
	env.enrolAndSignIn()

	sharedCtx := board.ThreadContext{
		ThreadID: "thr-shared-1",
		Messages: []board.ThreadContextMessage{
			{ID: "m1", Role: "assistant", Text: "Shared coordinator summary across multiple items.", CreatedAt: "1m ago"},
		},
		TotalTurns: 1,
	}
	ctxBytes, err := json.Marshal(sharedCtx)
	if err != nil {
		t.Fatalf("marshal context: %v", err)
	}
	sum := sha256.Sum256(ctxBytes)
	ctxSHA := hex.EncodeToString(sum[:])

	rep := board.MachineReport{
		SchemaVersion:        board.SchemaVersion,
		MachineID:            "studio-mac",
		MachineName:          "studio-mac",
		CollectedAt:          1_800_000_000,
		RemoteActionsEnabled: true,
		Projects:             []board.Project{{ProjectID: "p-1", Title: "mixtape", RepoName: "mixtape", HasBoardMd: true}},
		Threads: []board.Thread{
			{
				ThreadID:   "thr-shared-1",
				ProjectID:  "p-1",
				Title:      "Fix `board.js` *scroll* bug",
				Status:     board.ThreadWaitingOnYou,
				UpdatedAt:  "1m ago",
				ContextRef: &board.ThreadContextRef{SHA256: ctxSHA, MessageCount: 1, ByteLen: len(ctxBytes)},
			},
		},
		WaitingOnYou: []board.NeedItem{
			{
				ID:             "need-shared-a",
				MachineID:      "studio-mac",
				MachineName:    "studio-mac",
				ProjectTitle:   "mixtape",
				ThreadID:       "thr-shared-1",
				Headline:       "Approve `Track A` **migration**?",
				ContextSnippet: "Specific prompt for Track A only.",
				Kind:           board.BlockerAssistantQuestion,
				CanReplyViaCLI: true,
				UpdatedAt:      "1m ago",
				SourcePriority: 10,
			},
			{
				ID:             "need-shared-b",
				MachineID:      "studio-mac",
				MachineName:    "studio-mac",
				ProjectTitle:   "mixtape",
				ThreadID:       "thr-shared-1",
				Headline:       "Approve `Track B` *rollout*?",
				ContextSnippet: "Specific prompt for Track B only.",
				Kind:           board.BlockerAssistantQuestion,
				CanReplyViaCLI: true,
				UpdatedAt:      "2m ago",
				SourcePriority: 20,
			},
		},
		RecentDone: []board.DoneItem{
			{
				ID:          "T-300",
				ProjectID:   "p-1",
				Title:       "Ship `mixtape.js` *PJAX* fixes",
				CompletedAt: strPtr("10m ago"),
			},
		},
	}
	if _, err := env.state.Board.UpsertReport(rep); err != nil {
		t.Fatalf("UpsertReport: %v", err)
	}
	if err := env.state.Board.StoreContext("studio-mac", ctxSHA, ctxBytes); err != nil {
		t.Fatalf("StoreContext: %v", err)
	}

	resA, bodyA := env.do(http.MethodGet, "/board", nil, map[string]string{"Accept": "text/html"})
	if resA.StatusCode != http.StatusOK {
		t.Fatalf("GET /board status = %d", resA.StatusCode)
	}
	if h1s := strings.Count(bodyA, "<h1"); h1s != 1 {
		t.Errorf("GET /board h1 count = %d, want 1", h1s)
	}
	for _, want := range []string{
		"Approve Track A migration?",
		"Ship mixtape.js PJAX fixes",
		"Specific prompt for Track A only.",
		"Shared coordinator summary across multiple items.",
	} {
		if !strings.Contains(bodyA, want) {
			t.Errorf("GET /board missing %q", want)
		}
	}
	for _, bad := range []string{
		"Approve `Track A`",
		"**migration**",
		"Ship `mixtape.js`",
		"*PJAX*",
	} {
		if strings.Contains(bodyA, bad) {
			t.Errorf("GET /board leaked raw markdown %q", bad)
		}
	}

	resB, bodyB := env.do(http.MethodGet, "/board?need=need-shared-b", nil, map[string]string{"Accept": "text/html"})
	if resB.StatusCode != http.StatusOK {
		t.Fatalf("GET /board?need=need-shared-b status = %d", resB.StatusCode)
	}
	if !strings.Contains(bodyB, "Approve Track B rollout?") || !strings.Contains(bodyB, "Specific prompt for Track B only.") {
		t.Errorf("GET /board?need=need-shared-b did not isolate Track B copy")
	}
}

func TestBoardQuoteMetadataAndCitations(t *testing.T) {
	t.Parallel()
	env := newTestHub(t)
	env.enrolAndSignIn()

	citText := "[Assistant quote](t3-citation://v1/env-report/thr-q1/msg-a1?text=2-second+debounce&start=0&end=17&prefix=&suffix=&comment=Ship+this+%3Cb%3Esafely%3C%2Fb%3E)"
	ctxObj := board.ThreadContext{
		ThreadID:   "thr-q1",
		TotalTurns: 3,
		Messages: []board.ThreadContextMessage{
			{ID: "msg-a1", Role: "assistant", Text: "2-second debounce cuts WAL lag.", CreatedAt: "8m ago"},
			{ID: "msg-u2", Role: "user", Text: citText, CreatedAt: "5m ago"},
			{ID: "msg-a3", Role: "assistant", Text: "Confirmed and ready to deploy.", CreatedAt: "1m ago"},
		},
	}
	ctxBytes, err := json.Marshal(ctxObj)
	if err != nil {
		t.Fatalf("marshal context: %v", err)
	}
	sum := sha256.Sum256(ctxBytes)
	ctxSHA := hex.EncodeToString(sum[:])

	rep := board.MachineReport{
		SchemaVersion:        board.SchemaVersion,
		MachineID:            "studio-mac",
		MachineName:          "studio-mac",
		EnvironmentID:        strPtr("env-report"),
		CollectedAt:          1_800_000_000,
		RemoteActionsEnabled: true,
		Projects:             []board.Project{{ProjectID: "p-1", Title: "mixtape", RepoName: "mixtape", HasBoardMd: true}},
		Threads: []board.Thread{{
			ThreadID:   "thr-q1",
			ProjectID:  "p-1",
			Title:      "Quote thread",
			Status:     board.ThreadWaitingOnYou,
			UpdatedAt:  "1m ago",
			ContextRef: &board.ThreadContextRef{SHA256: ctxSHA, MessageCount: 3, ByteLen: len(ctxBytes)},
		}},
		WaitingOnYou: []board.NeedItem{{
			ID:             "need-q1",
			MachineID:      "studio-mac",
			MachineName:    "studio-mac",
			ProjectTitle:   "mixtape",
			ThreadID:       "thr-q1",
			EnvironmentID:  strPtr("env-item-override"),
			Headline:       "Confirm quote metadata?",
			ContextSnippet: "Fallback",
			Kind:           board.BlockerAssistantQuestion,
			CanReplyViaCLI: true,
			ContextRef:     &board.ThreadContextRef{SHA256: ctxSHA, MessageCount: 3, ByteLen: len(ctxBytes)},
			UpdatedAt:      "1m ago",
			SourcePriority: 10,
		}},
		Workstreams: []board.Workstream{{
			ID:           "T-157",
			ProjectID:    "p-1",
			Title:        "Ready item with thread",
			Phase:        board.WorkstreamMergedAwaitingDeploy,
			ThreadRef:    strPtr("thr-q1"),
			Verification: strPtr("All citation checks passed"),
		}},
	}
	if _, err := env.state.Board.UpsertReport(rep); err != nil {
		t.Fatalf("UpsertReport: %v", err)
	}
	if err := env.state.Board.StoreContext("studio-mac", ctxSHA, ctxBytes); err != nil {
		t.Fatalf("StoreContext: %v", err)
	}

	res, body := env.do(http.MethodGet, "/board", nil, map[string]string{"Accept": "text/html"})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /board status = %d", res.StatusCode)
	}
	for _, want := range []string{
		`data-env-id="env-item-override"`,
		`data-thread-id="thr-q1"`,
		`data-message-id="msg-a3"`,
		`data-message-role="assistant"`,
		`data-message-id="msg-a1"`,
		`data-message-id="msg-u2"`,
		`data-quote-prompt`,
		`data-quote-list`,
		`<figure class="board-citation"><blockquote class="board-citation-quote">2-second debounce</blockquote><figcaption class="board-citation-comment">Ship this &lt;b&gt;safely&lt;/b&gt;</figcaption></figure>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /board missing %q", want)
		}
	}

	resR, bodyR := env.do(http.MethodGet, "/board?tab=running&reader=item:studio-mac:0", nil, map[string]string{"Accept": "text/html"})
	if resR.StatusCode != http.StatusOK {
		t.Fatalf("GET /board reader status = %d", resR.StatusCode)
	}
	for _, want := range []string{
		`data-env-id="env-report"`,
		`data-thread-id="thr-q1"`,
		`data-quote-source="summary"`,
		`data-message-id="msg-a3"`,
	} {
		if !strings.Contains(bodyR, want) {
			t.Errorf("GET /board reader missing %q", want)
		}
	}

	// POST /board/action must refuse URL-encoded secrets inside t3-citation://v1/... quotes/comments with 400.
	secretParams := url.Values{
		"text":    {"safe quote"},
		"start":   {"0"},
		"end":     {"10"},
		"prefix":  {""},
		"suffix":  {""},
		"comment": {"OPENAI_API_KEY=sk-proj-1234567890abcdef1234567890abcdef12345678"}, // pre-commit:allow-secret
	}
	secretCitation := "[Assistant quote](t3-citation://v1/env-report/thr-q1/msg-a3?" +
		strings.ReplaceAll(secretParams.Encode(), "+", "%20") + ")"
	badForm := url.Values{
		"csrf":        {env.csrf},
		"machine":     {"studio-mac"},
		"action_type": {"reply_thread"},
		"thread_id":   {"thr-q1"},
		"message":     {secretCitation},
	}
	badRes, badBody := env.do(http.MethodPost, "/board/action", strings.NewReader(badForm.Encode()), map[string]string{
		"Content-Type":     "application/x-www-form-urlencoded",
		"Origin":           env.origin,
		"X-Requested-With": "XMLHttpRequest",
	})
	if badRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST /board/action with encoded secret citation expected 400, got %d body=%s", badRes.StatusCode, badBody)
	}
	if !strings.Contains(strings.ToLower(badBody), "secret") {
		t.Errorf("expected secret refusal error message in body, got %q", badBody)
	}
}

func TestBoardEmbedModeHidesChromeAndPreservesHubFrameDeny(t *testing.T) {
	t.Parallel()
	env := newTestHub(t)
	env.enrolAndSignIn()

	// Non-embed Hub /board renders nav rail and has no embed markers.
	resFull, bodyFull := env.do(http.MethodGet, "/board", nil, nil)
	if resFull.StatusCode != http.StatusOK {
		t.Fatalf("GET /board: %d", resFull.StatusCode)
	}
	if !strings.Contains(bodyFull, `id="nav-rail"`) {
		t.Errorf("non-embed /board missing nav rail")
	}
	if strings.Contains(bodyFull, `data-board-embed="1"`) || strings.Contains(bodyFull, `data-board-new-chat`) {
		t.Errorf("non-embed /board must not emit embed-only attributes or + New chat")
	}
	if resFull.Header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("non-embed /board X-Frame-Options = %q, want DENY", resFull.Header.Get("X-Frame-Options"))
	}
	if !strings.Contains(resFull.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Errorf("non-embed /board CSP missing frame-ancestors 'none': %q", resFull.Header.Get("Content-Security-Policy"))
	}

	// Embedded Hub /board?embed=1&theme=dark hides chrome while strictly preserving Hub frame-ancestors 'none' & X-Frame-Options: DENY.
	resEmb, bodyEmb := env.do(http.MethodGet, "/board?embed=1&theme=dark", nil, nil)
	if resEmb.StatusCode != http.StatusOK {
		t.Fatalf("GET /board?embed=1&theme=dark: %d", resEmb.StatusCode)
	}
	if resEmb.Header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("Hub /board?embed=1 X-Frame-Options = %q, want DENY", resEmb.Header.Get("X-Frame-Options"))
	}
	if !strings.Contains(resEmb.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Errorf("Hub /board?embed=1 CSP must preserve frame-ancestors 'none': %q", resEmb.Header.Get("Content-Security-Policy"))
	}
	for _, want := range []string{
		`<html lang="en" class="board-embed" data-theme="dark">`,
		`data-board-embed="1"`,
		`data-board-new-chat`,
	} {
		if !strings.Contains(bodyEmb, want) {
			t.Errorf("GET /board?embed=1&theme=dark missing %q", want)
		}
	}
	for _, forbid := range []string{`id="nav-rail"`, `class="mobile-bar"`, `style=`} {
		if strings.Contains(bodyEmb, forbid) {
			t.Errorf("GET /board?embed=1&theme=dark must not contain %q", forbid)
		}
	}

	// Follow-up normal GET /board right after embed=1 must NOT be poisoned by HTML micro-cache.
	resAfter, bodyAfter := env.do(http.MethodGet, "/board", nil, nil)
	if resAfter.StatusCode != http.StatusOK {
		t.Fatalf("follow-up GET /board: %d", resAfter.StatusCode)
	}
	if !strings.Contains(bodyAfter, `id="nav-rail"`) {
		t.Errorf("follow-up GET /board missing nav rail (HTML micro-cache poisoned!)")
	}
	for _, forbid := range []string{`class="board-embed"`, `data-board-embed="1"`, `data-theme="dark"`, `/__mixtape__/hub-board`} {
		if strings.Contains(bodyAfter, forbid) {
			t.Errorf("follow-up GET /board must not contain %q", forbid)
		}
	}
}

func TestBoardEmbedHubBaseMachineIDAndRemoteHubLinks(t *testing.T) {
	t.Parallel()
	env := newTestHub(t)
	env.enrolAndSignIn()

	// Seed two machines: "local-laptop" (the requesting overlay machine) and "studio-mac" (remote machine)
	// plus a preview attachment on studio-mac to verify preview URL base prefixing.
	previewBytes := []byte("<!doctype html><h1>ok</h1>")
	previewSum := sha256.Sum256(previewBytes)
	previewSHA := hex.EncodeToString(previewSum[:])
	if err := env.state.Board.StorePreview("studio-mac", "chart-1.html", previewBytes, previewSHA); err != nil {
		t.Fatalf("StorePreview: %v", err)
	}
	localRep := board.MachineReport{
		SchemaVersion:        board.SchemaVersion,
		MachineID:            "local-laptop",
		MachineName:          "local-laptop",
		EnvironmentID:        strPtr("env-local"),
		CollectedAt:          1_800_000_000,
		RemoteActionsEnabled: false,
		Projects:             []board.Project{{ProjectID: "p1", Title: "Mixtape", RepoName: "mixtape"}},
		Threads:              []board.Thread{{ThreadID: "thr-local", ProjectID: "p1", Title: "Local thread", Status: board.ThreadWaitingOnYou, UpdatedAt: "1m ago"}},
		WaitingOnYou: []board.NeedItem{{
			ID:             "need-local",
			MachineID:      "local-laptop",
			MachineName:    "local-laptop",
			ProjectTitle:   "Mixtape",
			ThreadID:       "thr-local",
			Headline:       "Approve local card?",
			ContextSnippet: "Local question.",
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
		EnvironmentID:        strPtr("env-remote"),
		CollectedAt:          1_800_000_000,
		RemoteActionsEnabled: true,
		Projects:             []board.Project{{ProjectID: "p1", Title: "Mixtape", RepoName: "mixtape"}},
		Threads: []board.Thread{{
			ThreadID:  "thr-remote",
			ProjectID: "p1",
			Title:     "Remote thread",
			Status:    board.ThreadWaitingOnYou,
			UpdatedAt: "2m ago",
			Previews: []board.PreviewRef{{
				AttachmentID: "chart-1",
				Kind:         board.PreviewHTMLRender,
				Title:        "Bench chart",
				MIMEType:     strPtr("text/html"),
				SHA256:       strPtr(previewSHA),
			}},
		}},
		WaitingOnYou: []board.NeedItem{{
			ID:             "need-remote",
			MachineID:      "studio-mac",
			MachineName:    "studio-mac",
			ProjectTitle:   "Mixtape",
			ThreadID:       "thr-remote",
			Headline:       "Approve remote card?",
			ContextSnippet: "Remote question.",
			Kind:           board.BlockerAssistantQuestion,
			CanReplyViaCLI: true,
			UpdatedAt:      "2m ago",
			SourcePriority: 20,
		}},
	}
	if _, err := env.state.Board.UpsertReport(localRep); err != nil {
		t.Fatalf("UpsertReport(local): %v", err)
	}
	if _, err := env.state.Board.UpsertReport(remoteRep); err != nil {
		t.Fatalf("UpsertReport(remote): %v", err)
	}

	embedHeaders := map[string]string{
		web.BoardEmbedBaseHeader:      webviews.OverlayHubBoardBase,
		web.BoardOverlayMachineHeader: "local-laptop",
	}

	// 1. Local card: gets /__mixtape__/hub-board base, Hub still enforces frame-ancestors 'none',
	// and local card renders full inline Quote & Reply composer even without a passkey session cookie.
	resLocal, bodyLocal := env.do(http.MethodGet, "/board?embed=1&theme=dark&need=need-local", nil, embedHeaders)
	if resLocal.StatusCode != http.StatusOK {
		t.Fatalf("GET /board embed local: %d", resLocal.StatusCode)
	}
	if resLocal.Header.Get("X-Frame-Options") != "DENY" || !strings.Contains(resLocal.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Errorf("Hub must still enforce X-Frame-Options: DENY and frame-ancestors 'none'")
	}
	for _, want := range []string{
		`data-base="/__mixtape__/hub-board"`,
		`/__mixtape__/hub-board/static/`,
		`action="/__mixtape__/hub-board/board"`,
		`data-is-this-machine="1"`,
		`data-board-open-thread`,
		`data-quote-prompt`,
		`form method="post" action="/board/action"`,
	} {
		if !strings.Contains(bodyLocal, want) {
			t.Errorf("embedded local card missing %q", want)
		}
	}

	// 2. Remote card: renders Open in Mixtape Hub link with canonical Hub origin, prefixed preview URL, and NO passkey form.
	resRemote, bodyRemote := env.do(http.MethodGet, "/board?embed=1&theme=dark&need=need-remote", nil, embedHeaders)
	if resRemote.StatusCode != http.StatusOK {
		t.Fatalf("GET /board embed remote: %d", resRemote.StatusCode)
	}
	wantHubLink := `href="` + strings.TrimRight(env.origin, "/") + `/board?need=need-remote"`
	for _, want := range []string{
		`data-board-remote-hub-link`,
		wantHubLink,
		`Open in Mixtape Hub ↗`,
		`/__mixtape__/hub-board/board/preview/studio-mac/chart-1.html`,
	} {
		if !strings.Contains(bodyRemote, want) {
			t.Errorf("embedded remote card missing %q", want)
		}
	}
	for _, forbid := range []string{`action="/board/action"`, `/signin?next=/board`, `data-board-open-thread`, `style=`} {
		if strings.Contains(bodyRemote, forbid) {
			t.Errorf("embedded remote card must not contain %q", forbid)
		}
	}

	// 3. Untrusted X-Mixtape-Embed-Base or invalid X-Mixtape-Overlay-Machine must be strictly ignored.
	resBadBase, bodyBadBase := env.do(http.MethodGet, "/board?embed=1&need=need-local", nil, map[string]string{
		web.BoardEmbedBaseHeader:      "/evil/prefix",
		web.BoardOverlayMachineHeader: "../bad-machine",
	})
	if resBadBase.StatusCode != http.StatusOK {
		t.Fatalf("GET /board bad headers: %d", resBadBase.StatusCode)
	}
	for _, forbid := range []string{`/evil/prefix`, `data-base=`, `data-is-this-machine="1"`} {
		if strings.Contains(bodyBadBase, forbid) {
			t.Errorf("untrusted embed headers must be ignored; body contained %q", forbid)
		}
	}

	// 4. Follow-up normal GET /board right after embed+base request must NOT be poisoned.
	resNormal, bodyNormal := env.do(http.MethodGet, "/board", nil, nil)
	if resNormal.StatusCode != http.StatusOK {
		t.Fatalf("follow-up normal GET /board: %d", resNormal.StatusCode)
	}
	if !strings.Contains(bodyNormal, `id="nav-rail"`) {
		t.Errorf("follow-up normal GET /board missing nav rail")
	}
	for _, forbid := range []string{`/__mixtape__/hub-board`, `class="board-embed"`, `data-board-embed="1"`} {
		if strings.Contains(bodyNormal, forbid) {
			t.Errorf("follow-up normal GET /board poisoned with %q", forbid)
		}
	}
}
