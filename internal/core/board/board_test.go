package board

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/secret"
)

func strPtr(s string) *string { return &s }

func TestIDsJSONAndActionValidation(t *testing.T) {
	for _, good := range []string{"4237daf0-6ee9-41c7-ae22-0f9c82f8d2c9", "proj_alpha.1", "wait:approval-1", "T-109a"} {
		if !IsValidT3ID(good) {
			t.Errorf("IsValidT3ID(%q) = false", good)
		}
	}
	for _, bad := range []string{
		"", ".", "..", ".hidden", "-flag", "--help", "a/b", `a\b`, "a..b",
		"has space", "has\ttab", "has\nnewline", "has\x00nul", "$(id)", "a;b",
		"a\u200Bb", strings.Repeat("a", MaxT3IDBytes+1),
	} {
		if IsValidT3ID(bad) {
			t.Errorf("IsValidT3ID(%q) = true", bad)
		}
	}

	for _, good := range []string{"att_01", "preview-abc-123", "A1_b2"} {
		if !IsValidAttachmentID(good) {
			t.Errorf("IsValidAttachmentID(%q) = false", good)
		}
	}
	for _, bad := range []string{"", "-flag", "file.png", "../secret", "a/b", strings.Repeat("x", MaxAttachmentIDBytes+1)} {
		if IsValidAttachmentID(bad) {
			t.Errorf("IsValidAttachmentID(%q) = true", bad)
		}
	}

	for _, valid := range []string{
		"{}", "[]", "null", "true", "false", "0", "-0", "42", "-12.34e+5",
		`"hello\n\t\"\\\/\b\f\r\u1234"`,
		` {"approved": true, "items": [1, 2.5, null, {"k": "v"}]} `,
		strings.Repeat("[", MaxJSONDepth) + strings.Repeat("]", MaxJSONDepth),
	} {
		if !IsValidJSON(valid) {
			t.Errorf("IsValidJSON(%q) = false", valid)
		}
	}
	for _, invalid := range []string{
		"", "   ", "not json", "{{{", "--flag", `{"a":1} trailing`,
		`[1, 2,]`, `{"a": 1,}`, "01", "-01", ".5", "1.", "1e",
		"\"unescaped\nnewline\"", "\"bad\\x41escape\"", `"short\u123"`, "tru",
		strings.Repeat("[", MaxJSONDepth+1) + strings.Repeat("]", MaxJSONDepth+1),
		strings.Repeat(`{"a":`, MaxJSONDepth+1) + "1" + strings.Repeat("}", MaxJSONDepth+1),
	} {
		if IsValidJSON(invalid) {
			t.Errorf("IsValidJSON(%q) = true", invalid)
		}
	}

	if WorkstreamMergedAwaitingDeploy.IsDone() || !WorkstreamDone.IsDone() {
		t.Fatal("Merged != Done invariant violated")
	}

	sig := Action{Value: ActionSignalWorkflow{RunID: "run-1", WaitName: "approval", ValueJSON: `{"approved":true}`}}
	if err := sig.Validate(); err != nil {
		t.Fatalf("valid signal action rejected: %v", err)
	}
	badSig := Action{Value: ActionSignalWorkflow{RunID: "run-1", WaitName: "approval", ValueJSON: "not json"}}
	var ve ValidationError
	if err := badSig.Validate(); !errors.As(err, &ve) || ve.Kind != ErrInvalidJSON {
		t.Fatalf("expected ErrInvalidJSON, got %v", err)
	}
	if err := (Action{Value: ActionReplyThread{ThreadID: "t-1", Message: "hi\x00there"}}).Validate(); !errors.As(err, &ve) || ve.Kind != ErrInvalidText {
		t.Fatalf("expected ErrInvalidText, got %v", err)
	}

	// JSON round-trip on Action & MachineReport.
	rawAct, err := json.Marshal(sig)
	if err != nil || !strings.Contains(string(rawAct), `"type":"signal_workflow"`) {
		t.Fatalf("Action marshal = (%s, %v)", rawAct, err)
	}
	var actBack Action
	if err = json.Unmarshal(rawAct, &actBack); err != nil || actBack.Value != sig.Value {
		t.Fatalf("Action unmarshal = (%#v, %v)", actBack, err)
	}
}

func TestBoardMdParserAndMergedNotDone(t *testing.T) {
	sample := `# Project Board

## Waiting on You
- **Live deploy sign-off:** Confirm whether to push v0.12 now or hold until morning. [choices: Deploy now | Hold until morning | Skip]
- **Design check**: Pick the card density for mobile view.
  [choices: Compact | Comfortable]
- Plain decision without bold heading

## Working (Active Ownership)
| ID | Task | Owned Paths | Branch | Delegate / Thread | Notes |
|---|---|---|---|---|---|
| ` + "`T-109a`" + ` | Board core & fs reader | ` + "`crates/mixtape-core/src/board/`" + ` | ` + "`feat/work-board-core-and-fs`" + ` | ` + "`thread-109a`" + ` | Phase 1A in progress |

## Ready for Review
| ID | Task | PR | Verification | Review Status |
|---|---|---|---|---|
| T-108 | Hook remote import | [#134](https://github.com/n0mahd/mixtape/pull/134) | ` + "`cargo test`" + ` green | Ready |
| T-107 | Quick link test | PR #129 | clippy + e2e | Approved |

## Merged (Awaiting Live Deploy)
| ID | Task | PR / Commit | Notes |
|---|---|---|---|
| T-106 | Per-machine skill controls | [#133](https://github.com/n0mahd/mixtape/pull/133) | Merged to main; awaiting hub deploy |

## Done (Recent)
| ID | Task | PR / Commit | Notes |
|---|---|---|---|
| T-105 | Bulk conflict overwrite | [#131](https://github.com/n0mahd/mixtape/pull/131) | Live and verified on hub |
`
	parsed := ParseMarkdown(sample)
	if len(parsed.WaitingOnYou) != 3 {
		t.Fatalf("waiting count = %d", len(parsed.WaitingOnYou))
	}
	if parsed.WaitingOnYou[0].Headline != "Live deploy sign-off" ||
		!slices.Equal(parsed.WaitingOnYou[0].Choices, []string{"Deploy now", "Hold until morning", "Skip"}) {
		t.Fatalf("waiting[0] = %+v", parsed.WaitingOnYou[0])
	}
	if len(parsed.Workstreams) != 4 ||
		parsed.Workstreams[3].ID != "T-106" ||
		parsed.Workstreams[3].Phase != WorkstreamMergedAwaitingDeploy ||
		parsed.Workstreams[3].Phase.IsDone() {
		t.Fatalf("workstreams[3] must be MergedAwaitingDeploy: %+v", parsed.Workstreams)
	}
	if len(parsed.RecentDone) != 1 || parsed.RecentDone[0].ID != "T-105" ||
		parsed.RecentDone[0].PRNumber == nil || *parsed.RecentDone[0].PRNumber != 131 {
		t.Fatalf("recent_done = %+v", parsed.RecentDone)
	}
}

