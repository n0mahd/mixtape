// Live Work Board (/board & / Needs-you banner — Full-Page Thread Reader & Reply Deck):
// Exercises calm state, multi-machine paired report + preview + content-addressed thread
// context upload (with XSS/external-img stripping), / Needs-you banner & nav badge,
// Full-Page Reader card (collapsible Earlier in thread, sanitized Markdown, inline sandboxed
// html_render iframe + Expand Lightbox, vertical body scroll with pinned reply dock),
// Send -> auto-advance to All clear, Running tab (Merged != Done + opening a live thread's
// full-page reader sheet), Done tab (Done recent, Recent replies, Machines), read-only
// consent & local-only approval gates, zero innerHTML in board.js, live /ui/events SSE
// in-place patching (0 iframe reloads, draft & focus preservation), zero overflow & zero
// top-strip overlap at 1280px, 728px, and 390px, plus Light & Dark visual proof PNGs.

import { spawn } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { test, expect, withContext, watchConsole } from "../lib/owner.mjs";
import { devices, webkit } from "@playwright/test";
import { noSideScroll } from "../lib/day.mjs";
import { gotoPage, pairCode } from "../lib/distribute.mjs";
import { BIN, freePort, machine, sandboxEnv } from "../lib/world.mjs";

const REPO_ROOT = path.resolve(import.meta.dirname, "../..");
const EVIDENCE_DIR = path.join(REPO_ROOT, "target", "verify", "board-proof");

