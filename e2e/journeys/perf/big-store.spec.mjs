// Performance with a big store (~300 skills, ~300 memory notes, 5 projects): time to
// first render and load of every screen, Save → commit, Send (start → finish) and
// `mxtp run` on a paired machine. Results go to <run>/perf.json and are compared with
// e2e/perf-baseline.json: a number fails only when it is over twice its baseline AND over
// an absolute floor, so noise on a fast machine can't fail it. Re-record the baseline with
// MIXTAPE_PERF_RECORD=1 after an intended change, and say why in the commit.

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { RUN_DIR, git, hubCli, machine } from "../../lib/world.mjs";
import { SCREENS, mxtpAsync, bigStore, pairCodeFrom } from "../../lib/screens.mjs";
import { agentsOnHub } from "../../lib/library.mjs";

// Three agents on the hub, as an owner has: every skill row gets its switches and drawer.
const seed = bigStore({ skills: 300, notes: 300, projects: 5 });
test.use({ worldOptions: { purpose: "perf", seedWith: (world) => { seed(world); agentsOnHub(world, ".claude", ".codex", ".pi/agent"); } } });
// Sync paused (decision 0108), so Save is timed alone and Send update on its own.
test.use({ sync: false });

const BASELINE = path.join(import.meta.dirname, "../../perf-baseline.json");
// Absolute regression floors (ms): a timing fails when it exceeds BOTH 2x its
// baseline AND its absolute floor, catching real regressions while tolerating
// minor host jitter.
const FLOOR = { fcp: 500, load: 600, save: 1500, send: 2500, mxtp_run: 2500 };

// Structural payload & DOM budgets for the big store (300 skills, 300 notes,
// 5 projects, 3 agents on hub). Default applies to normal/detail/form pages;
// bulk 300-row list routes get explicit ceilings grounded in baseline telemetry.
const DEFAULT_BUDGET = { maxHtmlKB: 128, maxNodes: 1500 };
const SCREEN_BUDGETS = {
  "/skills": { maxHtmlKB: 850, maxSentKB: 80, maxNodes: 9500 },
  "/memory": { maxHtmlKB: 450, maxNodes: 5500 },
  "/memory?select=1": { maxHtmlKB: 500, maxNodes: 6000 },
};

// Interactive feel budgets (ms) on the 300-skill store:
// - drawerOpenMs: clicking a collapsed <details> row summary to open its drawer.
// - liveFilterMs: typing in /skills form[data-live] input[name="q"] (includes
//   the intentional 200ms debounce + GET + DOM swap).
// - clientFilterMs: synchronous [data-filter-list] input pass on /hooks.
const INTERACTION_BUDGET = { drawerOpenMs: 400, liveFilterMs: 1500, clientFilterMs: 100 };

// Pages share one read of the store for 3 s; wait it out so each page reads the store.
const CACHE_MS = 3100;

/** Merges this project's numbers into a JSON file shared by both projects. */
function merge(file, project, numbers) {
  const all = fs.existsSync(file) ? JSON.parse(fs.readFileSync(file, "utf8")) : {};
  all[project] = numbers;
  fs.writeFileSync(file, JSON.stringify(all, null, 2) + "\n");
}