func TestBoardMdParserCoordPyRenderedFormat(t *testing.T) {
	// Exact format emitted by project-coordinator's coord.py render_board().
	coordMD := `# Project Board

> Auto-rendered from ` + "`.t3-project/coord.db`" + ` by ` + "`coord.py`" + `.

## Workstreams (Sub-Projects)
| Workstream | Outcome / Goal | Progress | Live for User? | Next Milestone |
| :--- | :--- | :--- | :--- | :--- |
| Board | Live Work Board v2 | 1/5 done, 1 awaiting deploy | Not yet | Ship Slice 1 |

## Waiting on You
| ID | Workstream | Task | Stage | Notes |
| :--- | :--- | :--- | :--- | :--- |
| T-140 | Board | Approve rollout timing [choices: Ship now \| Hold] | waiting | Choose deploy window |
| T-141 | Board | Pick default tab density | sign-off | Confirm layout [choices: Compact \| Spacious] |
| T-142 | Infra | Confirm DNS record | awaiting DNS | — |
| — | — | _Nothing currently blocked on user input._ | — | — |
| — | — | — | — | — |
| T-143 | Security | Rotate token | waiting | Use key ghp_1234567890abcdef1234567890abcdef |

## Working (Active Ownership & Deployment)
| ID | Workstream | Task | Stage | Owned Paths / Resources | Branch / PR | Delegate / Owner | Notes |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| T-139a | Board | Coord DB collector & MD parser | building | ` + "`internal/core/board/, internal/board/`" + ` | ` + "`feat/t139a`" + ` / https://github.com/n0mahd/mixtape/pull/220 | worker-a / thr-139a | Implementing Slice 1 |
| T-139b | Board | Fallback PR in notes | verifying | ` + "`internal/board/`" + ` | ` + "`feat/t139b`" + ` | worker-b | Tracking PR #221 with secret API_KEY=supersecretvalue1234567890 |
| T-139c | Board | Stage fallback when notes dash | deploying | ` + "`internal/web/`" + ` | ` + "`feat/t139c`" + ` | worker-c | — |

## Ready for Review (Not Done Yet)
| ID | Workstream | Task | PR | Tests & Real-Target Proof | Stage |
| :--- | :--- | :--- | :--- | :--- | :--- |
| T-138 | Hub | Pending hook proposals | https://github.com/n0mahd/mixtape/pull/215 | go test + playwright PNGs | awaiting review |

## Merged (Awaiting Deploy — Not Done Yet)
| ID | Workstream | Task | PR / Branch | Verification Proof | Next Gate |
| :--- | :--- | :--- | :--- | :--- | :--- |
| T-137 | Desktop | Local-first UI | https://github.com/n0mahd/mixtape/pull/213 | desktop e2e green | Deploy to hub & verify live |

## Queued (Sequenced / Pull Pool)
| ID | Workstream | Task | Pool / Kind | Target Paths | Blocked By |
| :--- | :--- | :--- | :--- | :--- | :--- |
| T-139d | Board | Live Work Board UI polish | subtask (frontend) | ` + "`internal/webviews/`" + ` | T-139a |

## Open Gaps
| ID | Workstream | Gap | Status | Notes |
| :--- | :--- | :--- | :--- | :--- |
| G-1 | Board | Missing dark mode check | queued | Tracked separately |

## Canceled / Deferred (Explicit Exit Only)
| ID | Workstream | Task | Reason | Updated |
| :--- | :--- | :--- | :--- | :--- |
| T-100 | Legacy | Old experiment | Superseded | 2026-12-18 |

## Done (Fully Verified & Shipped — Latest 15 in View; Full History in coord.db)
| ID | Workstream | Task | PR / Branch | Verification & Deploy Status | Completed |
| :--- | :--- | :--- | :--- | :--- | :--- |
| T-136 | Desktop | Dual-origin IPC | https://github.com/n0mahd/mixtape/pull/212 | check.sh green · Live (2026-12-20T01:00) | 2026-12-20 |
`
	parsed := ParseMarkdown(coordMD)
	parsed.Sanitize()

	// Waiting on You: 4 real rows (2 placeholder rows filtered), choices parsed from Task & Notes, secret scrubbed.
	if len(parsed.WaitingOnYou) != 4 {
		t.Fatalf("waiting count = %d, want 4: %+v", len(parsed.WaitingOnYou), parsed.WaitingOnYou)
	}
	if parsed.WaitingOnYou[0].Headline != "Approve rollout timing" ||
		!slices.Equal(parsed.WaitingOnYou[0].Choices, []string{"Ship now", "Hold"}) ||
		parsed.WaitingOnYou[0].Detail == nil || *parsed.WaitingOnYou[0].Detail != "Choose deploy window" {
		t.Fatalf("waiting[0] mismatch: %+v", parsed.WaitingOnYou[0])
	}
	if parsed.WaitingOnYou[1].Headline != "Pick default tab density" ||
		!slices.Equal(parsed.WaitingOnYou[1].Choices, []string{"Compact", "Spacious"}) ||
		parsed.WaitingOnYou[1].Detail == nil || *parsed.WaitingOnYou[1].Detail != "sign-off — Confirm layout" {
		t.Fatalf("waiting[1] mismatch: %+v", parsed.WaitingOnYou[1])
	}
	if parsed.WaitingOnYou[2].Headline != "Confirm DNS record" ||
		parsed.WaitingOnYou[2].Detail == nil || *parsed.WaitingOnYou[2].Detail != "awaiting DNS" {
		t.Fatalf("waiting[2] mismatch: %+v", parsed.WaitingOnYou[2])
	}
	if parsed.WaitingOnYou[3].Detail == nil || strings.Contains(*parsed.WaitingOnYou[3].Detail, "ghp_") {
		t.Fatalf("waiting[3] secret leaked: %+v", parsed.WaitingOnYou[3])
	}

	// Workstreams: 3 Working + 1 Ready + 1 Merged + 1 Queued = 6 (Workstreams summary, Open Gaps, Canceled excluded).
	if len(parsed.Workstreams) != 6 {
		t.Fatalf("workstreams count = %d, want 6: %+v", len(parsed.Workstreams), parsed.Workstreams)
	}

	// Working row 0: Title from Task (not Workstream), PR from Branch/PR, ThreadRef from Delegate/Owner.
	ws0 := parsed.Workstreams[0]
	if ws0.ID != "T-139a" || ws0.Title != "Coord DB collector & MD parser" || ws0.Phase != WorkstreamWorking {
		t.Fatalf("ws0 identity mismatch: %+v", ws0)
	}
	if ws0.OwnedPaths == nil || !strings.Contains(*ws0.OwnedPaths, "internal/core/board/") {
		t.Fatalf("ws0 OwnedPaths mismatch: %+v", ws0.OwnedPaths)
	}
	if ws0.PRNumber == nil || *ws0.PRNumber != 220 || ws0.PRURL == nil || *ws0.PRURL != "https://github.com/n0mahd/mixtape/pull/220" {
		t.Fatalf("ws0 PR mismatch: num=%v url=%v", ws0.PRNumber, ws0.PRURL)
	}
	if ws0.ThreadRef == nil || *ws0.ThreadRef != "worker-a / thr-139a" {
		t.Fatalf("ws0 ThreadRef mismatch: %v", ws0.ThreadRef)
	}
	if ws0.Notes == nil || *ws0.Notes != "Implementing Slice 1" {
		t.Fatalf("ws0 Notes mismatch: %v", ws0.Notes)
	}

	// Working row 1: PR fallback from Notes + secret redacted.
	ws1 := parsed.Workstreams[1]
	if ws1.ID != "T-139b" || ws1.PRNumber == nil || *ws1.PRNumber != 221 {
		t.Fatalf("ws1 PR fallback mismatch: %+v", ws1)
	}
	if ws1.Notes == nil || strings.Contains(*ws1.Notes, "supersecretvalue") {
		t.Fatalf("ws1 secret leaked in Notes: %v", ws1.Notes)
	}

	// Working row 2: Stage fallback into Notes when Notes cell is dash.
	ws2 := parsed.Workstreams[2]
	if ws2.ID != "T-139c" || ws2.Notes == nil || *ws2.Notes != "deploying" {
		t.Fatalf("ws2 stage fallback mismatch: %+v", ws2)
	}

	// Ready for Review row: Tests & Real-Target Proof -> Verification, Stage -> ReviewStatus.
	ws3 := parsed.Workstreams[3]
	if ws3.ID != "T-138" || ws3.Title != "Pending hook proposals" || ws3.Phase != WorkstreamReadyForReview ||
		ws3.PRNumber == nil || *ws3.PRNumber != 215 ||
		ws3.Verification == nil || *ws3.Verification != "go test + playwright PNGs" ||
		ws3.ReviewStatus == nil || *ws3.ReviewStatus != "awaiting review" {
		t.Fatalf("ws3 ready row mismatch: %+v", ws3)
	}

	// Merged row: Merged != Done, Next Gate -> Notes, Verification Proof -> Verification.
	ws4 := parsed.Workstreams[4]
	if ws4.ID != "T-137" || ws4.Title != "Local-first UI" || ws4.Phase != WorkstreamMergedAwaitingDeploy ||
		ws4.Phase.IsDone() ||
		ws4.PRNumber == nil || *ws4.PRNumber != 213 ||
		ws4.Verification == nil || *ws4.Verification != "desktop e2e green" ||
		ws4.Notes == nil || *ws4.Notes != "Deploy to hub & verify live" {
		t.Fatalf("ws4 merged row mismatch: %+v", ws4)
	}

	// Queued row: mapped to WorkstreamBlocked, Target Paths -> OwnedPaths, Branch/ThreadRef nil, Blocked By + Pool/Kind in Notes.
	ws5 := parsed.Workstreams[5]
	if ws5.ID != "T-139d" || ws5.Title != "Live Work Board UI polish" || ws5.Phase != WorkstreamBlocked {
		t.Fatalf("ws5 queued identity mismatch: %+v", ws5)
	}
	if ws5.OwnedPaths == nil || !strings.Contains(*ws5.OwnedPaths, "internal/webviews/") {
		t.Fatalf("ws5 OwnedPaths mismatch: %v", ws5.OwnedPaths)
	}
	if ws5.Branch != nil || ws5.ThreadRef != nil {
		t.Fatalf("ws5 should not leak shifted columns into Branch/ThreadRef: branch=%v thread=%v", ws5.Branch, ws5.ThreadRef)
	}
	if ws5.Notes == nil || !strings.Contains(*ws5.Notes, "Blocked by: T-139a") || !strings.Contains(*ws5.Notes, "subtask (frontend)") {
		t.Fatalf("ws5 Notes mismatch: %v", ws5.Notes)
	}

	// Done row: Verification & Deploy Status -> Notes, PR / Branch -> PROrCommit + PRNumber/PRURL, Merged row absent.
	if len(parsed.RecentDone) != 1 {
		t.Fatalf("recent_done count = %d, want 1: %+v", len(parsed.RecentDone), parsed.RecentDone)
	}
	done := parsed.RecentDone[0]
	if done.ID != "T-136" || done.Title != "Dual-origin IPC" ||
		done.PRNumber == nil || *done.PRNumber != 212 ||
		done.PRURL == nil || *done.PRURL != "https://github.com/n0mahd/mixtape/pull/212" ||
		done.PROrCommit == nil || *done.PROrCommit != "https://github.com/n0mahd/mixtape/pull/212" ||
		done.Notes == nil || !strings.Contains(*done.Notes, "check.sh green") ||
		done.CompletedAt == nil || *done.CompletedAt != "2026-12-20" {
		t.Fatalf("done row mismatch: %+v", done)
	}

	// Empty Waiting on You placeholder line produces zero items; legacy table with Workstream-as-Title
	// and custom column headers still keeps positional fallbacks.
	emptyAndLegacy := `## Waiting on You
_Nothing currently blocked on user input._

## Working
| ID | Workstream | Scope | Git Ref | Assignee | Summary |
|---|---|---|---|---|---|
| T-1 | Legacy workstream title | internal/core/ | feat/legacy | thr-1 | Active |
`
	p2 := ParseMarkdown(emptyAndLegacy)
	if len(p2.WaitingOnYou) != 0 {
		t.Fatalf("expected 0 waiting items for placeholder text, got %+v", p2.WaitingOnYou)
	}
	if len(p2.Workstreams) != 1 || p2.Workstreams[0].Title != "Legacy workstream title" ||
		p2.Workstreams[0].OwnedPaths == nil || *p2.Workstreams[0].OwnedPaths != "internal/core/" ||
		p2.Workstreams[0].Branch == nil || *p2.Workstreams[0].Branch != "feat/legacy" ||
		p2.Workstreams[0].ThreadRef == nil || *p2.Workstreams[0].ThreadRef != "thr-1" ||
		p2.Workstreams[0].Notes == nil || *p2.Workstreams[0].Notes != "Active" {
		t.Fatalf("legacy workstream-as-title positional fallback failed: %+v", p2.Workstreams)
	}
}

