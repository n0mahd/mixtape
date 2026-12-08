// Check for updates (documents/skills.md, "The skill library"): skills installed from
// GitHub with the `skills` CLI are checked against their source, previewed as a diff and
// updated in one commit. GitHub is a stand-in (lib/github.mjs) backed by a real git repo
// in the world; the hub is the unchanged binary and nothing reaches the network.
//
// Seed: acme/skills has `tone`, `layout` and `charts` at v1 (first commit) and v2 (HEAD).
// Knowledge holds tone (unedited) and layout (the owner edited line one, the source the
// last line); shop holds charts, recorded in its committed skills-lock.json. The global
// lock sits in the CLI's state folder, outside any repo, and is updated atomically after
// each global update commits.

import crypto from "node:crypto";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { git, sandboxEnv } from "../../lib/world.mjs";
import { atHead, lastCommit } from "../../lib/catalog.mjs";
import { githubEnv, serveGitHub } from "../../lib/github.mjs";

const md = (name, lines) => `---\nname: ${name}\ndescription: ${name} from acme\n---\n${lines.join("\n")}\n`;
const V1 = {
  "skills/tone/SKILL.md": md("tone", ["Write plainly."]),
  "skills/tone/check.sh": "#!/bin/sh\necho v1\n",
  "skills/layout/SKILL.md": md("layout", ["one", "two", "three", "four", "five"]),
  "skills/charts/SKILL.md": md("charts", ["Bar charts only."]),
};
const V2 = {
  "skills/tone/SKILL.md": md("tone", ["Write plainly and briefly."]),
  "skills/tone/check.sh": "#!/bin/sh\necho v2\n",
  "skills/tone/examples.md": "# Examples\n\nShort sentences.\n",
  "skills/layout/SKILL.md": md("layout", ["one", "two", "three", "four", "five (theirs)"]),
  "skills/charts/SKILL.md": md("charts", ["Bar and line charts."]),
};
const LAYOUT_MINE = md("layout", ["ONE (mine)", "two", "three", "four", "five"]);
const LAYOUT_MERGED = md("layout", ["ONE (mine)", "two", "three", "four", "five (theirs)"]);

function write(file, text, exec = false) {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  fs.writeFileSync(file, text);
  if (exec || file.endsWith(".sh")) fs.chmodSync(file, 0o755);
}

/** The upstream repo, the installed copies and both locks. */
function seedUpdates(world) {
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

  // Installed at v1, as `npx skills add acme/skills` would have left them.
  for (const rel of ["skills/tone/SKILL.md", "skills/tone/check.sh", "skills/layout/SKILL.md"])
    write(path.join(world.knowledge, rel), V1[rel]);
  write(path.join(world.knowledge, "skills/layout/SKILL.md"), LAYOUT_MINE);
  run(world.knowledge, "add", "-A");
  run(world.knowledge, "commit", "-q", "-m", "Install tone and layout from acme/skills");
  run(world.knowledge, "push", "-q");

  const record = (name) => ({
    source: "acme/skills",
    sourceType: "github",
    sourceUrl: "https://github.com/acme/skills.git",
    skillPath: `skills/${name}/SKILL.md`,
    skillFolderHash: run(upstream, "rev-parse", `${v1}:skills/${name}`),
    installedAt: "2026-01-01T00:00:00.000Z",
    updatedAt: "2026-01-01T00:00:00.000Z",
  });
  const lock = path.join(world.home, ".local/state/skills/.skill-lock.json");
  world.globalLock = lock;
  write(lock, JSON.stringify({ version: 3, skills: { tone: record("tone"), layout: record("layout") } }, null, 2));

  const shop = path.join(world.projectsDir, "shop");
  const charts = V1["skills/charts/SKILL.md"];
  write(path.join(shop, ".agents/skills/charts/SKILL.md"), charts);
  const computedHash = crypto.createHash("sha256").update("SKILL.md").update(charts).digest("hex");
  write(
    path.join(shop, "skills-lock.json"),
    JSON.stringify(
      { version: 1, skills: { charts: { source: "acme/skills", sourceType: "github", skillPath: "skills/charts/SKILL.md", computedHash } } },
      null,
      2,
    ) + "\n",
  );
  run(shop, "add", "-A");
  run(shop, "commit", "-q", "-m", "Install charts from acme/skills");
}