const SAMPLE_HTML_PREVIEW = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<style>
  * { box-sizing: border-box; }
  body { margin: 0; padding: 16px 18px; font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; background: #141318; color: #EDEAE4; }
  .grid { display: grid; grid-template-columns: 1.25fr 1fr; gap: 16px; align-items: center; }
  .label { font-size: 12px; color: #A29DAA; display: flex; justify-content: space-between; margin-bottom: 10px; }
  .ok { color: #6CDCA0; font-weight: 700; }
  .bars { display: flex; align-items: flex-end; gap: 7px; height: 140px; padding-top: 8px; }
  .bar { flex: 1; border-radius: 4px 4px 1px 1px; }
  .old { background: #FFB800; opacity: 0.72; }
  .new { background: #3DBE7A; }
  .stats { display: flex; flex-direction: column; gap: 10px; border-left: 1px solid #2B2930; padding-left: 16px; font-size: 13px; }
  .stat { display: flex; justify-content: space-between; }
  .k { color: #A29DAA; }
  .v { font-family: ui-monospace, Menlo, monospace; font-weight: 700; }
</style>
</head>
<body>
  <div class="grid">
    <div>
      <div class="label"><span>Sync latency per pass (ms)</span><span class="ok">-74% latency</span></div>
      <div class="bars">
        <span class="bar old" style="height:84%"></span>
        <span class="bar new" style="height:24%"></span>
        <span class="bar old" style="height:92%"></span>
        <span class="bar new" style="height:20%"></span>
        <span class="bar old" style="height:76%"></span>
        <span class="bar new" style="height:26%"></span>
        <span class="bar old" style="height:88%"></span>
        <span class="bar new" style="height:18%"></span>
      </div>
    </div>
    <div class="stats">
      <div class="stat"><span class="k">Peak WAL lag</span><span class="v ok">14 ms</span></div>
      <div class="stat"><span class="k">Playwright</span><span class="v">12 / 12</span></div>
      <div class="stat"><span class="k">Regressions</span><span class="v ok">0</span></div>
    </div>
  </div>
</body>
</html>`;

function sha256Hex(text) {
  return crypto.createHash("sha256").update(text, "utf8").digest("hex");
}

function readClientToken(homeDir) {
  const toml = fs.readFileSync(path.join(homeDir, ".config/mixtape/client.toml"), "utf8");
  const match = toml.match(/^token\s*=\s*"([^"]+)"/m);
  if (!match) throw new Error(`missing client token in ${homeDir}`);
  return match[1];
}

async function pairMachine(owner, world, name) {
  const m = machine(world, name);
  const { code } = await pairCode(owner);
  const res = await m.mxtp("pair", world.url, code, "--machine", name);
  expect(res.code, res.out).toBe(0);
  return { machine: m, token: readClientToken(m.home) };
}

async function assertTopStripNoOverlap(page, label) {
  const overlaps = await page.evaluate(() => {
    const strip = document.querySelector(".board-top-strip");
    if (!strip) return ["missing .board-top-strip"];
    const els = Array.from(
      strip.querySelectorAll(".board-seg-well, .board-filter-select, .board-queue-nav > button, .board-filter-toggle, .board-activity-btn"),
    ).filter((el) => {
      const style = window.getComputedStyle(el);
      if (style.display === "none" || style.visibility === "hidden") return false;
      const r = el.getBoundingClientRect();
      return r.width > 0 && r.height > 0;
    });
    const issues = [];
    const stripRect = strip.getBoundingClientRect();
    for (let i = 0; i < els.length; i++) {
      const a = els[i].getBoundingClientRect();
      if (a.right > stripRect.right + 2 || a.left < stripRect.left - 2) {
        issues.push(`control ${i} (${els[i].className}) overflows top strip`);
      }
      for (let j = i + 1; j < els.length; j++) {
        const b = els[j].getBoundingClientRect();
        const xOverlap = Math.min(a.right, b.right) - Math.max(a.left, b.left);
        const yOverlap = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top);
        if (xOverlap > 1 && yOverlap > 1) {
          issues.push(`overlap between ${els[i].className} and ${els[j].className}`);
        }
      }
    }
    return issues;
  });
  expect(overlaps, `${label}: top strip control overlap`).toEqual([]);
}

test("Live Work Board: Full-Page Thread Reader, sanitized Markdown, auto-advance, Running/Done tabs, SSE patching, and visual proof", async ({
  owner,
  browser,
  world,
}, testInfo) => {
  fs.mkdirSync(EVIDENCE_DIR, { recursive: true });

  // 1. Calm state: / has no Needs-you banner, /board shows calm card, nav badge hidden.
  await gotoPage(owner, "/");
  await expect(owner.locator("[data-board-overview-banner]")).toHaveCount(0);
  await expect(owner.locator('#nav-rail a[href="/board"] .nav-badge')).toHaveCount(0);

  await gotoPage(owner, "/board");
  await expect(owner.locator("[data-board-calm]")).toBeVisible();
  await expect(owner.locator("[data-board-calm]")).toContainText("All clear — nothing waiting on you.");
  await noSideScroll(owner);

  // 2. Pair machines (studio-mac opted-in, build-box read-only, edge-node reports later over SSE).
  const studio = await pairMachine(owner, world, "studio-mac");
  const builder = await pairMachine(owner, world, "build-box");
  const edge = await pairMachine(owner, world, "edge-node");

  const now = Math.floor(Date.now() / 1000);
  const previewHash = sha256Hex(SAMPLE_HTML_PREVIEW);

  // Rich multi-turn ThreadContext for Card 1 (includes headings, table, code block, long body for scroll test,
  // external tracking pixel & XSS script to prove strict sanitization).
  const card1ContextObj = {
    thread_id: "thread-board-01",
    total_turns: 4,
    truncated: true,
    messages: [
      {
        id: "m-1",
        role: "user",
        text: "Compare WAL sync batching strategies and include a benchmark table plus an interactive HTML render before we roll out.",
        created_at: "14m ago",
      },
      {
        id: "m-2",
        role: "assistant",
        text: "Audited `statev2.sqlite-wal` writes across 40 burst edits and drafted two debounce windows.",
        created_at: "9m ago",
      },
      {
        id: "m-3",
        role: "assistant",
        text: [
          "### WAL Sync Latency Benchmark",
          "",
          "Switching to a **2-second debounced reader** cuts peak WAL lag from `54ms` to `14ms` with zero missed updates.",
          "",
          "| Metric | Previous | Proposed | Delta | Notes |",
          "| --- | --- | --- | --- | --- |",
          "| Peak WAL lag | 54 ms | 14 ms | -74% | Read-only SQLite snapshot |",
          "| Hub payload | 48 KB | 6 KB | -87% | Content-addressed contexts |",
          "| E2E suites | 12/12 | 12/12 | 0 regressions | Desktop & phone verified |",
          "",
          "```go",
          "func (s *Syncer) ScheduleDebounce(d time.Duration) {",
          "    s.timer.Reset(d)",
          "}",
          "```",
          "",
          "> **Recommendation:** Ship the 2-second WAL debounce now and enable content-addressed context uploads.",
          "",
          "![tracking-pixel](https://evil.example/pixel.png)",
          '<script>window.__boardXSS = true;</script>',
          '<img src="https://evil.example/raw.png" onerror="window.__boardXSS=true">',
          "",
          "See [design notes](https://example.com/wal-debounce) for full traces.",
          "",
          "### Verification checklist",
          "- Zero `allow-same-origin` on preview iframes",
          "- External images stripped from agent Markdown",
          "- Pinned reply dock stays reachable while scrolling long threads",
          "- Safe-area and narrow-desktop `728px` layout verified with zero overlap",
        ].join("\n"),
        created_at: "2m ago",
      },
    ],
  };
  const card1ContextRaw = JSON.stringify(card1ContextObj);
  const card1ContextSHA = sha256Hex(card1ContextRaw);

  const card2ContextObj = {
    thread_id: "thread-pricing-02",
    total_turns: 2,
    messages: [
      {
        id: "p-1",
        role: "user",
        text: "Tighten the annual billing copy for mobile fold clearance.",
        created_at: "12m ago",
      },
      {
        id: "p-2",
        role: "assistant",
        text: "Reduced the banner height from `116px` to **84px** so Starter and Pro cards stay visible above the fold on `390px` phones. Ready to ship?",
        created_at: "3m ago",
      },
    ],
  };
  const card2ContextRaw = JSON.stringify(card2ContextObj);
  const card2ContextSHA = sha256Hex(card2ContextRaw);

  const runningThreadCtxObj = {
    thread_id: "thread-search-running",
    total_turns: 2,
    messages: [
      {
        id: "rs-1",
        role: "user",
        text: "Rebuild catalog synonyms and run the Playwright search suite.",
        created_at: "8m ago",
      },
      {
        id: "rs-2",
        role: "assistant",
        text: "### Active progress\n\nRebuilt **420 SKU synonym entries** and running the Playwright search suite (`14/18` passed).",
        created_at: "1m ago",
      },
    ],
  };
  const runningThreadCtxRaw = JSON.stringify(runningThreadCtxObj);
  const runningThreadCtxSHA = sha256Hex(runningThreadCtxRaw);

  const studioReport = {
    schema_version: 1,
    machine_id: "studio-mac",
    machine_name: "studio-mac",
    collected_at: now,
    remote_actions_enabled: true,
    projects: [
      { project_id: "p-mixtape", title: "mixtape", repo_name: "mixtape", has_board_md: true },
      { project_id: "p-store", title: "storefront-web", repo_name: "storefront-web", has_board_md: true },
      { project_id: "p-docs", title: "docs-site", repo_name: "docs-site", has_board_md: true },
      { project_id: "p-plain", title: "notes-cli", repo_name: "notes-cli", has_board_md: false },
    ],
    threads: [
      {
        thread_id: "thread-board-01",
        project_id: "p-mixtape",
        title: "Ship WAL sync debounce and full-page reader?",
        status: "waiting_on_you",
        branch: "feat/t116b-board-full-page-reader-ui",
        updated_at: "2m ago",
        subagent_counts: { running: 0, completed: 2, failed: 0, total: 2 },
        pull_requests: [
          {
            repository: "n0mahd/mixtape",
            number: 206,
            url: "https://github.com/n0mahd/mixtape/pull/206",
            title: "feat(board): full-page reader UI",
            state: "open",
            is_draft: true,
            checks_state: "passing",
          },
        ],
        blockers: [],
        previews: [],
        context_ref: {
          sha256: card1ContextSHA,
          message_count: card1ContextObj.messages.length,
          byte_len: Buffer.byteLength(card1ContextRaw, "utf8"),
        },
      },
      {
        thread_id: "thread-search-running",
        project_id: "p-store",
        title: "Indexing catalog synonyms & running search suite",
        status: "active",
        branch: "feat/fuzzy-search",
        updated_at: "1m ago",
        subagent_counts: { running: 1, completed: 0, failed: 0, total: 1 },
        pull_requests: [
          {
            repository: "n0mahd/storefront-web",
            number: 415,
            url: "https://github.com/n0mahd/storefront-web/pull/415",
            title: "feat: fuzzy search synonyms",
            state: "open",
            is_draft: false,
            checks_state: "pending",
          },
        ],
        blockers: [],
        previews: [],
        context_ref: {
          sha256: runningThreadCtxSHA,
          message_count: runningThreadCtxObj.messages.length,
          byte_len: Buffer.byteLength(runningThreadCtxRaw, "utf8"),
        },
      },
      {
        thread_id: "thread-notes-plain",
        project_id: "p-plain",
        title: "Shell autocomplete for nested #topic tags",
        status: "active",
        branch: "feat/tag-autocomplete",
        updated_at: "4m ago",
        subagent_counts: { running: 0, completed: 0, failed: 0, total: 0 },
        pull_requests: [],
        blockers: [],
        previews: [],
      },
    ],
    waiting_on_you: [
      {
        id: "need-preview-1",
        machine_id: "studio-mac",
        machine_name: "studio-mac",
        project_title: "mixtape",
        thread_id: "thread-board-01",
        headline: "Ship WAL sync debounce and full-page reader?",
        context_snippet: "Fallback snippet (replaced by full context).",
        kind: "assistant_question",
        choices: ["Ship it", "Hold for review"],
        can_reply_via_cli: true,
        previews: [
          {
            attachment_id: "att_wal_latency",
            kind: "html_render",
            title: "WAL sync latency (before vs. after)",
            mime_type: "text/html",
            height: 340,
            sha256: previewHash,
            size_bytes: Buffer.byteLength(SAMPLE_HTML_PREVIEW, "utf8"),
          },
        ],
        context_ref: {
          sha256: card1ContextSHA,
          message_count: card1ContextObj.messages.length,
          byte_len: Buffer.byteLength(card1ContextRaw, "utf8"),
        },
        updated_at: "2m ago",
        source_priority: 10,
      },
      {
        id: "need-reply-2",
        machine_id: "studio-mac",
        machine_name: "studio-mac",
        project_title: "storefront-web",
        thread_id: "thread-pricing-02",
        headline: "Ship annual pricing banner copy update?",
        context_snippet: "Banner height reduced to 84px.",
        kind: "assistant_question",
        choices: ["Ship annual banner", "Keep monthly default"],
        can_reply_via_cli: true,
        previews: [],
        context_ref: {
          sha256: card2ContextSHA,
          message_count: card2ContextObj.messages.length,
          byte_len: Buffer.byteLength(card2ContextRaw, "utf8"),
        },
        updated_at: "3m ago",
        source_priority: 20,
      },
      {
        id: "need-approval-3",
        machine_id: "studio-mac",
        machine_name: "studio-mac",
        project_title: "docs-site",
        thread_id: "thread-docs-03",
        headline: "Approve production deploy credentials check",
        context_snippet: "Requires local confirmation inside T3 Code.",
        kind: "approval_request",
        choices: [],
        can_reply_via_cli: false,
        previews: [],
        updated_at: "5m ago",
        source_priority: 30,
      },
    ],
    workstreams: [
      {
        id: "T-116b",
        project_id: "p-mixtape",
        workstream_name: "Offline Sync",
        title: "Full-Page Thread Reader & Reply Deck",
        phase: "working",
        branch: "feat/t116b-board-full-page-reader-ui",
        pr_number: 206,
        pr_url: "https://github.com/n0mahd/mixtape/pull/206",
        verification: "Playwright E2E + 6 PNGs",
        notes: "Full-page reader with sanitized Markdown and SSE patching.",
      },
      {
        id: "T-115",
        project_id: "p-mixtape",
        workstream_name: "Fast Search",
        title: "Universal subagent outside-import parity",
        phase: "ready_for_review",
        branch: "feat/subagents-import",
        pr_number: 199,
        pr_url: "https://github.com/n0mahd/mixtape/pull/199",
        review_status: "Ready for review",
      },
      {
        id: "T-116a",
        project_id: "p-mixtape",
        workstream_name: "Offline Sync",
        title: "Content-addressed multi-turn thread contexts",
        phase: "merged_awaiting_deploy",
        pr_number: 205,
        pr_url: "https://github.com/n0mahd/mixtape/pull/205",
        verification: "All 14 multi-device reconnect tests passed.",
        notes: "Merged to main; awaiting live rollout.",
      },
      {
        id: "T-117",
        project_id: "p-mixtape",
        workstream_name: "Fast Search",
        title: "Clean up old snapshot history after 14 days",
        phase: "blocked",
        notes: "Keeps local disk usage tidy by removing expired snapshot manifests.",
      },
    ],
    recent_done: [
      {
        id: "T-109a",
        project_id: "p-mixtape",
        workstream_name: "Device Pairing",
        title: "Core BoardStore port & secret redaction",
        pr_or_commit: "#135",
        pr_url: "https://github.com/n0mahd/mixtape/pull/135",
        notes: "All 12 pairing & redaction checks passed · Live (2026-12-21T10:00)",
        completed_at: "1h ago",
      },
    ],
    workstream_summaries: [
      {
        project_id: "p-mixtape",
        slug: "offline-sync",
        title: "Offline Sync",
        status: "ready_to_deploy",
        done_count: 3,
        total_count: 5,
        merged_count: 1,
      },
      {
        project_id: "p-mixtape",
        slug: "device-pairing",
        title: "Device Pairing",
        status: "live",
        done_count: 3,
        total_count: 3,
      },
      {
        project_id: "p-mixtape",
        slug: "fast-search",
        title: "Fast Search",
        status: "in_progress",
        done_count: 1,
        total_count: 5,
      },
    ],
    active_locks: [
      {
        project_id: "p-mixtape",
        resource: "mac-build",
        owner: "worker-mac",
        task_id: "T-116b",
        task_title: "signing the Mac app update",
        expires_at: new Date((now + 12 * 60) * 1000).toISOString(),
      },
    ],
    agent_notes: [
      {
        project_id: "p-mixtape",
        kind: "announce",
        author: "coordinator",
        topic: "Release",
        message: "Holding database format changes until the Offline Sync beta goes out so the update stays safe and small.",
        created_at: "8m ago",
      },
      {
        project_id: "p-mixtape",
        kind: "note",
        author: "worker-sim",
        topic: "Tests",
        message: "The first startup check passed cleanly on retry. Log header scrubbed: ••••",
        created_at: "11m ago",
        redacted: true,
      },
    ],
  };

  const builderReport = {
    schema_version: 1,
    machine_id: "build-box",
    machine_name: "build-box",
    collected_at: now,
    remote_actions_enabled: false,
    projects: [
      { project_id: "p-mixtape", title: "mixtape", repo_name: "mixtape", has_board_md: true },
    ],
    threads: [],
    waiting_on_you: [
      {
        id: "need-ro-4",
        machine_id: "build-box",
        machine_name: "build-box",
        project_title: "mixtape",
        thread_id: "thread-build-04",
        headline: "Should release workflow publish musl tarballs?",
        context_snippet: "Read-only machine — remote replies not enabled yet.",
        kind: "assistant_question",
        choices: ["Yes", "Skip"],
        can_reply_via_cli: true,
        previews: [],
        updated_at: "6m ago",
        source_priority: 40,
      },
    ],
    workstreams: [
      {
        id: "T-110",
        project_id: "p-mixtape",
        title: "Cross-compile Linux aarch64 release check",
        phase: "blocked",
        notes: "Waiting on builder cache refresh.",
      },
    ],
    recent_done: [],
  };

  const r1 = await owner.request.post("/api/board/report", {
    headers: { Authorization: `Bearer ${studio.token}` },
    data: studioReport,
  });
  expect(r1.status()).toBe(200);
  const r1Json = await r1.json();
  expect(r1Json.changed).toBe(true);
  expect(r1Json.missing_previews).toEqual(["att_wal_latency.html"]);
  expect(r1Json.missing_contexts).toEqual(
    expect.arrayContaining([card1ContextSHA, card2ContextSHA, runningThreadCtxSHA]),
  );

  // Upload preview + all three content-addressed thread contexts.
  const putPrev = await owner.request.put("/api/board/previews/att_wal_latency.html", {
    headers: {
      Authorization: `Bearer ${studio.token}`,
      "Content-Type": "application/octet-stream",
    },
    data: Buffer.from(SAMPLE_HTML_PREVIEW, "utf8"),
  });
  expect(putPrev.status()).toBe(200);

  for (const [sha, raw] of [
    [card1ContextSHA, card1ContextRaw],
    [card2ContextSHA, card2ContextRaw],
    [runningThreadCtxSHA, runningThreadCtxRaw],
  ]) {
    const putCtx = await owner.request.put(`/api/board/contexts/${sha}`, {
      headers: {
        Authorization: `Bearer ${studio.token}`,
        "Content-Type": "application/json",
      },
      data: Buffer.from(raw, "utf8"),
    });
    expect(putCtx.status(), `PUT /api/board/contexts/${sha}`).toBe(200);
  }

  const r2 = await owner.request.post("/api/board/report", {
    headers: { Authorization: `Bearer ${builder.token}` },
    data: builderReport,
  });
  expect(r2.status()).toBe(200);

  // 3. Verify sandboxed preview response headers directly (ZERO allow-same-origin).
  const prevRes = await owner.request.get("/board/preview/studio-mac/att_wal_latency.html");
  expect(prevRes.status()).toBe(200);
  const prevCsp = prevRes.headers()["content-security-policy"] || "";
  expect(prevCsp).toContain("sandbox allow-scripts allow-forms");
  expect(prevCsp).not.toContain("allow-same-origin");
  expect(prevRes.headers()["x-content-type-options"]).toBe("nosniff");
  expect(prevRes.headers()["referrer-policy"]).toBe("no-referrer");

  // 4. Verify `/` Overview banner and left-rail nav badge appear with count 4.
  await gotoPage(owner, "/");
  const banner = owner.locator("[data-board-overview-banner]");
  await expect(banner).toBeVisible();
  await expect(banner).toContainText("4 items need you");
  await expect(owner.locator('#nav-rail a[href="/board"] .nav-badge')).toHaveText("4");

  if (testInfo.project.name === "desktop") {
    await owner.setViewportSize({ width: 1280, height: 800 });
    await owner.screenshot({ path: path.join(EVIDENCE_DIR, "overview-banner-desktop-light.png"), fullPage: true });
  }

  // 5. Navigate to `/board` via Overview banner link.
  await banner.getByRole("link", { name: "Open board" }).click();
  await expect(owner).toHaveURL(/\/board$/);

  // Card 1 is active (`1 of 4`): verify rendered Markdown, stripped XSS/external img, collapsible Earlier in thread,
  // inline sandboxed html_render iframe + Expand Lightbox, and vertical scroll with pinned reply dock.
  await expect(owner.locator("[data-queue-toggle]")).toHaveText("1 of 4");
  const card1 = owner.locator('article[data-need-card][data-need-id="need-preview-1"]');
  await expect(card1).toBeVisible();
  await expect(card1.locator(".board-md[data-need-body] h3").first()).toHaveText("WAL Sync Latency Benchmark");
  await expect(card1.locator(".board-md[data-need-body] strong").first()).toHaveText("2-second debounced reader");
  await expect(card1.locator(".board-md[data-need-body] table")).toBeVisible();
  await expect(card1.locator(".board-md[data-need-body] pre code")).toContainText("ScheduleDebounce");
  await expect(card1.locator(".board-md[data-need-body]")).not.toContainText("**");
  await expect(card1.locator('.board-md[data-need-body] a[href="https://example.com/wal-debounce"]')).toHaveAttribute("target", "_blank");
  await expect(card1.locator('.board-md[data-need-body] a[href="https://example.com/wal-debounce"]')).toHaveAttribute("rel", "noopener noreferrer");
  await expect(card1.locator(".board-md img")).toHaveCount(0);
  expect(await owner.evaluate(() => Boolean(window.__boardXSS))).toBe(false);

  // Collapsible Earlier in thread fold expands cleanly.
  const earlierFold = card1.locator("details.board-earlier-fold");
  await expect(earlierFold).toBeVisible();
  await expect(earlierFold).toContainText("Earlier in thread (2 messages)");
  await earlierFold.locator("summary").click();
  await expect(earlierFold).toContainText("Compare WAL sync batching strategies");

  // Inline sandboxed HTML Render iframe (desktop) / compact launch card (phone) + Expand Lightbox.
  const iframe = card1.locator('iframe.board-preview-frame[src="/board/preview/studio-mac/att_wal_latency.html"]');
  await expect(iframe).toHaveAttribute("sandbox", "allow-scripts allow-forms");
  if (testInfo.project.name === "desktop") {
    await expect(iframe).toBeVisible();
  } else {
    await expect(card1.locator(".board-embed.is-html .board-embed-body")).toBeHidden();
  }
  await card1.locator("[data-open-lightbox]").first().click();
  const lightbox = owner.locator("#board-lightbox");
  await expect(lightbox).toBeVisible();
  await expect(lightbox.locator("iframe.board-lb-iframe")).toHaveAttribute("sandbox", "allow-scripts allow-forms");
  await lightbox.locator("[data-close-lightbox]").click();
  await expect(lightbox).toBeHidden();

  // Verify vertical scroll inside .board-card-body (desktop) or .board-card-scroll (phone)
  // while .board-reply-dock stays pinned at bottom!
  const scrollCheck = await card1.evaluate((el, isDesktop) => {
    const scroller = isDesktop ? el.querySelector(".board-card-body") : el.querySelector(".board-card-scroll");
    const dock = el.querySelector(".board-reply-dock");
    const dockBefore = dock.getBoundingClientRect();
    const canScroll = scroller.scrollHeight > scroller.clientHeight;
    scroller.scrollTop = scroller.scrollHeight;
    const scrolled = scroller.scrollTop;
    const dockAfter = dock.getBoundingClientRect();
    scroller.scrollTop = 0;
    return {
      canScroll,
      scrolled,
      dockTopDelta: Math.abs(dockAfter.top - dockBefore.top),
      dockBottomDelta: Math.abs(dockAfter.bottom - dockBefore.bottom),
    };
  }, testInfo.project.name === "desktop");
  expect(scrollCheck.canScroll, "card body should be vertically scrollable").toBe(true);
  expect(scrollCheck.scrolled, "card body should scroll vertically").toBeGreaterThan(20);
  expect(scrollCheck.dockTopDelta, "reply dock must remain pinned during body scroll").toBeLessThanOrEqual(1);
  expect(scrollCheck.dockBottomDelta, "reply dock bottom must remain pinned during body scroll").toBeLessThanOrEqual(1);

  // Close earlier fold back up so visual proof matches clean initial state.
  await earlierFold.locator("summary").click();

  // Check queue jump popover, local-only approval card (Card 3), and read-only machine card (Card 4).
  await owner.locator("[data-queue-toggle]").click();
  const pop = owner.locator("[data-queue-popover]");
  await expect(pop).toBeVisible();
  await pop.locator('[data-jump-need="need-approval-3"]').click();
  await expect(owner.locator('article[data-need-card][data-need-id="need-approval-3"] [data-board-local-hint]')).toContainText("tool approvals stay local");

  await owner.locator("[data-deck-next]").click();
  const roCard = owner.locator('article[data-need-card][data-need-id="need-ro-4"]');
  await expect(roCard).toBeVisible();
  await expect(roCard.locator(".board-consent-hint")).toContainText("Enable remote replies on build-box");
  await roCard.locator(".board-cli-hint summary").click();
  await expect(roCard.locator(".board-cli-hint code")).toContainText("mxtp board remote-actions enable");

  // Jump back to Card 1.
  await owner.locator("[data-queue-toggle]").click();
  await owner.locator('[data-jump-need="need-preview-1"]').click();
  await expect(card1).toBeVisible();

  // Verify board.js has strictly ZERO innerHTML.
  const boardJsSource = fs.readFileSync(
    path.join(REPO_ROOT, "internal/webviews/static/board.js"),
    "utf8",
  );
  expect(boardJsSource).not.toContain("innerHTML");

  // 6. Live /ui/events SSE in-place patching:
  //    - 0 iframe reloads & intact DOM element + contentWindow identity
  //    - Preserves blurred non-empty textarea draft
  //    - Updates filter selects & Running tab in place
  //    - Defers refresh while focused in textarea and flushes smoothly on blur
  const replyTextarea = card1.locator('textarea.board-reply-input[name="message"]');
  const previewSelector = 'iframe.board-preview-frame[data-preview-src="/board/preview/studio-mac/att_wal_latency.html"]';

  await owner.waitForTimeout(1300);
  await owner.evaluate((sel) => {
    const el = document.querySelector(sel);
    if (!el) throw new Error("preview iframe not found");
    window.__boardTestIframe = el;
    window.__boardTestWin = el.contentWindow;
    window.__boardIframeLoads = 0;
    el.addEventListener("load", () => {
      window.__boardIframeLoads += 1;
    });
  }, previewSelector);

  await replyTextarea.fill("Draft reply before SSE");
  await replyTextarea.blur();

  const edgeReport = {
    schema_version: 1,
    machine_id: "edge-node",
    machine_name: "edge-node",
    collected_at: now + 5,
    remote_actions_enabled: false,
    projects: [
      { project_id: "p-edge", title: "edge-service", repo_name: "edge-service", has_board_md: true },
    ],
    threads: [],
    waiting_on_you: [],
    workstreams: [
      {
        id: "T-111",
        project_id: "p-edge",
        title: "Updated via SSE tick",
        phase: "working",
        notes: "Arrived over real ui_events stream.",
      },
    ],
    recent_done: [],
  };
  const rEdge = await owner.request.post("/api/board/report", {
    headers: { Authorization: `Bearer ${edge.token}` },
    data: edgeReport,
  });
  expect(rEdge.status()).toBe(200);

  await expect(owner.locator('select[data-board-filter="machine"]')).toContainText("edge-node");
  await expect(owner.locator('select[data-board-filter="project"]')).toContainText("edge-service");
  await expect(owner.locator("#board-workstreams-section")).toContainText("Updated via SSE tick");

  const sseState = await owner.evaluate((sel) => {
    const el = document.querySelector(sel);
    return {
      loads: window.__boardIframeLoads,
      sameElement: el === window.__boardTestIframe,
      sameWindow: !!el && el.contentWindow === window.__boardTestWin,
    };
  }, previewSelector);
  expect(sseState.loads, "mounted preview iframe must not reload on SSE tick").toBe(0);
  expect(sseState.sameElement, "mounted preview iframe DOM identity must stay intact").toBe(true);
  expect(sseState.sameWindow, "mounted preview iframe contentWindow must stay intact").toBe(true);
  await expect(replyTextarea).toHaveValue("Draft reply before SSE");

  // SSE tick while focused in textarea defers until blur, still 0 iframe reloads.
  await replyTextarea.focus();
  edgeReport.collected_at += 5;
  edgeReport.workstreams[0].title = "Updated after reply blur";
  const rEdge2 = await owner.request.post("/api/board/report", {
    headers: { Authorization: `Bearer ${edge.token}` },
    data: edgeReport,
  });
  expect(rEdge2.status()).toBe(200);
  await owner.waitForTimeout(400);
  await expect(owner.locator("#board-workstreams-section")).not.toContainText("Updated after reply blur");
  await replyTextarea.blur();
  await expect(owner.locator("#board-workstreams-section")).toContainText("Updated after reply blur");
  await expect(replyTextarea).toHaveValue("Draft reply before SSE");
  expect(await owner.evaluate(() => window.__boardIframeLoads)).toBe(0);
  await replyTextarea.fill("");

  // 7. Capture real Light & Dark visual proof PNGs: Desktop 1440×900 & Phone 390×844 across
  //    Needs you (uncluttered), Running (feature cards + filter + Ready to deploy / Working now / Up next),
  //    Activity drawer (busy lock + redacted note), Done (Shipped & live), and plain non-coordinator project!
  if (testInfo.project.name === "desktop") {
    const prevDesktopSize = owner.viewportSize();
    try {
      const checkViewport = async (page, label) => {
        const overflow = await page.evaluate(
          () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
        );
        expect(overflow, `${label}: horizontal overflow`).toBeLessThanOrEqual(0);
        await assertTopStripNoOverlap(page, label);
      };

      await owner.setViewportSize({ width: 1440, height: 900 });
      for (const scheme of ["light", "dark"]) {
        await owner.emulateMedia({ colorScheme: scheme });

        // 7a. Needs you (uncluttered)
        await owner.goto("/board");
        await owner.evaluate(() => document.fonts.ready);
        await owner.waitForTimeout(150);
        await owner.screenshot({ path: path.join(EVIDENCE_DIR, `v2-needs-desktop-${scheme}.png`), fullPage: true });
        await checkViewport(owner, `desktop needs ${scheme}`);

        // 7b. Running (coordinated project: feature cards + Ready to deploy / Working now / Up next)
        await owner.goto("/board?tab=running&project=mixtape");
        await owner.evaluate(() => document.fonts.ready);
        await owner.waitForTimeout(150);
        await owner.screenshot({ path: path.join(EVIDENCE_DIR, `v2-running-desktop-${scheme}.png`), fullPage: true });
        await checkViewport(owner, `desktop running ${scheme}`);

        // 7c. Activity slide-over drawer (busy lock + redacted agent note)
        await owner.locator("[data-activity-trigger]").click();
        await expect(owner.locator("[data-activity-drawer]")).toHaveClass(/open/);
        await owner.waitForTimeout(250);
        await owner.screenshot({ path: path.join(EVIDENCE_DIR, `v2-activity-desktop-${scheme}.png`), fullPage: true });
        await owner.locator("[data-activity-close]").click();
        await expect(owner.locator("[data-activity-drawer]")).not.toHaveClass(/open/);

        // 7d. Done tab (Shipped & live)
        await owner.locator('[data-board-tab="done"]').click();
        await owner.waitForTimeout(150);
        await owner.screenshot({ path: path.join(EVIDENCE_DIR, `v2-done-desktop-${scheme}.png`), fullPage: true });
        await checkViewport(owner, `desktop done ${scheme}`);

        // 7e. Plain non-coordinator project (zero coordinator chrome)
        await owner.goto("/board?tab=running&project=notes-cli");
        await owner.evaluate(() => document.fonts.ready);
        await owner.waitForTimeout(150);
        await owner.screenshot({ path: path.join(EVIDENCE_DIR, `v2-plain-desktop-${scheme}.png`), fullPage: true });
        await checkViewport(owner, `desktop plain ${scheme}`);
      }
      await owner.emulateMedia({ colorScheme: null });

      await withContext(
        browser,
        {
          ...devices["Pixel 7"],
          baseURL: world.url,
          viewport: { width: 390, height: 844 },
          storageState: await owner.context().storageState(),
        },
        async ({ page: phonePage }) => {
          const phoneProblems = watchConsole(phonePage);
          for (const scheme of ["light", "dark"]) {
            await phonePage.emulateMedia({ colorScheme: scheme });

            await phonePage.goto("/board");
            await phonePage.evaluate(() => document.fonts.ready);
            await phonePage.waitForTimeout(150);
            await phonePage.screenshot({ path: path.join(EVIDENCE_DIR, `v2-needs-phone-${scheme}.png`), fullPage: true });
            await checkViewport(phonePage, `phone needs ${scheme}`);

            await phonePage.goto("/board?tab=running&project=mixtape");
            await phonePage.evaluate(() => document.fonts.ready);
            await phonePage.waitForTimeout(150);
            await phonePage.screenshot({ path: path.join(EVIDENCE_DIR, `v2-running-phone-${scheme}.png`), fullPage: true });
            await checkViewport(phonePage, `phone running ${scheme}`);

            await phonePage.locator("[data-activity-trigger]").click();
            await expect(phonePage.locator("[data-activity-drawer]")).toHaveClass(/open/);
            await phonePage.waitForTimeout(250);
            await phonePage.screenshot({ path: path.join(EVIDENCE_DIR, `v2-activity-phone-${scheme}.png`), fullPage: true });
            await phonePage.locator("[data-activity-close]").click();

            await phonePage.locator('[data-board-tab="done"]').click();
            await phonePage.waitForTimeout(150);
            await phonePage.screenshot({ path: path.join(EVIDENCE_DIR, `v2-done-phone-${scheme}.png`), fullPage: true });
            await checkViewport(phonePage, `phone done ${scheme}`);
          }
          await phonePage.emulateMedia({ colorScheme: null });
          expect(phoneProblems, "no console errors on phone").toEqual([]);
        },
      );
    } finally {
      if (prevDesktopSize) await owner.setViewportSize(prevDesktopSize);
      await owner.emulateMedia({ colorScheme: null });
    }
  } else {
    const overflow = await owner.evaluate(
      () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
    );
    expect(overflow, "phone project: horizontal overflow").toBeLessThanOrEqual(0);
    await assertTopStripNoOverlap(owner, "phone project");
  }

  // 8. Exercise v2 Running tab (Feature progress cards, click-to-filter + dismissible chip,
  //    Ready to deploy, Working now, collapsed-by-default Up next, Activity slide-over drawer,
  //    and opening a running thread's reader sheet), Done tab (Shipped & live + reader sheet),
  //    and plain non-coordinator project zero-chrome guarantee!
  await owner.goto("/board?project=mixtape");
  await owner.locator('[data-board-tab="running"]').click();

  // Level 1 Feature cards + click-to-filter (and queue pager must be hidden on Running/Done)
  await expect(owner.locator("[data-queue-nav-wrap]")).toBeHidden();
  await expect(owner.locator("[data-feature-grid]")).toBeVisible();
  await expect(owner.locator('[data-feature-card="offline-sync"]')).toContainText("Offline Sync");
  await expect(owner.locator('[data-feature-card="offline-sync"]')).toContainText("3 of 5 done");
  await expect(owner.locator('[data-ws-group="ready-to-deploy"]')).toContainText("Ready to deploy");
  await expect(owner.locator('[data-ws-group="ready-to-deploy"]')).toContainText("Content-addressed multi-turn thread contexts");
  await expect(owner.locator('[data-ws-group="working-now"]')).toContainText("Full-Page Thread Reader & Reply Deck");
  // Up next is collapsed by default
  const upNextDetails = owner.locator('details[data-ws-group="up-next"]');
  await expect(upNextDetails).toBeVisible();
  expect(await upNextDetails.evaluate((el) => el.open)).toBe(false);

  // Filter by Offline Sync -> dismissible chip appears, Up next (Fast Search) hides, clear restores.
  await owner.locator('[data-feature-card="offline-sync"]').click();
  await expect(owner.locator('[data-feature-filter-row="running"]')).toBeVisible();
  await expect(owner.locator('[data-feature-filter-row="running"]')).toContainText("Offline Sync");
  await expect(upNextDetails).toBeHidden();
  await owner.locator('[data-feature-filter-row="running"] [data-clear-feature]').click();
  await expect(owner.locator('[data-feature-filter-row="running"]')).toBeHidden();
  await expect(upNextDetails).toBeVisible();

  // Activity slide-over drawer (busy lock + redacted agent note + Escape close)
  await expect(owner.locator("[data-activity-trigger]")).toContainText("Mac busy");
  await owner.locator("[data-activity-trigger]").click();
  const drawer = owner.locator("[data-activity-drawer]");
  await expect(drawer).toHaveClass(/open/);
  await expect(drawer).toContainText("Busy right now");
  await expect(drawer).toContainText("Mac build machine");
  await expect(drawer).toContainText("signing the Mac app update");
  await expect(drawer).toContainText("Agent notes");
  await expect(drawer).toContainText("Hidden token");
  await expect(drawer).toContainText("A sensitive token was automatically hidden.");
  await owner.keyboard.press("Escape");
  await expect(drawer).not.toHaveClass(/open/);

  // Plain non-coordinator project: zero feature cards, zero Activity button/drawer, zero Ready to deploy/Up next.
  await owner.goto("/board?tab=running&project=notes-cli");
  await expect(owner.locator('[data-ws-group="working-now"]')).toContainText("Shell autocomplete for nested #topic tags");
  await expect(owner.locator("[data-feature-grid]")).toHaveCount(0);
  await expect(owner.locator("[data-activity-trigger]")).toHaveCount(0);
  await expect(owner.locator("[data-activity-drawer]")).toHaveCount(0);
  await expect(owner.locator('[data-ws-group="ready-to-deploy"]')).toHaveCount(0);
  await expect(owner.locator('[data-ws-group="up-next"]')).toHaveCount(0);

  // Open the running live thread's full-page reader sheet (all projects).
  await owner.goto("/board?tab=running");
  await expect(owner.locator('[data-ws-group="working-now"]')).toContainText("Indexing catalog synonyms");
  await owner.locator('[data-open-reader="thr:studio-mac:thread-search-running"]').click();
  const runningReader = owner.locator('[data-reader-sheet="thr:studio-mac:thread-search-running"]');
  await expect(runningReader).toBeVisible();
  await expect(runningReader.locator(".board-md h3")).toHaveText("Active progress");
  await expect(runningReader.locator(".board-md strong")).toHaveText("420 SKU synonym entries");
  await runningReader.locator("details.board-earlier-fold summary").click();
  await expect(runningReader.locator("details.board-earlier-fold")).toContainText("Rebuild catalog synonyms");
  await runningReader.locator("[data-close-reader]").click();
  await expect(runningReader).toBeHidden();

  // Done tab holds Shipped & live (clicking opens detail reader with verification) and Machines.
  await owner.locator('[data-board-tab="done"]').click();
  await expect(owner.locator("[data-ws-done]")).toContainText("Shipped & live");
  await expect(owner.locator("[data-ws-done]")).toContainText("Core BoardStore port & secret redaction");
  await owner.locator('[data-done-row]').first().click();
  const doneReader = owner.locator("[data-done-reader-sheet]:not([hidden])");
  await expect(doneReader).toBeVisible();
  await expect(doneReader).toContainText("Verified before shipping");
  await expect(doneReader).toContainText("All 12 pairing & redaction checks passed");
  await doneReader.locator("[data-close-done-reader]").click();
  await expect(doneReader).toHaveCount(0);
  await expect(owner.locator("#board-machines-section")).toContainText("studio-mac");
  await expect(owner.locator("#board-machines-section")).toContainText("Remote replies on");
  await expect(owner.locator("#board-machines-section")).toContainText("build-box");
  await expect(owner.locator("#board-machines-section")).toContainText("Read-only");

  // 9. Optimistic Send -> Auto-Advance: Card 1 -> Card 2 -> All clear!
  //    Trim non-replyable cards from reports so only the 2 replyable studio-mac cards remain in the queue.
  studioReport.collected_at += 15;
  studioReport.waiting_on_you = studioReport.waiting_on_you.slice(0, 2);
  builderReport.collected_at += 15;
  builderReport.waiting_on_you = [];
  expect((await owner.request.post("/api/board/report", {
    headers: { Authorization: `Bearer ${studio.token}` },
    data: studioReport,
  })).status()).toBe(200);
  expect((await owner.request.post("/api/board/report", {
    headers: { Authorization: `Bearer ${builder.token}` },
    data: builderReport,
  })).status()).toBe(200);

  await owner.goto("/board");
  await expect(owner.locator("[data-queue-toggle]")).toHaveText("1 of 2");
  await expect(owner.locator('article[data-need-card][data-need-id="need-preview-1"]')).toBeVisible();

  // Send typed reply on Card 1 -> toast + immediate auto-advance to Card 2!
  await owner.locator('article[data-need-card][data-need-id="need-preview-1"] textarea.board-reply-input').fill("Proceed with WAL debounce release");
  await owner.locator('article[data-need-card][data-need-id="need-preview-1"] button.board-send-btn').click();
  await expect(owner.locator("[data-board-toast]")).toContainText("Sent to mixtape · studio-mac — opening next");
  await expect(owner.locator('article[data-need-card][data-need-id="need-reply-2"]')).toBeVisible();
  await expect(owner.locator("[data-queue-toggle]")).toHaveText("1 of 1");

  // Send quick-choice reply on Card 2 -> toast + immediate auto-advance to All clear!
  await owner.locator('article[data-need-card][data-need-id="need-reply-2"] [data-choice-index="1"]').click();
  await expect(owner.locator("[data-board-toast]")).toContainText("Sent to storefront-web · studio-mac — queue clear");
  await expect(owner.locator("[data-board-calm]")).toBeVisible();
  await expect(owner.locator("[data-board-calm]")).toContainText("All clear — nothing waiting on you.");
  await expect(owner.locator("[data-session-sent-log]")).toContainText("Proceed with WAL debounce release");
  await expect(owner.locator("[data-session-sent-log]")).toContainText("Ship annual banner");

  // Confirm studio-mac claims both queued actions on its next report.
  studioReport.collected_at += 10;
  const claimRes = await owner.request.post("/api/board/report", {
    headers: { Authorization: `Bearer ${studio.token}` },
    data: studioReport,
  });
  expect(claimRes.status()).toBe(200);
  const claimJson = await claimRes.json();
  expect(claimJson.actions.length).toBe(2);
  expect(claimJson.actions.map((a) => a.action.message)).toEqual([
    "Proceed with WAL debounce release",
    "Ship annual banner",
  ]);
});

async function clickRailLink(page, href) {
  const toggle = page.locator(".rail-toggle");
  if (await toggle.isVisible()) {
    const expanded = await toggle.getAttribute("aria-expanded");
    if (expanded !== "true") {
      await toggle.click();
      await expect(page.locator("#nav-rail")).toBeVisible();
    }
  }
  await page.locator(`#nav-rail a[href="${href}"]`).first().click();
}

test("PJAX navigation away from /board neutralizes detached board.js listeners and filtered reply preserves global rail badge", async ({
  owner,
  world,
}) => {
  const studio = await pairMachine(owner, world, "studio-pjax");
  const now = Math.floor(Date.now() / 1000);

  const report = {
    schema_version: 1,
    machine_id: "studio-pjax",
    machine_name: "studio-pjax",
    collected_at: now,
    remote_actions_enabled: true,
    projects: [
      { project_id: "p-alpha", title: "alpha-app", repo_name: "alpha-app", has_board_md: true },
      { project_id: "p-beta", title: "beta-app", repo_name: "beta-app", has_board_md: true },
    ],
    threads: [],
    waiting_on_you: [
      {
        id: "need-alpha-1",
        machine_id: "studio-pjax",
        machine_name: "studio-pjax",
        project_title: "alpha-app",
        thread_id: "thread-alpha-1",
        headline: "Ship alpha release?",
        context_snippet: "Alpha waiting on approval.",
        kind: "assistant_question",
        choices: ["Ship alpha", "Hold alpha"],
        can_reply_via_cli: true,
        previews: [],
        updated_at: "1m ago",
        source_priority: 10,
      },
      {
        id: "need-beta-2",
        machine_id: "studio-pjax",
        machine_name: "studio-pjax",
        project_title: "beta-app",
        thread_id: "thread-beta-2",
        headline: "Ship beta release?",
        context_snippet: "Beta still waiting.",
        kind: "assistant_question",
        choices: ["Ship beta", "Hold beta"],
        can_reply_via_cli: true,
        previews: [],
        updated_at: "2m ago",
        source_priority: 20,
      },
    ],
    workstreams: [],
    recent_done: [],
  };

  const r = await owner.request.post("/api/board/report", {
    headers: { Authorization: `Bearer ${studio.token}` },
    data: report,
  });
  expect(r.status()).toBe(200);

  // 1. Filtered /board?project=alpha-app: sending a reply must NOT zero out the global rail badge
  //    when beta-app still has an open waiting item.
  await owner.goto("/board?project=alpha-app");
  await expect(owner.locator("[data-queue-toggle]")).toHaveText("1 of 1");
  const railBadge = owner.locator('#nav-rail a[href="/board"] .nav-badge');
  await expect(railBadge).toHaveCount(1);
  const initialGlobalCount = Number((await railBadge.textContent())?.trim());
  expect(initialGlobalCount).toBeGreaterThanOrEqual(2);

  await owner.locator('article[data-need-card][data-need-id="need-alpha-1"] [data-choice-index="1"]').click();
  await expect(owner.locator("[data-board-calm]")).toBeVisible();
  await expect(railBadge).toHaveCount(1);
  await expect(railBadge).toHaveText(String(initialGlobalCount));

  // 2. PJAX navigation away from /board: keyboard shortcuts (ArrowLeft/ArrowRight/1) stay
  //    un-intercepted and board.js does not fire refreshes against the detached #board-root.
  await owner.goto("/board");
  await expect(owner.locator("[data-queue-toggle]")).toBeVisible();
  await owner.evaluate(() => {
    window.__pjaxAlive = "yes";
  });

  await clickRailLink(owner, "/skills");
  await expect(owner).toHaveURL(/\/skills$/);
  await expect(owner.locator("#main h1")).toHaveText(/Skills/i);
  expect(await owner.evaluate(() => window.__pjaxAlive), "expected PJAX swap without reload").toBe("yes");
  expect(await owner.locator("#board-root").count()).toBe(0);

  const strayRequests = [];
  const onRequest = (req) => {
    const pathname = new URL(req.url()).pathname;
    if (pathname === "/skills" || pathname === "/board" || pathname.startsWith("/board/")) {
      strayRequests.push(`${req.method()} ${pathname}`);
    }
  };
  owner.on("request", onRequest);

  try {
    const prevented = await owner.evaluate(() => {
      const results = {};
      for (const key of ["ArrowLeft", "ArrowRight", "1"]) {
        const ev = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true });
        document.body.dispatchEvent(ev);
        results[key] = ev.defaultPrevented;
      }
      document.dispatchEvent(new CustomEvent("mixtape:board-refresh"));
      document.dispatchEvent(new FocusEvent("focusout", { bubbles: true }));
      return results;
    });
    expect(prevented, "detached board.js must not intercept keys after PJAX navigation").toEqual({
      ArrowLeft: false,
      ArrowRight: false,
      1: false,
    });

    await owner.waitForTimeout(250);
    expect(strayRequests, "detached board.js must not fetch or submit after PJAX navigation").toEqual([]);
  } finally {
    owner.off("request", onRequest);
  }
});