func TestClassifySettledSnoozeAndQuestions(t *testing.T) {
	if NeedsYouPriority(BlockerApprovalRequest) <= NeedsYouPriority(BlockerWorkflowWait) ||
		NeedsYouPriority(BlockerWorkflowWait) <= NeedsYouPriority(BlockerBoardMdWaiting) ||
		NeedsYouPriority(BlockerBoardMdWaiting) <= NeedsYouPriority(BlockerAssistantQuestion) {
		t.Fatal("priority ordering mismatch")
	}

	now := "2026-12-12T12:00:00.000Z"
	if UnixSecsToISO8601(0) != "1970-01-01T00:00:00.000Z" ||
		UnixSecsToISO8601(1_797_076_800) != now {
		t.Fatalf("UnixSecsToISO8601 mismatch: %s", UnixSecsToISO8601(1_797_076_800))
	}

	// Settled / unsettled precedence.
	if !IsThreadSettled(strPtr("settled"), strPtr("2026-12-10T00:00:00Z"), strPtr("2026-12-12T00:00:00Z")) {
		t.Fatal("settled override must win")
	}
	if IsThreadSettled(strPtr("unsettled"), strPtr("2026-12-12T12:00:00Z"), nil) {
		t.Fatal("unsettled override must win")
	}
	if !IsThreadSettled(nil, strPtr("2026-12-12T10:00:00.500Z"), strPtr("2026-12-12T10:00:00Z")) {
		t.Fatal("settledAt >= unsettledAt should be settled")
	}
	if IsThreadSettled(nil, strPtr("2026-12-12T10:00:00Z"), strPtr("2026-12-12T06:00:00-05:00")) {
		t.Fatal("timezone-aware unsettledAt > settledAt should be unsettled")
	}
	if IsThreadSettled(nil, nil, nil) || IsThreadUnsettled(nil, nil, nil) {
		t.Fatal("fresh thread with all nil should be neither settled nor explicitly unsettled")
	}

	// Snooze filtering.
	if !IsActivelySnoozed(strPtr("9999-12-31T23:59:59.000Z"), now) ||
		!IsActivelySnoozed(strPtr("2026-12-12T08:00:00-05:00"), now) ||
		IsActivelySnoozed(strPtr("2026-12-12T12:00:00Z"), now) ||
		IsActivelySnoozed(strPtr("not-a-timestamp"), now) {
		t.Fatal("IsActivelySnoozed mismatch")
	}
	if !ThreadIsQuestionCandidate(ThreadCompleted, true, strPtr("2026-12-12T00:00:00Z"), now) ||
		ThreadIsQuestionCandidate(ThreadCompleted, true, strPtr("2026-12-12T12:00:00.500Z"), now) {
		t.Fatal("ThreadIsQuestionCandidate snooze filter mismatch")
	}

	// Question classification.
	q, ok := ClassifyAssistantTurn("Tests are green across both crates.\n\nShould I open the Draft PR now?\n[choices: Open Draft PR | Wait for more edits]")
	if !ok || q.Headline != "Should I open the Draft PR now?" ||
		!slices.Equal(q.Choices, []string{"Open Draft PR", "Wait for more edits"}) {
		t.Fatalf("ClassifyAssistantTurn = (%+v, %v)", q, ok)
	}
	q2, ok2 := ClassifyAssistantTurn("Ready for your call: Option A / B / C.")
	if !ok2 || !slices.Equal(q2.Choices, []string{"Option A", "Option B", "Option C"}) {
		t.Fatalf("inline options = (%+v, %v)", q2, ok2)
	}
	for _, sample := range []string{
		"All 48 unit tests pass and clippy is clean.",
		"Updated:\n```rust\n// Should I retry?\n```\nBuild is green.",
		"> Should I enable this setting?\n\nEnabled it.",
		"Docs at https://docs.mxtp.dev/search?q=board and `Option<T>?`.",
		"Finished — [view results](https://example.com/view?tab=all)",
	} {
		if got, matched := ClassifyAssistantTurn(sample); matched {
			t.Errorf("false positive on %q: %+v", sample, got)
		}
	}
	// Fence opened before 32 KiB tail hides question-shaped code lines.
	padding := strings.Repeat("let x = 1;\n", 4000)
	if got, matched := ClassifyAssistantTurn("```rust\n" + padding + "\n// Should I retry?\n"); matched {
		t.Fatalf("unclosed fence before 32KiB tail leaked question: %+v", got)
	}
}

