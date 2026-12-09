// The skill library (documents/skills.md, "The skill library"): New skill, Delete…, the
// Select bar's bulk turn on/off, move and delete (each through a confirmation listing what
// changes), the file viewer, and editing, adding, renaming and deleting a skill's other
// files. Every change is one commit per repo, the destination first; Knowledge changes are
// sent with a passkey tap.
//
// Seed: Claude Code and Codex set up on the hub's machine, four throwaway private skills
// (alpha, beta, gamma, delta) for the bulk journeys, and files-kit with a runnable script
// for the file journeys.

import http from "node:http";
import fs from "node:fs";
import path from "node:path";
import { test, expect, shot, allowConsole } from "../../lib/owner.mjs";
import { git } from "../../lib/world.mjs";
import { atHead, lastCommit } from "../../lib/catalog.mjs";
import {
  addProject,
  agentsOnHub,
  commitSeed,
  commitsSince,
  filesOf,
  flash,
  flip,
  placements,
  press,
  remoteHead,
  skillMd,
  tomlTable,
  write,
} from "../../lib/library.mjs";

const BULK = ["alpha", "beta", "gamma", "delta"];
const KIT = "skills/files-kit";

test.use({
  worldOptions: {
    tag: "library",
    seedWith: (world) => {
      agentsOnHub(world, ".claude", ".codex", ".pi/agent");
      addProject(world, "notes", { "AGENTS.md": "# Notes\n" });
      for (const n of BULK) write(path.join(world.knowledge, `skills/${n}/SKILL.md`), skillMd(n, `The ${n} skill`));
      write(path.join(world.knowledge, `${KIT}/SKILL.md`), skillMd("files-kit", "Keeps helper files", "Use the helper script."));
      write(path.join(world.knowledge, `${KIT}/scripts/run.sh`), "#!/bin/sh\necho kit\n", 0o755);
      commitSeed(world, world.knowledge, "Add skills for the bulk journeys");
    },
  },
});
test.describe.configure({ mode: "serial" });

const REFUSED = /status of 4\d\d/;
const title = (page) => page.locator("header.masthead h1");
const shop = (world) => path.join(world.projectsDir, "shop");
const pick = (page, name) => page.getByLabel(`Choose ${name}`, { exact: true });

test("New skill: the browser refuses a bad name, the hub refuses a taken one", async ({ owner, world }) => {
  const before = lastCommit(world, world.knowledge).sha;
  await owner.goto("/skills");
  await owner.getByRole("link", { name: "New skill" }).click();
  await expect(owner).toHaveURL(/\/skills\/new/);
  await expect(title(owner)).toHaveText("New skill");
  await shot(owner, "new skill form");

  // Not a name agents accept: the browser won't send it.
  await owner.getByLabel("Name").fill("Bad Name");
  await owner.getByLabel("One-line description").fill("Anything");
  await owner.getByRole("button", { name: "Create" }).click();
  expect(await owner.getByLabel("Name").evaluate((e) => e.validity.patternMismatch)).toBe(true);
  await expect(owner).toHaveURL(/\/skills\/new/);

  // A valid name that a skill already has: the hub refuses it in place.
  allowConsole(owner, REFUSED);
  await owner.getByLabel("Name").fill("deploy");
  await owner.getByRole("button", { name: "Create" }).click();
  await expect(owner.locator("form.new-skill [data-error]")).toHaveText(/A skill named deploy already exists/);
  await shot(owner, "taken name refused");
  expect(lastCommit(world, world.knowledge).sha, "nothing committed").toBe(before);
});

test("New skill in Global commits it to Knowledge and sends it", async ({ owner, world }) => {
  await owner.goto("/skills/new");
  await owner.getByLabel("Name").fill("weekly-report");
  await owner.getByLabel("One-line description").fill("Summarise the week's merged work");
  await expect(owner.getByLabel("Global")).toBeChecked();
  await press(owner, owner.getByRole("button", { name: "Create" }), /\/skills\/private\/weekly-report/);
  await expect(title(owner)).toHaveText("weekly-report");
  await expect(owner.locator(".lede")).toHaveText("Summarise the week's merged work");
  await shot(owner, "weekly-report created");

  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Create skill weekly-report in Mixtape");
  expect(commit.files).toEqual(["skills/weekly-report/SKILL.md"]);
  expect(atHead(world, world.knowledge, "skills/weekly-report/SKILL.md")).toMatch(/^---\nname: weekly-report\ndescription: "?Summarise the week's merged work"?\n---\n/);
  expect(remoteHead(world, "Knowledge")).toBe(commit.sha);
});