test("Board reply textareas never mutate inline style attributes (zero style-src CSP violations)", async ({ owner, world }) => {
  const studio = await pairMachine(owner, world, "studio-csp");
  const now = Math.floor(Date.now() / 1000);
  const report = {
    schema_version: 1,
    machine_id: "studio-csp",
    machine_name: "studio-csp",
    collected_at: now,
    remote_actions_enabled: true,
    projects: [{ project_id: "p-csp", title: "csp-app", repo_name: "csp-app", has_board_md: true }],
    threads: [],
    waiting_on_you: [
      {
        id: "need-csp-1",
        machine_id: "studio-csp",
        machine_name: "studio-csp",
        project_title: "csp-app",
        thread_id: "thread-csp-1",
        headline: "Confirm zero inline styles?",
        context_snippet: "Checking strict style-src 'self' compliance.",
        kind: "assistant_question",
        choices: [],
        can_reply_via_cli: true,
        previews: [],
        updated_at: "1m ago",
        source_priority: 10,
      },
    ],
    workstreams: [],
    recent_done: [],
  };
  const r = await owner.request.post("/api/board/report", {
    headers: { Authorization: `Bearer ${studio.token}` },
    data: report,
  });
  expect(r.status()).toBe(200);

  await owner.goto("/board?project=csp-app");
  const ta = owner.locator('article[data-need-card][data-need-id="need-csp-1"] textarea.board-reply-input');
  await expect(ta).toBeVisible();
  await ta.fill("Line 1\nLine 2\nLine 3\nLine 4");

  const inlineStyleCount = await owner.evaluate(() => {
    return document.querySelectorAll("#board-root [style]").length;
  });
  expect(inlineStyleCount, "zero inline style attributes permitted under style-src 'self'").toBe(0);

  // Also verify 0 CSP console errors on /board under real Playwright WebKit when available locally.
  let wkExec = null;
  if (fs.existsSync(webkit.executablePath())) {
    wkExec = webkit.executablePath();
  } else {
    const cacheDir = path.join(process.env.HOME || "", ".cache", "ms-playwright");
    if (fs.existsSync(cacheDir)) {
      const match = fs.readdirSync(cacheDir).filter((d) => d.startsWith("webkit-")).sort().pop();
      if (match) {
        const bin = path.join(cacheDir, match, "pw_run.sh");
        if (fs.existsSync(bin)) wkExec = bin;
      }
    }
  }
  if (wkExec) {
    const wkBrowser = await webkit.launch({ executablePath: wkExec });
    try {
      const ctx = await wkBrowser.newContext({
        baseURL: new URL(owner.url()).origin,
        storageState: await owner.context().storageState(),
      });
      const wkPage = await ctx.newPage();
      await wkPage.addInitScript(() => {
        window.__boardSPV = [];
        document.addEventListener("securitypolicyviolation", (e) => {
          window.__boardSPV.push({
            dir: e.violatedDirective,
            eff: e.effectiveDirective,
            src: e.sourceFile,
            line: e.lineNumber,
          });
        });
      });
      const cspErrors = [];
      wkPage.on("console", (msg) => {
        const txt = msg.text();
        // WebKitGTK's own shadow-DOM UA stylesheet for native <select> logs
        // "Refused to apply a stylesheet..." without firing securitypolicyviolation;
        // every real page/script style-src violation fires securitypolicyviolation
        // and/or "Refused to apply a style".
        if (/^Refused to apply a stylesheet because its hash/.test(txt)) return;
        if (msg.type() === "error" || /Content Security Policy|style-src/i.test(txt)) {
          const loc = msg.location();
          cspErrors.push(`${txt} @ ${loc?.url || ""}:${loc?.lineNumber || 0}:${loc?.columnNumber || 0}`);
        }
      });
      wkPage.on("pageerror", (err) => cspErrors.push(String(err)));
      await wkPage.goto("/board?project=csp-app");
      const wkTa = wkPage.locator('article[data-need-card][data-need-id="need-csp-1"] textarea.board-reply-input');
      await expect(wkTa).toBeVisible();
      const spvBeforeFill = await wkPage.evaluate(() => (window.__boardSPV || []).length);
      await wkTa.fill("WebKit line 1\nWebKit line 2\nWebKit line 3");
      await wkPage.waitForTimeout(200);
      const spvAfter = await wkPage.evaluate(() => window.__boardSPV || []);
      // Zero script-triggered CSP violations during load or interaction, and zero new violations while typing.
      expect(spvAfter.filter((e) => e.src !== ""), "WebKit /board must emit 0 script-sourced CSP violations").toEqual([]);
      expect(spvAfter.length, "typing in WebKit /board reply textarea must emit 0 CSP violations").toBe(spvBeforeFill);
      expect(cspErrors, "WebKit /board must have 0 CSP/console errors").toEqual([]);
      const wkInlineStyles = await wkPage.evaluate(() => document.querySelectorAll("#board-root [style]").length);
      expect(wkInlineStyles, "WebKit /board must have 0 inline style attributes").toBe(0);
      await ctx.close();
    } finally {
      await wkBrowser.close();
    }
  }
});

