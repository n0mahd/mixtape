// Every screen of the hub, for the visual, accessibility and performance journeys, plus
// what changes per run on each (masked in screenshots) and a few small helpers.

import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { expect } from "@playwright/test";
import { addProject, commitSeed } from "./library.mjs";
import { addAuthenticator, shot, watchConsole } from "./owner.mjs";
import { BIN, sandboxEnv } from "./world.mjs";

/**
 * The signed-in screens with committed pixel + text baselines in `e2e/baselines/`.
 * Detail paths follow from the seed store (`seed.mjs`); `mask` names elements whose
 * text changes per run (dates, ports, codes). Keep this list in sync with committed
 * baselines so visual regression specs do not fail on unbaselined routes.
 */
export const SCREENS = [
  { name: "front", path: "/", hasBaseline: true },
  { name: "skills", path: "/skills", hasBaseline: true },
  { name: "skill-detail", path: "/skills/private/deploy", hasBaseline: true },
  { name: "instructions", path: "/instructions", hasBaseline: true },
  { name: "instruction-detail", path: "/instructions/global/AGENTS.md", hasBaseline: true },
  { name: "memory", path: "/memory", hasBaseline: true },
  { name: "memory-select", path: "/memory?select=1", hasBaseline: true },
  { name: "memory-confirm", path: "/memory/confirm?f=memory%2Fuser-tz.md&f=memory%2Fverify-outcomes.md&back=%2Fmemory", hasBaseline: true },
  { name: "memory-detail", path: "/memory/verify-outcomes", hasBaseline: true },
  { name: "hooks", path: "/hooks", hasBaseline: true },
  { name: "hook-new", path: "/hooks/new", hasBaseline: true },
  { name: "hook-edit", path: "/hooks/global/no-rm/edit", hasBaseline: true },
  { name: "subagents", path: "/subagents", hasBaseline: true },
  { name: "subagent-detail", path: "/subagents/reviewer", hasBaseline: true },
  { name: "subagent-new", path: "/subagents/new", hasBaseline: true },
  { name: "mcp", path: "/mcp", mask: ["[data-endpoint-url]"], hasBaseline: true },
  { name: "machines", path: "/machines", hasBaseline: true },
  { name: "settings", path: "/settings", mask: [".row-desc.mono"], hasBaseline: true },
  { name: "edit", path: "/skills/private/deploy/edit", hasBaseline: true },
  { name: "tidy", path: "/skills/tidy", hasBaseline: true },
];

/**
 * Newer signed-in hub screens that do not yet have committed PNG baselines in
 * `e2e/baselines/`. Kept separate from `SCREENS` so baseline-comparing specs remain
 * green while broader route sweeps can iterate `ALL_SCREENS`.
 */
export const EXTRA_SCREENS = [
  { name: "board", path: "/board", hasBaseline: false },
  { name: "agents", path: "/agents", hasBaseline: false },
  { name: "artifacts", path: "/artifacts", hasBaseline: false },
  { name: "cookies", path: "/cookies", hasBaseline: false },
  { name: "skills-updates", path: "/skills/updates", hasBaseline: false },
  { name: "mcp-activity", path: "/mcp/activity", hasBaseline: false },
];

/** Every signed-in screen (baselined + newer unbaselined screens). */
export const ALL_SCREENS = [...SCREENS, ...EXTRA_SCREENS];

/**
 * The 15 top-level routes exercised by the read-only live dogfood suite
 * (`e2e/journeys/live/live.spec.mjs`). Agent routines live inside each agent's
 * `/agents/{slug}?tab=routines` tab; optional T3 Code task backups live under
 * `/settings#t3-routines` and `/routines`.
 */
export const LIVE_SCREENS = [
  { name: "front", path: "/" },
  { name: "board", path: "/board" },
  { name: "skills", path: "/skills" },
  { name: "skills-updates", path: "/skills/updates" },
  { name: "instructions", path: "/instructions" },
  { name: "memory", path: "/memory" },
  { name: "hooks", path: "/hooks" },
  { name: "mcp", path: "/mcp" },
  { name: "mcp-activity", path: "/mcp/activity" },
  { name: "subagents", path: "/subagents" },
  { name: "agents", path: "/agents" },
  { name: "artifacts", path: "/artifacts" },
  { name: "cookies", path: "/cookies" },
  { name: "machines", path: "/machines" },
  { name: "settings", path: "/settings" },
];

/**
 * The screens' worlds add one thing to the seed store, so Tidy up has something to show:
 * shop holds a copy of Global's pdf-tools (identical), a project skill in both places.
 */
export function screensSeed(world) {
  const shop = path.join(world.projectsDir, "shop");
  fs.cpSync(path.join(world.knowledge, "skills/pdf-tools"), path.join(shop, ".agents/skills/pdf-tools"), { recursive: true });
  commitSeed(world, shop, "Copy pdf-tools into shop");
}

export const SCHEMES = ["light", "dark"];

/** Locators to mask on a screen. */
export function masks(page, screen) {
  return (screen.mask ?? []).map((sel) => page.locator(sel));
}

