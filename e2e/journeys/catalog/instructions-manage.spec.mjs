// Managing instructions (documents/skills.md, "Bringing things in · Instructions"): an
// agent's own home file → "Use Global instead"; a project's CLAUDE.md merged into its
// AGENTS.md or made AGENTS.md; "Move to Global"; "Copy to this project"; and the option
// for Claude Code to read a project's AGENTS.md. Each goes through a confirmation that
// shows the text, and lands as commits in the repos that own the files.
//
// Seed: Claude Code and Codex set up on the hub's machine, Codex with an AGENTS.md of its
// own (one line already in Global, one not); shop gets a CLAUDE.md next to its AGENTS.md;
// a second project, notes, has only a CLAUDE.md.

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { git } from "../../lib/world.mjs";
import { atHead, lastCommit } from "../../lib/catalog.mjs";
import {
  addProject,
  agentsOnHub,
  clean,
  commitSeed,
  commitsSince,
  filesOf,
  placements,
  press,
  remoteHead,
  tomlTable,
  tracked,
  write,
} from "../../lib/library.mjs";

const CODEX = "# Codex instructions\n\n- Always use the simplest solution that works.\n- Use rg instead of grep.\n";
const SHOP_CLAUDE = "# Shop (Claude)\n\n- The checkout flow lives in web/checkout/.\n";
const NOTES_CLAUDE = "# Notes app\n\n- Notes are Markdown files under data/.\n";

test.use({
  worldOptions: {
    tag: "instructions-manage",
    seedWith: (world) => {
      agentsOnHub(world, ".claude", ".codex");
      write(path.join(world.home, ".codex/AGENTS.md"), CODEX);
      write(path.join(world.projectsDir, "shop/CLAUDE.md"), SHOP_CLAUDE);
      commitSeed(world, path.join(world.projectsDir, "shop"), "Add CLAUDE.md");
      addProject(world, "notes", { "CLAUDE.md": NOTES_CLAUDE });
    },
  },
});
test.describe.configure({ mode: "serial" });

const title = (page) => page.locator("header.masthead h1");
const section = (page, name) => page.locator("section.section", { has: page.locator("h2", { hasText: name }) });
const confirmButton = (page, name) => page.locator("form.instr-confirm").getByRole("button", { name, exact: true });
const shop = (world) => path.join(world.projectsDir, "shop");
const notes = (world) => path.join(world.projectsDir, "notes");
const read = (file) => fs.readFileSync(file, "utf8");

test("Use Global instead adds an agent's own file to Global, once", async ({ owner, world }) => {
  await owner.goto("/instructions");
  const own = section(owner, "Agents' own files");
  await expect(own.locator(".row-name")).toHaveText(["Codex"]);
  await shot(owner, "Codex has its own file");
  await own.getByRole("link", { name: /Codex/ }).click();
  await expect(owner).toHaveURL(/\/instructions\/global\/codex\/use-global$/);
  await expect(owner.locator("form.instr-confirm")).toContainText("~/.codex/AGENTS.md's text is added to the end of Global.");
  await expect(owner.locator("pre.instr-preview")).toContainText("Use rg instead of grep.");
  await shot(owner, "use Global instead: confirm");

  await press(owner, confirmButton(owner, "Use Global instead"), /\/instructions/);
  await shot(owner, "Codex's lines in Global");
  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Add ~/.codex/AGENTS.md's instructions to Global");
  expect(commit.files).toEqual(["AGENTS.md"]);
  const global = atHead(world, world.knowledge, "AGENTS.md");
  expect(global).toContain("Always use the simplest solution that works.\n\n<!-- mixtape: from ~/.codex/AGENTS.md -->\n\n# Codex instructions");
  expect(global).toContain("- Use rg instead of grep.");
  expect(remoteHead(world, "Knowledge"), "sent").toBe(commit.sha);
  // Asked again, nothing would be added: Global holds every line now.
  await owner.goto("/instructions/global/codex/use-global");
  await expect(owner.locator("form.instr-confirm")).toContainText("Every line of ~/.codex/AGENTS.md is already in Global, so Global stays as it is.");
  // The hub's own Codex file is left for mixtaped to swap for the link.
  expect(read(path.join(world.home, ".codex/AGENTS.md"))).toBe(CODEX);
});