test("Mobile 390x844 Board layout: collapsible filters, scrollable card header, wide HTML launch card, full-bleed lightbox, and zero overflow", async ({
  owner,
  browser,
  world,
}, testInfo) => {
  const proofDir = process.env.MIXTAPE_BOARD_PROOF_DIR || EVIDENCE_DIR;
  fs.mkdirSync(proofDir, { recursive: true });

  const studio = await pairMachine(owner, world, "studio-mob");
  const build = await pairMachine(owner, world, "build-mob");
  const now = Math.floor(Date.now() / 1000);

  const wideHtmlPreview = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<style>
  * { box-sizing: border-box; }
  body { margin: 0; padding: 18px; background: #141318; color: #EDEAE4; font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; }
  .wide-report { width: 900px; min-width: 900px; border: 1px solid #2F2E37; border-radius: 8px; padding: 16px; background: #1A1920; }
  .wide-row { display: grid; grid-template-columns: repeat(5, 160px); gap: 12px; margin-top: 12px; }
  .wide-cell { padding: 10px 12px; border-radius: 6px; background: #23222B; font-family: ui-monospace, Menlo, monospace; font-size: 13px; }
</style>
</head>
<body>
  <div class="wide-report">
    <h2>Wide 900px HTML Render Benchmark Matrix</h2>
    <div class="wide-row">
      <div class="wide-cell">Node A: 11ms</div>
      <div class="wide-cell">Node B: 14ms</div>
      <div class="wide-cell">Node C: 12ms</div>
      <div class="wide-cell">Node D: 13ms</div>
      <div class="wide-cell">Node E: 9ms</div>
    </div>
  </div>
</body>
</html>`;
  const widePreviewHash = sha256Hex(wideHtmlPreview);

  const mobContextObj = {
    thread_id: "thread-mobile-wide-01",
    total_turns: 3,
    truncated: false,
    messages: [
      {
        id: "mob-1",
        role: "user",
        text: "Verify the mobile reader layout with a wide HTML report, wide Markdown table, and long single-line command.",
        created_at: "10m ago",
      },
      {
        id: "mob-2",
        role: "assistant",
        text: [
          "### Mobile Layout & Wide Embed Verification",
          "",
          "This thread includes a **900px wide HTML Render report**, a wide comparison table, and a long code block to verify zero horizontal overflow on `390px` screens.",
          "",
          "| Surface | Viewport | Top Strip Height | Card Scroll | Lightbox Framing | Overflow Status | Notes |",
          "| --- | --- | --- | --- | --- | --- | --- |",
          "| iOS WKWebView | 390x844 | Compact 2-row | Header scrolls with body | Full-bleed 100vw x 100dvh | Zero side scroll | Safe-area top and bottom padding |",
          "| Android Chrome | 412x915 | Compact 2-row | Header scrolls with body | Full-bleed 100vw x 100dvh | Zero side scroll | Pinned reply dock stays reachable |",
          "| Desktop Hub | 1440x900 | Single row | Pinned header + body scroll | Centered modal dialog | Zero side scroll | Inline HTML preview preserved |",
          "",
          "```bash",
          "mxtp board verify --viewport=390x844 --assert-no-horizontal-overflow --check-wide-html-render-lightbox --check-pinned-reply-dock --project=mixtape-mobile-verification-suite",
          "```",
          "",
          "### Reading Space Details",
          "- Collapsing project and machine filters behind a single **Filters** toggle reclaims vertical reading space on narrow phones.",
          "- Scrolling `.board-card-scroll` lets the card header scroll out of view while keeping the reply dock pinned at the bottom.",
          "- Wide HTML Render attachments render as a single-row launch card on mobile instead of a nested scroll-trapping iframe.",
          "- Tapping anywhere on the launch card header or `Expand ⤢` opens the full-bleed dark-safe lightbox sheet.",
          "- Additional trailing paragraph to ensure the card body extends well beyond the viewport height on 844px mobile screens so scrolling moves the header completely out of view.",
        ].join("\n"),
        created_at: "1m ago",
      },
    ],
  };
  const mobContextRaw = JSON.stringify(mobContextObj);
  const mobContextSHA = sha256Hex(mobContextRaw);

  const mobReport = {
    schema_version: 1,
    machine_id: "studio-mob",
    machine_name: "studio-mob",
    collected_at: now,
    remote_actions_enabled: true,
    projects: [
      { project_id: "p-mob-a", title: "mixtape", repo_name: "mixtape", has_board_md: true },
      { project_id: "p-mob-b", title: "ios-companion", repo_name: "ios-companion", has_board_md: true },
    ],
    threads: [
      {
        thread_id: "thread-mobile-wide-01",
        project_id: "p-mob-a",
        title: "Verify mobile board card scrolling, wide HTML render launch card, and full-bleed lightbox?",
        status: "waiting_on_you",
        branch: "fix/t155-mobile-board-layout-and-embeds",
        updated_at: "1m ago",
        subagent_counts: { running: 0, completed: 2, failed: 0, total: 2 },
        pull_requests: [
          {
            repository: "n0mahd/mixtape",
            number: 264,
            url: "https://github.com/n0mahd/mixtape/pull/264",
            title: "fix(board): mobile layout and HTML render embeds",
            state: "open",
            is_draft: true,
            checks_state: "passing",
          },
        ],
        blockers: [],
        previews: [],
        context_ref: {
          sha256: mobContextSHA,
          message_count: mobContextObj.messages.length,
          byte_len: Buffer.byteLength(mobContextRaw, "utf8"),
        },
      },
    ],
    waiting_on_you: [
      {
        id: "need-mob-wide-1",
        machine_id: "studio-mob",
        machine_name: "studio-mob",
        project_title: "mixtape",
        thread_id: "thread-mobile-wide-01",
        headline: "Verify mobile board card scrolling, wide HTML render launch card, and full-bleed lightbox?",
        context_snippet: "Wide HTML render and table test.",
        kind: "assistant_question",
        choices: ["Looks great", "Needs tweak"],
        can_reply_via_cli: true,
        previews: [
          {
            attachment_id: "att_wide_mobile_report",
            kind: "html_render",
            title: "Wide 900px HTML Render Latency & Mobile Layout Verification Matrix",
            mime_type: "text/html",
            height: 340,
            sha256: widePreviewHash,
            size_bytes: Buffer.byteLength(wideHtmlPreview, "utf8"),
          },
        ],
        context_ref: {
          sha256: mobContextSHA,
          message_count: mobContextObj.messages.length,
          byte_len: Buffer.byteLength(mobContextRaw, "utf8"),
        },
        updated_at: "1m ago",
        source_priority: 5,
      },
      {
        id: "need-mob-second-2",
        machine_id: "studio-mob",
        machine_name: "studio-mob",
        project_title: "ios-companion",
        thread_id: "thread-mobile-second-02",
        headline: "Confirm iOS companion safe-area inset?",
        context_snippet: "Second item so queue pager renders.",
        kind: "assistant_question",
        choices: ["Approve"],
        can_reply_via_cli: true,
        previews: [],
        updated_at: "2m ago",
        source_priority: 15,
      },
    ],
    workstreams: Array.from({ length: 12 }, (_, idx) => ({
      id: `T-156-${idx + 1}`,
      project_id: "p-mob-a",
      workstream_name: "Mobile Board",
      title: `Viewport lock verification task ${idx + 1} for mobile Running tab scrolling`,
      phase: idx < 4 ? "working" : "ready_for_review",
      branch: `fix/t156-task-${idx + 1}`,
      notes: "Ensures the Running list panel scrolls cleanly inside the locked viewport.",
    })),
    recent_done: Array.from({ length: 12 }, (_, idx) => ({
      id: `T-150-${idx + 1}`,
      project_id: "p-mob-a",
      workstream_name: "Mobile Board",
      title: `Completed mobile verification item ${idx + 1} for Done tab scrolling`,
      pr_or_commit: `#${250 + idx}`,
      notes: "Verified cleanly on mobile viewport.",
      completed_at: `${idx + 1}h ago`,
    })),
    active_locks: [
      {
        project_id: "p-mob-a",
        resource: "mac-build",
        owner: "worker-mac",
        task_id: "T-155",
        task_title: "verifying iOS simulator build",
        expires_at: new Date((now + 10 * 60) * 1000).toISOString(),
      },
    ],
  };

  const buildMobReport = {
    schema_version: 1,
    machine_id: "build-mob",
    machine_name: "build-mob",
    collected_at: now,
    remote_actions_enabled: false,
    projects: [{ project_id: "p-mob-b", title: "ios-companion", repo_name: "ios-companion", has_board_md: true }],
    threads: [],
    waiting_on_you: [],
    workstreams: [],
    recent_done: [],
  };

  expect((await owner.request.post("/api/board/report", {
    headers: { Authorization: `Bearer ${studio.token}` },
    data: mobReport,
  })).status()).toBe(200);
  expect((await owner.request.put("/api/board/previews/att_wide_mobile_report.html", {
    headers: { Authorization: `Bearer ${studio.token}`, "Content-Type": "application/octet-stream" },
    data: Buffer.from(wideHtmlPreview, "utf8"),
  })).status()).toBe(200);
  expect((await owner.request.put(`/api/board/contexts/${mobContextSHA}`, {
    headers: { Authorization: `Bearer ${studio.token}`, "Content-Type": "application/json" },
    data: Buffer.from(mobContextRaw, "utf8"),
  })).status()).toBe(200);
  expect((await owner.request.post("/api/board/report", {
    headers: { Authorization: `Bearer ${build.token}` },
    data: buildMobReport,
  })).status()).toBe(200);

  if (testInfo.project.name === "desktop") {
    const prevSize = owner.viewportSize();
    try {
      await owner.setViewportSize({ width: 1440, height: 900 });
      await owner.emulateMedia({ colorScheme: "dark" });
      await owner.goto("/board");
      await owner.evaluate(() => document.fonts.ready);
      await owner.waitForTimeout(150);
      await expect(owner.locator("[data-mobile-filter-toggle]")).toBeHidden();
      await expect(owner.locator("#board-filter-form")).toBeVisible();
      await expect(owner.locator('article[data-need-id="need-mob-wide-1"] iframe.board-preview-frame')).toBeVisible();
      await owner.screenshot({ path: path.join(proofDir, "board-desktop-needs-dark.png"), fullPage: false });
    } finally {
      if (prevSize) await owner.setViewportSize(prevSize);
      await owner.emulateMedia({ colorScheme: null });
    }
  }

  await withContext(
    browser,
    {
      ...devices["Pixel 7"],
      baseURL: world.url,
      viewport: { width: 390, height: 844 },
      storageState: await owner.context().storageState(),
    },
    async ({ page: mobile }) => {
      const mobileProblems = watchConsole(mobile);
      await mobile.emulateMedia({ colorScheme: "dark" });
      await mobile.goto("/board");
      await mobile.evaluate(() => document.fonts.ready);
      await mobile.waitForTimeout(150);

      const card = mobile.locator('article[data-need-card][data-need-id="need-mob-wide-1"]');
      await expect(card).toBeVisible();

      // 1. Zero horizontal AND zero vertical outer document scroll (strict viewport lock).
      const assertViewportLocked = async (label) => {
        const metrics = await mobile.evaluate(() => {
          const bar = document.querySelector(".mobile-bar");
          const dock = document.querySelector('article[data-need-card][data-need-id="need-mob-wide-1"] footer.board-reply-dock');
          const barRect = bar ? bar.getBoundingClientRect() : null;
          const dockRect = dock ? dock.getBoundingClientRect() : null;
          return {
            scrollWidth: document.documentElement.scrollWidth,
            innerWidth: window.innerWidth,
            scrollHeight: document.documentElement.scrollHeight,
            innerHeight: window.innerHeight,
            scrollY: window.scrollY,
            barTop: barRect ? barRect.top : null,
            dockTop: dockRect ? dockRect.top : null,
            dockBottom: dockRect ? dockRect.bottom : null,
          };
        });
        expect(metrics.scrollWidth, `${label}: scrollWidth must not exceed innerWidth`).toBeLessThanOrEqual(
          metrics.innerWidth,
        );
        expect(metrics.scrollHeight, `${label}: scrollHeight must not exceed innerHeight (zero outer vertical scroll)`).toBeLessThanOrEqual(
          metrics.innerHeight,
        );
        expect(metrics.scrollY, `${label}: window.scrollY must stay 0`).toBe(0);
        expect(metrics.barTop, `${label}: .mobile-bar must stay pinned at top`).toBeGreaterThanOrEqual(0);
        expect(metrics.barTop, `${label}: .mobile-bar top must stay <= 6`).toBeLessThanOrEqual(6);
        if (metrics.dockTop !== null && metrics.dockBottom !== null) {
          expect(metrics.dockTop, `${label}: footer.board-reply-dock top must be inside viewport`).toBeGreaterThanOrEqual(0);
          expect(metrics.dockBottom, `${label}: footer.board-reply-dock bottom must be inside viewport`).toBeLessThanOrEqual(
            metrics.innerHeight,
          );
        }
      };

      await assertViewportLocked("mobile initial load");

      // 2. Top strip has .board-filter-form collapsed by default; tapping [data-mobile-filter-toggle] expands cleanly without overlap.
      const filterForm = mobile.locator("#board-filter-form");
      const filterToggle = mobile.locator("[data-mobile-filter-toggle]");
      await expect(filterToggle).toBeVisible();
      await expect(filterToggle).toHaveAttribute("aria-expanded", "false");
      await expect(filterForm).toBeHidden();
      await assertTopStripNoOverlap(mobile, "mobile filters collapsed");

      await mobile.screenshot({ path: path.join(proofDir, "board-mobile-needs-dark.png"), fullPage: false });

      await filterToggle.click();
      await expect(filterToggle).toHaveAttribute("aria-expanded", "true");
      await expect(filterForm).toBeVisible();
      await assertTopStripNoOverlap(mobile, "mobile filters open");
      await mobile.screenshot({ path: path.join(proofDir, "board-mobile-filters-open-dark.png"), fullPage: false });

      // Collapse filters again for reading & scroll checks.
      await filterToggle.click();
      await expect(filterToggle).toHaveAttribute("aria-expanded", "false");
      await expect(filterForm).toBeHidden();

      // 3. Scroll .board-card-scroll: .board-card-head scrolls upward out of view while .board-reply-dock stays pinned.
      const scrollMetrics = await card.evaluate((el) => {
        const scroller = el.querySelector(".board-card-scroll");
        const head = el.querySelector(".board-card-head");
        const dock = el.querySelector(".board-reply-dock");
        const cardRect = el.getBoundingClientRect();
        const headBefore = head.getBoundingClientRect();
        const dockBefore = dock.getBoundingClientRect();
        scroller.scrollTop = scroller.scrollHeight;
        const scrolled = scroller.scrollTop;
        const headAfter = head.getBoundingClientRect();
        const dockAfter = dock.getBoundingClientRect();
        return {
          scrolled,
          cardTop: cardRect.top,
          headBeforeTop: headBefore.top,
          headAfterTop: headAfter.top,
          headAfterBottom: headAfter.bottom,
          dockTopDelta: Math.abs(dockAfter.top - dockBefore.top),
          dockBottomDelta: Math.abs(dockAfter.bottom - dockBefore.bottom),
        };
      });
      expect(scrollMetrics.scrolled, ".board-card-scroll must scroll vertically").toBeGreaterThan(80);
      expect(scrollMetrics.headAfterTop, ".board-card-head must scroll upward out of view").toBeLessThan(
        scrollMetrics.cardTop - 20,
      );
      expect(scrollMetrics.dockTopDelta, ".board-reply-dock top must stay pinned").toBeLessThanOrEqual(1);
      expect(scrollMetrics.dockBottomDelta, ".board-reply-dock bottom must stay pinned").toBeLessThanOrEqual(1);
      await assertViewportLocked("mobile scrolled bottom");

      await mobile.screenshot({ path: path.join(proofDir, "board-mobile-needs-scrolled-dark.png"), fullPage: false });

      // 4. On mobile, .board-embed.is-html .board-embed-body is hidden, .board-embed-head keeps Expand on the same row,
      //    and tapping the launch card header opens the full-bleed dialog.board-lightbox.
      const htmlEmbed = card.locator(".board-embed.is-html").first();
      await expect(htmlEmbed).toBeVisible();
      await expect(htmlEmbed.locator(".board-embed-body")).toBeHidden();

      const embedLayout = await htmlEmbed.evaluate((el) => {
        const head = el.querySelector(".board-embed-head");
        const label = el.querySelector(".board-embed-label");
        const btn = el.querySelector("[data-open-lightbox]");
        const h = head.getBoundingClientRect();
        const l = label.getBoundingClientRect();
        const b = btn.getBoundingClientRect();
        return {
          headRight: h.right,
          labelRight: l.right,
          btnLeft: b.left,
          btnRight: b.right,
          btnTop: b.top,
          btnBottom: b.bottom,
          labelTop: l.top,
          labelBottom: l.bottom,
        };
      });
      expect(embedLayout.btnLeft, "Expand button must sit to the right of embed label (same row)").toBeGreaterThanOrEqual(
        embedLayout.labelRight - 1,
      );
      expect(embedLayout.btnTop, "Expand button must not wrap onto a second row below label").toBeLessThan(
        embedLayout.labelBottom,
      );
      expect(embedLayout.btnRight, "Expand button must stay within embed header").toBeLessThanOrEqual(
        embedLayout.headRight + 1,
      );

      // Tap the launch card title (delegated head tap) to open full-bleed Lightbox.
      await htmlEmbed.locator(".board-embed-title").click();
      const lightbox = mobile.locator("#board-lightbox");
      await expect(lightbox).toBeVisible();
      await expect(lightbox.locator(".board-lb-body.is-html")).toBeVisible();
      await expect(lightbox.locator("iframe.board-lb-iframe")).toHaveAttribute("sandbox", "allow-scripts allow-forms");
      await mobile.waitForTimeout(150);

      const lbMetrics = await mobile.evaluate(() => {
        const dlg = document.getElementById("board-lightbox");
        const r = dlg.getBoundingClientRect();
        return {
          width: r.width,
          height: r.height,
          scrollWidth: document.documentElement.scrollWidth,
          innerWidth: window.innerWidth,
        };
      });
      expect(lbMetrics.width, "mobile lightbox must be full-bleed width").toBeGreaterThanOrEqual(388);
      expect(lbMetrics.height, "mobile lightbox must be full-bleed height").toBeGreaterThanOrEqual(800);
      expect(lbMetrics.scrollWidth, "mobile lightbox must have zero horizontal overflow").toBeLessThanOrEqual(
        lbMetrics.innerWidth,
      );

      await mobile.screenshot({ path: path.join(proofDir, "board-mobile-lightbox-dark.png"), fullPage: false });

      await lightbox.locator("[data-close-lightbox]").click();
      await expect(lightbox).toBeHidden();

      // Light mode capture at top of card
      await card.evaluate((el) => {
        const scroller = el.querySelector(".board-card-scroll");
        if (scroller) scroller.scrollTop = 0;
      });
      await mobile.emulateMedia({ colorScheme: "light" });
      await mobile.waitForTimeout(150);
      await mobile.screenshot({ path: path.join(proofDir, "board-mobile-needs-light.png"), fullPage: false });
      await mobile.emulateMedia({ colorScheme: "dark" });
      await mobile.waitForTimeout(100);

      // 5. Clicking mobile hamburger .rail-toggle opens #nav-rail visibly on top of the locked Board viewport, then closes cleanly.
      const railToggle = mobile.locator(".rail-toggle");
      const navRail = mobile.locator("#nav-rail");
      await expect(railToggle).toBeVisible();
      await railToggle.click();
      await expect(railToggle).toHaveAttribute("aria-expanded", "true");
      await expect(navRail).toBeVisible();
      await mobile.waitForTimeout(250);
      const railBox = await navRail.boundingBox();
      expect(railBox, "#nav-rail bounding box must exist when open").not.toBeNull();
      expect(railBox.x, "#nav-rail must slide into view at x=0").toBeGreaterThanOrEqual(-1);
      expect(railBox.width, "#nav-rail must have visible width").toBeGreaterThan(200);
      expect(railBox.height, "#nav-rail must fill viewport height").toBeGreaterThan(700);
      await mobile.screenshot({ path: path.join(proofDir, "board-mobile-nav-open-dark.png"), fullPage: false });

      await mobile.locator(".rail-close").click();
      await expect(railToggle).toHaveAttribute("aria-expanded", "false");
      await mobile.waitForTimeout(250);

      // 6. Switching to Running and Done tabs scrolls their .board-list-panel cleanly while keeping outer viewport locked.
      for (const tabName of ["running", "done"]) {
        await mobile.locator(`[data-board-tab="${tabName}"]`).click();
        await mobile.waitForTimeout(150);
        const panelScroll = await mobile.evaluate((tab) => {
          const panel = document.querySelector(`.board-list-panel[data-tab-panel="${tab}"]`);
          if (!panel) return { found: false };
          const canScroll = panel.scrollHeight > panel.clientHeight;
          panel.scrollTop = panel.scrollHeight;
          const scrolled = panel.scrollTop;
          panel.scrollTop = 0;
          return {
            found: true,
            canScroll,
            scrolled,
            docScrollHeight: document.documentElement.scrollHeight,
            innerHeight: window.innerHeight,
            scrollY: window.scrollY,
          };
        }, tabName);
        expect(panelScroll.found, `${tabName} .board-list-panel must exist`).toBe(true);
        expect(panelScroll.canScroll, `${tabName} .board-list-panel must be scrollable`).toBe(true);
        expect(panelScroll.scrolled, `${tabName} .board-list-panel must scroll vertically`).toBeGreaterThan(40);
        expect(panelScroll.docScrollHeight, `${tabName} outer document must stay locked`).toBeLessThanOrEqual(
          panelScroll.innerHeight,
        );
        expect(panelScroll.scrollY, `${tabName} window.scrollY must stay 0`).toBe(0);
      }

      expect(mobileProblems, "zero console/page errors on mobile board").toEqual([]);
    },
  );
});

