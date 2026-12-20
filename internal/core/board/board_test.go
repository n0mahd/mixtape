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
