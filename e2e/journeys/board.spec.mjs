// Live Work Board (/board & / Needs-you banner):
// Exercises calm state, multi-machine paired report ingest + sandboxed html_render preview
// upload, / Needs-you banner & nav badge, stacked Needs you deck (< > & Show all),
// full-size sandboxed Lightbox, read-only remote-actions hint vs opted-in inline reply
// queueing, Merged — awaiting deploy (Merged != Done) vs collapsible Done (recent),
// and captures 4 real visual proof PNGs (Desktop/Phone × Light/Dark) with zero overflow.

import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { test, expect, withContext, watchConsole } from "../lib/owner.mjs";
import { devices } from "@playwright/test";
import { noSideScroll } from "../lib/day.mjs";
import { gotoPage, pairCode } from "../lib/distribute.mjs";
import { machine } from "../lib/world.mjs";

const REPO_ROOT = path.resolve(import.meta.dirname, "../..");
const EVIDENCE_DIR = path.join(REPO_ROOT, "target", "verify", "board-proof");

const SAMPLE_HTML_PREVIEW = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<style>
  * { box-sizing: border-box; }
  body { margin: 0; padding: 14px 16px; font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; background: #141318; color: #EDEAE4; }
  .grid { display: grid; grid-template-columns: 1.2fr 1fr; gap: 14px; align-items: center; }
  .label { font-size: 11px; color: #A29DAA; display: flex; justify-content: space-between; margin-bottom: 8px; }
  .ok { color: #6CDCA0; font-weight: 700; }
  .bars { display: flex; align-items: flex-end; gap: 6px; height: 92px; padding-top: 8px; }
  .bar { flex: 1; border-radius: 4px 4px 1px 1px; }
  .old { background: #FFB800; opacity: 0.72; }
  .new { background: #3DBE7A; }
  .stats { display: flex; flex-direction: column; gap: 8px; border-left: 1px solid #2B2930; padding-left: 14px; font-size: 12px; }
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

test("Live Work Board: calm state, multi-machine sync, sandboxed preview & lightbox, replies, Merged != Done, and visual proof", async ({
  owner,
  browser,
  world,
}, testInfo) => {
  fs.mkdirSync(EVIDENCE_DIR, { recursive: true });

  // 1. Calm state: / has no Needs-you banner, /board shows calm banner, nav badge hidden.
  await gotoPage(owner, "/");
  await expect(owner.locator("[data-board-overview-banner]")).toHaveCount(0);
  await expect(owner.locator('#nav-rail a[href="/board"] .nav-badge')).toHaveCount(0);

  await gotoPage(owner, "/board");
  await expect(owner.locator("[data-board-calm]")).toBeVisible();
  await expect(owner.locator("[data-board-calm]")).toContainText("All clear");
  await noSideScroll(owner);

  // 2. Pair machines (studio-mac with remote replies ON, build-box read-only, edge-node reports later over SSE).
  const studio = await pairMachine(owner, world, "studio-mac");
  const builder = await pairMachine(owner, world, "build-box");
  const edge = await pairMachine(owner, world, "edge-node");

  const now = Math.floor(Date.now() / 1000);
  const previewHash = sha256Hex(SAMPLE_HTML_PREVIEW);

  const studioReport = {
    schema_version: 1,
    machine_id: "studio-mac",
    machine_name: "studio-mac",
    collected_at: now,
    remote_actions_enabled: true,
    projects: [
      { project_id: "p-mixtape", title: "mixtape", repo_name: "mixtape", has_board_md: true },
      { project_id: "p-docs", title: "docs-site", repo_name: "docs-site", has_board_md: true },
    ],
    threads: [],
    waiting_on_you: [
      {
        id: "need-preview-1",
        machine_id: "studio-mac",
        machine_name: "studio-mac",
        project_title: "mixtape",
        thread_id: "thread-board-01",
        headline: "Ship Live Work Board Phase 2A and enable WAL sync?",
        context_snippet: "Desktop & mobile screenshots passed with strict sandbox CSP.",
        kind: "assistant_question",
        choices: ["Ship it", "Hold for review"],
        can_reply_via_cli: true,
        previews: [
          {
            attachment_id: "att_wal_latency",
            kind: "html_render",
            title: "WAL sync latency (before vs. after)",
            mime_type: "text/html",
            height: 220,
            sha256: previewHash,
            size_bytes: Buffer.byteLength(SAMPLE_HTML_PREVIEW, "utf8"),
          },
        ],
        updated_at: "2m ago",
        source_priority: 20,
      },
      {
        id: "need-approval-2",
        machine_id: "studio-mac",
        machine_name: "studio-mac",
        project_title: "docs-site",
        thread_id: "thread-docs-02",
        headline: "Approve production deploy credentials check",
        context_snippet: "Requires local confirmation inside T3 Code.",
        kind: "approval_request",
        choices: [],
        can_reply_via_cli: false,
        previews: [],
        updated_at: "5m ago",
        source_priority: 10,
      },
    ],
    workstreams: [
      {
        id: "T-109d",
        project_id: "p-mixtape",
        title: "Multi-machine Hub /board & WAL daemon sync",
        phase: "working",
        branch: "feat/work-board-hub-and-sync",
        pr_number: 143,
        pr_url: "https://github.com/n0mahd/mixtape/pull/143",
        verification: "Playwright E2E + 4 PNGs",
        notes: "Active implementation with zero-pill expandable rows.",
      },
      {
        id: "T-108c",
        project_id: "p-mixtape",
        title: "Universal subagent outside-import parity",
        phase: "ready_for_review",
        branch: "feat/subagents-import",
        pr_number: 142,
        pr_url: "https://github.com/n0mahd/mixtape/pull/142",
        review_status: "Ready for review",
      },
      {
        id: "T-109c",
        project_id: "p-mixtape",
        title: "T3 Code Home Tab UI in overlay",
        phase: "merged_awaiting_deploy",
        pr_number: 141,
        pr_url: "https://github.com/n0mahd/mixtape/pull/141",
        notes: "Merged to main; awaiting live rollout.",
      },
    ],
    recent_done: [
      {
        id: "T-109a",
        project_id: "p-mixtape",
        title: "Core BoardStore port & secret redaction",
        pr_or_commit: "#135",
        pr_url: "https://github.com/n0mahd/mixtape/pull/135",
        completed_at: "1h ago",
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
        id: "need-ro-3",
        machine_id: "build-box",
        machine_name: "build-box",
        project_title: "mixtape",
        thread_id: "thread-build-03",
        headline: "Should release workflow publish musl tarballs?",
        context_snippet: "Read-only machine — remote replies not enabled yet.",
        kind: "assistant_question",
        choices: ["Yes", "Skip"],
        can_reply_via_cli: true,
        previews: [],
        updated_at: "4m ago",
        source_priority: 30,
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

  const putPrev = await owner.request.put("/api/board/previews/att_wal_latency.html", {
    headers: {
      Authorization: `Bearer ${studio.token}`,
      "Content-Type": "application/octet-stream",
    },
    data: Buffer.from(SAMPLE_HTML_PREVIEW, "utf8"),
  });
  expect(putPrev.status()).toBe(200);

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

  // 4. Verify `/` Overview banner and left-rail nav badge appear with count 3.
  await gotoPage(owner, "/");
  const banner = owner.locator("[data-board-overview-banner]");
  await expect(banner).toBeVisible();
  await expect(banner).toContainText("3 items need you");
  await expect(owner.locator('#nav-rail a[href="/board"] .nav-badge')).toHaveText("3");

  // Capture overview banner proof too.
  await owner.setViewportSize({ width: 1280, height: 800 });
  await owner.screenshot({ path: path.join(EVIDENCE_DIR, "overview-banner-desktop-light.png"), fullPage: true });

  // 5. Navigate to `/board` via the Overview banner link.
  await banner.getByRole("link", { name: "Open board" }).click();
  await expect(owner).toHaveURL(/\/board$/);

  // Stacked deck shows 1 of 3 initially.
  await expect(owner.locator("[data-deck-heading]")).toHaveText("Needs you · 1 of 3");
  await expect(owner.locator("[data-need-card]:not(.hidden-in-stack)")).toHaveCount(1);

  // Advance to card 2 (which has the sandboxed html_render preview!) and test Lightbox.
  await owner.locator("[data-deck-next]").click();
  await expect(owner.locator("[data-deck-heading]")).toHaveText("Needs you · 2 of 3");
  const iframe = owner.locator('iframe.board-preview-frame[src="/board/preview/studio-mac/att_wal_latency.html"]');
  await expect(iframe).toBeVisible();
  await expect(iframe).toHaveAttribute("sandbox", "allow-scripts allow-forms");

  await owner.locator("[data-open-lightbox]").first().click();
  const lightbox = owner.locator("#board-lightbox");
  await expect(lightbox).toBeVisible();
  await expect(lightbox.locator("iframe.board-lb-iframe")).toHaveAttribute("sandbox", "allow-scripts allow-forms");
  await lightbox.locator("[data-close-lightbox]").click();
  await expect(lightbox).toBeHidden();

  // Spread all 3 cards: verify read-only machine shows plain-English CLI hint (never a dead button).
  await owner.locator("[data-deck-spread]").click();
  await expect(owner.locator("[data-need-card]:not(.hidden-in-stack)")).toHaveCount(3);
  await expect(owner.locator(".board-consent-hint")).toContainText("Enable remote replies on build-box");
  await expect(owner.locator(".board-consent-hint")).toContainText("mxtp board remote-actions enable");

  // Verify Merged — awaiting deploy is separate from collapsible Done (recent).
  await expect(owner.locator('[data-ws-group="merged"]')).toContainText("Merged — awaiting deploy");
  await expect(owner.locator('[data-ws-group="merged"]')).toContainText("T3 Code Home Tab UI in overlay");
  const doneFold = owner.locator("details[data-ws-done]");
  await expect(doneFold).toBeVisible();
  await expect(doneFold).not.toHaveAttribute("open", "");
  await doneFold.locator("summary").click();
  await expect(doneFold).toContainText("Core BoardStore port");

  // Verify board.js uses zero innerHTML reads or writes.
  const boardJsSource = fs.readFileSync(
    path.join(REPO_ROOT, "crates/mixtape-web/static/board.js"),
    "utf8",
  );
  expect(boardJsSource).not.toContain("innerHTML");

  // 5b. Verify real ui_events SSE refresh:
  //   - Never detaches or reloads an already-mounted preview <iframe>
  //   - Preserves a blurred non-empty reply draft keyed by data-need-id
  //   - Refreshes .board-filters when a new machine reports
  //   - Defers refresh while focused inside a reply input and runs smoothly on blur
  const replyCard = owner.locator('[data-need-id="need-preview-1"]');
  const replyInput = replyCard.locator('input[type="text"][name="message"]');
  const previewSelector = 'iframe.board-preview-frame[data-preview-src="/board/preview/studio-mac/att_wal_latency.html"]';

  // Wait briefly for the initial iframe load and mixtape.js's 1s deferred EventSource(/ui/events) connect.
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

  // Type a non-empty reply draft and blur the input before triggering an SSE update.
  await replyInput.fill("Draft reply before SSE");
  await replyInput.blur();

  // Submit edge-node's first board report to trigger a real ui_events SSE tick while staying on /board.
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

  // Confirm the real SSE refresh patched workstreams AND .board-filters in place.
  await expect(owner.locator("#board-workstreams-section")).toContainText("Updated via SSE tick");
  await expect(owner.locator(".board-filters")).toContainText("edge-node");
  await expect(owner.locator(".board-filters")).toContainText("edge-service");

  // Confirm mounted preview iframe NEVER reloaded and kept exact DOM identity & contentWindow,
  // AND the blurred non-empty reply draft survived intact!
  const sseState = await owner.evaluate((sel) => {
    const el = document.querySelector(sel);
    return {
      loads: window.__boardIframeLoads,
      sameElement: el === window.__boardTestIframe,
      sameWindow: !!el && el.contentWindow === window.__boardTestWin,
    };
  }, previewSelector);
  expect(sseState.loads, "mounted preview iframe must not reload on SSE tick").toBe(0);
  expect(sseState.sameElement, "mounted preview iframe element identity must stay intact").toBe(true);
  expect(sseState.sameWindow, "mounted preview iframe contentWindow must stay intact").toBe(true);
  await expect(replyInput).toHaveValue("Draft reply before SSE");

  // Confirm an SSE tick arriving while focused inside a reply input is queued (not dropped)
  // and applies smoothly right after blur without reloading the iframe or losing the draft.
  await replyInput.focus();
  edgeReport.collected_at += 5;
  edgeReport.workstreams[0].title = "Updated after reply blur";
  const rEdge2 = await owner.request.post("/api/board/report", {
    headers: { Authorization: `Bearer ${edge.token}` },
    data: edgeReport,
  });
  expect(rEdge2.status()).toBe(200);
  await owner.waitForTimeout(400);
  await expect(owner.locator("#board-workstreams-section")).not.toContainText("Updated after reply blur");
  await replyInput.blur();
  await expect(owner.locator("#board-workstreams-section")).toContainText("Updated after reply blur");
  await expect(replyInput).toHaveValue("Draft reply before SSE");
  const loadsAfterBlur = await owner.evaluate(() => window.__boardIframeLoads);
  expect(loadsAfterBlur, "iframe must still have 0 reloads after blur-flushed SSE refresh").toBe(0);

  // 6. Queue an inline reply on studio-mac and verify machine claims it on next report.
  await replyInput.fill("Proceed with release");
  await replyCard.getByRole("button", { name: "Send" }).click();
  await expect(owner.locator("[data-board-toast]")).toContainText("Queued action for studio-mac");

  studioReport.collected_at += 10;
  const claimRes = await owner.request.post("/api/board/report", {
    headers: { Authorization: `Bearer ${studio.token}` },
    data: studioReport,
  });
  expect(claimRes.status()).toBe(200);
  const claimJson = await claimRes.json();
  expect(claimJson.actions.length).toBe(1);
  expect(claimJson.actions[0].action.message).toBe("Proceed with release");

  // 7. Capture 4 mandatory visual proof PNGs: Desktop (1280x800) & Phone (390x844) × Light & Dark!
  // Re-stack deck with card 2 (preview card) active so screenshots showcase the Tactile Studio
  // stacked deck + sandboxed html_render preview + workstreams + machines!
  const prevDesktopSize = owner.viewportSize();
  await owner.setViewportSize({ width: 1280, height: 800 });
  try {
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
        for (const [label, page] of [
          ["desktop", owner],
          ["phone", phonePage],
        ]) {
          for (const scheme of ["light", "dark"]) {
            await page.emulateMedia({ colorScheme: scheme });
            await page.goto("/board");
            await page.evaluate(() => document.fonts.ready);
            // Move to the card with the embedded HTML Render preview so visual proof shows it clearly.
            const next = page.locator("[data-deck-next]");
            if (await next.isVisible()) await next.click();
            await page.waitForTimeout(200);
            const file = path.join(EVIDENCE_DIR, `board-${label}-${scheme}.png`);
            await page.screenshot({ path: file, fullPage: true });
            await testInfo.attach(`board ${label} ${scheme}`, { path: file, contentType: "image/png" });
            const overflow = await page.evaluate(
              () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
            );
            expect(overflow, `board ${label} ${scheme}: horizontal overflow`).toBeLessThanOrEqual(0);
          }
          await page.emulateMedia({ colorScheme: null });
        }
        expect(phoneProblems, "no console errors on the phone").toEqual([]);
      },
    );
  } finally {
    if (prevDesktopSize) await owner.setViewportSize(prevDesktopSize);
  }
});
