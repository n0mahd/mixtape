//! Asset security, QuickJS/non-DOM purity, and Node VM behavioral tests for the
//! T3 Code Live Work Board Home Tab UI (`overlay-core.js` + `t3-overlay/overlay.js`).

use std::path::PathBuf;
use std::process::Command;

const OVERLAY_CORE_JS: &str = include_str!("../../assets/overlay-core.js");
const T3_OVERLAY_JS: &str = include_str!("../../assets/t3-overlay/overlay.js");

fn repo_asset_path(rel: &str) -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("assets")
        .join(rel)
}

#[test]
fn overlay_core_stays_quickjs_safe_and_dom_free() {
    for forbidden in [
        "window.",
        "document.",
        "HTMLElement",
        "localStorage",
        "sessionStorage",
        "innerHTML",
        "outerHTML",
        "insertAdjacentHTML",
        "eval(",
        "new Function",
    ] {
        assert!(
            !OVERLAY_CORE_JS.contains(forbidden),
            "overlay-core.js must stay pure ES2022/QuickJS-safe without `{forbidden}`"
        );
    }

    for required in [
        "getBoard:",
        "runBoardAction:",
        "getBoardPreviewGrant:",
        "export function buildThreadPath(",
        "export function isHashRouterMode(",
        "export function buildRouterThreadTarget(",
        "export function computeBrandSlotLayout(",
        "export function computeHomeStageLayout(",
        "export function sortBoardNeeds(",
        "export function isActivelySnoozed(",
        "export function groupBoardWork(",
        "export function isWorkstreamDone(",
        "export function formatRelativeTime(",
        "export function resolvePreviewOrigin(",
        "export function buildPreviewGrantUrl(",
        "export function buildNeedAction(",
        "export function findMatchingThread(",
    ] {
        assert!(
            OVERLAY_CORE_JS.contains(required),
            "overlay-core.js missing expected board export/method `{required}`"
        );
    }
}

#[test]
fn t3_overlay_js_enforces_zero_inner_html_and_strict_iframe_sandbox() {
    for forbidden in [
        "innerHTML",
        "outerHTML",
        "insertAdjacentHTML",
        "document.write",
        "allow-same-origin",
        "eval(",
        "new Function",
        "mx-home-pill",
        "mx-dock-group",
        "HOME_TAB",
    ] {
        assert!(
            !T3_OVERLAY_JS.contains(forbidden),
            "t3-overlay/overlay.js must never contain `{forbidden}`"
        );
    }

    for required in [
        r#"sandbox: "allow-scripts allow-forms""#,
        r#"referrerpolicy: "no-referrer""#,
        "Merged — awaiting deploy",
        "Done (recent)",
        "Open in T3 Code",
        "Open thread",
        "All clear — nothing waiting on you.",
        "+ New chat",
        "startNewChat()",
        "_bypassHomeIntercept",
        "data-mixtape-home-brand",
        r#"a[aria-label="T3 Code home"]"#,
        r#"main[data-slot="sidebar-inset"]"#,
        "li[data-thread-item] [data-sidebar-row]",
        "z-index: 35;",
        "z-index: 55;",
        "mx-home-brand",
        "mx-home-stage",
        "mx-lightbox",
        "toggleHome()",
        "_boardReqSeq",
        "failedAt",
        "PREVIEW_ERROR_BACKOFF_MS",
        "isEditableEvent",
        "e.defaultPrevented",
        "hydratePreviewEmbeds",
        "homeToastSlot",
        "findActiveNeedChoiceButton",
        "clearPreviewGrantErrors",
        "flex: 0 1 var(--mx-home-brand-w, 80px) !important;",
        "min-width: 0 !important;",
        "max-width: 100% !important;",
        "--mx-brand-max-w",
    ] {
        assert!(
            T3_OVERLAY_JS.contains(required),
            "t3-overlay/overlay.js missing expected Work Board UI feature `{required}`"
        );
    }
}