async function selectSubstringInLocator(locator, substring) {
  await locator.evaluate((el, target) => {
    const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
    const nodes = [];
    let full = "";
    while (walker.nextNode()) {
      const n = walker.currentNode;
      nodes.push({ node: n, start: full.length, end: full.length + n.nodeValue.length });
      full += n.nodeValue;
    }
    const idx = full.indexOf(target);
    if (idx < 0) throw new Error(`substring ${JSON.stringify(target)} not found in ${JSON.stringify(full)}`);
    const endIdx = idx + target.length;
    let startNode = null;
    let startOffset = 0;
    let endNode = null;
    let endOffset = 0;
    for (const entry of nodes) {
      if (!startNode && idx >= entry.start && idx <= entry.end) {
        startNode = entry.node;
        startOffset = idx - entry.start;
      }
      if (endIdx >= entry.start && endIdx <= entry.end) {
        endNode = entry.node;
        endOffset = endIdx - entry.start;
        break;
      }
    }
    if (!startNode || !endNode) throw new Error("could not map range endpoints");
    const range = document.createRange();
    range.setStart(startNode, startOffset);
    range.setEnd(endNode, endOffset);
    const sel = window.getSelection();
    sel.removeAllRanges();
    sel.addRange(range);
    document.dispatchEvent(new Event("selectionchange"));
    el.dispatchEvent(new MouseEvent("mouseup", { bubbles: true }));
  }, substring);
}