test("New skill in a project commits it to the project's .agents/skills", async ({ owner, world }) => {
  const kBefore = lastCommit(world, world.knowledge).sha;
  await owner.goto("/skills?scope=shop");
  await owner.getByRole("link", { name: "New skill" }).click();
  await owner.getByLabel("Name").fill("refund-policy");
  await owner.getByLabel("One-line description").fill("Explain the shop's refund rules");
  await owner.getByLabel("This project (shop)").check();
  await press(owner, owner.getByRole("button", { name: "Create" }), /\/skills\/shop\/refund-policy/);
  await expect(owner.locator("dl.facts")).toContainText("The shop repo");
  await shot(owner, "refund-policy created in shop");

  const commit = lastCommit(world, shop(world));
  expect(commit.subject).toBe("Create skill refund-policy in Mixtape");
  expect(commit.files).toEqual([".agents/skills/refund-policy/SKILL.md"]);
  expect(git(world, shop(world), "status", "--porcelain")).toBe("");
  expect(lastCommit(world, world.knowledge).sha, "Knowledge untouched").toBe(kBefore);
});

test("the file viewer shows a skill's files read only; paths outside the folder are 404", async ({ owner, world }) => {
  await owner.goto("/skills/private/deploy");
  await expect(owner.locator(".aside .warn-note")).toContainText("It has scripts (scripts/run.sh)");
  await owner.locator('.file-tree a[title="scripts/run.sh"]').click();
  await expect(owner).toHaveURL(/\/skills\/private\/deploy\/files\/scripts\/run\.sh$/);
  await expect(owner.locator("article")).toContainText("A script. An agent using this skill may run it; Mixtape never does.");
  await expect(owner.locator("pre.file-text")).toHaveText("#!/bin/sh\necho deploy\n");
  await expect(owner.locator("dl.facts")).toContainText("scripts/run.sh");
  await shot(owner, "viewing scripts/run.sh");
  await owner.getByRole("link", { name: "Back to the skill" }).click();
  await expect(owner).toHaveURL(/\/skills\/private\/deploy$/);

  // SKILL.md renders as markdown.
  await owner.goto("/skills/private/deploy/files/SKILL.md");
  await expect(owner.locator("article.prose")).toContainText("Run the deploy script.");

  // Nothing outside the skill's folder, however the path is written. Sent as raw paths
  // through the identity proxy: a browser would fold the dots away before sending.
  for (const p of ["../../AGENTS.md", "..%2f..%2fAGENTS.md", "%2e%2e/%2e%2e/AGENTS.md", "scripts/../../pdf-tools/SKILL.md", "no-such-file.md"]) {
    const res = await rawGet(world, `/skills/private/deploy/files/${p}`, owner);
    expect(res.status, p).toBe(404);
    expect(res.body, p).not.toContain("Global agent instructions");
  }
});