const NODE_BOARD_VM_TEST_SCRIPT: &str = r##"
import assert from "node:assert/strict";
import fs from "node:fs";
import vm from "node:vm";
import { pathToFileURL } from "node:url";

const corePath = process.argv[1];
const overlayPath = process.argv[2];

// Confirm QuickJS-like VM sandbox (no window/document/Node builtins) parses & runs core cleanly.
const coreSrc = fs.readFileSync(corePath, "utf8");
const cjsSrc = coreSrc
  .replace(/^export const /gm, "const ")
  .replace(/^export async function /gm, "async function ")
  .replace(/^export function /gm, "function ");
const sandbox = {
  URL,
  encodeURIComponent,
  Date,
  Math,
  Number,
  String,
  Boolean,
  Array,
  Object,
  Set,
  Map,
  Promise,
  JSON,
  Error,
  RegExp,
};
vm.runInNewContext(
  `${cjsSrc}\n;globalThis.__ok = typeof createOverlayClient === "function" && typeof groupBoardWork === "function";`,
  sandbox,
);
assert.equal(sandbox.__ok, true, "overlay-core.js must run cleanly without DOM globals");

// Also verify overlay.js contains zero unsafe HTML sinks or allow-same-origin.
const overlaySrc = fs.readFileSync(overlayPath, "utf8");
for (const bad of ["innerHTML", "outerHTML", "insertAdjacentHTML", "allow-same-origin"]) {
  assert.equal(overlaySrc.includes(bad), false, `overlay.js must not contain ${bad}`);
}

const core = await import(pathToFileURL(corePath).href);

// --- Client board endpoints ---
const calls = [];
const fakeFetch = async (url, opts) => {
  calls.push({ url, method: opts.method || "GET", headers: opts.headers, body: opts.body });
  return {
    ok: true,
    status: 200,
    text: async () => JSON.stringify({ ok: true, url: "/__mixtape__/board-preview/~123.sig/att_1.html", expires_in_secs: 300 }),
  };
};
const client = core.createOverlayClient({
  baseUrl: "http://127.0.0.1:47391/__mixtape__/api",
  token: "tok-secret-test",
  fetchFn: fakeFetch,
});

await client.getBoard();
await client.runBoardAction({ type: "reply_thread", thread_id: "t-1", message: "Ship it" });
await client.getBoardPreviewGrant("att_1.html");

assert.equal(calls.length, 3);
assert.equal(calls[0].url, "http://127.0.0.1:47391/__mixtape__/api/board");
assert.equal(calls[0].method, "GET");
assert.equal(calls[0].headers.Authorization, "Bearer tok-secret-test");

assert.equal(calls[1].url, "http://127.0.0.1:47391/__mixtape__/api/board/action");
assert.equal(calls[1].method, "POST");
assert.deepEqual(JSON.parse(calls[1].body), { type: "reply_thread", thread_id: "t-1", message: "Ship it" });

assert.equal(calls[2].url, "http://127.0.0.1:47391/__mixtape__/api/board/preview-grant/att_1.html");
assert.equal(calls[2].method, "GET");

// --- Config drawer tabs stay clean (no Home tab in TABS / ALL_TABS / computeVisibleTabs) ---
assert.deepEqual(
  core.TABS.map((t) => t.id),
  ["skills", "instructions", "memory", "hooks", "mcp"],
);
assert.equal(core.ALL_TABS.some((t) => t.id === "home"), false);
assert.deepEqual(
  core.computeVisibleTabs({ subagents: false, artifacts: false }).map((t) => t.id),
  ["skills", "instructions", "memory", "hooks", "mcp"],
);
assert.equal(
  core.computeVisibleTabs({ subagents: true, artifacts: true }).some((t) => t.id === "home"),
  false,
);