test("a big store stays quick to read, save, send and apply", async ({ owner, world }, info) => {
  test.setTimeout(240000);
  const project = info.project.name;
  const numbers = { store: { bulkSkills: 300, bulkNotes: 300, projects: 5 }, screens: {}, interactions: {} };

  // Every screen, cold: Navigation Timing, first contentful paint, HTML KB, and DOM nodes.
  for (const screen of SCREENS) {
    await owner.waitForTimeout(CACHE_MS);
    const res = await owner.goto(screen.path);
    expect(res.status(), screen.path).toBe(200);
    await owner.waitForLoadState("load");
    const m = await owner.evaluate(() => {
      const n = performance.getEntriesByType("navigation")[0];
      const fcp = performance.getEntriesByName("first-contentful-paint")[0];
      const ms = (v) => Math.round(v);
      const decoded = n.decodedBodySize || new TextEncoder().encode(document.documentElement.outerHTML).length;
      return {
        ttfb: ms(n.responseStart),
        fcp: ms(fcp ? fcp.startTime : n.domContentLoadedEventEnd),
        load: ms(n.loadEventEnd),
        htmlKB: Math.round((decoded / 1024) * 10) / 10,
        sentKB: Math.round(((n.encodedBodySize || 0) / 1024) * 10) / 10,
        nodes: document.getElementsByTagName("*").length,
      };
    });
    numbers.screens[screen.path] = m;
    const budget = SCREEN_BUDGETS[screen.path] ?? DEFAULT_BUDGET;
    expect(m.htmlKB, `${screen.path} HTML payload (${m.htmlKB} KB > ${budget.maxHtmlKB} KB)`).toBeLessThanOrEqual(budget.maxHtmlKB);
    expect(m.nodes, `${screen.path} DOM nodes (${m.nodes} > ${budget.maxNodes})`).toBeLessThanOrEqual(budget.maxNodes);
    if (budget.maxSentKB !== undefined && m.sentKB > 0) {
      expect(m.sentKB, `${screen.path} wire payload (${m.sentKB} KB > ${budget.maxSentKB} KB)`).toBeLessThanOrEqual(budget.maxSentKB);
    }
  }
  await owner.goto("/skills");
  await expect(owner.locator(".row-name", { hasText: "bulk-skill-299" })).toHaveCount(1);
  await shot(owner, "skills with the bulk rows");
  // What the Skills list costs the wire and the browser.
  numbers.skills_page = await owner.evaluate(() => {
    const n = performance.getEntriesByType("navigation")[0];
    return { sent: n.encodedBodySize, html: n.decodedBodySize, nodes: document.getElementsByTagName("*").length };
  });

  // Interactive drawer latency on the 300-skill page.
  const firstSummary = owner.locator("#main details > summary").first();
  const drawerT0 = Date.now();
  await firstSummary.click();
  await expect(firstSummary.locator("..")).toHaveAttribute("open", "");
  numbers.interactions.drawerOpenMs = Date.now() - drawerT0;
  expect(
    numbers.interactions.drawerOpenMs,
    `opening a skill drawer on 300-skill page (${numbers.interactions.drawerOpenMs} ms > ${INTERACTION_BUDGET.drawerOpenMs} ms)`,
  ).toBeLessThanOrEqual(INTERACTION_BUDGET.drawerOpenMs);
  await firstSummary.click();

  // Interactive live search filter latency on the 300-skill page (includes 200ms debounce).
  const searchInput = owner.locator('#main form[data-live] input[name="q"]');
  const filterT0 = Date.now();
  await searchInput.fill("bulk-skill-150");
  await expect(owner).toHaveURL(/\/skills\?.*q=bulk-skill-150/);
  await expect(owner.locator(".row-name", { hasText: "bulk-skill-150" })).toHaveCount(1);
  await expect(owner.locator(".row-name", { hasText: "bulk-skill-299" })).toHaveCount(0);
  numbers.interactions.liveFilterMs = Date.now() - filterT0;
  expect(
    numbers.interactions.liveFilterMs,
    `live search filter on 300-skill page (${numbers.interactions.liveFilterMs} ms > ${INTERACTION_BUDGET.liveFilterMs} ms)`,
  ).toBeLessThanOrEqual(INTERACTION_BUDGET.liveFilterMs);

  // Interactive client-side filter latency on /hooks.
  await owner.goto("/hooks");
  const hooksFilter = owner.locator("input[data-filter-list]").first();
  if ((await hooksFilter.count()) > 0 && (await hooksFilter.isVisible())) {
    numbers.interactions.clientFilterMs = await owner.evaluate(() => {
      const input = document.querySelector("input[data-filter-list]");
      const t = performance.now();
      input.value = "no-rm";
      input.dispatchEvent(new Event("input", { bubbles: true }));
      const dt = performance.now() - t;
      input.value = "";
      input.dispatchEvent(new Event("input", { bubbles: true }));
      return Math.round(dt * 10) / 10;
    });
    expect(
      numbers.interactions.clientFilterMs,
      `client-side filter on /hooks (${numbers.interactions.clientFilterMs} ms > ${INTERACTION_BUDGET.clientFilterMs} ms)`,
    ).toBeLessThanOrEqual(INTERACTION_BUDGET.clientFilterMs);
  }

  // Save alone: sync is paused, so the save only commits.
  const before = git(world, world.knowledge, "rev-parse", "HEAD");
  await owner.goto("/skills/private/bulk-skill-150/edit");
  const text = owner.getByLabel("File text");
  await text.fill((await text.inputValue()) + "\nTimed save.\n");
  let t0 = Date.now();
  await owner.getByRole("button", { name: "Save", exact: true }).click();
  await owner.waitForURL((u) => !u.pathname.endsWith("/edit"));
  numbers.save = Date.now() - t0;
  await shot(owner, "saved");
  expect(git(world, world.knowledge, "rev-parse", "HEAD")).not.toBe(before);
  expect(git(world, world.knowledge, "show", "HEAD:skills/bulk-skill-150/SKILL.md")).toContain("Timed save.");

  // Send update: one passkey tap builds and signs the update.
  await owner.goto("/settings#updates");
  t0 = Date.now();
  await owner.locator("#updates [data-send-update] [data-action='send']").click();
  await owner.waitForURL(/flash=sent/, { timeout: 60000 });
  numbers.send = Date.now() - t0;
  await shot(owner, "sent");

  // mxtp on a machine with Claude Code: pair with a fresh code, then time one run.
  const m = machine(world, "laptop");
  fs.mkdirSync(path.join(m.home, ".claude"), { recursive: true });
  const paired = await mxtpAsync(m, "pair", world.url, pairCodeFrom(hubCli(world, "pair-code")), "--machine", "laptop");
  expect(paired.code, paired.out).toBe(0);
  const ran = await mxtpAsync(m, "run");
  numbers.mxtp_run = ran.ms;
  expect(ran.code, ran.out).toBe(0);
  fs.writeFileSync(info.outputPath("mxtp-run.txt"), ran.out);
  const skills = fs.readdirSync(path.join(m.home, ".claude/skills")).filter((n) => n.startsWith("bulk-skill-"));
  expect(skills.length, "mxtp placed every bulk skill").toBe(300);

  // "All off" on the biggest section or group: every switch in it flips inside one frame.
  await owner.goto("/skills");
  numbers.all_off = await owner.evaluate(() => {
    let best = null;
    let most = 0;
    let button = null;
    document.querySelectorAll("form.switches[data-optimistic-scope]").forEach((f) => {
      const scope = document.getElementById(f.getAttribute("data-optimistic-scope"));
      const n = scope ? scope.querySelectorAll('[role="switch"]').length : 0;
      if (n > most) { most = n; best = scope; button = f.querySelector('button[value="off"]'); }
    });
    const t = performance.now();
    button.click();
    const ms = performance.now() - t;
    return { ms: Math.round(ms * 10) / 10, switches: most, on: best.querySelectorAll('[role="switch"][aria-checked="true"]').length };
  });
  await expect(owner.locator("html")).not.toHaveAttribute("data-saving", "", { timeout: 60000 });
  expect(numbers.all_off.switches, "the bulk section's switches").toBeGreaterThanOrEqual(300);
  expect(numbers.all_off.on, "every switch flipped at once").toBe(0);
  expect.soft(numbers.all_off.ms, `All off flipped ${numbers.all_off.switches} switches in ${numbers.all_off.ms} ms`).toBeLessThan(16);

  merge(path.join(RUN_DIR, "perf.json"), project, numbers);
  await info.attach("perf", { body: JSON.stringify(numbers, null, 2), contentType: "application/json" });

  if (process.env.MIXTAPE_PERF_RECORD) {
    merge(BASELINE, project, numbers);
    return;
  }
  const base = fs.existsSync(BASELINE) ? JSON.parse(fs.readFileSync(BASELINE, "utf8"))[project] : null;
  expect(base, "a recorded baseline (MIXTAPE_PERF_RECORD=1)").toBeTruthy();
  const check = (label, now, was, floor) =>
    expect.soft(now > 2 * was && now > floor, `${label}: ${now} ms against a baseline of ${was} ms`).toBe(false);
  for (const [p, t] of Object.entries(numbers.screens)) {
    const b = base.screens?.[p];
    expect.soft(b, `${p} missing from e2e/perf-baseline.json (re-record with MIXTAPE_PERF_RECORD=1)`).toBeTruthy();
    if (!b) continue;
    check(`${p} first render`, t.fcp, b.fcp, FLOOR.fcp);
    check(`${p} load`, t.load, b.load, FLOOR.load);
  }
  if (base.skills_page) {
    const maxHtml = Math.round(base.skills_page.html * 1.35);
    const maxNodes = Math.round(base.skills_page.nodes * 1.35);
    expect.soft(
      numbers.skills_page.html <= maxHtml,
      `/skills HTML bytes regressed: ${numbers.skills_page.html} > ${maxHtml} (1.35x baseline ${base.skills_page.html})`,
    ).toBe(true);
    expect.soft(
      numbers.skills_page.nodes <= maxNodes,
      `/skills DOM nodes regressed: ${numbers.skills_page.nodes} > ${maxNodes} (1.35x baseline ${base.skills_page.nodes})`,
    ).toBe(true);
  }
  for (const k of ["save", "send", "mxtp_run"]) check(k, numbers[k], base[k], FLOOR[k]);
});
