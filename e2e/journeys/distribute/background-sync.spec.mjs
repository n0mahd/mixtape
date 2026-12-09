// Background sync and updatable skills (decisions 0082 and 0108), driven as the owner would:
// the first passkey's one check turns background sync on for good, every save (a memory
// note, a hook with its script, an MCP server) then reaches the machines with no tap, and
// Pause sync stops it until Resume, one tap. Auto-update has a default on
// Settings and a per-skill switch in a tracked skill's drawer on Skills. Update all and Add
// from GitHub run against the GitHub stand-in (lib/github.mjs); nothing reaches the network.
//
// Seed: acme/skills has `tone` at v1 (first commit) and v2 (HEAD), plus `brief` (plain) and
// `runner` (an executable script) at HEAD. Knowledge holds tone at v1, recorded in the
// global lock outside git, so tone is tracked and has a clean update waiting.

import AxeBuilder from "@axe-core/playwright";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test, expect, shot, signIn } from "../../lib/owner.mjs";
import { git, sandboxEnv } from "../../lib/world.mjs";
import { lastCommit } from "../../lib/catalog.mjs";
import { remoteHead, updateCount } from "../../lib/distribute.mjs";
import { flip } from "../../lib/library.mjs";
import { githubEnv, serveGitHub } from "../../lib/github.mjs";

const md = (name, lines) => `---\nname: ${name}\ndescription: ${name} from acme\n---\n${lines.join("\n")}\n`;
const V1 = { "skills/tone/SKILL.md": md("tone", ["Write plainly."]) };
const V2 = {
  "skills/tone/SKILL.md": md("tone", ["Write plainly and briefly."]),
  "skills/brief/SKILL.md": md("brief", ["Keep it short."]),
  "skills/runner/SKILL.md": md("runner", ["Run the script."]),
  "skills/runner/run.sh": "#!/bin/sh\necho run\n",
};

function write(file, text) {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  fs.writeFileSync(file, text);
  if (file.endsWith(".sh")) fs.chmodSync(file, 0o755);
}

function seedTracked(world) {
  const run = (cwd, ...args) => execFileSync("git", args, { cwd, env: sandboxEnv(world.home), encoding: "utf8" }).trim();
  const upstream = path.join(world.root, "upstream/acme-skills");
  fs.mkdirSync(upstream, { recursive: true });
  run(upstream, "init", "-q", "-b", "main");
  for (const [rel, text] of Object.entries(V1)) write(path.join(upstream, rel), text);
  run(upstream, "add", "-A");
  run(upstream, "commit", "-q", "-m", "v1");
  const v1 = run(upstream, "rev-parse", "HEAD");
  for (const [rel, text] of Object.entries(V2)) write(path.join(upstream, rel), text);
  run(upstream, "add", "-A");
  run(upstream, "commit", "-q", "-m", "v2");
  world.upstream = upstream;

  write(path.join(world.knowledge, "skills/tone/SKILL.md"), V1["skills/tone/SKILL.md"]);
  run(world.knowledge, "add", "-A");
  run(world.knowledge, "commit", "-q", "-m", "Install tone from acme/skills");
  run(world.knowledge, "push", "-q");
  const record = {
    source: "acme/skills",
    sourceType: "github",
    sourceUrl: "https://github.com/acme/skills.git",
    skillPath: "skills/tone/SKILL.md",
    skillFolderHash: run(upstream, "rev-parse", `${v1}:skills/tone`),
    installedAt: "2026-01-01T00:00:00.000Z",
    updatedAt: "2026-01-01T00:00:00.000Z",
  };
  write(path.join(world.home, ".local/state/skills/.skill-lock.json"), JSON.stringify({ version: 3, skills: { tone: record } }, null, 2));
}

test.use({ worldOptions: { tag: "background-sync", seedWith: seedTracked, env: githubEnv } });
test.describe.configure({ mode: "serial" });

let gh;
test.beforeAll(async ({ world }) => {
  gh = await serveGitHub(world, { "acme/skills": world.upstream });
});
test.afterAll(async () => {
  expect(
    gh.refused.filter((h) => h !== "raw.githubusercontent.com:443"),
    "the hub asked nothing but GitHub",
  ).toEqual([]);
  await gh.close();
});

const taps = async (auth) => (await auth.credentials())[0].signCount;
const placements = (world) => git(world, world.knowledge, "show", "HEAD:mixtape/placements.toml");