// --- ID & path builders + router-aware HashHistory vs BrowserHistory ---
assert.equal(core.buildThreadPath("env-1", "thr-42"), "/env-1/thr-42");
assert.equal(core.buildThreadPath("", "thr-42"), "/thr-42");
assert.equal(core.buildThreadPath(null, "thr-42"), "/thr-42");
assert.equal(core.buildThreadPath("../evil", "thr-42"), "");
assert.equal(core.buildThreadPath("env-1", "../evil"), "");
assert.equal(core.buildThreadPath("env-1", "-flag"), "");
assert.equal(core.buildThreadPath("env-1", "has space"), "");
assert.equal(core.buildThreadPath("env-1", ""), "");

assert.equal(core.isHashRouterMode({ hasDesktopBridge: true, hash: "" }), true);
assert.equal(core.isHashRouterMode({ hasDesktopBridge: false, hash: "#/env-1/thr-1" }), true);
assert.equal(core.isHashRouterMode({ hasDesktopBridge: false, hash: "", protocol: "file:" }), true);
assert.equal(core.isHashRouterMode({ hasDesktopBridge: false, hash: "", protocol: "http:" }), false);

assert.deepEqual(
  core.buildRouterThreadTarget("env-1", "thr-42", { hasDesktopBridge: true, hash: "#/" }),
  { mode: "hash", path: "/env-1/thr-42", hash: "#/env-1/thr-42", href: "#/env-1/thr-42" },
);
assert.deepEqual(
  core.buildRouterThreadTarget("env-1", "thr-42", { hasDesktopBridge: false, hash: "", protocol: "http:" }),
  { mode: "browser", path: "/env-1/thr-42", hash: "", href: "/env-1/thr-42" },
);
assert.equal(core.buildRouterThreadTarget("../bad", "thr-42", { hasDesktopBridge: true }), null);

// --- Top-left brand slot & full main-pane Home stage layout helpers ---
assert.deepEqual(
  core.computeBrandSlotLayout({
    expanded: true,
    logoRect: { left: 50, top: 12, width: 92, height: 28 },
    controlRect: { left: 10, top: 12, right: 38, width: 28, height: 28 },
  }),
  { mode: "expanded", left: 50, top: 12 },
);
assert.deepEqual(
  core.computeBrandSlotLayout({
    expanded: false,
    logoRect: { left: 50, top: 12, width: 92, height: 28 },
    controlRect: { left: 10, top: 12, right: 38, width: 28, height: 28 },
  }),
  { mode: "collapsed", left: 44, top: 12 },
);
// macOS traffic-light offset fallback when controlRect is unavailable
assert.deepEqual(
  core.computeBrandSlotLayout({
    expanded: false,
    logoRect: null,
    controlRect: null,
    controlsLeft: 78,
    controlSize: 28,
    topbarHeight: 52,
  }),
  { mode: "collapsed", left: 112, top: 12 },
);

const expandedStage = core.computeHomeStageLayout({
  insetRect: { left: 260, top: 0, width: 1020, height: 800 },
  viewportWidth: 1280,
  viewportHeight: 800,
  collapsed: false,
  brandRect: { left: 50, right: 162, width: 112, height: 28 },
  pillRect: { left: 1060, right: 1168, width: 108, height: 26 },
  topbarHeight: 52,
});
assert.equal(expandedStage.left, 260);
assert.equal(expandedStage.width, 1020);
assert.equal(expandedStage.padLeft, 24);
assert.equal(expandedStage.padRight, 234);
assert.equal(expandedStage.compactHeader, false);

const collapsedStage = core.computeHomeStageLayout({
  insetRect: { left: 0, top: 0, width: 1280, height: 800 },
  viewportWidth: 1280,
  viewportHeight: 800,
  collapsed: true,
  brandRect: { left: 44, right: 152, width: 108, height: 28 },
  pillRect: { left: 1060, right: 1168, width: 108, height: 26 },
  topbarHeight: 52,
});
assert.equal(collapsedStage.left, 0);
assert.equal(collapsedStage.width, 1280);
assert.equal(collapsedStage.padLeft, 168);
assert.equal(collapsedStage.padRight, 234);
assert.equal(collapsedStage.compactHeader, false);

