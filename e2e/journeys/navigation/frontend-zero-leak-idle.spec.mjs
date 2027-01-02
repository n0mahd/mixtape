// T-169: Universal cross-platform frontend zero-leak, reload-storm elimination,
// Work Board DOM/iframe dehydration, CSS GPU layer diet, and mixtape:window-idle /
// __MIXTAPE_HAS_UNSAVED_STATE__ contract.
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { test, expect } from "../../lib/owner.mjs";
import { pairCode } from "../../lib/distribute.mjs";
import { machine } from "../../lib/world.mjs";

const PROOF_DIR = process.env.MIXTAPE_PROOF_DIR || "";

const PREVIEW_HTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><style>
body{margin:0;padding:12px;font-family:system-ui,sans-serif;background:#141318;color:#edeae4}
.pill{display:inline-block;padding:4px 10px;border-radius:999px;background:#3dbe7a;color:#0d0c10;font-weight:700;font-size:12px}
</style></head><body><span class="pill">Preview OK</span><p>Dehydration check</p></body></html>`;

function sha256Hex(text) {
  return crypto.createHash("sha256").update(text, "utf8").digest("hex");
}

function readClientToken(homeDir) {
  const toml = fs.readFileSync(path.join(homeDir, ".config/mixtape/client.toml"), "utf8");
  const m = toml.match(/^token\s*=\s*"([^"]+)"/m);
  if (!m) throw new Error(`missing client token in ${homeDir}`);
  return m[1];
}

async function pairMachine(owner, world, name) {
  const m = machine(world, name);
  const { code } = await pairCode(owner);
  const res = await m.mxtp("pair", world.url, code, "--machine", name);
  expect(res.code, res.out).toBe(0);
  return { machine: m, token: readClientToken(m.home) };
}

test("PJAX hover/click prefetch, consumed-entry eviction, and mixtape:window-idle pause/resume", async ({ owner }) => {
  const gets = { "/hooks": 0, "/memory": 0, "/instructions": 0, "/ui/events": 0 };
  owner.on("request", (req) => {
    if (req.method() !== "GET") return;
    const p = new URL(req.url()).pathname;
    if (p in gets) gets[p]++;
  });

  await owner.goto("/skills");
  await expect(owner.locator("#main h1")).toHaveText(/Skills/i);
  await owner.evaluate(() => { window.__pjaxAlive = "yes"; });

  // No eager startup warmup.
  await owner.waitForTimeout(500);
  expect(gets["/hooks"]).toBe(0);
  expect(gets["/memory"]).toBe(0);
  expect(gets["/instructions"]).toBe(0);

  // Wait for deferred /ui/events SSE connection.
  await expect.poll(() => gets["/ui/events"], { timeout: 5000 }).toBeGreaterThanOrEqual(1);

  // 60ms hover prefetch warms /hooks; click issues 0 extra GETs and consumes entry.
  await owner.locator('#nav-rail a[href="/hooks"]').first().hover();
  await expect.poll(() => gets["/hooks"], { timeout: 3000 }).toBe(1);
  await owner.locator('#nav-rail a[href="/hooks"]').first().click();
  await expect(owner).toHaveURL(/\/hooks$/);
  expect(await owner.evaluate(() => window.__pjaxAlive)).toBe("yes");
  expect(gets["/hooks"]).toBe(1);

  // Hover /memory to cache it, then enter window-idle -> cache must drop & data-window-idle="1" set.
  await owner.locator('#nav-rail a[href="/memory"]').first().hover();
  await expect.poll(() => gets["/memory"], { timeout: 3000 }).toBe(1);

  const sseBeforeIdle = gets["/ui/events"];
  await owner.evaluate(() => {
    window.dispatchEvent(new CustomEvent("mixtape:window-idle", { detail: { idle: true } }));
  });
  await expect(owner.locator("html")).toHaveAttribute("data-window-idle", "1");

  // Verify animations are paused while idle.
  const animState = await owner.evaluate(() => {
    const el = document.createElement("div");
    el.style.animation = "board-pulse 2s infinite";
    document.body.appendChild(el);
    const s = window.getComputedStyle(el).animationPlayState;
    el.remove();
    return s;
  });
  expect(animState).toBe("paused");

  // Wake window -> data-window-idle cleared and /ui/events reconnects immediately.
  await owner.evaluate(() => {
    window.dispatchEvent(new CustomEvent("mixtape:window-idle", { detail: { idle: false } }));
  });
  await expect(owner.locator("html")).not.toHaveAttribute("data-window-idle", "1");
  await expect.poll(() => gets["/ui/events"], { timeout: 5000 }).toBeGreaterThan(sseBeforeIdle);

  // Clicking /memory now must fetch fresh because idle dropped the PJAX cache.
  await owner.locator('#nav-rail a[href="/memory"]').first().click();
  await expect(owner).toHaveURL(/\/memory$/);
  expect(gets["/memory"]).toBeGreaterThanOrEqual(2);
});

test("topic=board SSE never reloads non-Board pages and refreshes Overview in place", async ({ owner, world }) => {
  const paired = await pairMachine(owner, world, "t169-sse-box");
  const nowSec = Math.floor(Date.now() / 1000);
  const updatedAt = new Date(Date.now() - 120_000).toISOString();

  await owner.goto("/skills");
  await expect(owner.locator("#main h1")).toHaveText(/Skills/i);
  await owner.evaluate(() => { window.__stayAliveSkills = "yes"; });
  // Wait for deferred SSE to connect.
  await owner.waitForTimeout(1300);

  // Upload a Board report -> triggers /ui/events topic="board".
  const rep1 = await owner.request.post("/api/board/report", {
    headers: {
      Authorization: `Bearer ${paired.token}`,
      "Content-Type": "application/json",
    },
    data: {
      schema_version: 1,
      machine_id: "t169-sse-box",
      machine_name: "t169-sse-box",
      collected_at: nowSec,
      remote_actions_enabled: true,
      projects: [{ project_id: "p1", title: "Mixtape", repo_name: "mixtape", has_board_md: true }],
      threads: [],
      waiting_on_you: [
        {
          id: "need-sse-1",
          machine_id: "t169-sse-box",
          machine_name: "t169-sse-box",
          project_title: "Mixtape",
          thread_id: "thr-sse-1",
          kind: "assistant_question",
          headline: "First SSE board question",
          context_snippet: "Should we ship?",
          can_reply_via_cli: true,
          previews: [],
          updated_at: updatedAt,
          source_priority: 10,
        },
      ],
    },
  });
  expect(rep1.status(), await rep1.text()).toBe(200);

  // Wait > 800ms to ensure no reload happens on /skills.
  await owner.waitForTimeout(800);
  expect(await owner.evaluate(() => window.__stayAliveSkills)).toBe("yes");

  // Navigate to Home (/) and verify topic=board updates the Overview banner in place without reload.
  await owner.goto("/");
  await expect(owner.locator("[data-board-overview-banner]")).toContainText("First SSE board question");
  await owner.evaluate(() => { window.__homeAlive = "yes"; });
  await owner.waitForTimeout(1300);

  const rep2 = await owner.request.post("/api/board/report", {
    headers: {
      Authorization: `Bearer ${paired.token}`,
      "Content-Type": "application/json",
    },
    data: {
      schema_version: 1,
      machine_id: "t169-sse-box",
      machine_name: "t169-sse-box",
      collected_at: nowSec + 5,
      remote_actions_enabled: true,
      projects: [{ project_id: "p1", title: "Mixtape", repo_name: "mixtape", has_board_md: true }],
      threads: [],
      waiting_on_you: [
        {
          id: "need-sse-2",
          machine_id: "t169-sse-box",
          machine_name: "t169-sse-box",
          project_title: "Mixtape",
          thread_id: "thr-sse-2",
          kind: "assistant_question",
          headline: "Second SSE board question",
          context_snippet: "Updated live!",
          can_reply_via_cli: true,
          previews: [],
          updated_at: updatedAt,
          source_priority: 10,
        },
      ],
    },
  });
  expect(rep2.status(), await rep2.text()).toBe(200);

  await expect(owner.locator("[data-board-overview-banner]")).toContainText("Second SSE board question", { timeout: 6000 });
  expect(await owner.evaluate(() => window.__homeAlive)).toBe("yes");
});

test("topic=update_status SSE updates #rail-update in place without reloading Home", async ({ owner }) => {
  let sseGets = 0;
  let updateStatusFetches = 0;
  let settingsGets = 0;
  let skillsGets = 0;
  let releaseUpdateTick;
  const updateTickGate = new Promise((resolve) => { releaseUpdateTick = resolve; });
  owner.on("request", (req) => {
    try {
      if (req.method() !== "GET") return;
      const p = new URL(req.url()).pathname;
      if (p === "/updates/status") updateStatusFetches++;
      else if (p === "/settings") settingsGets++;
      else if (p === "/skills") skillsGets++;
    } catch {}
  });

  // Intercept /ui/events so the first connect adopts gen=900001 during the initial
  // settle window and the reconnect (2s later, past the 1500ms load settle guard)
  // delivers a live topic="update_status" tick (gen=900002).
  await owner.route("**/ui/events", async (route) => {
    const req = route.request();
    if (req.method() === "HEAD") {
      return route.fulfill({ status: 200, body: "" });
    }
    sseGets++;
    if (sseGets === 1) {
      return route.fulfill({
        status: 200,
        headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-store" },
        body: 'event: state\ndata: {"gen":900001}\n\n',
      });
    }
    if (sseGets === 2) {
      await updateTickGate;
      return route.fulfill({
        status: 200,
        headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-store" },
        body: 'event: state\ndata: {"gen":900002,"topic":"update_status"}\n\n',
      });
    }
    return route.continue();
  });

  await owner.goto("/");
  await owner.evaluate(() => { window.__homeUpdateAlive = "yes"; });
  await expect.poll(() => sseGets, { timeout: 5000 }).toBeGreaterThanOrEqual(1);

  // On desktop (visible rail), warm PJAX prefetch cache for /settings (must be evicted)
  // and /skills (must stay warm).
  const settingsLink = owner.locator('#nav-rail a[href="/settings"]').first();
  const skillsLink = owner.locator('#nav-rail a[href="/skills"]').first();
  const canHoverRail = await settingsLink.isVisible();
  if (canHoverRail) {
    await settingsLink.hover();
    await expect.poll(() => settingsGets, { timeout: 5000 }).toBe(1);
    await skillsLink.hover();
    await expect.poll(() => skillsGets, { timeout: 5000 }).toBe(1);
  }

  // Release the post-settle update_status tick and verify in-place refresh without reload.
  releaseUpdateTick();
  await expect.poll(() => sseGets, { timeout: 8000 }).toBeGreaterThanOrEqual(2);
  await expect.poll(() => updateStatusFetches, { timeout: 5000 }).toBeGreaterThanOrEqual(2);
  // Wait past mixtape.js's 250ms reload debounce to prove zero full-page reload occurred.
  await owner.waitForTimeout(600);
  expect(await owner.evaluate(() => window.__homeUpdateAlive)).toBe("yes");

  if (canHoverRail) {
    // /skills should still be warm in PJAX cache, while /settings was selectively evicted.
    await skillsLink.click();
    await expect(owner).toHaveURL(/\/skills$/);
    expect(skillsGets).toBe(1);
    await settingsLink.click();
    await expect(owner).toHaveURL(/\/settings$/);
    expect(settingsGets).toBe(2);
    expect(await owner.evaluate(() => window.__homeUpdateAlive)).toBe("yes");
  }
});

test("Work Board iframe dehydration, unsaved-state contract, <time data-ts-unix>, and visual proof", async ({ owner, world }) => {
  if (PROOF_DIR) fs.mkdirSync(PROOF_DIR, { recursive: true });
  const snap = async (name) => {
    if (PROOF_DIR) {
      await owner.screenshot({ path: path.join(PROOF_DIR, name) });
    }
  };

  const paired = await pairMachine(owner, world, "t169-board-box");
  const nowSec = Math.floor(Date.now() / 1000);
  const updatedAt = new Date(Date.now() - 120_000).toISOString();
  const completedAt = new Date(Date.now() - 3600_000).toISOString();
  const lockExpires = new Date(Date.now() + 900_000).toISOString();

  // Upload preview HTML asset for the 3 Need cards.
  const prevHash = sha256Hex(PREVIEW_HTML);
  const prevBytes = Buffer.byteLength(PREVIEW_HTML, "utf8");
  const prevRes = await owner.request.put("/api/board/previews/att_demo_preview.html", {
    headers: {
      Authorization: `Bearer ${paired.token}`,
      "Content-Type": "text/html; charset=utf-8",
    },
    data: PREVIEW_HTML,
  });
  expect(prevRes.status(), await prevRes.text()).toBe(200);

  const previewRef = (title) => ({
    attachment_id: "att_demo_preview",
    kind: "html_render",
    title,
    mime_type: "text/html",
    height: 220,
    sha256: prevHash,
    size_bytes: prevBytes,
  });

  const repRes = await owner.request.post("/api/board/report", {
    headers: {
      Authorization: `Bearer ${paired.token}`,
      "Content-Type": "application/json",
    },
    data: {
      schema_version: 1,
      machine_id: "t169-board-box",
      machine_name: "t169-board-box",
      collected_at: nowSec,
      remote_actions_enabled: true,
      projects: [{ project_id: "p-main", title: "Mixtape", repo_name: "mixtape", has_board_md: true }],
      active_locks: [
        {
          project_id: "p-main",
          resource: "mac-ci",
          owner: "worker-mac",
          task_id: "T-169",
          task_title: "Signing release build",
          expires_at: lockExpires,
        },
      ],
      agent_notes: [
        {
          project_id: "p-main",
          kind: "announce",
          author: "coordinator",
          topic: "Verification",
          message: "All frontend leak checks green.",
          created_at: updatedAt,
        },
      ],
      threads: [
        {
          thread_id: "thr-1",
          project_id: "p-main",
          title: "Frontend zero-leak pass",
          status: "active",
          updated_at: updatedAt,
          subagent_counts: { running: 1, completed: 0, failed: 0, total: 1 },
          pull_requests: [],
          blockers: [],
          previews: [],
        },
        {
          thread_id: "thr-2",
          project_id: "p-main",
          title: "Second review card",
          status: "waiting_on_you",
          updated_at: updatedAt,
          subagent_counts: { running: 0, completed: 0, failed: 0, total: 0 },
          pull_requests: [],
          blockers: [],
          previews: [],
        },
        {
          thread_id: "thr-3",
          project_id: "p-main",
          title: "Third review card",
          status: "waiting_on_you",
          updated_at: updatedAt,
          subagent_counts: { running: 0, completed: 0, failed: 0, total: 0 },
          pull_requests: [],
          blockers: [],
          previews: [],
        },
      ],
      waiting_on_you: [
        {
          id: "need-1",
          machine_id: "t169-board-box",
          machine_name: "t169-board-box",
          project_title: "Mixtape",
          thread_id: "thr-1",
          kind: "assistant_question",
          headline: "Card 1: Approve preview layout?",
          context_snippet: "Check the embedded preview below.",
          can_reply_via_cli: true,
          previews: [previewRef("Preview 1")],
          updated_at: updatedAt,
          source_priority: 10,
        },
        {
          id: "need-2",
          machine_id: "t169-board-box",
          machine_name: "t169-board-box",
          project_title: "Mixtape",
          thread_id: "thr-2",
          kind: "assistant_question",
          headline: "Card 2: Confirm cache budget?",
          context_snippet: "PREFETCH_MAX = 4.",
          can_reply_via_cli: true,
          previews: [previewRef("Preview 2")],
          updated_at: updatedAt,
          source_priority: 20,
        },
        {
          id: "need-3",
          machine_id: "t169-board-box",
          machine_name: "t169-board-box",
          project_title: "Mixtape",
          thread_id: "thr-3",
          kind: "assistant_question",
          headline: "Card 3: Ship idle contract?",
          context_snippet: "Window idle pauses timers and SSE.",
          can_reply_via_cli: true,
          previews: [previewRef("Preview 3")],
          updated_at: updatedAt,
          source_priority: 30,
        },
      ],
      recent_done: [
        {
          id: "done-1",
          project_id: "p-main",
          title: "Stage 1 Zero-Leak Audit",
          notes: "All checks passed · Live",
          completed_at: completedAt,
        },
      ],
    },
  });
  expect(repRes.status(), await repRes.text()).toBe(200);

  await owner.setViewportSize({ width: 1280, height: 840 });
  await owner.goto("/board?machine=t169-board-box");
  await expect(owner.locator('[data-need-card][data-need-id="need-1"]')).toBeVisible();

  // 1. Verify <time data-ts-unix> is rendered.
  expect(await owner.locator("time[data-ts-unix]").count()).toBeGreaterThanOrEqual(3);

  // 2. Verify __MIXTAPE_HAS_UNSAVED_STATE__ contract.
  expect(await owner.evaluate(() => window.__MIXTAPE_HAS_UNSAVED_STATE__())).toBe(false);
  await owner.evaluate(() => document.documentElement.setAttribute("data-saving", ""));
  expect(await owner.evaluate(() => window.__MIXTAPE_HAS_UNSAVED_STATE__())).toBe(true);
  await owner.evaluate(() => document.documentElement.removeAttribute("data-saving"));
  expect(await owner.evaluate(() => window.__MIXTAPE_HAS_UNSAVED_STATE__())).toBe(false);

  // Type a draft on Card 1 -> unsaved state becomes true; clearing it returns false (non-sticky).
  const card1Ta = owner.locator('[data-need-card][data-need-id="need-1"] textarea.board-reply-input');
  await card1Ta.fill("Temporary unsaved draft");
  expect(await owner.evaluate(() => window.__MIXTAPE_HAS_UNSAVED_STATE__())).toBe(true);
  await card1Ta.fill("");
  expect(await owner.evaluate(() => window.__MIXTAPE_HAS_UNSAVED_STATE__())).toBe(false);

  // Type a draft on Card 1 -> unsaved state becomes true across dehydration.
  await card1Ta.fill("Keep this draft safe across dehydration");
  expect(await owner.evaluate(() => window.__MIXTAPE_HAS_UNSAVED_STATE__())).toBe(true);

  // 3. Step to Card 2 -> Card 3: Card 1 must dehydrate (data-need-lazy="1", 0 iframes) while draft stays preserved!
  await owner.locator("[data-deck-next]").click();
  await expect(owner.locator('[data-need-card][data-need-id="need-2"]')).toBeVisible();
  await owner.locator("[data-deck-next]").click();
  await expect(owner.locator('[data-need-card][data-need-id="need-3"]')).toBeVisible();

  const card1State = await owner.evaluate(() => {
    const c = document.querySelector('[data-need-card][data-need-id="need-1"]');
    return {
      lazy: c ? c.hasAttribute("data-need-lazy") : false,
      iframes: c ? c.querySelectorAll("iframe").length : -1,
      hasUnsaved: window.__MIXTAPE_HAS_UNSAVED_STATE__(),
    };
  });
  expect(card1State.lazy, "hidden non-neighbor Need card must be dehydrated").toBe(true);
  expect(card1State.iframes, "dehydrated Need card must unload its iframes").toBe(0);
  expect(card1State.hasUnsaved, "unsaved draft must stay tracked while card is dehydrated").toBe(true);

  // Navigate back to Card 1 -> rehydrates and restores the draft!
  await owner.locator("[data-deck-prev]").click();
  await owner.locator("[data-deck-prev]").click();
  await expect(owner.locator('[data-need-card][data-need-id="need-1"] textarea.board-reply-input')).toHaveValue("Keep this draft safe across dehydration");

  // Clear draft for clean screenshots.
  await owner.locator('[data-need-card][data-need-id="need-1"] textarea.board-reply-input').fill("");

  // 4. Visual proof screenshots (opt-in via MIXTAPE_PROOF_DIR) + Activity drawer checks.
  await owner.evaluate(() => { document.documentElement.setAttribute("data-theme", "dark"); });
  await owner.waitForTimeout(150);
  await snap("board-dark.png");

  // Closed Activity drawer check: content-visibility: hidden.
  const closedCV = await owner.evaluate(() => {
    const d = document.querySelector("[data-activity-drawer]");
    return d ? window.getComputedStyle(d).contentVisibility : "";
  });
  expect(closedCV).toBe("hidden");
  await snap("board-activity-closed.png");

  // Open Activity drawer -> visible + screenshot.
  await owner.locator("[data-activity-trigger]").click();
  await expect(owner.locator("[data-activity-drawer]")).toHaveClass(/open/);
  await owner.waitForTimeout(250);
  await snap("board-activity-open.png");
  await owner.locator("[data-activity-close]").click();
  await expect(owner.locator("[data-activity-drawer]")).not.toHaveClass(/open/);

  // Light theme Work Board.
  await owner.evaluate(() => { document.documentElement.setAttribute("data-theme", "light"); });
  await owner.waitForTimeout(150);
  await snap("board-light.png");

  // Home & Agents screenshots.
  await owner.goto("/");
  await owner.evaluate(() => { document.documentElement.setAttribute("data-theme", "dark"); });
  await owner.waitForTimeout(150);
  await snap("home.png");

  await owner.goto("/agents");
  await owner.evaluate(() => { document.documentElement.setAttribute("data-theme", "dark"); });
  await owner.waitForTimeout(150);
  await snap("agents.png");
});