test("Board Quote & Cite (T-157): native T3 citation serialization, summary blockquote fallback, XSS-safe rendering, SSE preservation, CSP purity, and mobile viewport lock", async ({
  owner,
  browser,
  world,
}, testInfo) => {
  const proofDir = process.env.MIXTAPE_T157_PROOF_DIR || "/tmp/t157-proof";
  fs.mkdirSync(proofDir, { recursive: true });

  const studio = await pairMachine(owner, world, "studio-cite");
  const now = Math.floor(Date.now() / 1000);

  const xssComment = `<script>window.__citXSS=1</script><img src=x onerror=alert(1)>`;
  const existingCitationParams = new URLSearchParams({
    text: "2-second debounced reader cuts WAL lag to 14ms",
    start: "0",
    end: "46",
    prefix: "",
    suffix: " with zero drops.",
    comment: `Keep this safe: ${xssComment}`,
  });
  const existingCitationMD = `[Assistant quote](t3-citation://v1/env-studio-1/thread-cite-1/msg-a1?${existingCitationParams.toString()})`;

  const citeContextObj = {
    thread_id: "thread-cite-1",
    total_turns: 3,
    truncated: false,
    messages: [
      {
        id: "msg-a1",
        role: "assistant",
        text: "2-second debounced reader cuts WAL lag to 14ms with zero drops.",
        created_at: "9m ago",
      },
      {
        id: "msg-u2",
        role: "user",
        text: `${existingCitationMD}\n\nCan we also verify mobile viewport lock?`,
        created_at: "5m ago",
      },
      {
        id: "msg-a3",
        role: "assistant",
        text: [
          "### Citation & Viewport Verification",
          "",
          "The **2-second debounced reader** keeps peak WAL lag at `14ms` while preserving live SSE updates without reloading iframes.",
          "",
          "We also verified that the **mobile reply dock** stays pinned inside the 390x844 viewport even when multiple quotes are attached.",
        ].join("\n"),
        created_at: "1m ago",
      },
    ],
  };
  const citeContextRaw = JSON.stringify(citeContextObj);
  const citeContextSHA = sha256Hex(citeContextRaw);

  const report = {
    schema_version: 1,
    machine_id: "studio-cite",
    machine_name: "studio-cite",
    environment_id: "env-studio-1",
    collected_at: now,
    remote_actions_enabled: true,
    projects: [{ project_id: "p-cite", title: "cite-app", repo_name: "cite-app", has_board_md: true }],
    threads: [
      {
        thread_id: "thread-cite-1",
        project_id: "p-cite",
        title: "Verify quote and cite workflow",
        status: "waiting_on_you",
        branch: "feat/t157-board-quote-and-cite",
        updated_at: "1m ago",
        subagent_counts: { running: 0, completed: 1, failed: 0, total: 1 },
        pull_requests: [],
        blockers: [],
        previews: [],
        context_ref: {
          sha256: citeContextSHA,
          message_count: citeContextObj.messages.length,
          byte_len: Buffer.byteLength(citeContextRaw, "utf8"),
        },
      },
    ],
    waiting_on_you: [
      {
        id: "need-cite-1",
        machine_id: "studio-cite",
        machine_name: "studio-cite",
        environment_id: "env-studio-1",
        project_title: "cite-app",
        thread_id: "thread-cite-1",
        headline: "Approve quote & cite rollout?",
        context_snippet: "Fallback snippet.",
        kind: "assistant_question",
        choices: ["Approve"],
        can_reply_via_cli: true,
        previews: [],
        context_ref: {
          sha256: citeContextSHA,
          message_count: citeContextObj.messages.length,
          byte_len: Buffer.byteLength(citeContextRaw, "utf8"),
        },
        updated_at: "1m ago",
        source_priority: 5,
      },
    ],
    workstreams: [
      {
        id: "T-157",
        project_id: "p-cite",
        workstream_name: "Work Board",
        title: "Quote and cite verification summary",
        phase: "merged_awaiting_deploy",
        thread_ref: "thread-cite-1",
        verification: "All 14 citation parser and CSP tests passed with zero inline styles.",
        notes: "Merged to main and ready for rollout.",
      },
    ],
    recent_done: [],
  };

  expect((await owner.request.post("/api/board/report", {
    headers: { Authorization: `Bearer ${studio.token}` },
    data: report,
  })).status()).toBe(200);
  expect((await owner.request.put(`/api/board/contexts/${citeContextSHA}`, {
    headers: { Authorization: `Bearer ${studio.token}`, "Content-Type": "application/json" },
    data: Buffer.from(citeContextRaw, "utf8"),
  })).status()).toBe(200);

  // Track CSP violations & captured /board/action payloads.
  await owner.addInitScript(() => {
    window.__t157SPV = [];
    document.addEventListener("securitypolicyviolation", (e) => {
      window.__t157SPV.push(e.violatedDirective || e.effectiveDirective || "spv");
    });
  });

  const actionPayloads = [];
  const onRequest = (req) => {
    if (req.method() === "POST" && new URL(req.url()).pathname === "/board/action") {
      const params = new URLSearchParams(req.postData() || "");
      actionPayloads.push(params.get("message") || "");
    }
  };
  owner.on("request", onRequest);

  try {
    if (testInfo.project.name === "desktop") {
      await owner.setViewportSize({ width: 1280, height: 800 });
    }
    await owner.emulateMedia({ colorScheme: "light" });
    await owner.goto("/board?project=cite-app");
    await owner.evaluate(() => document.fonts.ready);

    const card = owner.locator('article[data-need-card][data-need-id="need-cite-1"]');
    await expect(card).toBeVisible();
    await expect(card).toHaveAttribute("data-env-id", "env-studio-1");
    await expect(card).toHaveAttribute("data-thread-id", "thread-cite-1");
    const latestMd = card.locator(".board-md[data-need-body]");
    await expect(latestMd).toHaveAttribute("data-message-id", "msg-a3");
    await expect(latestMd).toHaveAttribute("data-message-role", "assistant");

    // 1. Pre-existing t3-citation:// inside earlier user turn renders as .board-citation with escaped XSS comment.
    const earlierFold = card.locator("details.board-earlier-fold");
    await earlierFold.locator("summary").click();
    const renderedCitation = earlierFold.locator("figure.board-citation");
    await expect(renderedCitation).toBeVisible();
    await expect(renderedCitation.locator("blockquote.board-citation-quote")).toContainText(
      "2-second debounced reader cuts WAL lag to 14ms",
    );
    await expect(renderedCitation.locator("figcaption.board-citation-comment")).toContainText(
      `<script>window.__citXSS=1</script><img src=x onerror=alert(1)>`,
    );
    await expect(earlierFold.locator("img")).toHaveCount(0);
    expect(await owner.evaluate(() => Boolean(window.__citXSS))).toBe(false);

    // 2. Selecting text in agent message reveals docked prompt.
    await selectSubstringInLocator(latestMd, "2-second debounced reader");
    const prompt = card.locator("[data-quote-prompt]");
    await expect(prompt).toBeVisible();
    await expect(prompt.locator("[data-quote-prompt-text]")).toContainText("2-second debounced reader");

    // Verify zero inline styles before any Playwright screenshot() call.
    expect(await owner.evaluate(() => document.querySelectorAll("#board-root [style]").length)).toBe(0);
    if (testInfo.project.name === "desktop") {
      await owner.waitForTimeout(120);
      await owner.screenshot({ path: path.join(proofDir, "desktop-light-prompt.png"), fullPage: false, caret: "initial" });
    }

    // 3. Click "Quote & comment", type a comment, verify chip + focus.
    await prompt.locator("[data-quote-comment]").click();
    await expect(prompt).toBeHidden();
    const quoteList = card.locator("[data-quote-list]");
    await expect(quoteList).toBeVisible();
    const commentInput1 = quoteList.locator("input.board-quote-comment-input").first();
    await expect(commentInput1).toBeFocused();
    await commentInput1.fill("Confirm this latency under burst writes");
    await commentInput1.press("Enter");
    await expect(commentInput1).not.toBeFocused();

    // 4. Select second excerpt and press keyboard shortcut 'q' to attach a second quote chip.
    await selectSubstringInLocator(latestMd, "mobile reply dock");
    await expect(prompt).toBeVisible();
    await owner.keyboard.press("q");
    await expect(prompt).toBeHidden();
    await expect(quoteList.locator(".board-quote-chip")).toHaveCount(2);

    // Verify zero inline styles and zero CSP violations with multiple quote chips & comment inputs mounted.
    expect(await owner.evaluate(() => document.querySelectorAll("#board-root [style]").length)).toBe(0);
    expect(await owner.evaluate(() => window.__t157SPV || [])).toEqual([]);

    // 5. SSE preservation: push a live report update while quotes + comments are attached (blurred).
    await card.locator("textarea.board-reply-input").blur();
    report.collected_at += 5;
    report.workstreams[0].notes = "Updated via SSE while quotes attached.";
    expect((await owner.request.post("/api/board/report", {
      headers: { Authorization: `Bearer ${studio.token}` },
      data: report,
    })).status()).toBe(200);
    await owner.waitForTimeout(500);
    await expect(quoteList.locator(".board-quote-chip")).toHaveCount(2);
    await expect(quoteList.locator("input.board-quote-comment-input").first()).toHaveValue(
      "Confirm this latency under burst writes",
    );
    expect(await owner.evaluate(() => document.querySelectorAll("#board-root [style]").length)).toBe(0);
    expect(await owner.evaluate(() => window.__t157SPV || [])).toEqual([]);

    // 5b. Focused quote comment input preserves focus, typed text, and caret position across
    // an in-flight SSE refresh that resolves while the user is typing in input[data-quote-comment-input].
    const focusedCommentInput = quoteList.locator("input[data-quote-comment-input]").first();
    await focusedCommentInput.focus();
    await focusedCommentInput.evaluate((el) => {
      el.setSelectionRange(7, 7);
    });
    // Trigger an SSE report update while blurred-start -> focus mid-flight by dispatching
    // a refresh while the input is focused and verifying DOM/focus/caret survive.
    let releaseRefresh;
    const refreshBlocked = new Promise((resolve) => { releaseRefresh = resolve; });
    let interceptedRefresh = false;
    await owner.route("**/board**", async (route) => {
      const req = route.request();
      if (!interceptedRefresh && req.method() === "GET" && req.resourceType() === "fetch") {
        interceptedRefresh = true;
        await refreshBlocked;
      }
      await route.continue();
    });
    await focusedCommentInput.blur();
    report.collected_at += 5;
    report.workstreams[0].notes = "In-flight SSE update while typing in quote comment.";
    expect((await owner.request.post("/api/board/report", {
      headers: { Authorization: `Bearer ${studio.token}` },
      data: report,
    })).status()).toBe(200);
    // Wait until the SSE-triggered fetch is in-flight, then focus and place caret inside the quote comment input.
    await expect.poll(() => interceptedRefresh, { timeout: 5000 }).toBe(true);
    await focusedCommentInput.focus();
    await focusedCommentInput.evaluate((el) => {
      el.setSelectionRange(7, 7);
    });
    await owner.keyboard.type(" NOW");
    releaseRefresh();
    await owner.waitForTimeout(300);
    await owner.unroute("**/board**");

    await expect(focusedCommentInput).toBeFocused();
    await expect(focusedCommentInput).toHaveValue("Confirm NOW this latency under burst writes");
    const caretPos = await focusedCommentInput.evaluate((el) => ({
      start: el.selectionStart,
      end: el.selectionEnd,
    }));
    expect(caretPos).toEqual({ start: 11, end: 11 });
    expect(await owner.evaluate(() => document.querySelectorAll("#board-root [style]").length)).toBe(0);
    expect(await owner.evaluate(() => window.__t157SPV || [])).toEqual([]);

    // Restore original comment text before submission assertion below.
    await focusedCommentInput.fill("Confirm this latency under burst writes");
    await focusedCommentInput.blur();

    // Capture desktop dark visual proof showing multiple attached quote chips + rendered .board-citation.
    if (testInfo.project.name === "desktop") {
      await owner.emulateMedia({ colorScheme: "dark" });
      await owner.waitForTimeout(150);
      await owner.screenshot({ path: path.join(proofDir, "desktop-dark-chips.png"), fullPage: false, caret: "initial" });
      await owner.emulateMedia({ colorScheme: "light" });
    }

    // Remove the 2nd quote chip so we test exact single native T3 citation submission with empty main textarea.
    await quoteList.locator("[data-quote-remove]").nth(1).click();
    await expect(quoteList.locator(".board-quote-chip")).toHaveCount(1);

    // 6. Submit with EMPTY main textarea -> sends exact t3-citation://v1/... token & renders clean sent log.
    const mainTa = card.locator("textarea.board-reply-input");
    await expect(mainTa).toHaveValue("");
    await card.locator("button.board-send-btn").click();
    await expect(owner.locator("[data-board-calm]")).toBeVisible();

    expect(actionPayloads.length).toBe(1);
    const sentPayload = actionPayloads[0];
    expect(sentPayload).toMatch(
      /^\[Assistant quote\]\(t3-citation:\/\/v1\/env-studio-1\/thread-cite-1\/msg-a3\?/,
    );
    const matchUrl = sentPayload.match(/\((t3-citation:\/\/[^)]+)\)/);
    expect(matchUrl).not.toBeNull();
    const parsedUrl = new URL(matchUrl[1]);
    expect(parsedUrl.searchParams.get("text")).toBe("2-second debounced reader");
    expect(parsedUrl.searchParams.get("comment")).toBe("Confirm this latency under burst writes");
    const startNum = Number(parsedUrl.searchParams.get("start"));
    const endNum = Number(parsedUrl.searchParams.get("end"));
    expect(endNum - startNum).toBe("2-second debounced reader".length);

    // Session sent log renders clean citation figure (ZERO raw t3-citation:// visible!).
    const sentLog = owner.locator("[data-session-sent-log]");
    await expect(sentLog).toBeVisible();
    await expect(sentLog.locator("figure.board-citation blockquote.board-citation-quote")).toContainText(
      "2-second debounced reader",
    );
    await expect(sentLog.locator("figure.board-citation figcaption.board-citation-comment")).toContainText(
      "Confirm this latency under burst writes",
    );
    await expect(sentLog).not.toContainText("t3-citation://");

    // 7. Summary / verification callout quote fallback -> Markdown `> ...` blockquote.
    await owner.goto("/board?tab=running&project=cite-app&reader=item:studio-cite:0");
    const readerSheet = owner.locator('article[data-reader-sheet="item:studio-cite:0"]');
    await expect(readerSheet).toBeVisible();
    const verifyCallout = readerSheet.locator('.board-verify-callout[data-quote-source="summary"]');
    await expect(verifyCallout).toBeVisible();
    await selectSubstringInLocator(verifyCallout, "All 14 citation parser and CSP tests passed");
    const readerPrompt = readerSheet.locator("[data-quote-prompt]");
    await expect(readerPrompt).toBeVisible();
    await readerPrompt.locator("[data-quote-add]").click();
    await expect(readerSheet.locator("[data-quote-list] .board-quote-source")).toHaveText("Summary");
    await readerSheet.locator("button.board-send-btn").click();
    await expect(owner.locator("[data-board-toast]")).toContainText("Sent to");

    expect(actionPayloads.length).toBe(2);
    expect(actionPayloads[1]).toBe("> All 14 citation parser and CSP tests passed");

    // 8. Mobile 390x844 viewport lock with multiple quote chips attached.
    await withContext(
      browser,
      {
        ...devices["Pixel 7"],
        baseURL: world.url,
        viewport: { width: 390, height: 844 },
        storageState: await owner.context().storageState(),
      },
      async ({ page: mobile }) => {
        const mobileProblems = watchConsole(mobile);
        await mobile.emulateMedia({ colorScheme: "dark" });
        await mobile.goto("/board?project=cite-app");
        await mobile.evaluate(() => document.fonts.ready);

        const mCard = mobile.locator('article[data-need-card][data-need-id="need-cite-1"]');
        const mMd = mCard.locator(".board-md[data-need-body]");
        await expect(mMd).toBeVisible();

        for (const phrase of [
          "2-second debounced reader",
          "peak WAL lag",
          "mobile reply dock",
        ]) {
          await selectSubstringInLocator(mMd, phrase);
          const mPrompt = mCard.locator("[data-quote-prompt]");
          await expect(mPrompt).toBeVisible();
          await mPrompt.locator("[data-quote-comment]").click();
          const lastInput = mCard.locator("input.board-quote-comment-input").last();
          await lastInput.fill(`Note on ${phrase}`);
          await lastInput.blur();
        }
        await expect(mCard.locator(".board-quote-chip")).toHaveCount(3);
        await mobile.waitForTimeout(150);

        const mobMetrics = await mobile.evaluate(() => {
          const ta = document.querySelector('article[data-need-id="need-cite-1"] textarea.board-reply-input');
          const r = ta ? ta.getBoundingClientRect() : null;
          return {
            scrollWidth: document.documentElement.scrollWidth,
            innerWidth: window.innerWidth,
            scrollHeight: document.documentElement.scrollHeight,
            innerHeight: window.innerHeight,
            scrollY: window.scrollY,
            taTop: r ? r.top : -1,
            taBottom: r ? r.bottom : -1,
            inlineStyles: document.querySelectorAll("#board-root [style]").length,
          };
        });
        expect(mobMetrics.scrollWidth).toBeLessThanOrEqual(mobMetrics.innerWidth);
        expect(mobMetrics.scrollHeight).toBeLessThanOrEqual(mobMetrics.innerHeight);
        expect(mobMetrics.scrollY).toBe(0);
        expect(mobMetrics.taTop).toBeGreaterThanOrEqual(0);
        expect(mobMetrics.taBottom).toBeLessThanOrEqual(mobMetrics.innerHeight);
        expect(mobMetrics.inlineStyles).toBe(0);

        if (testInfo.project.name === "desktop") {
          await mobile.screenshot({ path: path.join(proofDir, "mobile-dark-chips.png"), fullPage: false });
        }
        expect(mobileProblems).toEqual([]);
      },
    );
  } finally {
    owner.off("request", onRequest);
    await owner.emulateMedia({ colorScheme: null });
  }
});