// Fallback to full viewport when main[data-slot="sidebar-inset"] is absent
const fallbackStage = core.computeHomeStageLayout({
  insetRect: null,
  viewportWidth: 1024,
  viewportHeight: 700,
  collapsed: false,
});
assert.equal(fallbackStage.left, 0);
assert.equal(fallbackStage.width, 1024);
assert.equal(fallbackStage.height, 700);

// --- Preview helpers ---
assert.deepEqual(
  core.previewFileCandidates({ attachment_id: "att_01", kind: "html_render" }),
  ["att_01.html"],
);
assert.deepEqual(
  core.previewFileCandidates({ attachment_id: "img-2", kind: "image", mime_type: "image/jpeg" }),
  ["img-2.jpg", "img-2.jpeg"],
);
assert.deepEqual(
  core.previewFileCandidates({ attachment_id: "../etc/passwd", kind: "html_render" }),
  [],
);
assert.equal(
  core.resolvePreviewOrigin("http://127.0.0.1:47391/__mixtape__/api"),
  "http://127.0.0.1:47391",
);
assert.equal(
  core.resolvePreviewOrigin("https://localhost:8443/__mixtape__/api"),
  "https://localhost:8443",
);
assert.equal(core.resolvePreviewOrigin("javascript:foo"), "");
assert.equal(core.resolvePreviewOrigin("data:text/html,hi"), "");
assert.equal(core.resolvePreviewOrigin("file:///etc/passwd"), "");
assert.equal(
  core.buildPreviewGrantUrl(
    "http://127.0.0.1:47391/__mixtape__/api",
    "/__mixtape__/board-preview/~1700000300.abc/att_01.html",
  ),
  "http://127.0.0.1:47391/__mixtape__/board-preview/~1700000300.abc/att_01.html",
);
assert.equal(
  core.buildPreviewGrantUrl(
    "http://127.0.0.1:47391/__mixtape__/api",
    "/__mixtape__/board-preview/~1700000300.abc_123/img-9.webp",
  ),
  "http://127.0.0.1:47391/__mixtape__/board-preview/~1700000300.abc_123/img-9.webp",
);
assert.equal(
  core.buildPreviewGrantUrl("http://127.0.0.1:47391/__mixtape__/api", "https://evil.test/x"),
  "",
);
assert.equal(
  core.buildPreviewGrantUrl("http://127.0.0.1:47391/__mixtape__/api", "/__mixtape__/board-preview/~1.s/../secret"),
  "",
);
assert.equal(
  core.buildPreviewGrantUrl("http://127.0.0.1:47391/__mixtape__/api", "/__mixtape__/board-preview/~1.s/att_01.svg"),
  "",
);
assert.equal(
  core.buildPreviewGrantUrl("http://127.0.0.1:47391/__mixtape__/api", "/__mixtape__/board-preview/~notnum.sig/att_01.html"),
  "",
);
assert.equal(
  core.buildPreviewGrantUrl("http://127.0.0.1:47391/__mixtape__/api", "/__mixtape__/board-preview/~1.sig/att_01.html?x=1"),
  "",
);
assert.equal(
  core.buildPreviewGrantUrl("javascript:foo", "/__mixtape__/board-preview/~1700000300.abc/att_01.html"),
  "/__mixtape__/board-preview/~1700000300.abc/att_01.html",
);

// --- findMatchingThread prefers exact ID match over earlier prefix match ---
const exactMatchThread = core.findMatchingThread(
  { thread_ref: "thr-1" },
  [
    { thread_id: "thr-10", title: "Prefix false positive" },
    { thread_id: "thr-1", title: "Exact thread match" },
  ],
);
assert.ok(exactMatchThread);
assert.equal(exactMatchThread.thread_id, "thr-1");
const prefixMatchThread = core.findMatchingThread(
  { thread_ref: "thr-9" },
  [
    { thread_id: "thr-999-abc", title: "Prefix fallback" },
    { thread_id: "thr-2", title: "Other" },
  ],
);
assert.ok(prefixMatchThread);
assert.equal(prefixMatchThread.thread_id, "thr-999-abc");