func TestRedactTextAndMemoryStoreContract(t *testing.T) {
	cases := [][2]string{
		{"* Connect to https://alice:hunter2secret@example.com/repo.git", "hunter2secret"},
		{"## Deploy https://user:secret@host", "user:secret"},
		{"* DB_PW=hunter2", "hunter2"},
		{"Run cli --api-key mysecretvalue", "mysecretvalue"},
		{"--token mysecret123", "mysecret123"},
		{"https://api.example.com/v1?foo=bar&api_key=mysecret123", "mysecret123"},
		{"-----BEGIN PRIVATE KEY-----\nMIIEvgIBADANBgkqhkiG9w0BAQEFAASCBK\n-----END PRIVATE KEY-----", "MIIEvgIBADAN"}, // pre-commit:allow-secret
	}
	for _, tc := range cases {
		clean := RedactText(tc[0])
		if strings.Contains(clean, tc[1]) {
			t.Errorf("secret %q leaked in %q", tc[1], clean)
		}
		if _, found := secret.FirstLine(clean); found {
			t.Errorf("secret.FirstLine still flagged %q", clean)
		}
	}
	safe := "PR #135 ready for review on branch feat/work-board-core-and-fs"
	if got := RedactText(safe); got != safe {
		t.Fatalf("safe prose altered: %q", got)
	}

	// MemoryStore contract: dedupe, lease claim-once, cross-machine isolation, unpair purge.
	var store Store = NewMemoryStore()
	mkReport := func(mid string, ts uint64, title string) MachineReport {
		return MachineReport{
			SchemaVersion: SchemaVersion,
			MachineID:     mid,
			MachineName:   mid,
			CollectedAt:   ts,
			Projects:      []Project{{ProjectID: "p1", Title: title, RepoName: "mixtape", HasBoardMd: true}},
		}
	}
	mkAct := func(id, mid string, created, expires uint64) ActionRequest {
		return ActionRequest{
			ID:              id,
			TargetMachineID: mid,
			Action:          Action{Value: ActionReplyThread{ThreadID: "thread-1", Message: "Proceed"}},
			CreatedAt:       created,
			ExpiresAt:       expires,
		}
	}

	if changed, err := store.UpsertReport(mkReport("laptop", 100, "Mixtape")); err != nil || !changed {
		t.Fatalf("first upsert = (%v, %v)", changed, err)
	}
	if changed, err := store.UpsertReport(mkReport("laptop", 120, "Mixtape")); err != nil || changed {
		t.Fatalf("heartbeat upsert = (%v, %v)", changed, err)
	}
	if r, ok := store.GetReport("laptop"); !ok || r.CollectedAt != 120 {
		t.Fatalf("expected updated collected_at=120, got (%+v, %v)", r, ok)
	}
	if changed, err := store.UpsertReport(mkReport("laptop", 110, "Stale")); err != nil || changed {
		t.Fatalf("stale upsert = (%v, %v)", changed, err)
	}
	if err := store.EnqueueAction(mkAct("act-exp", "laptop", 100, 150)); err != nil {
		t.Fatal(err)
	}
	if err := store.EnqueueAction(mkAct("act-live", "laptop", 100, 300)); err != nil {
		t.Fatal(err)
	}
	if err := store.EnqueueAction(mkAct("act-desk", "desktop", 100, 300)); err != nil {
		t.Fatal(err)
	}
	var se StoreError
	if err := store.EnqueueAction(mkAct("act-live", "laptop", 100, 300)); !errors.As(err, &se) || se.Kind != StoreErrConflict {
		t.Fatalf("expected StoreErrConflict, got %v", err)
	}

	claimed := store.ClaimActions("laptop", 200)
	if len(claimed) != 1 || claimed[0].ID != "act-live" {
		t.Fatalf("claimed = %+v", claimed)
	}
	if second := store.ClaimActions("laptop", 201); len(second) != 0 {
		t.Fatalf("claim-once violated: %+v", second)
	}
	if err := store.RecordActionResult("desktop", ActionResult{ID: "act-live", OK: true, Message: "hijack", FinishedAt: 205}); !errors.As(err, &se) || se.Kind != StoreErrNotClaimed {
		t.Fatalf("cross-machine hijack should fail NotClaimed: %v", err)
	}
	if err := store.RecordActionResult("laptop", ActionResult{ID: "act-live", OK: true, Message: "Done ghp_1234567890abcdef1234567890abcdef", FinishedAt: 210}); err != nil {
		t.Fatal(err)
	}
	results := store.ListRecentResults(10)
	if len(results) != 1 || strings.Contains(results[0].Message, "ghp_") {
		t.Fatalf("results = %+v", results)
	}
	if !store.RemoveMachine("laptop") || store.RemoveMachine("laptop") {
		t.Fatal("RemoveMachine idempotency mismatch")
	}
	if len(store.ClaimActions("desktop", 225)) != 1 {
		t.Fatal("desktop action should remain after laptop removal")
	}

	// Queue overflow check.
	s2 := NewMemoryStore()
	for i := range MaxPendingActionsPerMachine {
		if err := s2.EnqueueAction(mkAct(fmt.Sprintf("a-%d", i), "laptop", 100, 500)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s2.EnqueueAction(mkAct("a-overflow", "laptop", 100, 500)); !errors.As(err, &se) || se.Kind != StoreErrQueueFull {
		t.Fatalf("expected QueueFull, got %v", err)
	}
}

func TestRedactTextSingleLinePEMPreservesSubsequentLines(t *testing.T) {
	input := "Intro line\n" +
		"-----BEGIN RSA PRIVATE KEY-----MIIEowIBAAKCAQEA0123456789-----END RSA PRIVATE KEY-----\n" + // pre-commit:allow-secret
		"Safe follow-up line that must remain visible."
	got := RedactText(input)
	if !strings.Contains(got, "Intro line") {
		t.Errorf("missing intro line in %q", got)
	}
	if !strings.Contains(got, "Safe follow-up line that must remain visible.") {
		t.Errorf("single-line PEM swallowed subsequent line: %q", got)
	}
	if strings.Contains(got, "MIIEowIBAAKCAQEA") || strings.Contains(got, "BEGIN RSA") {
		t.Errorf("single-line PEM leaked key material: %q", got)
	}
	if !strings.Contains(got, secret.Hidden) {
		t.Errorf("missing redaction marker in %q", got)
	}
}

func TestThreadContextValidationSanitizeAndContentEq(t *testing.T) {
	validSHA := strings.Repeat("a", 64)
	validRef := ThreadContextRef{SHA256: validSHA, MessageCount: 2, ByteLen: 512}
	if err := validRef.Validate(); err != nil {
		t.Fatalf("validRef.Validate() = %v", err)
	}
	for _, bad := range []ThreadContextRef{
		{SHA256: "not-hex", MessageCount: 1, ByteLen: 100},
		{SHA256: validSHA, MessageCount: 0, ByteLen: 100},
		{SHA256: validSHA, MessageCount: MaxContextMessages + 1, ByteLen: 100},
		{SHA256: validSHA, MessageCount: 1, ByteLen: 0},
		{SHA256: validSHA, MessageCount: 1, ByteLen: MaxThreadContextBytes + 1},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("expected error for invalid ThreadContextRef %+v", bad)
		}
	}

	// ThreadContext validation: role allowlist, empty text, invalid ID, NUL byte.
	goodCtx := ThreadContext{
		ThreadID: "thr-ctx-1",
		Messages: []ThreadContextMessage{
			{ID: "m1", Role: "user", Text: "Please check PR #42", CreatedAt: "2026-12-20T01:00:00Z"},
			{ID: "m2", Role: "assistant", Text: "Checked and looks good.", CreatedAt: "2026-12-20T01:01:00Z"},
		},
		TotalTurns: 2,
	}
	if err := goodCtx.Validate(); err != nil {
		t.Fatalf("goodCtx.Validate() = %v", err)
	}
	for _, bad := range []ThreadContext{
		{ThreadID: "-bad", Messages: goodCtx.Messages},
		{ThreadID: "thr-ctx-1", Messages: nil},
		{ThreadID: "thr-ctx-1", Messages: []ThreadContextMessage{{ID: "m1", Role: "system", Text: "nope"}}},
		{ThreadID: "thr-ctx-1", Messages: []ThreadContextMessage{{ID: "m1", Role: "tool", Text: "nope"}}},
		{ThreadID: "thr-ctx-1", Messages: []ThreadContextMessage{{ID: "m1", Role: "assistant", Text: "   "}}},
		{ThreadID: "thr-ctx-1", Messages: []ThreadContextMessage{{ID: "m1", Role: "assistant", Text: "has\x00nul"}}},
		{ThreadID: "thr-ctx-1", Messages: []ThreadContextMessage{{ID: "../bad", Role: "user", Text: "hi"}}},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("expected validation failure for %+v", bad)
		}
	}

	// Sanitize redacts secrets and trims oldest turns when > MaxThreadContextBytes while preserving newest reply.
	bigChunk := strings.Repeat("x", MaxContextMessageBodyBytes)
	newestReply := "Newest assistant reply with token ghp_1234567890abcdef1234567890abcdef must survive intact." // pre-commit:allow-secret
	hugeCtx := ThreadContext{
		ThreadID: "thr-huge",
		Messages: []ThreadContextMessage{
			{ID: "m1", Role: "user", Text: bigChunk, CreatedAt: "2026-12-20T01:00:00Z"},
			{ID: "m2", Role: "assistant", Text: bigChunk, CreatedAt: "2026-12-20T01:01:00Z"},
			{ID: "m3", Role: "user", Text: bigChunk, CreatedAt: "2026-12-20T01:02:00Z"},
			{ID: "m4", Role: "system", Text: "dropped system message", CreatedAt: "2026-12-20T01:02:30Z"},
			{ID: "m5", Role: "assistant", Text: newestReply, CreatedAt: "2026-12-20T01:03:00Z"},
		},
		TotalTurns: 5,
	}
	hugeCtx.Sanitize()
	if err := hugeCtx.Validate(); err != nil {
		t.Fatalf("sanitized hugeCtx.Validate() = %v", err)
	}
	if !hugeCtx.Truncated {
		t.Fatalf("expected Truncated=true after trimming oldest turns")
	}
	raw, err := json.Marshal(hugeCtx)
	if err != nil || len(raw) > MaxThreadContextBytes {
		t.Fatalf("sanitized JSON len=%d err=%v (max %d)", len(raw), err, MaxThreadContextBytes)
	}
	last := hugeCtx.Messages[len(hugeCtx.Messages)-1]
	if last.ID != "m5" || strings.Contains(last.Text, "ghp_") || !strings.Contains(last.Text, "Newest assistant reply") {
		t.Fatalf("newest reply was not preserved or redacted properly: %+v", last)
	}
	for _, m := range hugeCtx.Messages {
		if m.Role == "system" {
			t.Fatalf("system role should have been stripped during Sanitize")
		}
	}

	// ContentEq detects ContextRef changes, cloneReport deep-copies ContextRef, and older reports without ContextRef stay valid.
	repA := MachineReport{
		SchemaVersion: SchemaVersion,
		MachineID:     "devbox",
		MachineName:   "Devbox",
		CollectedAt:   100,
		Threads:       []Thread{{ThreadID: "thr-1", ProjectID: "p1", Status: ThreadIdle}},
		WaitingOnYou:  []NeedItem{{ID: "n1", MachineID: "devbox", ThreadID: "thr-1", Kind: BlockerAssistantQuestion}},
	}
	if valErr := repA.Validate(); valErr != nil {
		t.Fatalf("backward-compatible report without ContextRef failed Validate: %v", valErr)
	}
	repB := cloneReport(repA)
	repB.Threads[0].ContextRef = &ThreadContextRef{SHA256: validSHA, MessageCount: 2, ByteLen: 256}
	if repA.ContentEq(repB) {
		t.Fatalf("ContentEq failed to detect ContextRef addition")
	}
	repC := cloneReport(repB)
	repC.Threads[0].ContextRef.SHA256 = strings.Repeat("b", 64)
	if repB.Threads[0].ContextRef.SHA256 != validSHA {
		t.Fatalf("cloneReport did not deep-copy Thread.ContextRef")
	}
	if repB.ContentEq(repC) {
		t.Fatalf("ContentEq failed to detect ContextRef digest change")
	}

	// Heavily JSON-escaped single message (each '<' expands to '\u003c' = 6 bytes in JSON):
	// proportional scaling must keep > 10 KiB of content while fitting <= MaxThreadContextBytes.
	escapedCtx := ThreadContext{
		ThreadID: "thr-escaped",
		Messages: []ThreadContextMessage{{
			ID:        "m1",
			Role:      "assistant",
			Text:      strings.Repeat("<", MaxContextMessageBodyBytes),
			CreatedAt: "2026-12-20T01:00:00Z",
		}},
		TotalTurns: 1,
	}
	escapedCtx.Sanitize()
	if valErr := escapedCtx.Validate(); valErr != nil {
		t.Fatalf("sanitized escapedCtx.Validate() = %v", valErr)
	}
	if !escapedCtx.Truncated || len(escapedCtx.Messages) != 1 {
		t.Fatalf("expected 1 truncated message, got Truncated=%v len=%d", escapedCtx.Truncated, len(escapedCtx.Messages))
	}
	escapedRaw, err := json.Marshal(escapedCtx)
	if err != nil || len(escapedRaw) > MaxThreadContextBytes {
		t.Fatalf("escapedCtx JSON len=%d err=%v (max %d)", len(escapedRaw), err, MaxThreadContextBytes)
	}
	if len(escapedCtx.Messages[0].Text) <= 10*1024 {
		t.Fatalf("proportional trim collapsed escaped payload too aggressively: got %d bytes, want > 10 KiB", len(escapedCtx.Messages[0].Text))
	}
}