test("a project's CLAUDE.md merges into its AGENTS.md", async ({ owner, world }) => {
  const before = lastCommit(world, shop(world)).sha;
  await owner.goto("/instructions?scope=shop");
  await section(owner, "This project").getByRole("link", { name: /CLAUDE\.md/ }).click();
  await expect(title(owner)).toHaveText("shop · CLAUDE.md");
  await owner.getByRole("link", { name: "Merge into AGENTS.md" }).click();
  await expect(owner).toHaveURL(/\/instructions\/shop\/CLAUDE\.md\/to-agents$/);
  await expect(owner.locator("form.instr-confirm")).toContainText("CLAUDE.md's text is added to the end of AGENTS.md, then CLAUDE.md is deleted.");
  await shot(owner, "merge CLAUDE.md: confirm");
  await press(owner, confirmButton(owner, "Merge into AGENTS.md"), /\/instructions\/shop\/AGENTS\.md/);
  await expect(owner.locator("article.prose")).toContainText("The checkout flow lives in web/checkout/.");
  await shot(owner, "shop AGENTS.md after the merge");

  expect(commitsSince(world, shop(world), before)).toEqual(["Merge CLAUDE.md into AGENTS.md in Mixtape"]);
  expect(filesOf(world, shop(world))).toEqual(["AGENTS.md", "CLAUDE.md"]);
  const agents = atHead(world, shop(world), "AGENTS.md");
  expect(agents).toContain("Run the tests before committing.");
  expect(agents).toContain("<!-- mixtape: from CLAUDE.md");
  expect(agents).toContain("- The checkout flow lives in web/checkout/.");
  expect(tracked(world, shop(world), "CLAUDE.md")).toBe(false);
  expect(fs.existsSync(path.join(shop(world), "CLAUDE.md"))).toBe(false);
  expect(clean(world, shop(world))).toBe(true);
});

test("a project's only CLAUDE.md becomes its AGENTS.md", async ({ owner, world }) => {
  await owner.goto("/instructions/notes/CLAUDE.md");
  await owner.getByRole("link", { name: "Make it AGENTS.md" }).click();
  await expect(owner.locator("form.instr-confirm")).toContainText("CLAUDE.md becomes AGENTS.md, so every agent reads it.");
  await shot(owner, "make it AGENTS.md: confirm");
  await press(owner, confirmButton(owner, "Make it AGENTS.md"), /\/instructions\/notes\/AGENTS\.md/);
  await shot(owner, "notes AGENTS.md");

  const commit = lastCommit(world, notes(world));
  expect(commit.subject).toBe("Rename CLAUDE.md to AGENTS.md in Mixtape");
  expect(git(world, notes(world), "show", "--name-status", "--format=", "HEAD"), "git sees a rename").toMatch(/^R\d+\tCLAUDE\.md\tAGENTS\.md$/);
  expect(atHead(world, notes(world), "AGENTS.md")).toBe(NOTES_CLAUDE.trimEnd());
  expect(tracked(world, notes(world), "CLAUDE.md")).toBe(false);
});

test("Move to Global adds the project's text to Global, then deletes the project's file", async ({ owner, world }) => {
  const kBefore = lastCommit(world, world.knowledge).sha;
  const sBefore = lastCommit(world, shop(world)).sha;
  await owner.goto("/instructions/shop/AGENTS.md");
  await owner.getByRole("link", { name: "Move to Global" }).click();
  await expect(owner).toHaveURL(/\/instructions\/shop\/AGENTS\.md\/to-global$/);
  await expect(owner.locator("form.instr-confirm")).toContainText("AGENTS.md's text is added to the end of Global, then AGENTS.md is deleted from shop.");
  await expect(owner.locator("form.instr-confirm")).toContainText("Two commits, Global first, then shop; git can undo both.");
  await shot(owner, "move to Global: confirm");
  await press(owner, confirmButton(owner, "Move to Global"), /\/instructions\/global\/AGENTS\.md/);
  await expect(owner.locator("article.prose")).toContainText("Run the tests before committing.");
  await shot(owner, "Global after the move");

  expect(commitsSince(world, world.knowledge, kBefore)).toEqual(["Add shop/AGENTS.md to Global"]);
  expect(commitsSince(world, shop(world), sBefore)).toEqual(["Move AGENTS.md to Global in Mixtape"]);
  const global = atHead(world, world.knowledge, "AGENTS.md");
  expect(global).toContain("<!-- mixtape: from shop/AGENTS.md");
  expect(global).toContain("Run the tests before committing.");
  expect(tracked(world, shop(world), "AGENTS.md")).toBe(false);
  // Global first: Knowledge's commit is no later than shop's.
  expect(Number(git(world, world.knowledge, "log", "-1", "--format=%ct"))).toBeLessThanOrEqual(Number(git(world, shop(world), "log", "-1", "--format=%ct")));
  expect(remoteHead(world, "Knowledge")).toBe(lastCommit(world, world.knowledge).sha);
});