// --- Relative times ---
const nowMs = Date.parse("2026-12-11T15:00:00Z");
assert.equal(core.formatRelativeTime("2026-12-11T14:59:40Z", nowMs), "just now");
assert.equal(core.formatRelativeTime("2026-12-11T14:57:00Z", nowMs), "3m ago");
assert.equal(core.formatRelativeTime("2026-12-11T13:00:00Z", nowMs), "2h ago");
assert.equal(core.formatRelativeTime("2026-12-08T15:00:00Z", nowMs), "3d ago");
assert.equal(core.formatRelativeTime(Math.floor((nowMs - 5 * 60_000) / 1000), nowMs), "5m ago");
assert.equal(core.formatRelativeTime("", nowMs), "");
assert.equal(core.formatRelativeTime("not-a-date", nowMs), "");

// --- Priority sorting (non-mutating) ---
const rawNeeds = [
  { id: "n-low", source_priority: 20, updated_at: "2026-12-11T14:59:00Z" },
  { id: "n-hi-old", source_priority: 90, updated_at: "2026-12-11T14:50:00Z" },
  { id: "n-hi-new", source_priority: 90, updated_at: "2026-12-11T14:58:00Z" },
  { id: "n-hi-tie-a", source_priority: 90, updated_at: "2026-12-11T14:58:00Z" },
];
const sorted = core.sortBoardNeeds(rawNeeds);
assert.deepEqual(
  sorted.map((x) => x.id),
  ["n-hi-new", "n-hi-tie-a", "n-hi-old", "n-low"],
);
assert.equal(rawNeeds[0].id, "n-low", "sortBoardNeeds must not mutate input array");

// --- Action payloads ---
assert.deepEqual(
  core.buildNeedAction({ kind: "assistant_question", thread_id: "thr-1" }, "  Yes, ship it "),
  { type: "reply_thread", thread_id: "thr-1", message: "Yes, ship it" },
);
assert.deepEqual(
  core.buildNeedAction(
    { kind: "workflow_wait", thread_id: "thr-1", workflow_run_id: "run-9", workflow_wait_name: "deploy_gate" },
    "approve",
  ),
  { type: "signal_workflow", run_id: "run-9", wait_name: "deploy_gate", value_json: "\"approve\"" },
);
assert.equal(core.buildNeedAction({ kind: "assistant_question", thread_id: "thr-1" }, "   "), null);
assert.equal(core.buildNeedAction({ kind: "assistant_question", thread_id: "../bad" }, "hi"), null);

// --- Merged != Done invariant + workstream/thread grouping ---
assert.equal(core.isWorkstreamDone("done"), true);
assert.equal(core.isWorkstreamDone("merged_awaiting_deploy"), false);
assert.equal(core.isWorkstreamDone("working"), false);
assert.equal(core.formatSubagentRollup({ running: 3, completed: 2, failed: 0, total: 5 }), "3 running");
assert.equal(core.formatSubagentRollup({ running: 2, completed: 1, failed: 1, total: 4 }), "2 running · 1 failed");
assert.equal(core.formatSubagentRollup({ running: 0, completed: 4, failed: 0, total: 4 }), "");