/** Waits until the page's web fonts are in, so text metrics don't move between runs. */
export async function settle(page) {
  await page.waitForLoadState("load");
  await page.evaluate(() => document.fonts.ready);
}

/**
 * Reloads a freshly opened page while background sync is mid-round, so the sync key reads
 * Synced rather than "Syncing…" in a baseline. Call it right after `goto`, before anything
 * is opened on the page.
 */
export async function quietSync(page) {
  for (let i = 0; i < 80 && (await page.locator('a.live-pill[data-sync="syncing"]').count()); i++) {
    await page.waitForTimeout(100);
    await page.reload();
  }
}

const MULTI_VIEWS = [
  [1280, "light"],
  [1280, "dark"],
  [390, "light"],
  [390, "dark"],
];

/**
 * Checks horizontal overflow and takes one screenshot per `[width, colorScheme]` view,
 * then restores the original viewport and light scheme.
 */
export async function multiViewShots(page, label, views = MULTI_VIEWS) {
  const before = page.viewportSize();
  for (const [width, scheme] of views) {
    await page.setViewportSize({ width, height: 900 });
    await page.emulateMedia({ colorScheme: scheme });
    await page.mouse.move(0, 0);
    await page.evaluate(() => document.fonts.ready.then(() => new Promise((r) => requestAnimationFrame(r))));
    const scroll = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    expect(scroll, `${label} at ${width}px scrolls sideways`).toBeLessThanOrEqual(0);
    await shot(page, `${label} ${width} ${scheme}`);
  }
  await page.emulateMedia({ colorScheme: "light" });
  if (before) await page.setViewportSize(before);
}

/**
 * A second browser context in the same project (device, viewport) with nobody signed in,
 * for sign-in screens; `credentials` (from another authenticator) let it sign in.
 * Returns { context, page, auth, problems }.
 */
export async function strangerPage(browser, world, info, credentials = []) {
  const context = await browser.newContext({ ...info.project.use, baseURL: world.url });
  const page = await context.newPage();
  const problems = watchConsole(page);
  const auth = await addAuthenticator(page, credentials);
  return { context, page, auth, problems };
}

/**
 * Runs mxtp on machine `m` without blocking. `m.mxtp()` uses execFileSync, which
 * stalls this process's event loop, and with it the world's proxy, so any mxtp command
 * that talks to the hub (pair, run) can't get an answer. Resolves to { code, out, ms }.
 */
export function mxtpAsync(m, ...args) {
  return new Promise((resolve) => {
    const t0 = Date.now();
    const p = spawn(path.join(BIN, "mxtp"), args, { env: sandboxEnv(m.home), stdio: ["ignore", "pipe", "pipe"] });
    let out = "";
    p.stdout.on("data", (c) => (out += c));
    p.stderr.on("data", (c) => (out += c));
    p.on("close", (code) => resolve({ code, out, ms: Date.now() - t0 }));
  });
}

/** The one-time code inside `mixtape-hub pair-code`'s printed install command. */
export function pairCodeFrom(output) {
  const m = output.match(/sh -s -- (\S+)/);
  if (!m) throw new Error(`no pairing code in:\n${output}`);
  return m[1];
}

/** The setup link `mixtape-hub setup` prints. */
export function setupLinkFrom(output) {
  const m = output.match(/(https?:\/\/\S+\/setup\/\S+)/);
  if (!m) throw new Error(`no setup link in:\n${output}`);
  return m[1];
}

/**
 * A `seedWith` callback for a big store: `skills` more global skills, `notes` more memory
 * notes and enough projects to make `projects` in all (the seed has one).
 */
export function bigStore({ skills = 300, notes = 300, projects = 5 } = {}) {
  return (world) => {
    for (let i = 0; i < skills; i++) {
      const name = `bulk-skill-${String(i).padStart(3, "0")}`;
      const dir = path.join(world.knowledge, "skills", name);
      fs.mkdirSync(dir, { recursive: true });
      fs.writeFileSync(
        path.join(dir, "SKILL.md"),
        `---\nname: ${name}\ndescription: Bulk skill number ${i} for the performance journey\n---\n# ${name}\n\nStep one.\n\nStep two.\n`,
      );
    }
    for (let i = 0; i < notes; i++) {
      const name = `bulk-note-${String(i).padStart(3, "0")}`;
      const next = `bulk-note-${String((i + 1) % notes).padStart(3, "0")}`;
      fs.writeFileSync(
        path.join(world.knowledge, "memory", `${name}.md`),
        `---\nname: ${name}\ndescription: Bulk note ${i}\nmetadata:\n  type: reference\n  host: all\n---\nSee [[${next}]].\n`,
      );
    }
    commitSeed(world, world.knowledge, "Bulk seed");
    for (let p = 1; p < projects; p++) {
      addProject(world, `project-${p}`, {
        "AGENTS.md": `# Project ${p}\n\nKeep it small.\n`,
        [`.agents/skills/tool-${p}/SKILL.md`]: `---\nname: tool-${p}\ndescription: Project ${p} tool\n---\n# tool-${p}\n`,
      });
    }
  };
}