test("Work Board ?embed=1: chromeless mode, strict-origin postMessage bridge, theme toggle, zero CSP violations, and visual proof", async ({
  owner,
  browser,
  world,
}, testInfo) => {
  const embedProofDir = "/tmp/t158a-proof";
  fs.mkdirSync(embedProofDir, { recursive: true });

  const embedBox = await pairMachine(owner, world, "embed-box");
  const clientToml = fs.readFileSync(path.join(embedBox.machine.home, ".config/mixtape/client.toml"), "utf8");
  const idMatch = clientToml.match(/^client_id\s*=\s*"([^"]+)"/m);
  if (!idMatch) throw new Error("missing client_id in client.toml");
  const embedClientId = idMatch[1];

  const now = Math.floor(Date.now() / 1000);
  const ctxObj = {
    thread_id: "thread-embed-1",
    total_turns: 3,
    messages: [
      {
        id: "em-1",
        role: "user",
        text: "Retire the duplicate v1 Shadow-DOM Board and share the unified Work Board via ?embed=1.",
        created_at: "8m ago",
      },
      {
        id: "em-2",
        role: "assistant",
        text: "Extracted `webviews.BuildBoardPage`, wired `/__mixtape__/board` + `/__mixtape__/static/*`, and added `build_id` auto-reload.",
        created_at: "4m ago",
      },
      {
        id: "em-3",
        role: "assistant",
        text: [
          "### Unified Embedded Work Board Ready",
          "",
          "The T3 Code overlay now embeds the **single shared Work Board** directly with full Quote & Cite support and zero duplicate JS view models.",
          "",
          "| Surface | Route | Frame Policy |",
          "| --- | --- | --- |",
          "| Mixtape Hub | `/board` | `frame-ancestors 'none'` |",
          "| Local Overlay | `/__mixtape__/board?embed=1` | `t3code://app` + loopback |",
          "",
          "Ready to merge Slice 1?",
        ].join("\n"),
        created_at: "1m ago",
      },
    ],
  };
  const ctxRaw = JSON.stringify(ctxObj);
  const ctxSHA = sha256Hex(ctxRaw);

  const report = {
    schema_version: 1,
    machine_id: "embed-box",
    machine_name: "embed-box",
    environment_id: "env-embed-1",
    collected_at: now,
    remote_actions_enabled: false,
    projects: [
      { project_id: "p-embed", title: "mixtape", repo_name: "mixtape", has_board_md: true },
    ],
    threads: [
      {
        thread_id: "thread-embed-1",
        project_id: "p-embed",
        title: "Ship shared embeddable Work Board?",
        status: "waiting_on_you",
        branch: "feat/t158a-shared-overlay-work-board",
        updated_at: "1m ago",
        subagent_counts: { running: 0, completed: 1, failed: 0, total: 1 },
        pull_requests: [],
        blockers: [],
        previews: [],
        context_ref: {
          sha256: ctxSHA,
          message_count: ctxObj.messages.length,
          byte_len: Buffer.byteLength(ctxRaw, "utf8"),
        },
      },
    ],
    waiting_on_you: [
      {
        id: "need-embed-1",
        machine_id: "embed-box",
        machine_name: "embed-box",
        environment_id: "env-embed-1",
        project_title: "mixtape",
        thread_id: "thread-embed-1",
        headline: "Ship shared embeddable Work Board?",
        context_snippet: "Unified Work Board ready for review.",
        kind: "assistant_question",
        choices: ["Ship it", "Hold for review"],
        can_reply_via_cli: true,
        previews: [],
        context_ref: {
          sha256: ctxSHA,
          message_count: ctxObj.messages.length,
          byte_len: Buffer.byteLength(ctxRaw, "utf8"),
        },
        updated_at: "1m ago",
        source_priority: 10,
      },
    ],
    workstreams: [
      {
        id: "T-158a",
        project_id: "p-embed",
        workstream_name: "Unified Board",
        title: "Shared embeddable Work Board (?embed=1)",
        phase: "working",
        thread_ref: "thread-embed-1",
        branch: "feat/t158a-shared-overlay-work-board",
      },
    ],
    recent_done: [],
  };

  const postRep = await owner.request.post("/api/board/report", {
    headers: { Authorization: `Bearer ${embedBox.token}`, "Content-Type": "application/json" },
    data: JSON.stringify(report),
  });
  expect(postRep.status(), await postRep.text()).toBe(200);

  const putCtx = await owner.request.put(`/api/board/contexts/${ctxSHA}`, {
    headers: { Authorization: `Bearer ${embedBox.token}`, "Content-Type": "application/json" },
    data: ctxRaw,
  });
  expect(putCtx.status(), await putCtx.text()).toBe(200);

  await withContext(
    browser,
    {
      baseURL: world.url,
      viewport: { width: 1280, height: 800 },
      userAgent: `Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 MixtapeDesktop/2 MixtapeClient/${embedClientId}`,
      storageState: await owner.context().storageState(),
    },
    async ({ page: emb }) => {
      const problems = watchConsole(emb);
      const cspViolations = [];
      let hubActionPosts = 0;
      emb.on("request", (req) => {
        if (req.method() === "POST" && new URL(req.url()).pathname === "/board/action") {
          hubActionPosts++;
        }
      });

      await emb.goto("/board?embed=1&theme=dark&project=mixtape&machine=embed-box");
      await emb.evaluate(() => {
        document.addEventListener("securitypolicyviolation", (e) => {
          window.__embedCSPViolations = window.__embedCSPViolations || [];
          window.__embedCSPViolations.push(e.violatedDirective);
        });
        return document.fonts.ready;
      });

      // 1. Chromeless assertions + zero inline styles.
      await expect(emb.locator("#nav-rail")).toHaveCount(0);
      await expect(emb.locator(".mobile-bar")).toHaveCount(0);
      await expect(emb.locator("html.board-embed")).toHaveAttribute("data-theme", "dark");
      await expect(emb.locator("#board-root")).toHaveAttribute("data-board-embed", "1");

      const card = emb.locator('article[data-need-card][data-need-id="need-embed-1"]');
      await expect(card).toBeVisible();
      await expect(card).toHaveAttribute("data-is-this-machine", "1");
      await expect(emb.locator("[data-board-new-chat]")).toBeVisible();
      await expect(card.locator("[data-board-open-thread]")).toBeVisible();
      await expect(card.locator("details.board-earlier-fold")).toBeVisible();

      // Expand Earlier in thread & attach a Quote & Cite chip for full visual proof.
      await card.locator("details.board-earlier-fold summary").click();
      await expect(card.locator("details.board-earlier-fold")).toHaveAttribute("open", "");
      await selectSubstringInLocator(card.locator(".board-md[data-need-body]"), "single shared Work Board");
      const qPrompt = card.locator("[data-quote-prompt]");
      await expect(qPrompt).toBeVisible();
      await qPrompt.locator("[data-quote-comment]").click();
      const qCommentInput = card.locator("input.board-quote-comment-input").first();
      await qCommentInput.fill("Looks clean — zero duplicate v1 code");
      await qCommentInput.blur();
      await expect(card.locator(".board-quote-chip")).toHaveCount(1);

      const initialMetrics = await emb.evaluate(() => ({
        inlineStyles: document.querySelectorAll("[style]").length,
        scrollWidth: document.documentElement.scrollWidth,
        innerWidth: window.innerWidth,
        csp: window.__embedCSPViolations || [],
      }));
      expect(initialMetrics.inlineStyles).toBe(0);
      expect(initialMetrics.scrollWidth).toBeLessThanOrEqual(initialMetrics.innerWidth);
      expect(initialMetrics.csp).toEqual([]);

      if (testInfo.project.name === "desktop") {
        await emb.screenshot({ path: path.join(embedProofDir, "embed-dark.png"), fullPage: false });
      }

      // 2. Theme toggle via strict-origin postMessage (Dark -> Light) with zero el.style.*!
      await emb.evaluate(() => {
        window.postMessage({ type: "mixtape-board:theme", theme: "light" }, window.location.origin);
      });
      await expect(emb.locator("html.board-embed")).toHaveAttribute("data-theme", "light");
      await emb.waitForTimeout(150);
      const lightNonEmptyStyles = await emb.evaluate(() =>
        Array.from(document.querySelectorAll("[style]"))
          .map((el) => (el.getAttribute("style") || "").trim())
          .filter(Boolean),
      );
      expect(lightNonEmptyStyles).toEqual([]);

      if (testInfo.project.name === "desktop") {
        await emb.screenshot({ path: path.join(embedProofDir, "embed-light.png"), fullPage: false });
      }

      // 3. Narrow overlay pane (760x700 Dark) visual proof.
      await emb.evaluate(() => {
        window.postMessage({ type: "mixtape-board:theme", theme: "dark" }, window.location.origin);
      });
      await expect(emb.locator("html.board-embed")).toHaveAttribute("data-theme", "dark");
      await emb.setViewportSize({ width: 760, height: 700 });
      await emb.waitForTimeout(100);
      const narrowMetrics = await emb.evaluate(() => ({
        scrollWidth: document.documentElement.scrollWidth,
        innerWidth: window.innerWidth,
        nonEmptyStyles: Array.from(document.querySelectorAll("[style]"))
          .map((el) => (el.getAttribute("style") || "").trim())
          .filter(Boolean),
        csp: window.__embedCSPViolations || [],
      }));
      expect(narrowMetrics.scrollWidth).toBeLessThanOrEqual(narrowMetrics.innerWidth);
      expect(narrowMetrics.nonEmptyStyles).toEqual([]);
      expect(narrowMetrics.csp).toEqual([]);

      if (testInfo.project.name === "desktop") {
        await emb.screenshot({ path: path.join(embedProofDir, "embed-narrow-dark.png"), fullPage: false });
      }

      // 4. Verify + New chat, Open thread, and local reply postMessage bridge (zero POST /board/action!).
      await emb.evaluate(() => {
        window.__capturedBoardMsgs = [];
        window.addEventListener("message", (event) => {
          if (event.origin !== window.location.origin) return;
          const d = event.data;
          if (!d || typeof d !== "object" || typeof d.type !== "string") return;
          if (d.type === "mixtape-board:new-chat" || d.type === "mixtape-board:open-thread" || d.type === "mixtape-board:action") {
            window.__capturedBoardMsgs.push(d);
          }
          if (d.type === "mixtape-board:action" && d.requestId) {
            window.postMessage(
              { type: "mixtape-board:action-result", requestId: d.requestId, ok: true },
              window.location.origin,
            );
          }
        });
      });

      await emb.locator("[data-board-new-chat]").click();
      await card.locator("[data-board-open-thread]").click();
      await card.locator("button.board-send-btn").click();
      await expect(emb.locator("[data-board-calm]")).toBeVisible();
      await expect(emb.locator("[data-session-sent-log]")).toContainText("single shared Work Board");

      const captured = await emb.evaluate(() => window.__capturedBoardMsgs || []);
      expect(captured.some((m) => m.type === "mixtape-board:new-chat")).toBe(true);
      expect(
        captured.some(
          (m) => m.type === "mixtape-board:open-thread" && m.envId === "env-embed-1" && m.threadId === "thread-embed-1",
        ),
      ).toBe(true);
      const actionMsg = captured.find((m) => m.type === "mixtape-board:action");
      expect(actionMsg).toBeTruthy();
      expect(actionMsg.payload.type).toBe("reply_thread");
      expect(actionMsg.payload.thread_id).toBe("thread-embed-1");
      expect(actionMsg.payload.message).toContain("t3-citation://v1/env-embed-1/thread-embed-1/em-3");
      expect(hubActionPosts).toBe(0);

      expect(cspViolations).toEqual([]);
      expect(problems).toEqual([]);
    },
  );
});