func TestCoordExtrasValidationRedactionAndCompat(t *testing.T) {
	t.Parallel()

	clean, didClean := RedactSecrets("Startup tests passed on retry.\r\nAll green.")
	if didClean || clean != "Startup tests passed on retry.\nAll green." {
		t.Fatalf("expected clean text unredacted, got (%q, %v)", clean, didClean)
	}
	masked, didMask := RedactSecrets("Header leaked ghp_1234567890abcdef1234567890abcdef during retry")
	if !didMask || strings.Contains(masked, "ghp_") || !strings.Contains(masked, "••••") {
		t.Fatalf("expected secret masked with didRedact=true, got (%q, %v)", masked, didMask)
	}

	if !IsTimestampAfter("2026-12-21T12:15:00Z", "2026-12-21T12:00:00Z") {
		t.Fatal("expected future timestamp to be after nowISO")
	}
	if IsTimestampAfter("2026-12-21T11:59:59Z", "2026-12-21T12:00:00Z") {
		t.Fatal("expected past timestamp not to be after nowISO")
	}
	if IsTimestampAfter("not-a-timestamp", "2026-12-21T12:00:00Z") {
		t.Fatal("expected invalid timestamp not to be after nowISO")
	}

	rep := MachineReport{
		SchemaVersion: SchemaVersion,
		MachineID:     "devbox",
		MachineName:   "Devbox",
		CollectedAt:   100,
		WorkstreamSummaries: []WorkstreamSummary{
			{
				ProjectID:     "p1",
				Title:         "Offline Sync",
				Status:        SummaryReadyToDeploy,
				DoneCount:     3,
				TotalCount:    5,
				MergedCount:   2,
				NextMilestone: "Ship v2.4",
			},
		},
		ActiveLocks: []ActiveLock{
			{
				ProjectID: "p1",
				Resource:  "mac-build",
				Owner:     "worker-1",
				TaskID:    "T-1",
				TaskTitle: "Signing the Mac app",
				ExpiresAt: "2026-12-21T12:15:00Z",
			},
		},
		AgentNotes: []AgentNote{
			{
				ProjectID: "p1",
				Kind:      AgentNoteEntry,
				Author:    "worker-1",
				Topic:     "Tests",
				Message:   "Log header scrubbed: ghp_1234567890abcdef1234567890abcdef",
				CreatedAt: "2026-12-21T12:01:00Z",
			},
			{
				ProjectID: "p1",
				Kind:      AgentNoteAnnounce,
				Author:    "coordinator",
				Topic:     "Release",
				Message:   "Holding DB migrations until beta ships.",
				CreatedAt: "2026-12-21T12:02:00Z",
			},
		},
	}
	rep.Sanitize()
	if err := rep.Validate(); err != nil {
		t.Fatalf("sanitized report with coord extras failed Validate: %v", err)
	}
	if rep.WorkstreamSummaries[0].Slug != "offline-sync" {
		t.Fatalf("expected auto-slugged offline-sync, got %q", rep.WorkstreamSummaries[0].Slug)
	}
	if !rep.AgentNotes[0].Redacted || strings.Contains(rep.AgentNotes[0].Message, "ghp_") {
		t.Fatalf("expected first note redacted with flag, got %+v", rep.AgentNotes[0])
	}
	if rep.AgentNotes[1].Redacted {
		t.Fatalf("expected clean note Redacted=false, got %+v", rep.AgentNotes[1])
	}

	// Backward compatibility: older daemon JSON without new fields still unmarshals and validates.
	legacyJSON := `{"schema_version":1,"machine_id":"old-box","machine_name":"Old Box","collected_at":42,"remote_actions_enabled":false,"projects":[],"threads":[],"waiting_on_you":[],"workstreams":[],"recent_done":[]}`
	var legacy MachineReport
	if err := json.Unmarshal([]byte(legacyJSON), &legacy); err != nil {
		t.Fatalf("unmarshal legacy report: %v", err)
	}
	if err := legacy.Validate(); err != nil {
		t.Fatalf("legacy report Validate: %v", err)
	}
	if len(legacy.WorkstreamSummaries) != 0 || len(legacy.ActiveLocks) != 0 || len(legacy.AgentNotes) != 0 {
		t.Fatalf("expected empty coord extras on legacy report")
	}

	// Secret redaction matrix across multiline PEM keys, Bearer tokens, URL userinfo,
	// env assignments, and JSON-escaped credentials in RedactSecrets and MachineReport.Sanitize().
	pemKey := "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7\n-----END PRIVATE KEY-----" // pre-commit:allow-secret
	urlUserinfo := "postgres://" + "admin:supersecretpass99@db.example.internal:5432/prod"
	envSecret := "API_KEY=" + "sk_" + "live_9876543210abcdef9876543210abcdef"
	bearerVal := "Bearer " + "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.payload.sig"
	jsonEscaped := `{"token":"` + "ghp_" + `1234567890abcdef1234567890abcdef","ok":true}`
	secretCases := []struct {
		name      string
		input     string
		forbidden string
	}{
		{name: "multiline_pem", input: "Key:\n" + pemKey + "\nDone", forbidden: "MIIEvQIBADAN"},
		{name: "bearer_token", input: "Authorization: " + bearerVal, forbidden: "eyJhbGciOiJIUzI1NiIs"},
		{name: "url_userinfo", input: urlUserinfo, forbidden: "supersecretpass99"},
		{name: "env_assignment", input: envSecret, forbidden: "9876543210abcdef"},
		{name: "json_escaped", input: jsonEscaped, forbidden: "ghp_1234567890"},
	}
	for _, sc := range secretCases {
		got, did := RedactSecrets(sc.input)
		if !did || strings.Contains(got, sc.forbidden) {
			t.Errorf("RedactSecrets(%s): did=%v got=%q still contains %q", sc.name, did, got, sc.forbidden)
		}
	}

	dirtyRep := MachineReport{
		SchemaVersion: SchemaVersion,
		MachineID:     "devbox",
		MachineName:   "Devbox",
		CollectedAt:   101,
		WorkstreamSummaries: []WorkstreamSummary{
			{
				ProjectID:     "p1",
				Title:         "Auth " + envSecret,
				Status:        SummaryInProgress,
				DoneCount:     1,
				TotalCount:    2,
				NextMilestone: "Deploy " + urlUserinfo,
			},
		},
		ActiveLocks: []ActiveLock{
			{
				ProjectID: "p1",
				Resource:  "mac-build",
				Owner:     bearerVal,
				TaskID:    "T-9",
				TaskTitle: "Rotate " + jsonEscaped,
				ExpiresAt: "2026-12-21T12:15:00Z",
			},
		},
		AgentNotes: []AgentNote{
			{
				ProjectID: "p1",
				Kind:      AgentNoteEntry,
				Author:    "worker-1",
				Topic:     "TLS",
				Message:   "Found key:\n" + pemKey,
				CreatedAt: "2026-12-21T12:05:00Z",
			},
		},
	}
	dirtyRep.Sanitize()
	if err := dirtyRep.Validate(); err != nil {
		t.Fatalf("dirtyRep Validate after Sanitize: %v", err)
	}
	if strings.Contains(dirtyRep.WorkstreamSummaries[0].Title, "sk_live_") ||
		strings.Contains(dirtyRep.WorkstreamSummaries[0].NextMilestone, "supersecretpass99") {
		t.Fatalf("WorkstreamSummary leaked secret: %+v", dirtyRep.WorkstreamSummaries[0])
	}
	if strings.Contains(dirtyRep.ActiveLocks[0].Owner, "eyJhbGciOiJIUzI1NiIs") ||
		strings.Contains(dirtyRep.ActiveLocks[0].TaskTitle, "ghp_1234567890") {
		t.Fatalf("ActiveLock leaked secret: %+v", dirtyRep.ActiveLocks[0])
	}
	if !dirtyRep.AgentNotes[0].Redacted || strings.Contains(dirtyRep.AgentNotes[0].Message, "MIIEvQIBADAN") {
		t.Fatalf("AgentNote leaked PEM key or missed Redacted=true: %+v", dirtyRep.AgentNotes[0])
	}

	// Waiting table in board.md extracts optional thread / thread_ref column.
	waitingMD := "## Waiting on You\n" +
		"| ID | Task | Thread | Notes |\n" +
		"|---|---|---|---|\n" +
		"| W-1 | Approve release | `thr-wait-1` | Needs sign-off |\n" +
		"| W-2 | Pick color | `t3:thr-wait-2` | Blue or green |\n"
	parsedWait := ParseMarkdown(waitingMD)
	if len(parsedWait.WaitingOnYou) != 2 {
		t.Fatalf("expected 2 waiting items, got %+v", parsedWait.WaitingOnYou)
	}
	if parsedWait.WaitingOnYou[0].ThreadRef == nil || *parsedWait.WaitingOnYou[0].ThreadRef != "thr-wait-1" {
		t.Fatalf("expected W-1 ThreadRef=thr-wait-1, got %v", parsedWait.WaitingOnYou[0].ThreadRef)
	}
	if parsedWait.WaitingOnYou[1].ThreadRef == nil || *parsedWait.WaitingOnYou[1].ThreadRef != "t3:thr-wait-2" {
		t.Fatalf("expected W-2 ThreadRef=t3:thr-wait-2, got %v", parsedWait.WaitingOnYou[1].ThreadRef)
	}
}