test("a skill's other files can be added, edited, renamed and deleted, one commit each", async ({ owner, world }) => {
  const next = (page, name) => page.getByRole("button", { name, exact: true });
  await owner.goto("/skills/private/files-kit");
  await expect(owner.locator(".aside .warn-note")).toContainText("It has scripts (scripts/run.sh)");
  await shot(owner, "file list with Add a file");

  // Add: a path and text, then a confirmation, then one commit, sent.
  await owner.getByRole("link", { name: "Add a file…" }).click();
  await expect(title(owner)).toHaveText("Add a file to files-kit");
  await owner.getByLabel("Path in the skill").fill("references/usage.md");
  await owner.getByLabel("Text").fill("# Usage\n\nRun it once.");
  await press(owner, next(owner, "Next"), /\/skills\/private\/files-kit\/files$/);
  await expect(owner.locator(".confirm-list")).toContainText(`Add ~/Knowledge/${KIT}/references/usage.md`);
  await expect(owner.locator(".confirm-list")).toContainText("not executable");
  await shot(owner, "add confirmation");
  await press(owner, next(owner, "Add file"), /\/skills\/private\/files-kit\?saved=/);
  let commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Add files-kit/references/usage.md in Mixtape");
  expect(commit.files).toEqual([`${KIT}/references/usage.md`]);
  expect(atHead(world, world.knowledge, `${KIT}/references/usage.md`)).toBe("# Usage\n\nRun it once.");
  expect(remoteHead(world, "Knowledge")).toBe(commit.sha);

  // Edit it from its page.
  await owner.locator('.file-tree a[title="references/usage.md"]').click();
  await owner.getByRole("link", { name: "Edit references/usage.md" }).click();
  await expect(owner.getByLabel("File text")).toHaveValue(/Run it once\./);
  await shot(owner, "editing a file");
  await owner.getByLabel("File text").fill("# Usage\n\nRun it twice.\n");
  await press(owner, next(owner, "Save"), /\/skills\/private\/files-kit\?saved=/);
  commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Edit files-kit/references/usage.md in Mixtape");
  expect(commit.files).toEqual([`${KIT}/references/usage.md`]);

  // Rename the script: it stays executable.
  await owner.locator('.file-tree a[title="scripts/run.sh"]').click();
  await owner.getByRole("link", { name: "Rename…" }).click();
  await owner.getByLabel("New path in the skill").fill("bin/run.sh");
  await press(owner, next(owner, "Next"), /\/files$/);
  await expect(owner.locator(".confirm-list")).toContainText("It stays executable.");
  await shot(owner, "rename confirmation");
  await press(owner, next(owner, "Rename"), /\/skills\/private\/files-kit\?saved=/);
  commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Rename files-kit/scripts/run.sh to bin/run.sh in Mixtape");
  expect(git(world, world.knowledge, "ls-files", "-s", `${KIT}/bin/run.sh`)).toMatch(/^100755 /);
  await expect(owner.locator(".file-tree")).toContainText("bin/run.sh");

  // Delete the notes.
  await owner.locator('.file-tree a[title="references/usage.md"]').click();
  await owner.getByRole("link", { name: "Delete…" }).click();
  await expect(owner.locator(".confirm-list")).toContainText(`Delete ~/Knowledge/${KIT}/references/usage.md`);
  await shot(owner, "delete confirmation");
  await press(owner, next(owner, "Delete file"), /\/skills\/private\/files-kit\?saved=/);
  expect(lastCommit(world, world.knowledge).subject).toBe("Delete files-kit/references/usage.md in Mixtape");
  expect(fs.existsSync(path.join(world.knowledge, KIT, "references"))).toBe(false);

  // A path out of the skill is refused in place; nothing is committed.
  allowConsole(owner, REFUSED);
  const before = lastCommit(world, world.knowledge).sha;
  await owner.goto("/skills/private/files-kit/add");
  await owner.getByLabel("Path in the skill").fill("../escape.md");
  await owner.getByLabel("Text").fill("nope");
  await press(owner, next(owner, "Next"), /\/files$/);
  await expect(owner.getByRole("alert")).toContainText("isn't an allowed path");
  await expect(owner.getByLabel("Path in the skill")).toHaveValue("../escape.md");
  await shot(owner, "refused path");
  expect(lastCommit(world, world.knowledge).sha).toBe(before);
  expect(fs.existsSync(path.join(world.knowledge, "skills/escape.md"))).toBe(false);

  // SKILL.md can't be deleted: the page says so and offers no button.
  await owner.goto("/skills/private/files-kit/delete/SKILL.md");
  await expect(owner.getByRole("alert")).toContainText("SKILL.md can't be renamed or deleted");
  await expect(next(owner, "Delete file")).toHaveCount(0);

  // The editor and the confirmations never reach outside the folder, however written.
  for (const route of ["edit", "rename", "delete"]) {
    for (const p of ["../../../AGENTS.md", "..%2f..%2f..%2fAGENTS.md", "%2e%2e/%2e%2e/%2e%2e/AGENTS.md"]) {
      const res = await rawGet(world, `/skills/private/files-kit/${route}/${p}`, owner);
      expect(res.status, `${route} ${p}`).not.toBe(200);
      expect(res.body, `${route} ${p}`).not.toContain("Global agent instructions");
    }
  }
});