test("T-158b: mxtp t3-overlay live Hub /board?embed=1 loopback proxy, multi-machine remote Open in Mixtape Hub link, and offline fallback", async ({
  owner,
  browser,
  world,
}, testInfo) => {
  const proofDir = "/tmp/t158b-proof";
  fs.mkdirSync(proofDir, { recursive: true });

  const localBox = await pairMachine(owner, world, "local-laptop");
  const remoteBox = await pairMachine(owner, world, "remote-studio");
  const now = Math.floor(Date.now() / 1000);

  const localCtxObj = {
    thread_id: "thread-local-158b",
    total_turns: 2,
    messages: [
      {
        id: "loc-1",
        role: "user",
        text: "Wire the live Hub /board?embed=1 same-origin proxy with automatic local fallback.",
        created_at: "6m ago",
      },
      {
        id: "loc-2",
        role: "assistant",
        text: [
          "### Live Hub Proxy Ready on `local-laptop`",
          "",
          "The overlay now proxies **live Hub `/board?embed=1`** over a cookie-less, read-only loopback bridge and falls back instantly when offline.",
          "",
          "- Local machine cards keep inline **Quote & Cite** + Reply composer",
          "- Remote machine cards link directly to **Mixtape Hub** without a passkey form",
          "",
          "Approve rolling out Slice 2?",
        ].join("\n"),
        created_at: "1m ago",
      },
    ],
  };
  const localCtxRaw = JSON.stringify(localCtxObj);
  const localCtxSHA = sha256Hex(localCtxRaw);

  const remoteCtxObj = {
    thread_id: "thread-remote-158b",
    total_turns: 2,
    messages: [
      {
        id: "rem-1",
        role: "user",
        text: "Run the staging canary benchmark on remote-studio and attach the latency preview.",
        created_at: "10m ago",
      },
      {
        id: "rem-2",
        role: "assistant",
        text: [
          "### Staging Canary Ready on `remote-studio`",
          "",
          "Canary passed all **12/12** checks with peak WAL lag down to **14 ms**. Review the attached HTML preview and approve production rollout from Mixtape Hub.",
        ].join("\n"),
        created_at: "2m ago",
      },
    ],
  };
  const remoteCtxRaw = JSON.stringify(remoteCtxObj);
  const remoteCtxSHA = sha256Hex(remoteCtxRaw);
  const remotePrevSHA = sha256Hex(SAMPLE_HTML_PREVIEW);

  const localReport = {
    schema_version: 1,
    machine_id: "local-laptop",
    machine_name: "local-laptop",
    environment_id: "env-local-158b",
    collected_at: now,
    remote_actions_enabled: false,
    projects: [{ project_id: "p-overlay-live", title: "overlay-live", repo_name: "mixtape", has_board_md: true }],
    threads: [
      {
        thread_id: "thread-local-158b",
        project_id: "p-overlay-live",
        title: "Approve live Hub proxy rollout?",
        status: "waiting_on_you",
        branch: "feat/t158b-overlay-live-hub-board-proxy",
        updated_at: "1m ago",
        subagent_counts: { running: 0, completed: 2, failed: 0, total: 2 },
        pull_requests: [],
        blockers: [],
        previews: [],
        context_ref: {
          sha256: localCtxSHA,
          message_count: localCtxObj.messages.length,
          byte_len: Buffer.byteLength(localCtxRaw, "utf8"),
        },
      },
    ],
    waiting_on_you: [
      {
        id: "need-local-158b",
        machine_id: "local-laptop",
        machine_name: "local-laptop",
        environment_id: "env-local-158b",
        project_title: "overlay-live",
        thread_id: "thread-local-158b",
        headline: "Approve live Hub proxy rollout?",
        context_snippet: "Live Hub proxy ready on local-laptop.",
        kind: "assistant_question",
        choices: ["Ship Slice 2", "Inspect diff"],
        can_reply_via_cli: true,
        previews: [],
        context_ref: {
          sha256: localCtxSHA,
          message_count: localCtxObj.messages.length,
          byte_len: Buffer.byteLength(localCtxRaw, "utf8"),
        },
        updated_at: "1m ago",
        source_priority: 10,
      },
    ],
    workstreams: [],
    recent_done: [],
  };

  const remoteReport = {
    schema_version: 1,
    machine_id: "remote-studio",
    machine_name: "remote-studio",
    environment_id: "env-remote-158b",
    collected_at: now,
    remote_actions_enabled: true,
    projects: [{ project_id: "p-overlay-live", title: "overlay-live", repo_name: "mixtape", has_board_md: true }],
    threads: [
      {
        thread_id: "thread-remote-158b",
        project_id: "p-overlay-live",
        title: "Approve production canary deploy?",
        status: "waiting_on_you",
        branch: "feat/canary-bench",
        updated_at: "2m ago",
        subagent_counts: { running: 1, completed: 1, failed: 0, total: 2 },
        pull_requests: [],
        blockers: [],
        previews: [
          {
            attachment_id: "remote-chart",
            kind: "html_render",
            title: "Canary latency chart",
            mime_type: "text/html",
            sha256: remotePrevSHA,
            size_bytes: Buffer.byteLength(SAMPLE_HTML_PREVIEW, "utf8"),
          },
        ],
        context_ref: {
          sha256: remoteCtxSHA,
          message_count: remoteCtxObj.messages.length,
          byte_len: Buffer.byteLength(remoteCtxRaw, "utf8"),
        },
      },
    ],
    waiting_on_you: [
      {
        id: "need-remote-158b",
        machine_id: "remote-studio",
        machine_name: "remote-studio",
        environment_id: "env-remote-158b",
        project_title: "overlay-live",
        thread_id: "thread-remote-158b",
        headline: "Approve production canary deploy?",
        context_snippet: "Canary ready on remote-studio.",
        kind: "assistant_question",
        choices: ["Deploy canary"],
        can_reply_via_cli: true,
        previews: [
          {
            attachment_id: "remote-chart",
            kind: "html_render",
            title: "Canary latency chart",
            mime_type: "text/html",
            sha256: remotePrevSHA,
            size_bytes: Buffer.byteLength(SAMPLE_HTML_PREVIEW, "utf8"),
          },
        ],
        context_ref: {
          sha256: remoteCtxSHA,
          message_count: remoteCtxObj.messages.length,
          byte_len: Buffer.byteLength(remoteCtxRaw, "utf8"),
        },
        updated_at: "2m ago",
        source_priority: 20,
      },
    ],
    workstreams: [],
    recent_done: [],
  };

  for (const [tok, rep, ctxSHA, ctxRaw] of [
    [localBox.token, localReport, localCtxSHA, localCtxRaw],
    [remoteBox.token, remoteReport, remoteCtxSHA, remoteCtxRaw],
  ]) {
    const rRep = await owner.request.post("/api/board/report", {
      headers: { Authorization: `Bearer ${tok}`, "Content-Type": "application/json" },
      data: JSON.stringify(rep),
    });
    expect(rRep.status(), await rRep.text()).toBe(200);
    const rCtx = await owner.request.put(`/api/board/contexts/${ctxSHA}`, {
      headers: { Authorization: `Bearer ${tok}`, "Content-Type": "application/json" },
      data: ctxRaw,
    });
    expect(rCtx.status(), await rCtx.text()).toBe(200);
  }
  const rPrev = await owner.request.put("/api/board/previews/remote-chart.html", {
    headers: {
      Authorization: `Bearer ${remoteBox.token}`,
      "Content-Type": "text/html; charset=utf-8",
      "X-Mixtape-SHA256": remotePrevSHA,
    },
    data: SAMPLE_HTML_PREVIEW,
  });
  expect(rPrev.status(), await rPrev.text()).toBe(200);

  const overlayPort = await freePort();
  const overlayURL = `http://127.0.0.1:${overlayPort}`;
  const overlayProc = spawn(path.join(BIN, "mxtp"), ["t3-overlay", "serve", "--port", String(overlayPort)], {
    env: sandboxEnv(localBox.machine.home),
    stdio: "pipe",
  });

  try {
    // Wait for overlay to listen.
    const deadline = Date.now() + 10000;
    let ready = false;
    while (Date.now() < deadline) {
      try {
        const res = await fetch(`${overlayURL}/__mixtape__/board?embed=1&theme=dark`);
        if (res.status === 200) {
          ready = true;
          break;
        }
      } catch {}
      await new Promise((r) => setTimeout(r, 50));
    }
    expect(ready, "mxtp t3-overlay failed to start").toBe(true);

    // Verify local=1 forces local fallback.
    const localRes = await fetch(`${overlayURL}/__mixtape__/board?embed=1&local=1`);
    expect(localRes.status).toBe(200);
    expect(localRes.headers.get("x-mixtape-board-source")).toBe("local");

    // Verify disallowed path is strictly 404 and mutation is 405.
    const badPathRes = await fetch(`${overlayURL}/__mixtape__/hub-board/settings`);
    expect(badPathRes.status).toBe(404);
    const badMethodRes = await fetch(`${overlayURL}/__mixtape__/hub-board/board`, { method: "POST" });
    expect(badMethodRes.status).toBe(405);

    await withContext(
      browser,
      {
        baseURL: overlayURL,
        viewport: { width: 760, height: 780 },
      },
      async ({ page: ovPage }) => {
        const problems = watchConsole(ovPage);
        const cspViolations = [];
        ovPage.on("pageerror", (e) => problems.push(`pageerror: ${e.message}`));

        const mainResp = await ovPage.goto("/__mixtape__/board?embed=1&theme=dark&project=overlay-live");
        expect(mainResp.status()).toBe(200);
        expect(mainResp.headers()["x-mixtape-board-source"]).toBe("hub");
        expect(mainResp.headers()["set-cookie"]).toBeUndefined();

        await ovPage.evaluate(() => {
          document.addEventListener("securitypolicyviolation", (e) => {
            window.__ovCSPViolations = window.__ovCSPViolations || [];
            window.__ovCSPViolations.push(e.violatedDirective);
          });
          return document.fonts.ready;
        });

        await expect(ovPage.locator("body")).toHaveAttribute("data-base", "/__mixtape__/hub-board");
        await expect(ovPage.locator("html.board-embed")).toHaveAttribute("data-theme", "dark");

        // Card 1: local-laptop -> inline Quote & Cite + Reply composer + Open thread.
        const localCard = ovPage.locator('article[data-need-card][data-need-id="need-local-158b"]');
        await expect(localCard).toBeVisible();
        await expect(localCard).toHaveAttribute("data-is-this-machine", "1");
        await expect(localCard.locator("[data-board-open-thread]")).toBeVisible();
        await expect(localCard.locator('form[action="/board/action"]')).toHaveCount(3); // 2 quick choices + composer

        await selectSubstringInLocator(localCard.locator(".board-md[data-need-body]"), "cookie-less, read-only loopback bridge");
        await expect(localCard.locator("[data-quote-prompt]")).toBeVisible();
        await localCard.locator("[data-quote-prompt] [data-quote-comment]").click();
        const qInput = localCard.locator("input.board-quote-comment-input").first();
        await qInput.fill("Verified live Hub proxy + offline fallback");
        await qInput.blur();
        await expect(localCard.locator(".board-quote-chip")).toHaveCount(1);

        let localShotB64 = "";
        if (testInfo.project.name === "desktop") {
          const buf = await ovPage.screenshot({ fullPage: false });
          localShotB64 = buf.toString("base64");
        }

        // Card 2: remote-studio -> Open in Mixtape Hub link, zero passkey form, proxied preview iframe.
        await ovPage.locator("[data-deck-next]").click();
        const remoteCard = ovPage.locator('article[data-need-card][data-need-id="need-remote-158b"]');
        await expect(remoteCard).toBeVisible();
        await expect(remoteCard.locator("[data-board-remote-hub-link]")).toBeVisible();
        const hubLink = remoteCard.locator('[data-board-remote-hub-link] a[target="_blank"]');
        await expect(hubLink).toContainText("Open in Mixtape Hub");
        await expect(hubLink).toHaveAttribute("rel", "noopener noreferrer");
        const href = await hubLink.getAttribute("href");
        expect(href).toBe(`${world.url.replace(/\/+$/, "")}/board?need=need-remote-158b`);
        await expect(remoteCard.locator('form[action="/board/action"]')).toHaveCount(0);
        await expect(remoteCard.locator("[data-board-open-thread]")).toHaveCount(0);

        const prevFrame = remoteCard.locator("iframe.board-preview-frame");
        await expect(prevFrame).toHaveAttribute(
          "src",
          "/__mixtape__/hub-board/board/preview/remote-studio/remote-chart.html",
        );
        await expect(prevFrame).toHaveAttribute("sandbox", "allow-scripts allow-forms");

        const metrics = await ovPage.evaluate(() => ({
          nonEmptyStyles: Array.from(document.querySelectorAll("[style]"))
            .map((el) => (el.getAttribute("style") || "").trim())
            .filter(Boolean),
          scrollWidth: document.documentElement.scrollWidth,
          innerWidth: window.innerWidth,
          csp: window.__ovCSPViolations || [],
        }));
        expect(metrics.nonEmptyStyles).toEqual([]);
        expect(metrics.scrollWidth).toBeLessThanOrEqual(metrics.innerWidth);
        expect(metrics.csp).toEqual([]);

        if (testInfo.project.name === "desktop") {
          const remoteBuf = await ovPage.screenshot({ fullPage: false });
          const remoteShotB64 = remoteBuf.toString("base64");
          // Compose both real live screenshots side-by-side into /tmp/t158b-proof/live-hub-embed-dark.png
          const compPage = await ovPage.context().newPage();
          await compPage.setViewportSize({ width: 1560, height: 830 });
          await compPage.setContent(`<!doctype html><html><body style="margin:0;padding:16px;background:#0F0F13;font-family:system-ui,sans-serif;color:#EDEAE4">
            <div style="display:grid;grid-template-columns:1fr 1fr;gap:16px">
              <div>
                <div style="font-size:12px;color:#A29DAA;margin:0 0 8px 2px">Local machine card (local-laptop) — Inline Quote &amp; Cite + Reply composer</div>
                <img src="data:image/png;base64,${localShotB64}" style="width:100%;display:block;border-radius:10px;border:1px solid #2B2930">
              </div>
              <div>
                <div style="font-size:12px;color:#A29DAA;margin:0 0 8px 2px">Remote machine card (remote-studio) — Proxied preview + Open in Mixtape Hub ↗</div>
                <img src="data:image/png;base64,${remoteShotB64}" style="width:100%;display:block;border-radius:10px;border:1px solid #2B2930">
              </div>
            </div>
          </body></html>`);
          await compPage.screenshot({ path: path.join(proofDir, "live-hub-embed-dark.png"), fullPage: false });
          await compPage.close();
        }

        expect(cspViolations).toEqual([]);
        expect(problems).toEqual([]);
      },
    );
  } finally {
    overlayProc.kill("SIGTERM");
  }
});