const boardReport = {
  schema_version: 1,
  machine_id: "workstation",
  machine_name: "workstation",
  environment_id: "env-local",
  collected_at: 1700000000,
  projects: [
    { project_id: "p-mix", title: "mixtape", repo_name: "mixtape", has_board_md: true },
    { project_id: "p-app", title: "demo-app", repo_name: "demo-app", has_board_md: false },
  ],
  threads: [
    {
      thread_id: "t-working",
      project_id: "p-mix",
      title: "Work Board T3 UI",
      status: "active",
      branch: "feat/work-board-t3-home-ui",
      updated_at: "2026-12-11T14:55:00Z",
      subagent_counts: { running: 3, completed: 1, failed: 0, total: 4 },
      pull_requests: [],
      previews: [],
      last_assistant_snippet: "Building Home tab",
    },
    {
      thread_id: "t-subagent-child",
      project_id: "p-mix",
      title: "Subagent worker",
      parent_thread_id: "t-working",
      relationship: "subagent",
      status: "active",
      updated_at: "2026-12-11T14:55:00Z",
      subagent_counts: { running: 0, completed: 0, failed: 0, total: 0 },
    },
    {
      thread_id: "t-review",
      project_id: "p-app",
      title: "Audio timing PR",
      status: "idle",
      branch: "fix/audio-timing",
      updated_at: "2026-12-11T14:50:00Z",
      pull_requests: [
        {
          repository: "owner/demo-app",
          number: 77,
          url: "https://github.com/owner/demo-app/pull/77",
          title: "Fix audio timing",
          state: "open",
          checks_state: "passing",
        },
      ],
    },
    {
      thread_id: "t-merged-unsettled",
      project_id: "p-app",
      title: "Release pipeline cleanup",
      status: "idle",
      unsettled: true,
      updated_at: "2026-12-11T14:40:00Z",
      pull_requests: [
        {
          repository: "owner/demo-app",
          number: 76,
          url: "javascript:alert(1)",
          title: "Cleanup",
          state: "merged",
          checks_state: "passing",
        },
      ],
    },
  ],
  waiting_on_you: [
    {
      id: "need-1",
      machine_id: "workstation",
      machine_name: "workstation",
      project_title: "mixtape",
      thread_id: "t-working",
      environment_id: "env-local",
      headline: "<script>alert(1)</script> Ship now?",
      context_snippet: "All checks green",
      kind: "assistant_question",
      choices: ["Ship it", "Hold"],
      can_reply_via_cli: true,
      previews: [],
      updated_at: "2026-12-11T14:59:00Z",
      source_priority: 50,
    },
  ],
  workstreams: [
    {
      id: "T-109c",
      project_id: "p-mix",
      title: "T3 Home Tab UI",
      phase: "working",
      branch: "feat/work-board-t3-home-ui",
      thread_ref: "t-working",
    },
    {
      id: "T-105",
      project_id: "p-mix",
      title: "Bulk skill update scan",
      phase: "merged_awaiting_deploy",
      pr_number: 131,
      pr_url: "https://github.com/n0mahd/mixtape/pull/131",
      notes: "Merged on main, waiting for live release",
    },
  ],
  recent_done: [
    {
      id: "T-104",
      project_id: "p-mix",
      title: "Unified skill provenance tags",
      pr_number: 129,
      pr_url: "https://github.com/n0mahd/mixtape/pull/129",
      completed_at: "2026-12-11T13:00:00Z",
    },
  ],
};

const grouped = core.groupBoardWork(boardReport);
assert.equal(grouped.totalNeedsCount, 1);
assert.equal(grouped.waitingOnYou.length, 1);
// Subagent child rolled up, linked t-working not duplicated!
assert.equal(grouped.groups.working.length, 1);
assert.equal(grouped.groups.working[0].id, "T-109c");
assert.equal(grouped.groups.working[0].subagentCounts.running, 3);
assert.equal(grouped.groups.readyForReview.length, 1);
assert.equal(grouped.groups.readyForReview[0].pr.number, 77);
// Merged != Done: both workstream T-105 and merged unsettled thread are in mergedAwaitingDeploy, NOT done!
assert.equal(grouped.groups.mergedAwaitingDeploy.length, 2);
assert.equal(grouped.groups.done.length, 1);
assert.equal(grouped.groups.done[0].id, "T-104");
// Unsafe javascript: PR URL stripped by safeHttpUrl!
const mergedThreadItem = grouped.groups.mergedAwaitingDeploy.find((x) => x.threadId === "t-merged-unsettled");
assert.ok(mergedThreadItem);
assert.equal(mergedThreadItem.pr.url, "");