func TestBoardRedactionPreservesBenignIdentifiersAndCatchesAllSecrets(t *testing.T) {
	t.Parallel()

	// 1. Benign T3 project IDs, git SHAs, worktree IDs, branch slugs, and prose must NEVER be redacted.
	benignTexts := []string{
		"e86c0d0b-9e66-4a5e-b747-3d2ea03fee71",
		"mcp:e86c0d0b-9e66-4a5e-b747-3d2ea03fee71",
		"project-e86c0d0b-9e66-4a5e-b747-3d2ea03fee71",
		"78c8600131033e08efbd51e95aea9eed3c770025 Committed 3 fixes",
		"t3-cd488261-93b130f81a0faf6c Committed 3 fixes",
		"T-146b-cli-help-board-redaction Committed 3 fixes",
		"PR-245-Fix-Board-Redaction merged on fix/t146b-cli-help-board-redaction-and-mcp-discover",
		"Built mixtape-v0.12.3-darwin-arm64.tar.gz (sha256: " + strings.Repeat("a1b2c3d4", 8) + ")",
		"Commit https://github.com/n0mahd/mixtape/commit/78c8600131033e08efbd51e95aea9eed3c770025",
		"Branch https://github.com/n0mahd/mixtape/tree/fix/t146b-cli-help-board-redaction-and-mcp-discover",
		"Bearer token refresh fixed and Basic auth login verified",
		"OAuth2ProviderClientManager key-rotation-checklist pass:3 key:board token:refresh",
	}
	for _, sample := range benignTexts {
		out, did := RedactSecrets(sample)
		if did || out != sample {
			t.Errorf("benign board text falsely redacted:\n  in:  %q\n  out: %q (did=%v)", sample, out, did)
		}
		if _, found := secret.FirstLine(out); found {
			t.Errorf("secret.FirstLine unexpectedly flagged benign sample %q", out)
		}
	}

	// 2. MachineReport.Sanitize preserves structured UUID/prefixed project IDs and keeps clean notes Redacted=false.
	rep := MachineReport{
		SchemaVersion: SchemaVersion,
		MachineID:     "devbox",
		MachineName:   "Devbox",
		CollectedAt:   200,
		Projects: []Project{
			{ProjectID: "a1b2c3d4-9e66-4a5e-b747-3d2ea03fee71", Title: "alpha-growth", RepoName: "alpha-growth"},
			{ProjectID: "mcp:e86c0d0b-9e66-4a5e-b747-3d2ea03fee71", Title: "mixtape", RepoName: "mixtape"},
			{ProjectID: "01JFK8A9B2C3D4E5F6G7H8J9K0", Title: "No project", RepoName: "No project"},
			{ProjectID: "proj_78c8600131033e08efbd51e95aea9eed", Title: "beta-os", RepoName: "beta-os"},
		},
		Threads: []Thread{
			{
				ThreadID:  "a6544253-af22-4cb2-b941-2f73ce8aceeb",
				ProjectID: "a1b2c3d4-9e66-4a5e-b747-3d2ea03fee71",
				Title:     "T-146b-cli-help-board-redaction Committed 3 fixes",
				Branch:    strPtr("fix/t146b-cli-help-board-redaction-and-mcp-discover"),
				Status:    ThreadActive,
			},
		},
		Workstreams: []Workstream{
			{
				ID:        "T-146b-cli-board",
				ProjectID: "a1b2c3d4-9e66-4a5e-b747-3d2ea03fee71",
				Title:     "Offline CLI help & board redaction",
				Branch:    strPtr("fix/t146b-cli-help-board-redaction-and-mcp-discover"),
				PRURL:     strPtr("https://github.com/n0mahd/mixtape/commit/78c8600131033e08efbd51e95aea9eed3c770025"),
				Phase:     WorkstreamWorking,
			},
		},
		RecentDone: []DoneItem{
			{
				ID:         "T-146b-cli-board-done-1",
				ProjectID:  "a1b2c3d4-9e66-4a5e-b747-3d2ea03fee71",
				Title:      "78c8600131033e08efbd51e95aea9eed3c770025 Committed 3 fixes",
				PROrCommit: strPtr("78c8600131033e08efbd51e95aea9eed3c770025"),
				Notes:      strPtr("t3-cd488261-93b130f81a0faf6c verified cleanly"),
			},
		},
		AgentNotes: []AgentNote{
			{
				ProjectID: "a1b2c3d4-9e66-4a5e-b747-3d2ea03fee71",
				Kind:      AgentNoteEntry,
				Author:    "worker-1",
				Topic:     "T-146b-cli-help-board-redaction",
				TaskID:    "T-146b-cli-board-fix",
				Message:   "78c8600131033e08efbd51e95aea9eed3c770025 Committed 3 fixes on fix/t146b-cli-help-board-redaction-and-mcp-discover",
				CreatedAt: "2026-12-22T12:00:00Z",
			},
		},
	}
	rep.Sanitize()
	if err := rep.Validate(); err != nil {
		t.Fatalf("sanitized benign report failed Validate: %v", err)
	}
	wantProjectIDs := []string{
		"a1b2c3d4-9e66-4a5e-b747-3d2ea03fee71",
		"mcp:e86c0d0b-9e66-4a5e-b747-3d2ea03fee71",
		"01JFK8A9B2C3D4E5F6G7H8J9K0",
		"proj_78c8600131033e08efbd51e95aea9eed",
	}
	for i, want := range wantProjectIDs {
		if rep.Projects[i].ProjectID != want {
			t.Errorf("Projects[%d].ProjectID = %q, want %q", i, rep.Projects[i].ProjectID, want)
		}
	}
	if rep.Threads[0].ProjectID != wantProjectIDs[0] || rep.Threads[0].Title != "T-146b-cli-help-board-redaction Committed 3 fixes" {
		t.Errorf("Thread falsely redacted: %+v", rep.Threads[0])
	}
	if rep.Workstreams[0].PRURL == nil || *rep.Workstreams[0].PRURL != "https://github.com/n0mahd/mixtape/commit/78c8600131033e08efbd51e95aea9eed3c770025" {
		t.Errorf("Workstream commit PRURL falsely dropped: %+v", rep.Workstreams[0])
	}
	if rep.RecentDone[0].Title != "78c8600131033e08efbd51e95aea9eed3c770025 Committed 3 fixes" ||
		rep.RecentDone[0].PROrCommit == nil || *rep.RecentDone[0].PROrCommit != "78c8600131033e08efbd51e95aea9eed3c770025" {
		t.Errorf("RecentDone falsely redacted: %+v", rep.RecentDone[0])
	}
	if rep.AgentNotes[0].Redacted || strings.Contains(rep.AgentNotes[0].Message, secret.Hidden) {
		t.Errorf("benign AgentNote falsely flagged Redacted: %+v", rep.AgentNotes[0])
	}

	// 3. Every real secret pattern MUST still redact fail-closed and satisfy secret.FirstLine(out) == (_, false).
	realSecrets := []struct {
		name      string
		input     string
		forbidden string
	}{
		{"ghp", "Leaked " + "ghp_" + "1234567890abcdef1234567890abcdef", "ghp_"},
		{"github_pat", "Token " + "github_pat_" + "11ABCDEFG0123456789_abcdefghijklmnop", "github_pat_"},
		{"sk_openai", "Key " + "sk-" + "proj1234567890abcdef1234567890abcdef", "sk-proj"},
		{"sk_ant", "Key " + "sk-ant-" + "api03-1234567890abcdef1234567890abcdef", "sk-ant-"},
		{"akia", "AWS " + "AKIA" + "IOSFODNN7EXAMPLE", "AKIAIOSFODNN7"},
		{"pem", "-----BEGIN PRIVATE KEY-----\nMIIEvgIBADANBgkqhkiG9w0BAQEFAASCBK\n-----END PRIVATE KEY-----", "MIIEvgIBADAN"}, // pre-commit:allow-secret
		{"bearer", "Authorization: Bearer " + "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxIn0.sig123456", "eyJhbGci"},
		{"basic", "Authorization: Basic " + "dXNlcjpwYXNz", "dXNlcjpwYXNz"},
		{"token_eq", "token=supersecret998877", "supersecret998877"},
		{"password_eq", "password=hunter2secret", "hunter2secret"},
		{"secret_eq", "secret=mytopsecret42", "mytopsecret42"},
		{"api_key_eq", "api_key=val99887766", "val99887766"},
		{"webhook_slack", "Post to https://hooks.slack.com/services/T00000000/B00000000/XXXXXXXXXXXXXXXXXXXX", "hooks.slack.com"},
		{"webhook_discord", "Post to https://discord.com/api/webhooks/1234567890/AbCdEfGhIjKlMnOpQrSt", "api/webhooks"},
		{"high_entropy_mixed", "Raw key a1B2c3D4e5F6g7H8i9J0k1L2m3N4 in output", "a1B2c3D4e5F6"},
		{"high_entropy_b64", "Cred dG9rZW4tc2VjcmV0LXZhbHVlLTEyMzQ1Njc4OTA= exposed", "dG9rZW4tc2VjcmV0"},
		{"high_entropy_urlsafe", "Cred a1B2c3D4e5F6-g7H8i9J0k1L2_m3N4 exposed", "a1B2c3D4e5F6"},
	}
	for _, tc := range realSecrets {
		out, did := RedactSecrets(tc.input)
		if !did || strings.Contains(out, tc.forbidden) {
			t.Errorf("secret %s leaked: did=%v out=%q", tc.name, did, out)
		}
		if ln, found := secret.FirstLine(out); found {
			t.Errorf("secret.FirstLine(%s redacted=%q) still matched line %d", tc.name, out, ln)
		}
	}

	// 4. Even inside structured ProjectID, an actual secret token must still redact.
	leakyProj := Project{ProjectID: "ghp_" + "1234567890abcdef1234567890abcdef", Title: "oops", RepoName: "oops"}
	sanitizeProject(&leakyProj)
	if strings.Contains(leakyProj.ProjectID, "ghp_") || leakyProj.ProjectID != secret.Hidden {
		t.Errorf("secret inside ProjectID was not redacted: %q", leakyProj.ProjectID)
	}
}