test("Delete… asks first, then removes the folder in one commit", async ({ owner, world }) => {
  await owner.goto("/skills/private/weekly-report");
  await owner.getByRole("link", { name: "Delete…" }).click();
  await expect(owner).toHaveURL(/\/skills\/confirm\?action=delete/);
  await expect(owner.locator(".confirm-list")).toContainText("skills/weekly-report");
  await shot(owner, "delete confirmation");
  await press(owner, owner.locator(".confirm-actions").getByRole("button", { name: /^Delete/ }), /\/skills(\?|$)/);
  await shot(owner, "weekly-report deleted");

  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Delete weekly-report in Mixtape");
  expect(commit.files).toEqual(["skills/weekly-report/SKILL.md"]);
  expect(fs.existsSync(path.join(world.knowledge, "skills/weekly-report"))).toBe(false);
  expect(remoteHead(world, "Knowledge")).toBe(commit.sha);
  expect((await owner.request.get("/skills/private/weekly-report")).status()).toBe(404);
});

test("Select: turning several skills off for an agent asks first, then one commit", async ({ owner, world }) => {
  await owner.goto("/skills");
  await owner.getByRole("link", { name: "Select" }).click();
  await expect(owner).toHaveURL(/select=1/);
  await pick(owner, "alpha").check();
  await pick(owner, "beta").check();
  await owner.locator("#bulk-agent").selectOption("codex");
  await shot(owner, "two chosen for Codex");
  await owner.locator("#bulk").getByRole("button", { name: "Turn off" }).click();
  await expect(owner).toHaveURL(/\/skills\/confirm/);
  await expect(title(owner)).toHaveText("Turn 2 skills off for Codex?");
  await shot(owner, "bulk off confirmation");
  await press(owner, owner.locator(".confirm-actions").getByRole("button", { name: "Turn off" }), /\/skills(\?|$)/);

  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Turn 2 skills off for Codex in Mixtape");
  expect(commit.files).toEqual(["mixtape/placements.toml"]);
  const toml = placements(world);
  for (const n of ["alpha", "beta"]) expect(tomlTable(toml, `global.${n}`)).toMatch(/^off = \["codex"\]$/m);
  expect(tomlTable(toml, "global.gamma")).toBe("");

  // Back on needs no confirmation.
  await owner.goto("/skills?select=1");
  await pick(owner, "alpha").check();
  await pick(owner, "beta").check();
  await owner.locator("#bulk-agent").selectOption("codex");
  await press(owner, owner.locator("#bulk").getByRole("button", { name: "Turn on" }), /\/skills(\?|$)/);
  expect(lastCommit(world, world.knowledge).subject).toBe("Turn 2 skills on for Codex in Mixtape");
  for (const n of ["alpha", "beta"]) expect(tomlTable(placements(world), `global.${n}`)).toBe("");
});

test("Select: moving skills into a project asks first; the project commits first", async ({ owner, world }) => {
  const kBefore = lastCommit(world, world.knowledge).sha;
  const sBefore = lastCommit(world, shop(world)).sha;
  await owner.goto("/skills?select=1");
  await pick(owner, "gamma").check();
  await owner.locator("#bulk-to").selectOption("shop");
  await owner.locator("#bulk").getByRole("button", { name: "Move" }).click();
  await expect(owner).toHaveURL(/\/skills\/confirm/);
  await expect(title(owner)).toHaveText(/^Move 1 skill to /);
  await expect(owner.locator(".confirm-list")).toContainText("gamma");
  await shot(owner, "move confirmation");
  await press(owner, owner.locator(".confirm-actions").getByRole("button", { name: /^Move/ }), /\/skills(\?|$)/);
  await shot(owner, "gamma moved");

  expect(commitsSince(world, shop(world), sBefore)).toEqual([expect.stringMatching(/^Move gamma to /)]);
  expect(commitsSince(world, world.knowledge, kBefore)).toEqual([expect.stringMatching(/^Move gamma to /)]);
  expect(filesOf(world, shop(world))).toEqual([".agents/skills/gamma/SKILL.md"]);
  expect(filesOf(world, world.knowledge)).toEqual(["skills/gamma/SKILL.md"]);
  expect(fs.existsSync(path.join(world.knowledge, "skills/gamma"))).toBe(false);
  // The destination committed first.
  const shopTime = Number(git(world, shop(world), "log", "-1", "--format=%ct"));
  const kTime = Number(git(world, world.knowledge, "log", "-1", "--format=%ct"));
  expect(shopTime).toBeLessThanOrEqual(kTime);
});