// Project filter narrows cleanly AND retains board_md_waiting items with empty thread_id when project_id !== title
const boardWithMdWaiting = {
  ...boardReport,
  waiting_on_you: [
    ...boardReport.waiting_on_you,
    {
      id: "need-board-md-mix",
      machine_id: "workstation",
      machine_name: "workstation",
      project_title: "mixtape",
      thread_id: "",
      environment_id: "env-local",
      headline: "Confirm release notes in board.md",
      context_snippet: "No thread linked yet",
      kind: "board_md_waiting",
      choices: [],
      can_reply_via_cli: false,
      previews: [],
      updated_at: "2026-12-11T14:58:00Z",
      source_priority: 30,
    },
    {
      id: "need-board-md-app",
      machine_id: "workstation",
      machine_name: "workstation",
      project_title: "demo-app",
      thread_id: "",
      environment_id: "env-local",
      headline: "Approve demo-app schema migration",
      context_snippet: "Waiting on review",
      kind: "board_md_waiting",
      choices: [],
      can_reply_via_cli: false,
      previews: [],
      updated_at: "2026-12-11T14:57:00Z",
      source_priority: 30,
    },
  ],
};
const mixOnly = core.groupBoardWork(boardWithMdWaiting, { projectFilter: "p-mix" });
assert.equal(mixOnly.groups.working.length, 1);
assert.equal(mixOnly.groups.readyForReview.length, 0);
assert.equal(mixOnly.groups.mergedAwaitingDeploy.length, 1);
assert.equal(mixOnly.groups.done.length, 1);
assert.deepEqual(
  mixOnly.waitingOnYou.map((n) => n.id),
  ["need-1", "need-board-md-mix"],
);
const appOnly = core.groupBoardWork(boardWithMdWaiting, { projectFilter: "p-app" });
assert.deepEqual(
  appOnly.waitingOnYou.map((n) => n.id),
  ["need-board-md-app"],
);

// --- Active snooze defense-in-depth vs expired snooze wake-up ---
assert.equal(core.isActivelySnoozed({ snoozed_until: "9999-12-31T23:59:59.000Z" }, nowMs), true);
assert.equal(core.isActivelySnoozed({ snoozed_until: "2026-12-11T15:00:01Z" }, nowMs), true);
assert.equal(core.isActivelySnoozed({ snoozed_until: "2026-12-11T15:00:00Z" }, nowMs), false);
assert.equal(core.isActivelySnoozed({ snoozed_until: "2026-12-11T14:00:00Z" }, nowMs), false);
assert.equal(core.isActivelySnoozed({ snoozed_until: "" }, nowMs), false);
assert.equal(core.isActivelySnoozed({ snoozed_until: "not-a-date" }, nowMs), false);
assert.equal(core.isActivelySnoozed({}, nowMs), false);

