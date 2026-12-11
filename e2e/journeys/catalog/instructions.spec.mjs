// Instructions: reading, editing, reader status, and managing instruction files
// (Use Global instead, merge/rename CLAUDE.md into AGENTS.md, Move to Global,
// Copy to this project, New CLAUDE.local.md, and Claude Code's AGENTS.md option).

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { git } from "../../lib/world.mjs";
import { atHead, lastCommit, openEditor, saveText, section, title } from "../../lib/catalog.mjs";
import {
  addProject,
  agentsOnHub,
  clean,
  commitSeed,
  commitsSince,
  expectPushed,
  filesOf,
  placements,
  press,
  tomlTable,
  tracked,
  write,
} from "../../lib/library.mjs";

test.use({
  worldOptions: {
    tag: "instructions",
    seedWith: (world) => {
      addProject(world, "notes", { "CLAUDE.md": NOTES_CLAUDE });
      addProject(world, "docs", { "CLAUDE.md": DOCS_CLAUDE });
    },
  },
});
test.describe.configure({ mode: "serial" });

const CODEX = "# Codex instructions\n\n- Always use the simplest solution that works.\n- Use rg instead of grep.\n";
const SHOP_CLAUDE = "# Shop (Claude)\n\n- The checkout flow lives in web/checkout/.\n";
const NOTES_CLAUDE = "# Notes app\n\n- Notes are Markdown files under data/.\n";
const DOCS_CLAUDE = "# Docs site\n\n- Keep examples runnable.\n";

const confirmButton = (page, name) => page.locator("form.instr-confirm").getByRole("button", { name, exact: true });
const shop = (world) => path.join(world.projectsDir, "shop");
const notes = (world) => path.join(world.projectsDir, "notes");
const docs = (world) => path.join(world.projectsDir, "docs");
const read = (file) => fs.readFileSync(file, "utf8");
const instructionRow = (container, dom) => container.locator(`li[data-row="${dom}"]`);
async function openInstruction(container, dom, file) {
  const row = instructionRow(container, dom);
  await row.locator("details.row > summary").click();
  await row.locator(".drawer").getByRole("link", { name: `Open ${file}`, exact: true }).click();
}

test("the list shows the global file, and Showing adds the project's", async ({ owner }) => {
  await owner.goto("/");
  await owner.getByRole("link", { name: "Instructions" }).first().click();
  await expect(title(owner)).toHaveText("Instructions");
  const global = section(owner, "Global");
  await expect(global.locator(".row-name")).toHaveText(["AGENTS.md"]);
  await expect(instructionRow(global, "global--AGENTS-md").locator(".instr-size")).toBeVisible();
  await shot(owner, "instructions global");

  await owner.getByLabel("Scope").selectOption("shop");
  await expect(owner).toHaveURL(/[?&]scope=shop/);
  const project = section(owner, "This project");
  await expect(project.locator(".row-name")).toHaveText(["AGENTS.md"]);
  const shopRow = instructionRow(project, "shop--AGENTS-md");
  await expect(shopRow.locator(".instr-size")).toBeVisible();
  await shopRow.locator("details.row > summary").click();
  await expect(shopRow.locator(".drawer").getByRole("link", { name: "Open AGENTS.md", exact: true })).toHaveAttribute(
    "href",
    "/instructions/shop/AGENTS.md",
  );
  await expect(owner.locator(".title-totals")).toContainText("2 files");
  await shot(owner, "instructions for shop");
});

test("each file has its own page", async ({ owner }) => {
  await owner.goto("/instructions");
  await openInstruction(owner, "global--AGENTS-md", "AGENTS.md");
  await expect(owner).toHaveURL(/\/instructions\/global\/AGENTS\.md$/);
  await expect(title(owner)).toHaveText("Global AGENTS.md");
  await expect(owner.locator("article.prose h1")).toHaveText("Global agent instructions");
  await expect(owner.locator("dl.facts")).toContainText("~/Knowledge/AGENTS.md");
  await expect(owner.locator("dl.facts")).toContainText(/\bB\b|\bKB\b/);
  await shot(owner, "global AGENTS.md");

  await owner.goto("/instructions?scope=shop");
  await openInstruction(owner, "shop--AGENTS-md", "AGENTS.md");
  await expect(title(owner)).toHaveText("shop · AGENTS.md");
  await expect(owner.locator("article.prose")).toContainText("Run the tests before committing.");
  await expect(owner.locator("dl.facts")).toContainText("~/Projects/shop/AGENTS.md");
  await shot(owner, "shop AGENTS.md");

  await owner.getByRole("link", { name: "All instructions" }).click();
  await expect(owner).toHaveURL(/\/instructions$/);

  expect((await owner.request.get("/instructions/no-such-project/AGENTS.md")).status()).toBe(404);
  expect((await owner.request.get("/instructions/global/CLAUDE.md")).status()).toBe(404);
});