test("Select: deleting skills asks first and removes them in one commit", async ({ owner, world }) => {
  await owner.goto("/skills?select=1");
  await pick(owner, "alpha").check();
  await pick(owner, "delta").check();
  await owner.locator("#bulk").getByRole("button", { name: "Delete" }).click();
  await expect(owner).toHaveURL(/\/skills\/confirm/);
  await expect(title(owner)).toHaveText("Delete 2 skills?");
  await expect(owner.locator(".confirm-list")).toContainText("alpha");
  await expect(owner.locator(".confirm-list")).toContainText("delta");
  await shot(owner, "bulk delete confirmation");
  // Cancel first: nothing happens.
  const before = lastCommit(world, world.knowledge).sha;
  await owner.locator(".confirm-actions").getByRole("link", { name: "Cancel" }).click();
  expect(lastCommit(world, world.knowledge).sha).toBe(before);

  await owner.goto("/skills?select=1");
  await pick(owner, "alpha").check();
  await pick(owner, "delta").check();
  await owner.locator("#bulk").getByRole("button", { name: "Delete" }).click();
  await press(owner, owner.locator(".confirm-actions").getByRole("button", { name: "Delete 2 skills" }), /\/skills(\?|$)/);
  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Delete alpha and delta in Mixtape");
  expect(commit.files.sort()).toEqual(["skills/alpha/SKILL.md", "skills/delta/SKILL.md"]);
  for (const n of ["alpha", "delta"]) expect(fs.existsSync(path.join(world.knowledge, `skills/${n}`))).toBe(false);
  expect(fs.existsSync(path.join(world.knowledge, "skills/beta/SKILL.md"))).toBe(true);
  expect(remoteHead(world, "Knowledge")).toBe(commit.sha);
});

test("Select with nothing chosen is refused in place", async ({ owner, world }) => {
  allowConsole(owner, REFUSED);
  const before = lastCommit(world, world.knowledge).sha;
  await owner.goto("/skills?select=1");
  await owner.locator("#bulk").getByRole("button", { name: "Turn off" }).click();
  await expect(owner.locator("#bulk [data-error]")).toHaveText("Pick at least one skill first.");
  await shot(owner, "nothing chosen");
  expect(lastCommit(world, world.knowledge).sha).toBe(before);
});

test("Duplicate skill copies its folder in one commit and Copy raw markdown is present", async ({ owner, world }) => {
  await owner.goto("/skills/private/deploy");
  await expect(owner.getByRole("button", { name: "Copy raw markdown" })).toBeVisible();
  const dup = owner.locator('details[data-key="duplicate-skill"]');
  await dup.locator("summary").click();
  await dup.locator('input[name="name"]').fill("deploy-clone");
  await press(owner, dup.getByRole("button", { name: "Duplicate", exact: true }), /\/skills\/private\/deploy-clone(\?|$)/);
  await expect(title(owner)).toHaveText("deploy-clone");
  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Duplicate skill deploy as deploy-clone in Mixtape");
  expect(fs.readFileSync(path.join(world.knowledge, "skills/deploy-clone/SKILL.md"), "utf8")).toContain("name: deploy-clone");
  expect(fs.existsSync(path.join(world.knowledge, "skills/deploy-clone/scripts/run.sh"))).toBe(true);
});

const sw = (page, agent, skill) => page.getByRole("switch", { name: `${agent} uses ${skill}` });
const allAgents = (page, skill) => page.locator(".aside").getByRole("switch", { name: `Every agent uses ${skill}` });