/** Serious and critical axe violations on the page as it is now. */
async function axe(page) {
  const { violations } = await new AxeBuilder({ page }).analyze();
  return violations
    .filter((v) => v.impact === "serious" || v.impact === "critical")
    .flatMap((v) => v.nodes.map((n) => `${v.id}: ${n.target.join(" ")}`));
}

/** A skill's row in Add from GitHub's list. */
const foundRow = (list, name) => list.locator("li", { has: list.page().locator(".row-name", { hasText: new RegExp(`^${name}$`) }) });

/** The page never scrolls sideways (phone width included). */
async function noSideScroll(page) {
  expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
}

/** Saves `text` over memory note `name`'s editor and waits for the answer. */
async function saveNote(owner, name, edit) {
  await owner.goto(`/memory/${name}/edit`);
  const text = owner.locator("#editor-text");
  await text.fill(edit(await text.inputValue()));
  await owner.getByRole("button", { name: "Save" }).click();
  await owner.waitForURL(/saved=/);
}

test("the first check turns sync on; saves, hooks and MCP servers then sync with no tap", async ({ owner, world, auth }) => {
  // Enrolment ran the one check: sync is on, and Update 1 went out on its own.
  await expect.poll(() => updateCount(owner)).toBeGreaterThanOrEqual(1);
  await owner.goto("/");
  const key = owner.locator("a.live-pill");
  await expect(key).toHaveAttribute("data-sync", /synced|syncing/);
  await expect(key).toContainText(/Synced|Syncing…/);
  await expect(key).toHaveAttribute("href", "/settings#sync");
  await expect(owner.locator("section.get-started")).not.toContainText("Turn on sync");
  await expect(owner.locator("[data-sync-notice]")).toHaveCount(0);
  await expect(owner.locator('[data-action="send"]'), "no Send while sync is on").toHaveCount(0);
  await noSideScroll(owner);
  await shot(owner, "home: synced");

  await owner.goto("/settings#sync");
  const section = owner.locator("#sync");
  await expect(section).toContainText("Syncing automatically");
  await expect(section.getByRole("button", { name: "Pause sync" })).toBeVisible();
  for (const gone of ["Send on save", "Live duration", "Go live", "Send now"]) {
    await expect(owner.getByText(gone, { exact: false }), gone).toHaveCount(0);
  }
  // What syncs on its own and what always asks sits behind the (i).
  await section.getByRole("button", { name: "About background sync" }).click();
  await expect(section.getByRole("tooltip")).toBeVisible();
  await expect(section.getByRole("tooltip")).toContainText("Always asks for your passkey");
  await owner.keyboard.press("Escape");
  await expect(section.getByRole("tooltip")).toBeHidden();
  expect(await axe(owner)).toEqual([]);
  await noSideScroll(owner);
  await shot(owner, "settings: background sync on");

  const tapped = await taps(auth);
  // A memory save: committed, signed by background sync and pushed, with no prompt.
  let updates = await updateCount(owner);
  await saveNote(owner, "user-tz", (t) => t.replace("Eastern.", "Eastern, synced on its own."));
  await expect(owner).toHaveURL(/sent=1/);
  await expect(owner.locator(".flash")).toHaveText("Saved");
  await expect.poll(() => remoteHead(world, "Knowledge")).toBe(git(world, world.knowledge, "rev-parse", "HEAD"));
  await expect.poll(() => updateCount(owner), "the save became the next update").toBe(updates + 1);
  await shot(owner, "memory save synced without a tap");

  // A hook with its script syncs too: no check page.
  updates = await updateCount(owner);
  await owner.goto("/hooks/new");
  await owner.getByLabel("Name", { exact: true }).fill("guard");
  await owner.getByLabel("Description").fill("Guard every tool call");
  await owner.getByText("Before a tool", { exact: true }).click();
  await owner.getByLabel("Tools").fill("Bash");
  await owner.getByLabel("Text").fill("#!/bin/sh\nexit 0\n");
  await owner.getByRole("button", { name: "Create" }).click();
  await owner.waitForURL(/\/hooks\?.*sent=1/);
  await expect.poll(() => updateCount(owner), "the hook became the next update").toBe(updates + 1);

  // An MCP server too.
  updates = await updateCount(owner);
  await owner.goto("/mcp/new");
  await owner.getByLabel("Name", { exact: true }).fill("docs");
  await owner.getByLabel("Description").fill("The team's docs");
  await owner.getByLabel("Command", { exact: true }).fill("docs-mcp");
  await owner.getByRole("button", { name: "Save" }).click();
  await owner.waitForURL((u) => u.pathname === "/mcp" && u.searchParams.has("sent"));
  await expect.poll(() => updateCount(owner), "the server became the next update").toBe(updates + 1);

  expect(await taps(auth), "not one passkey tap for any of it").toBe(tapped);
});