test("saving the global file commits it to Knowledge and sends it", async ({ owner, world }) => {
  await owner.goto("/instructions/global/AGENTS.md");
  const editor = await openEditor(owner, "Global AGENTS.md");
  await expect(editor).toHaveValue(/# Global agent instructions/);
  await expect(owner.locator(".editor-bar")).toContainText("~/Knowledge/AGENTS.md");
  await shot(owner, "editing global AGENTS.md");

  const text = "# Global agent instructions\n\nAlways use the simplest solution that works.\n\nRead the strategy first.\n";
  await saveText(owner, text);
  await expect(owner).toHaveURL(/\/instructions\/global\/AGENTS\.md\?saved=[0-9a-f]+.*sent=1/);
  await expect(owner.locator(".flash")).toHaveText("Saved");
  await expect(owner.locator("article.prose")).toContainText("Read the strategy first.");
  await shot(owner, "global AGENTS.md saved");

  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Edit global AGENTS.md in Mixtape");
  expect(commit.files).toEqual(["AGENTS.md"]);
  expect(atHead(world, world.knowledge, "AGENTS.md")).toContain("Read the strategy first.");
  await expectPushed(world, commit.sha);
});

test("saving a project's file commits it to the project's main", async ({ owner, world }) => {
  await owner.goto("/instructions/shop/AGENTS.md");
  await openEditor(owner, "shop · AGENTS.md");
  await expect(owner.locator(".editor-note")).toHaveText("Saving commits to shop's main branch.");
  await saveText(owner, "# Shop\n\nRun the tests before committing.\n\nNever touch the payments table.\n");
  const commit = lastCommit(world, shop(world));
  await expect(owner.locator(".flash")).toHaveText(`Saved and committed as ${commit.sha.slice(0, 10)}.`);
  await expect(owner.locator("article.prose")).toContainText("Never touch the payments table.");
  await shot(owner, "shop AGENTS.md saved");

  expect(commit.subject).toBe("Edit shop AGENTS.md in Mixtape");
  expect(commit.files).toEqual(["AGENTS.md"]);
  expect(atHead(world, shop(world), "AGENTS.md")).toContain("Never touch the payments table.");
});

test("the file's page says how each agent reads the global file, and the list marks them", async ({ owner, world }) => {
  const claude = path.join(world.home, ".claude");
  const codex = path.join(world.home, ".codex");
  fs.mkdirSync(claude, { recursive: true });
  fs.mkdirSync(codex, { recursive: true });
  fs.symlinkSync(path.join(world.knowledge, "AGENTS.md"), path.join(claude, "CLAUDE.md"));
  await expect
    .poll(
      async () => {
        await owner.goto("/instructions/global/AGENTS.md");
        const claudeRow = owner.locator(".instr-toggles li").filter({ hasText: "Claude" });
        return (await claudeRow.count()) ? claudeRow.innerText() : "";
      },
      { timeout: 6000, intervals: [300, 500, 1000] },
    )
    .toMatch(/reads it through/);
  const toggles = owner.locator(".instr-toggles li");
  await expect(toggles.filter({ hasText: "Claude" }).locator(".instr-state")).toHaveText("reads it through ~/.claude/CLAUDE.md, a link to it");
  await expect(toggles.filter({ hasText: "Codex" }).locator(".instr-state")).toHaveText("no ~/.codex/AGENTS.md yet; mxtp links it");
  await shot(owner, "agents reading the global file");

  await owner.goto("/instructions");
  const row = instructionRow(owner, "global--AGENTS-md").locator("details.row > summary");
  await shot(owner, "only Claude reads it");
  await expect(row.locator(".row-flag")).toHaveCount(0);
  await expect(row.getByRole("img", { name: "Every agent has it" })).toHaveCount(0);

  fs.symlinkSync(path.join(world.knowledge, "AGENTS.md"), path.join(codex, "AGENTS.md"));
  await expect
    .poll(
      async () => {
        await owner.reload();
        return instructionRow(owner, "global--AGENTS-md").locator("details.row > summary").getByRole("img", { name: "Every agent has it" }).count();
      },
      { timeout: 6000, intervals: [300, 500, 1000] },
    )
    .toBe(1);
  await shot(owner, "every agent reads it");

  // Prepare for management tests: Codex has its own file, shop has CLAUDE.md.
  fs.rmSync(path.join(codex, "AGENTS.md"), { force: true });
  agentsOnHub(world, ".claude", ".codex");
  write(path.join(world.home, ".codex/AGENTS.md"), CODEX);
  write(path.join(shop(world), "CLAUDE.md"), SHOP_CLAUDE);
  commitSeed(world, shop(world), "Add CLAUDE.md");
  await expect
    .poll(
      async () => {
        await owner.goto("/instructions");
        return section(owner, "Agents' own files").locator(".row-name").count();
      },
      { timeout: 6000, intervals: [300, 500, 1000] },
    )
    .toBe(1);
});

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
  expect(global).toContain("<!-- mixtape: from ~/.codex/AGENTS.md -->\n\n# Codex instructions");
  expect(global).toContain("- Use rg instead of grep.");
  await expectPushed(world, commit.sha);
  await owner.goto("/instructions/global/codex/use-global");
  await expect(owner.locator("form.instr-confirm")).toContainText("Every line of ~/.codex/AGENTS.md is already in Global, so Global stays as it is.");
  expect(read(path.join(world.home, ".codex/AGENTS.md"))).toBe(CODEX);
});