test.use({ worldOptions: { tag: "updates", seedWith: seedUpdates, env: githubEnv } });
test.describe.configure({ mode: "serial" });

let gh;
test.beforeAll(async ({ world }) => {
  gh = await serveGitHub(world, { "acme/skills": world.upstream });
});
test.afterAll(async () => {
  expect(gh.refused, "the hub asked nothing but the GitHub stand-in").toEqual([]);
  await gh.close();
});

const row = (page, name) => page.locator("#from-github li", { has: page.locator(".row-name", { hasText: new RegExp(`^${name}$`) }) });

test("nothing is asked until Check for updates; a check lists the source once", async ({ owner }) => {
  await owner.goto("/skills");
  const group = owner.locator(".group", { has: owner.getByText("From acme/skills") });
  await expect(group.locator(".row-name")).toHaveText(["layout", "tone"]);
  await shot(owner, "skills grouped by source");

  await owner.goto("/skills/updates");
  await expect(owner.locator("#from-github")).toContainText("Not checked yet.");
  await expect(row(owner, "tone")).toContainText("Not checked yet");
  await shot(owner, "updates before a check");
  expect(gh.hits, "showing the page asks GitHub nothing").toEqual([]);

  // The group head's Check for updates.
  await owner.goto("/skills");
  await group.getByRole("button", { name: "Check for updates" }).click();
  await expect(owner).toHaveURL(/\/skills\/updates\?checked=1/);
  await expect(owner.locator("#from-github")).toContainText(/Checked at \d\d:\d\d UTC\./);
  await expect(row(owner, "tone").locator(".update-state")).toHaveText(/^Update available · acme\/skills/);
  await expect(row(owner, "layout").locator(".update-state")).toHaveText(/^Update available · you edited it · acme\/skills/);
  await expect(row(owner, "charts").locator(".update-state")).toHaveText(/^Update available/);
  await shot(owner, "updates after a check");
  expect(gh.hits.filter((h) => h === "/repos/acme/skills/git/trees/HEAD?recursive=1"), "one listing of the repo").toHaveLength(1);
  expect(gh.hits.every((h) => h.startsWith("/repos/acme/skills/")), gh.hits.join("\n")).toBe(true);
});

test("the preview shows each change and writes nothing; Update takes the new version", async ({ owner, world }) => {
  const before = lastCommit(world, world.knowledge).sha;
  const lockBefore = fs.readFileSync(world.globalLock, "utf8");
  await owner.goto("/skills/updates");
  await row(owner, "tone").getByRole("link", { name: "Preview the update to tone" }).click();
  await expect(owner).toHaveURL(/\/skills\/private\/tone\/update$/);
  const files = owner.locator("li.update-file");
  await expect(files.filter({ hasText: "SKILL.md" }).first()).toContainText("Uses the new version");
  await expect(files.filter({ hasText: "examples.md" })).toContainText("New file");
  await expect(owner.getByLabel("Changes to SKILL.md")).toContainText("+Write plainly and briefly.");
  await expect(owner.locator("#update-why")).toHaveText(/updated right after the commit/);
  await shot(owner, "tone preview");
  expect(fs.readFileSync(path.join(world.knowledge, "skills/tone/SKILL.md"), "utf8"), "the preview writes nothing").toContain("Write plainly.\n");

  await Promise.all([owner.waitForURL(/\/skills\/private\/tone\/update\?/), owner.getByRole("button", { name: "Update", exact: true }).click()]);
  await expect(owner.locator(".flash")).toBeVisible();
  await shot(owner, "tone updated");

  const commit = lastCommit(world, world.knowledge);
  expect(commit.sha).not.toBe(before);
  expect(commit.subject).toBe("Update tone from acme/skills");
  expect(commit.files.sort()).toEqual(["skills/tone/SKILL.md", "skills/tone/check.sh", "skills/tone/examples.md"]);
  expect(atHead(world, world.knowledge, "skills/tone/SKILL.md")).toContain("Write plainly and briefly.");
  expect(atHead(world, world.knowledge, "skills/tone/examples.md")).toContain("Short sentences.");
  expect(git(world, world.knowledge, "ls-files", "-s", "skills/tone/check.sh")).toMatch(/^100755 /);
  expect(fs.statSync(path.join(world.knowledge, "skills/tone/check.sh")).mode & 0o111, "the script stays executable").not.toBe(0);
  // Knowledge saves send: the commit reached the remote.
  expect(git(world, path.join(world.remotes, "Knowledge.git"), "rev-parse", "main")).toBe(commit.sha);
  // The global lock is updated atomically with tone's new tree SHA (no trailing newline).
  const lockAfter = fs.readFileSync(world.globalLock, "utf8");
  expect(lockAfter).not.toBe(lockBefore);
  expect(lockAfter.endsWith("\n")).toBe(false);
  expect(JSON.parse(lockAfter).skills.tone.skillFolderHash).not.toBe(JSON.parse(lockBefore).skills.tone.skillFolderHash);
});