test("Pause sync holds saves, survives a sign-in, and Resume is one tap", async ({ owner, world, auth }) => {
  await owner.goto("/settings#sync");
  const section = owner.locator("#sync");
  await section.getByRole("button", { name: "Pause sync" }).click();
  await owner.waitForURL(/\/settings/);
  await expect(section).toHaveAttribute("data-sync", "paused");
  await expect(owner.locator("a.live-pill")).toContainText("Paused");
  await expect(section.getByRole("button", { name: "Resume sync" })).toBeVisible();
  await shot(owner, "settings: paused");

  // A save while paused stays on the hub; Home says so and offers Resume.
  const updates = await updateCount(owner);
  await saveNote(owner, "user-tz", (t) => `${t.trimEnd()}\nSaved while paused.\n`);
  await expect(owner).not.toHaveURL(/sent=1/);
  expect(await updateCount(owner), "nothing sent while paused").toBe(updates);
  await owner.goto("/");
  const notice = owner.locator('[data-sync-notice="paused"]');
  await expect(notice).toContainText("Background sync is paused");
  await expect(notice.getByRole("button", { name: "Resume" })).toBeVisible();
  await noSideScroll(owner);
  await shot(owner, "home: paused, a change waits");

  // Signing in again doesn't resume it.
  await owner.context().clearCookies();
  await signIn(owner, world, "/");
  await expect(owner.locator('[data-sync-notice="paused"]')).toBeVisible();

  // Resume: one tap, and what waited goes out.
  const before = await taps(auth);
  await owner.locator('[data-sync-notice="paused"]').getByRole("button", { name: "Resume" }).click();
  await expect(owner.locator("a.live-pill")).toHaveAttribute("data-sync", /synced|syncing/);
  expect(await taps(auth), "resuming takes one tap").toBe(before + 1);
  await expect.poll(() => updateCount(owner), "what waited went out").toBe(updates + 1);
  await owner.goto("/");
  await expect(owner.locator("[data-sync-notice]")).toHaveCount(0);
  await shot(owner, "home: resumed");
});

test("a closed passkey prompt on Resume leaves sync paused and says so", async ({ owner, auth }) => {
  await owner.goto("/settings#sync");
  const section = owner.locator("#sync");
  await section.getByRole("button", { name: "Pause sync" }).click();
  await expect(section).toHaveAttribute("data-sync", "paused");
  await auth.refuse();
  try {
    await section.getByRole("button", { name: "Resume sync" }).click();
    await expect(section.getByRole("alert")).toContainText(/sync stays paused|passkey/i);
  } finally {
    await auth.refuse(false);
  }
  await owner.reload();
  await expect(section).toHaveAttribute("data-sync", "paused");
  await shot(owner, "settings: resume cancelled");
  // Back on for the rest of the file.
  await section.getByRole("button", { name: "Resume sync" }).click();
  await expect(owner.locator("a.live-pill")).toHaveAttribute("data-sync", /synced|syncing/);
});