const snoozeBoard = {
  ...boardReport,
  workstreams: [],
  recent_done: [],
  threads: [
    {
      thread_id: "t-snoozed-working",
      project_id: "p-app",
      title: "Snoozed Project — Coordinator",
      status: "active",
      unsettled: true,
      snoozed_until: "9999-12-31T23:59:59.000Z",
      updated_at: "2026-12-11T14:55:00Z",
    },
    {
      thread_id: "t-snoozed-review",
      project_id: "p-app",
      title: "Snoozed open PR",
      status: "completed",
      snoozed_until: "2026-12-12T15:00:00Z",
      updated_at: "2026-12-11T14:50:00Z",
      pull_requests: [{ number: 88, state: "open", url: "https://github.com/owner/demo-app/pull/88" }],
    },
    {
      thread_id: "t-snoozed-merged",
      project_id: "p-app",
      title: "Snoozed merged PR",
      status: "idle",
      unsettled: true,
      snoozed_until: "2026-12-12T15:00:00Z",
      updated_at: "2026-12-11T14:45:00Z",
      pull_requests: [{ number: 89, state: "merged", url: "https://github.com/owner/demo-app/pull/89" }],
    },
    {
      thread_id: "t-snoozed-done",
      project_id: "p-app",
      title: "Snoozed completed",
      status: "completed",
      snoozed_until: "2026-12-12T15:00:00Z",
      updated_at: "2026-12-11T14:40:00Z",
    },
    {
      thread_id: "t-expired-snooze",
      project_id: "p-app",
      title: "Expired snooze wakes up",
      status: "completed",
      unsettled: true,
      snoozed_until: "2026-12-11T14:00:00Z",
      updated_at: "2026-12-11T14:35:00Z",
    },
  ],
  waiting_on_you: [
    {
      id: "need-snoozed",
      machine_id: "workstation",
      machine_name: "workstation",
      project_title: "demo-app",
      thread_id: "t-snoozed-working",
      headline: "Should be hidden while snoozed",
      kind: "assistant_question",
      updated_at: "2026-12-11T14:55:00Z",
      source_priority: 30,
    },
    {
      id: "need-expired",
      machine_id: "workstation",
      machine_name: "workstation",
      project_title: "demo-app",
      thread_id: "t-expired-snooze",
      headline: "Visible once snooze expires",
      kind: "assistant_question",
      updated_at: "2026-12-11T14:35:00Z",
      source_priority: 30,
    },
  ],
};
const snoozeGrouped = core.groupBoardWork(snoozeBoard, { nowMs });
assert.deepEqual(
  snoozeGrouped.waitingOnYou.map((n) => n.id),
  ["need-expired"],
);
assert.equal(snoozeGrouped.totalNeedsCount, 1);
assert.deepEqual(
  snoozeGrouped.groups.working.map((w) => w.threadId),
  ["t-expired-snooze"],
);
assert.equal(snoozeGrouped.groups.readyForReview.length, 0);
assert.equal(snoozeGrouped.groups.mergedAwaitingDeploy.length, 0);
assert.equal(snoozeGrouped.groups.done.length, 0);

console.log("ALL_BOARD_UI_VM_TESTS_PASSED");
"##;

#[test]
fn node_vm_verifies_overlay_core_board_client_view_model_and_dom_safety() {
    let Ok(node_check) = Command::new("node").arg("--version").output() else {
        // Skip only when `node` is genuinely absent from PATH.
        return;
    };
    if !node_check.status.success() {
        return;
    }

    let core_path = repo_asset_path("overlay-core.js");
    let overlay_path = repo_asset_path("t3-overlay/overlay.js");

    // 1. Verify syntax of both assets with `node --check`.
    for path in [&core_path, &overlay_path] {
        let out = Command::new("node")
            .arg("--check")
            .arg(path)
            .output()
            .expect("node --check should run");
        assert!(
            out.status.success(),
            "node --check failed for {}: {}",
            path.display(),
            String::from_utf8_lossy(&out.stderr)
        );
    }

    // 2. Run thorough behavioral tests against `overlay-core.js` in Node with zero DOM globals
    //    (matching Herdr QuickJS constraints) and validate every board helper & client method.
    let out = Command::new("node")
        .arg("--input-type=module")
        .arg("-e")
        .arg(NODE_BOARD_VM_TEST_SCRIPT)
        .arg(&core_path)
        .arg(&overlay_path)
        .output()
        .expect("node vm board test should run");

    assert!(
        out.status.success(),
        "Node VM board UI tests failed!\nstdout:\n{}\nstderr:\n{}",
        String::from_utf8_lossy(&out.stdout),
        String::from_utf8_lossy(&out.stderr)
    );
    assert!(
        String::from_utf8_lossy(&out.stdout).contains("ALL_BOARD_UI_VM_TESTS_PASSED"),
        "unexpected node output: {}",
        String::from_utf8_lossy(&out.stdout)
    );
}
