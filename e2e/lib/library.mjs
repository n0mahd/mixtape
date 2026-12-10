// Helpers for the skill library, placement, instructions and import journeys: seeding
// what those screens act on (agents set up on the hub's machine, a second project, things
// made outside Mixtape), reading what a change wrote, and pressing a button that commits.

import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { expect } from "@playwright/test";
import { git, sandboxEnv } from "./world.mjs";
import { remoteHead } from "./distribute.mjs";

export { remoteHead };

/** Claude Code's folder name for a repo's memory: every non-alphanumeric becomes '-'. */
export const memoryKey = (dir) => dir.replace(/[^A-Za-z0-9]/g, "-");

export function write(file, text, mode) {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  fs.writeFileSync(file, text);
  if (mode !== undefined) fs.chmodSync(file, mode);
}

export const skillMd = (name, description, body = `Use ${name} when asked.`) =>
  `---\nname: ${name}\ndescription: ${description}\n---\n# ${name}\n\n${body}\n`;

/**
 * Makes agents "set up" on the hub's own machine, as an owner who installed them has:
 * each one's home folder (the harness layout's marker). Switches show only for these.
 */
export function agentsOnHub(world, ...folders) {
  for (const f of folders) fs.mkdirSync(path.join(world.home, f), { recursive: true });
}

/** A new registered project: a git repo under ~/Projects with a bare remote. */
export function addProject(world, name, files) {
  const dir = path.join(world.projectsDir, name);
  const run = (cwd, ...args) => execFileSync("git", args, { cwd, env: sandboxEnv(world.home), stdio: "pipe" });
  for (const [rel, text] of Object.entries(files)) write(path.join(dir, rel), text);
  run(dir, "init", "-q", "-b", "main");
  run(dir, "add", "-A");
  run(dir, "commit", "-q", "-m", "Seed");
  const bare = path.join(world.remotes, `${name}.git`);
  run(world.remotes, "init", "-q", "--bare", "-b", "main", bare);
  run(dir, "remote", "add", "origin", bare);
  run(dir, "push", "-q", "-u", "origin", "main");
  return dir;
}

/** Commits everything in `dir` and pushes, as the owner setting up their store would. */
export function commitSeed(world, dir, message, push = true) {
  const run = (...args) => execFileSync("git", args, { cwd: dir, env: sandboxEnv(world.home), stdio: "pipe" });
  run("add", "-A");
  run("commit", "-q", "-m", message);
  if (push) run("push", "-q");
}

/** `mixtape/placements.toml` in Knowledge's working tree ("" when there is none). */
export function placements(world) {
  const file = path.join(world.knowledge, "mixtape/placements.toml");
  return fs.existsSync(file) ? fs.readFileSync(file, "utf8") : "";
}

/** The `[table]` block of a TOML text, up to the next table ("" when absent). */
export function tomlTable(text, table) {
  const lines = text.split("\n");
  const start = lines.findIndex((l) => l.trim() === `[${table}]`);
  if (start < 0) return "";
  const end = lines.findIndex((l, i) => i > start && /^\s*\[/.test(l));
  return lines.slice(start, end < 0 ? undefined : end).join("\n");
}

/** Commit subjects in `dir` since `sha`, oldest first. */
export function commitsSince(world, dir, sha) {
  const out = git(world, dir, "log", "--reverse", "--format=%s", `${sha}..HEAD`);
  return out ? out.split("\n") : [];
}

/** Files one commit touched. */
export const filesOf = (world, dir, rev = "HEAD") =>
  git(world, dir, "show", "--name-only", "--format=", rev).split("\n").filter(Boolean).sort();

/** Whether `rel` is tracked at HEAD in `dir`. */
export const tracked = (world, dir, rel) => git(world, dir, "ls-files", "--", rel) !== "";

/** Whether a repo has no uncommitted changes. */
export const clean = (world, dir) => git(world, dir, "status", "--porcelain") === "";

/**
 * Presses a button whose form commits (and, for Knowledge, sends with a passkey tap), and
 * waits until the page that follows matches `url`. The page script posts it, sends, then
 * navigates; a refusal is shown in place instead.
 */
export async function press(page, button, url) {
  // The next navigation, not the current address: a change may come back to the same page.
  await Promise.all([page.waitForNavigation({ url, waitUntil: "load", timeout: 30000 }), button.click()]);
}

/**
 * Waits until a page that saves in the background (static/optimistic.js) has nothing on its
 * way: every save answered, the touched parts read again and any passkey prompt over.
 */
export async function settled(page) {
  await expect(page.locator("html")).not.toHaveAttribute("data-saving", { timeout: 30000 });
}

/** Clicks a switch that saves in the background and waits until it has settled. */
export async function flip(page, button) {
  await button.click();
  await settled(page);
}

/** The status pill of background saves. */
export const savedStatus = (page) => page.locator("[data-optimistic-status]");

/** The flash line on the page that follows a change. */
export const flash = (page) => page.locator(".flash");

/** Waits until background sync pushes `sha` to `repo`'s bare remote. */
export async function expectPushed(world, sha, repo = "Knowledge") {
  await expect.poll(() => remoteHead(world, repo), { timeout: 15_000 }).toBe(sha);
}

export { expect };