test("Copy to this project puts Global's text in the project's AGENTS.md; Global stays", async ({ owner, world }) => {
  const globalBefore = atHead(world, world.knowledge, "AGENTS.md");
  await owner.goto("/instructions?scope=shop");
  await section(owner, "Global").getByRole("link", { name: "Copy to this project" }).click();
  await expect(owner).toHaveURL(/\/instructions\/shop\/AGENTS\.md\/from-global$/);
  await expect(owner.locator("form.instr-confirm")).toContainText("Global's text is added to the end of shop's AGENTS.md. Global stays as it is.");
  await shot(owner, "copy to this project: confirm");
  await press(owner, confirmButton(owner, "Copy to this project"), /\/instructions\/shop\/AGENTS\.md/);
  await shot(owner, "shop AGENTS.md from Global");

  const commit = lastCommit(world, shop(world));
  expect(commit.subject).toBe("Copy Global's instructions into AGENTS.md in Mixtape");
  expect(commit.files).toEqual(["AGENTS.md"]);
  expect(atHead(world, shop(world), "AGENTS.md")).toContain("Always use the simplest solution that works.");
  expect(atHead(world, world.knowledge, "AGENTS.md")).toBe(globalBefore);
});

test("a new CLAUDE.local.md is written in the project but kept out of git", async ({ owner, world }) => {
  const before = lastCommit(world, shop(world)).sha;
  await owner.goto("/instructions?scope=shop");
  await section(owner, "This project").getByRole("link", { name: "New CLAUDE.local.md" }).click();
  await expect(owner).toHaveURL(/\/instructions\/shop\/CLAUDE\.local\.md\/create$/);
  await expect(owner.locator("form.instr-confirm")).toContainText("so git can't undo it; delete the file to undo.");
  await owner.getByLabel("The new file's text").fill("# Just me\n\nUse the staging database.\n");
  await shot(owner, "new CLAUDE.local.md");
  await press(owner, confirmButton(owner, "Create"), /\/instructions\/shop\/CLAUDE\.local\.md\?local=1/);
  await shot(owner, "CLAUDE.local.md created");

  expect(read(path.join(shop(world), "CLAUDE.local.md"))).toContain("Use the staging database.");
  expect(read(path.join(shop(world), ".git/info/exclude"))).toMatch(/^\/CLAUDE\.local\.md$/m);
  expect(lastCommit(world, shop(world)).sha, "nothing committed").toBe(before);
  expect(clean(world, shop(world)), "git doesn't see it").toBe(true);
});

test("Claude Code's AGENTS.md option autosaves on change as one commit of placements.toml", async ({ owner, world }) => {
  await owner.goto("/instructions");
  const option = section(owner, "More settings");
  await expect(option).toBeVisible();
  await expect(option.getByRole("button", { name: "Save" })).toHaveCount(0);
  await shot(owner, "Claude's option");
  const select = option.getByLabel("Claude Code reads a project's AGENTS.md");
  await select.selectOption("alongside");
  await expect(owner.locator("[data-optimistic-status]")).toContainText(/Synced|Saved/);
  await owner.reload();
  await expect(section(owner, "More settings").getByLabel("Claude Code reads a project's AGENTS.md")).toHaveValue("alongside");
  await shot(owner, "Claude reads AGENTS.md alongside");

  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Claude Code reads AGENTS.md: alongside");
  expect(commit.files).toEqual(["mixtape/placements.toml"]);
  expect(tomlTable(placements(world), "instructions")).toMatch(/^claude-reads-agents-md = "alongside"$/m);
  expect(remoteHead(world, "Knowledge")).toBe(commit.sha);
});