test("Auto-update: the default on Settings and one skill's own setting on Skills", async ({ owner, world }) => {
  await owner.goto("/settings");
  const all = owner.getByRole("switch", { name: "Auto-update tracked skills" });
  await expect(all).toHaveAttribute("aria-checked", "false");
  await flip(owner, all);
  await expect(owner.getByRole("switch", { name: "Auto-update tracked skills" })).toHaveAttribute("aria-checked", "true");
  expect(placements(world)).toMatch(/auto-update-all = true/);
  await shot(owner, "settings: auto-update on");

  // Skills: the toolbar leads to Updates and Add from GitHub; tone's drawer has its switch.
  await owner.goto("/skills");
  await expect(owner.getByRole("link", { name: "Updates", exact: true })).toHaveAttribute("href", "/skills/updates");
  await expect(owner.getByRole("link", { name: "Add from GitHub" })).toHaveAttribute("href", "/skills/add-github");
  await owner.locator("summary", { has: owner.locator(".row-name", { hasText: /^tone$/ }) }).click();
  const tone = owner.getByRole("switch", { name: /^Auto-update tone/ });
  await expect(tone).toHaveAttribute("aria-checked", "true");
  await expect(tone).toContainText("On · follows the default");
  await shot(owner, "skills: tone follows the default");
  await flip(owner, tone);
  await expect(tone).toHaveAttribute("aria-checked", "false");
  await expect(tone).toContainText("Off (override)");
  expect(placements(world)).toMatch(/auto-update = false/);
  await shot(owner, "skills: tone opted out");

  await flip(owner, owner.getByRole("button", { name: "Use the default" }));
  await expect(tone).toContainText("On · follows the default");
  expect(placements(world)).not.toMatch(/auto-update = false/);
  // A project's Skills keeps the project for Add from GitHub.
  await owner.goto("/skills?scope=shop");
  await expect(owner.getByRole("link", { name: "Add from GitHub" })).toHaveAttribute("href", "/skills/add-github?scope=shop");
});

test("Update all lists what can go in one go and updates the ticked skills", async ({ owner, world }) => {
  await owner.goto("/skills/updates/all");
  await expect(owner.locator("#update-all")).toContainText("Not checked yet.");
  await owner.getByRole("button", { name: "Check for updates" }).click();
  await owner.waitForURL(/\/skills\/updates\?checked=1/);
  await noSideScroll(owner);
  await shot(owner, "skill updates after a check");
  await owner.getByRole("link", { name: "Update all (1)" }).click();
  await owner.waitForURL(/\/skills\/updates\/all/);

  const tick = owner.getByRole("checkbox", { name: /tone/ });
  await expect(tick).toBeChecked();
  await expect(owner.locator(".preview-list li", { hasText: "tone" }).locator(".row-kind")).toHaveText("Clean");
  await expect(owner.locator(".preview-foot")).toContainText("Background sync sends these updates to your machines on its own.");
  expect(await axe(owner)).toEqual([]);
  await noSideScroll(owner);
  await shot(owner, "update all preview");
  expect(gh.hits.length, "the preview reuses the check").toBeGreaterThan(0);

  await owner.getByRole("button", { name: "Update selected" }).click();
  await owner.waitForURL(/\/skills\/updates\?/);
  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Update tone from acme/skills");
  expect(git(world, world.knowledge, "show", "HEAD:skills/tone/SKILL.md")).toContain("Write plainly and briefly.");
});

test("Add from GitHub finds skills, starts flagged ones unticked and adds the chosen", async ({ owner, world }) => {
  await owner.goto("/skills/add-github");
  await expect(owner.getByRole("heading", { name: "Find skills in a repo" })).toBeVisible();
  await expect(owner.getByLabel("Repository")).toHaveAttribute("required", "");
  await expect(owner.getByLabel("Add to")).toHaveValue("global");
  expect(await axe(owner)).toEqual([]);
  await shot(owner, "add from github: find");

  await owner.getByLabel("Repository").fill("acme/skills");
  await owner.getByRole("button", { name: "Discover skills" }).click();
  await owner.waitForURL(/\/skills\/add-github\/discover/);
  const found = owner.locator("#discovered");
  await expect(found.getByRole("heading", { name: "Choose what to add" })).toBeVisible();
  await expect(found.getByRole("checkbox", { name: /^tone/ })).toBeDisabled();
  await expect(foundRow(found, "tone")).toContainText("Already in Mixtape");
  await expect(found.getByRole("checkbox", { name: /^brief/ })).toBeChecked();
  await expect(found.getByRole("checkbox", { name: /^runner/ })).not.toBeChecked();
  await expect(foundRow(found, "runner")).toContainText("Executable script (0755)");
  await expect(found.locator('input[name="pin"]')).toHaveCount(3);
  expect(await axe(owner)).toEqual([]);
  await noSideScroll(owner);
  await shot(owner, "add from github: choose");

  await found.getByRole("button", { name: "Add selected" }).click();
  await owner.waitForURL((u) => !u.pathname.startsWith("/skills/add-github"));
  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Add skill brief from acme/skills");
  expect(commit.files).toEqual(["skills/brief/SKILL.md"]);
});