test("an update to a skill the owner edited merges both edits", async ({ owner, world }) => {
  await owner.goto("/skills/private/layout");
  await owner.getByRole("link", { name: "Check for updates" }).click();
  await expect(owner).toHaveURL(/\/skills\/private\/layout\/update$/);
  await expect(owner.locator("li.update-file")).toContainText("Merged with your edits");
  await shot(owner, "layout preview: merged");
  await Promise.all([owner.waitForURL(/\/skills\/private\/layout\/update\?/), owner.getByRole("button", { name: "Update", exact: true }).click()]);
  await shot(owner, "layout updated");

  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Update layout from acme/skills");
  expect(commit.files).toEqual(["skills/layout/SKILL.md"]);
  expect(atHead(world, world.knowledge, "skills/layout/SKILL.md")).toBe(LAYOUT_MERGED.trimEnd());
});

test("a project skill's update commits the folder and its skills-lock.json to the project", async ({ owner, world }) => {
  const shop = path.join(world.projectsDir, "shop");
  await owner.goto("/skills/shop/charts/update");
  await expect(owner.locator("li.update-file")).toContainText("Uses the new version");
  await expect(owner.locator("#update-why")).toHaveText(/skills-lock\.json\) is updated in the same change/);
  await shot(owner, "charts preview");
  await Promise.all([owner.waitForURL(/\/skills\/shop\/charts\/update\?/), owner.getByRole("button", { name: "Update", exact: true }).click()]);
  await shot(owner, "charts updated");

  const commit = lastCommit(world, shop);
  expect(commit.subject).toBe("Update charts from acme/skills");
  expect(commit.files.sort()).toEqual([".agents/skills/charts/SKILL.md", "skills-lock.json"]);
  const now = V2["skills/charts/SKILL.md"];
  expect(atHead(world, shop, ".agents/skills/charts/SKILL.md")).toBe(now.trimEnd());
  const lock = JSON.parse(atHead(world, shop, "skills-lock.json"));
  expect(lock.skills.charts.computedHash).toBe(crypto.createHash("sha256").update("SKILL.md").update(now).digest("hex"));

  // The next check finds tone, charts and layout current (with layout keeping your edits),
  // because the global lock was atomically updated to v2.
  await owner.goto("/skills/updates");
  await owner.locator("form.updates-check").getByRole("button", { name: "Check for updates" }).click();
  await expect(owner).toHaveURL(/\/skills\/updates\?checked=1/);
  for (const name of ["tone", "charts"]) await expect(row(owner, name)).not.toContainText("Update available");
  await expect(row(owner, "layout").locator(".update-state")).toHaveText(/^Current, with your edits/);
  await shot(owner, "after the updates");
});