test("a project's CLAUDE.md merges into its AGENTS.md, and a solo CLAUDE.md becomes AGENTS.md", async ({ owner, world }) => {
  const before = lastCommit(world, shop(world)).sha;
  await owner.goto("/instructions?scope=shop");
  await openInstruction(section(owner, "This project"), "shop--CLAUDE-md", "CLAUDE.md");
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

test("Move to Global, Copy to this project, New CLAUDE.local.md, and Claude Code's option", async ({ owner, world }) => {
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
  expect(Number(git(world, world.knowledge, "log", "-1", "--format=%ct"))).toBeLessThanOrEqual(Number(git(world, shop(world), "log", "-1", "--format=%ct")));
  await expectPushed(world, lastCommit(world, world.knowledge).sha);

  const globalBefore = atHead(world, world.knowledge, "AGENTS.md");
  await owner.goto("/instructions?scope=shop");
  await section(owner, "Global").getByRole("link", { name: "Copy to this project" }).click();
  await expect(owner).toHaveURL(/\/instructions\/shop\/AGENTS\.md\/from-global$/);
  await expect(owner.locator("form.instr-confirm")).toContainText("Global's text is added to the end of shop's AGENTS.md. Global stays as it is.");
  await shot(owner, "copy to this project: confirm");
  await press(owner, confirmButton(owner, "Copy to this project"), /\/instructions\/shop\/AGENTS\.md/);
  await shot(owner, "shop AGENTS.md from Global");

  let commit = lastCommit(world, shop(world));
  expect(commit.subject).toBe("Copy Global's instructions into AGENTS.md in Mixtape");
  expect(commit.files).toEqual(["AGENTS.md"]);
  expect(atHead(world, shop(world), "AGENTS.md")).toContain("Always use the simplest solution that works.");
  expect(atHead(world, world.knowledge, "AGENTS.md")).toBe(globalBefore);

  const beforeLocal = lastCommit(world, shop(world)).sha;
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
  expect(lastCommit(world, shop(world)).sha, "nothing committed").toBe(beforeLocal);
  expect(clean(world, shop(world)), "git doesn't see it").toBe(true);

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

  commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Claude Code reads AGENTS.md: alongside");
  expect(commit.files).toEqual(["mixtape/placements.toml"]);
  expect(tomlTable(placements(world), "instructions")).toMatch(/^claude-reads-agents-md = "alongside"$/m);
  await expectPushed(world, commit.sha);
});

test("per-agent switches toggle Global opt-out, project bridges, and refresh project rows live", async ({ owner, world }) => {
  // 1. Toggle Codex OFF then ON for Global AGENTS.md from the list drawer.
  await owner.goto("/instructions");
  const globalRow = instructionRow(owner, "global--AGENTS-md");
  await expect(globalRow.locator(".instr-size")).toContainText(/\bB\b|\bKB\b/);
  await globalRow.locator("details.row > summary").click();
  const globalCodexSwitch = globalRow.getByRole("switch", { name: "Codex reads AGENTS.md" });
  await expect(globalCodexSwitch).toHaveAttribute("aria-checked", "true");
  await globalCodexSwitch.click();
  await expect(globalCodexSwitch).toHaveAttribute("aria-checked", "false");
  await expect(owner.locator("[data-optimistic-status]")).toContainText(/Synced|Saved/);
  await expect(globalRow.locator(".instr-toggles li").filter({ hasText: "Codex" }).locator(".instr-state")).toHaveText("off (opted out of Global)");
  expect(tomlTable(placements(world), "instructions")).toMatch(/^global-off = \["codex"\]$/m);

  await globalRow.getByRole("switch", { name: "Codex reads AGENTS.md" }).click();
  await expect(globalRow.getByRole("switch", { name: "Codex reads AGENTS.md" })).toHaveAttribute("aria-checked", "true");
  await expect(owner.locator("[data-optimistic-status]")).toContainText(/Synced|Saved/);
  expect(tomlTable(placements(world), "instructions")).not.toMatch(/global-off/);

  // 2. Project bridge flow on docs/CLAUDE.md: toggle Codex ON -> local git-excluded AGENTS.md symlink!
  await owner.goto("/instructions?scope=docs");
  const project = section(owner, "This project");
  const docsRow = instructionRow(project, "docs--CLAUDE-md");
  await expect(docsRow.locator(".instr-size")).toContainText(/\bB\b/);
  await expect(docsRow.locator(".row-flag")).toHaveText("Not read by Codex");
  await docsRow.locator("details.row > summary").click();
  await expect(docsRow.getByRole("switch", { name: "Claude reads CLAUDE.md" })).toBeDisabled();
  const docsCodexSwitch = docsRow.getByRole("switch", { name: "Codex reads CLAUDE.md" });
  await expect(docsCodexSwitch).toHaveAttribute("aria-checked", "false");
  await docsCodexSwitch.click();
  await expect(docsCodexSwitch).toHaveAttribute("aria-checked", "true");
  await expect(owner.locator("[data-optimistic-status]")).toContainText(/Synced|Saved/);
  await expect(docsRow.locator(".row-flag")).toHaveCount(0);
  await expect(docsRow.locator(".instr-toggles li").filter({ hasText: "Codex" }).locator(".instr-state")).toHaveText(
    "reads via Mixtape's local git-excluded AGENTS.md bridge",
  );
  await shot(owner, "docs CLAUDE.md bridged for Codex");

  expect(fs.readlinkSync(path.join(docs(world), "AGENTS.md"))).toBe("CLAUDE.md");
  expect(clean(world, docs(world)), "bridge stays git-excluded").toBe(true);
  await expect(project.locator(".row-name"), "bridged AGENTS.md never shows as duplicate row").toHaveText(["CLAUDE.md"]);

  // Toggle Codex OFF -> removes bridge symlink and silences unread warning.
  await docsRow.getByRole("switch", { name: "Codex reads CLAUDE.md" }).click();
  await expect(docsRow.getByRole("switch", { name: "Codex reads CLAUDE.md" })).toHaveAttribute("aria-checked", "false");
  await expect(owner.locator("[data-optimistic-status]")).toContainText(/Synced|Saved/);
  await expect(docsRow.locator(".row-flag")).toHaveCount(0);
  expect(fs.existsSync(path.join(docs(world), "AGENTS.md"))).toBe(false);

  // 3. Changing Claude's AGENTS.md option refreshes project rows immediately without reload.
  await owner.goto("/instructions?scope=shop");
  const shopRow = instructionRow(section(owner, "This project"), "shop--AGENTS-md");
  await expect(shopRow.locator(".row-flag")).toHaveCount(0);
  await section(owner, "More settings").getByLabel("Claude Code reads a project's AGENTS.md").selectOption("never");
  await expect(owner.locator("[data-optimistic-status]")).toContainText(/Synced|Saved/);
  await expect(instructionRow(section(owner, "This project"), "shop--AGENTS-md").locator(".row-flag")).toHaveText("Not read by Claude");
});