test("per-agent, every-agent, list-row and drawer switches toggle optimistically in one commit each", async ({ owner, world }) => {
  // 1. Per-agent switch on skill detail page.
  await owner.goto("/skills/private/pdf-tools");
  for (const agent of ["Claude", "Codex", "Pi"]) await expect(sw(owner, agent, "pdf-tools")).toHaveAttribute("aria-checked", "true");
  await expect(allAgents(owner, "pdf-tools")).toHaveAttribute("aria-checked", "true");
  await shot(owner, "every agent has pdf-tools");

  await flip(owner, sw(owner, "Codex", "pdf-tools"));
  await expect(sw(owner, "Codex", "pdf-tools")).toHaveAttribute("aria-checked", "false");
  await expect(sw(owner, "Claude", "pdf-tools")).toHaveAttribute("aria-checked", "true");
  await shot(owner, "Codex switched off");
  let commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Turn pdf-tools off for Codex in Mixtape");
  expect(commit.files).toEqual(["mixtape/placements.toml"]);
  expect(tomlTable(placements(world), "global.pdf-tools")).toMatch(/^off = \["codex"\]$/m);
  expect(remoteHead(world, "Knowledge"), "the change was sent").toBe(commit.sha);

  await flip(owner, sw(owner, "Codex", "pdf-tools"));
  await expect(sw(owner, "Codex", "pdf-tools")).toHaveAttribute("aria-checked", "true");
  expect(lastCommit(world, world.knowledge).subject).toBe("Turn pdf-tools on for Codex in Mixtape");
  expect(tomlTable(placements(world), "global.pdf-tools"), "no exception left").toBe("");

  // 2. Every-agent switch on skill detail page.
  await owner.goto("/skills/private/deploy");
  await flip(owner, allAgents(owner, "deploy"));
  for (const agent of ["Claude", "Codex", "Pi"]) await expect(sw(owner, agent, "deploy")).toHaveAttribute("aria-checked", "false");
  await shot(owner, "deploy off for every agent");
  commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Turn deploy off for every agent in Mixtape");
  for (const id of ["claude-code", "codex", "pi"]) expect(tomlTable(placements(world), "global.deploy")).toContain(`"${id}"`);

  await flip(owner, allAgents(owner, "deploy"));
  await expect(allAgents(owner, "deploy")).toHaveAttribute("aria-checked", "true");
  expect(lastCommit(world, world.knowledge).subject).toBe("Turn deploy on for every agent in Mixtape");
  expect(tomlTable(placements(world), "global.deploy")).toBe("");

  // 3. List row switch toggles in place without a confirm page.
  await owner.goto("/skills");
  const rowSwitch = (skill) => owner.locator("#results li", { has: owner.locator(".row-name", { hasText: new RegExp(`^${skill}$`) }) }).getByRole("switch", { name: `Every agent uses ${skill}` });
  await expect(rowSwitch("pdf-tools")).toHaveAttribute("aria-checked", "true");
  const before = lastCommit(world, world.knowledge).sha;
  await flip(owner, rowSwitch("pdf-tools"));
  expect(new URL(owner.url()).pathname).toBe("/skills");
  await expect(owner.getByRole("button", { name: "Turn off" })).toHaveCount(0);
  await expect(rowSwitch("pdf-tools")).toHaveAttribute("aria-checked", "false");
  await expect(rowSwitch("deploy")).toHaveAttribute("aria-checked", "true");
  await shot(owner, "pdf-tools off on the list");
  commit = lastCommit(world, world.knowledge);
  expect(commit.sha).not.toBe(before);
  expect(commit.subject).toBe("Turn pdf-tools off for every agent in Mixtape");
  for (const id of ["claude-code", "codex", "pi"]) expect(tomlTable(placements(world), "global.pdf-tools")).toContain(`"${id}"`);
  expect(remoteHead(world, "Knowledge")).toBe(commit.sha);

  await flip(owner, rowSwitch("pdf-tools"));
  await expect(rowSwitch("pdf-tools")).toHaveAttribute("aria-checked", "true");
  expect(tomlTable(placements(world), "global.pdf-tools")).toBe("");

  // 4. Per-agent switch inside a Skills row drawer keeps the row open.
  const row = owner.locator("#results details.row", { has: owner.locator(".row-name", { hasText: /^deploy$/ }) });
  await row.locator(":scope > summary").click();
  await flip(owner, sw(owner, "Codex", "deploy"));
  expect(new URL(owner.url()).pathname).toBe("/skills");
  await expect(owner.locator("#results details.row[open]", { has: owner.locator(".row-name", { hasText: /^deploy$/ }) })).toHaveCount(1);
  await expect(sw(owner, "Codex", "deploy")).toHaveAttribute("aria-checked", "false");
  await expect(sw(owner, "Claude", "deploy")).toHaveAttribute("aria-checked", "true");
  await shot(owner, "deploy off for Codex on the list");
  expect(lastCommit(world, world.knowledge).subject).toBe("Turn deploy off for Codex in Mixtape");
  expect(tomlTable(placements(world), "global.deploy")).toMatch(/^off = \["codex"\]$/m);

  await flip(owner, sw(owner, "Codex", "deploy"));
  await expect(sw(owner, "Codex", "deploy")).toHaveAttribute("aria-checked", "true");
  expect(tomlTable(placements(world), "global.deploy")).toBe("");
});

test("Use in… scopes to chosen projects, returns globally, or moves folder into one project", async ({ owner, world }) => {
  await owner.goto("/skills/private/deploy");
  await owner.getByText("Use in…").click();
  const form = owner.locator("form.use-form");
  await form.getByLabel("Only these projects").check();
  await form.getByRole("checkbox", { name: "notes" }).check();
  await shot(owner, "use in: only notes");
  await flip(owner, form.getByRole("button", { name: "Apply" }));
  expect(new URL(owner.url()).pathname, "no page load").toBe("/skills/private/deploy");
  await shot(owner, "deploy only in notes");
  let commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Use deploy only in notes in Mixtape");
  expect(commit.files).toEqual(["mixtape/placements.toml"]);
  expect(tomlTable(placements(world), "global.deploy")).toMatch(/^only-projects = \["notes"\]$/m);

  await owner.getByText("Use in…").click();
  await expect(form.getByLabel("Only these projects")).toBeChecked();
  await form.getByLabel("Globally").check();
  await flip(owner, form.getByRole("button", { name: "Apply" }));
  expect(lastCommit(world, world.knowledge).subject).toBe("Use deploy globally in Mixtape");
  expect(tomlTable(placements(world), "global.deploy")).toBe("");

  const kBefore = lastCommit(world, world.knowledge).sha;
  const shopBefore = lastCommit(world, shop(world)).sha;
  await owner.goto("/skills/private/pdf-tools");
  await owner.getByText("Use in…").click();
  await form.getByLabel("One project only").check();
  await form.getByLabel("Which project").selectOption("shop");
  await press(owner, form.getByRole("button", { name: "Apply" }), /\/skills\/shop\/pdf-tools\?.*used=project/);
  await expect(flash(owner)).toContainText("Moved into the project");
  await expect(owner.locator("dl.facts")).toContainText("The shop repo");
  await shot(owner, "pdf-tools moved into shop");

  expect(lastCommit(world, world.knowledge).sha).not.toBe(kBefore);
  expect(lastCommit(world, shop(world)).sha).not.toBe(shopBefore);
  expect(filesOf(world, shop(world))).toEqual([".agents/skills/pdf-tools/SKILL.md"]);
  expect(filesOf(world, world.knowledge)).toContain("skills/pdf-tools/SKILL.md");
  expect(fs.existsSync(path.join(world.knowledge, "skills/pdf-tools"))).toBe(false);
  expect(fs.readFileSync(path.join(shop(world), ".agents/skills/pdf-tools/SKILL.md"), "utf8")).toContain("name: pdf-tools");
});

/** A GET through the identity proxy with the path exactly as written, with the owner's cookies. */
async function rawGet(world, p, page) {
  const cookies = (await page.context().cookies(world.url)).map((c) => `${c.name}=${c.value}`).join("; ");
  return new Promise((resolve, reject) => {
    const req = http.request({ host: "127.0.0.1", port: world.port, path: p, method: "GET", headers: { cookie: cookies } }, (res) => {
      let body = "";
      res.on("data", (c) => (body += c));
      res.on("end", () => resolve({ status: res.statusCode, body }));
    });
    req.on("error", reject);
    req.end();
  });
}
