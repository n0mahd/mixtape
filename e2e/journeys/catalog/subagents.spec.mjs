// Subagents (decisions 0028 and "Hooks and subagents edited in the hub"): Skills →
// Subagents lists Mixtape's and the ones in Claude Code's own folder on the hub's machine;
// Bring in, Compare and Take this machine's, Leave it outside; New subagent, its page,
// editing its prompt and deleting it. Every change is one Knowledge commit, sent with a
// passkey tap.

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot, openNav } from "../../lib/owner.mjs";
import { atHead, lastCommit, openEditor, saveText } from "../../lib/catalog.mjs";
import { placements, press, remoteHead } from "../../lib/library.mjs";

const title = (page) => page.locator("header.masthead h1");
const section = (page, name) => page.locator("section.section", { has: page.locator("h2", { hasText: name }) });
const PLANNER = "---\nname: planner\ndescription: Plans a change before it is made\n---\nPlan first.\n";
const THEIRS = "---\nname: reviewer\ndescription: Reviews a diff, my way\n---\nReview it my way.\n";
const SCRATCH = "---\nname: scratch\ndescription: Throwaway\n---\nScratch.\n";

test("Subagents: rail discovery, live filter, bring in, compare and take this machine's, leave outside", async ({ owner, world }) => {
  const agents = path.join(world.home, ".claude/agents");
  fs.mkdirSync(agents, { recursive: true });
  fs.writeFileSync(path.join(agents, "planner.md"), PLANNER);
  fs.writeFileSync(path.join(agents, "reviewer.md"), THEIRS);
  fs.writeFileSync(path.join(agents, "scratch.md"), SCRATCH);
  try {
    // Subagents is off by default: hidden from the rail and /subagents offers a one-click Turn on button.
    await owner.goto("/skills");
    await expect(owner.locator("nav.rail").getByRole("link", { name: "Subagents" })).toHaveCount(0);
    await owner.goto("/subagents");
    await expect(owner.getByRole("heading", { name: "Subagents are off" })).toBeVisible();
    await owner.getByRole("button", { name: "Turn on Subagents" }).click();
    await expect(owner).toHaveURL(/\/subagents$/);
    // Once enabled, Subagents sits in the rail immediately below MCP.
    const hrefs = await owner.locator(".rail .nav > li a").evaluateAll((as) => as.map((a) => a.getAttribute("href")));
    expect(hrefs.indexOf("/subagents")).toBe(hrefs.indexOf("/mcp") + 1);
    await owner.goto("/skills");
    await openNav(owner);
    await owner.locator("nav.rail").getByRole("link", { name: "Subagents" }).click();
    await expect(owner).toHaveURL(/\/subagents$/);
    await expect(title(owner)).toHaveText("Subagents");
    await expect(owner.locator(".title-totals")).toHaveText("1 in Mixtape · 3 outside");
    await expect(section(owner, "In Mixtape").locator("a.row", { hasText: "reviewer" })).toContainText("Reviews a diff for bugs");
    await shot(owner, "subagents");

    // Live client-side filter narrows both sections and Clear restores them.
    const filter = owner.getByLabel("Filter subagents");
    const clear = owner.locator('[data-filter-clear="subagents-filter"]');
    await expect(clear).toBeHidden();
    await filter.fill("planner");
    await expect(clear).toBeVisible();
    await expect(section(owner, "Outside Mixtape").locator("li:not([hidden])")).toHaveCount(1);
    await expect(section(owner, "In Mixtape").locator("li:not([hidden])")).toHaveCount(0);
    await clear.click();
    await expect(clear).toBeHidden();
    await expect(section(owner, "Outside Mixtape").locator("li:not([hidden])")).toHaveCount(3);
    await expect(section(owner, "In Mixtape").locator("li:not([hidden])")).toHaveCount(1);

    const outside = section(owner, "Outside Mixtape");
    const planner = outside.locator("details.row", { hasText: "planner" });
    await planner.locator(":scope > summary").click();
    await shot(owner, "outside subagent open");
    await press(owner, planner.getByRole("button", { name: "Import" }), /\/subagents\/planner\?.*sent=1/);
    let commit = lastCommit(world, world.knowledge);
    expect(commit.subject).toBe("Bring subagent planner into Mixtape from ~/.claude/agents/planner.md");
    expect(atHead(world, world.knowledge, "agents/planner.md")).toBe(PLANNER.trimEnd());
    expect(remoteHead(world, "Knowledge")).toBe(commit.sha);
    await expect(title(owner)).toHaveText("planner");

    await owner.goto("/subagents");
    const reviewer = section(owner, "Outside Mixtape").locator("details.row", { hasText: "reviewer" });
    await expect(reviewer.locator(".row-flag")).toHaveText("Differs");
    await reviewer.locator(":scope > summary").click();
    await reviewer.getByRole("link", { name: "Compare" }).click();
    await expect(title(owner)).toHaveText("Compare reviewer");
    await expect(owner.locator(".compare")).toContainText("Review it my way.");
    await shot(owner, "compare subagent");
    await press(owner, owner.getByRole("button", { name: "Take this machine's" }), /\/subagents\/reviewer\?.*sent=1/);
    commit = lastCommit(world, world.knowledge);
    expect(commit.subject).toBe("Take ~/.claude/agents/reviewer.md's copy of subagent reviewer into Mixtape");
    await expect(owner.locator("p.lede")).toHaveText("Reviews a diff, my way");

    await owner.goto("/subagents");
    const scratch = section(owner, "Outside Mixtape").locator("details.row", { hasText: "scratch" });
    await scratch.locator(":scope > summary").click();
    await press(owner, scratch.getByRole("button", { name: "Leave it outside" }), /\/subagents\?.*done=kept/);
    await expect(owner.locator(".flash")).toContainText("It stays outside Mixtape");
    expect(placements(world)).toContain("subagent:~/.claude/agents/scratch.md");
    await expect(section(owner, "Outside Mixtape").locator("details.row", { hasText: "scratch" })).toHaveCount(0);
    await shot(owner, "after bring in and leave outside");
  } finally {
    fs.rmSync(agents, { recursive: true, force: true });
  }
});

test("New subagent, edit its prompt, delete it", async ({ owner, world }) => {
  await owner.goto("/subagents");
  const turnOn = owner.getByRole("button", { name: "Turn on Subagents" });
  if (await turnOn.count()) await turnOn.click();
  await owner.getByRole("link", { name: "New subagent" }).click();
  await expect(title(owner)).toHaveText("New subagent");
  await shot(owner, "new subagent form");
  await owner.getByLabel("Name").fill("helper");
  await owner.getByLabel("One-line description").fill("Answers questions about the codebase");
  await press(owner, owner.getByRole("button", { name: "Create" }), /\/subagents\/helper\?.*sent=1/);
  expect(lastCommit(world, world.knowledge).subject).toBe("Create subagent helper in Mixtape");
  await expect(title(owner)).toHaveText("helper");
  await expect(owner.locator("p.lede")).toHaveText("Answers questions about the codebase");
  await shot(owner, "subagent page");

  const text = await openEditor(owner, "helper");
  await expect(text).toHaveValue(/name: helper/);
  // Edit / Preview tab renders sanitized markdown and switches back cleanly.
  await text.fill("---\nname: helper\ndescription: Answers questions\nmodel: sonnet\n---\n# Helper Guide\n\nRead the code, then **answer**.\n<script>window.__xss='preview'</script>\n");
  await owner.getByRole("tab", { name: "Preview" }).click();
  await expect(owner.locator("#editor-preview")).toBeVisible();
  await expect(owner.locator("#editor-preview h1")).toHaveText("Helper Guide");
  await expect(owner.locator("#editor-preview strong")).toHaveText("answer");
  expect(await owner.locator("#editor-preview script").count()).toBe(0);
  expect(await owner.evaluate(() => window.__xss)).toBeUndefined();
  await owner.getByRole("tab", { name: "Edit" }).click();
  await expect(text).toBeVisible();
  await shot(owner, "subagent editor");
  await saveText(owner, "---\nname: helper\ndescription: Answers questions\nmodel: sonnet\n---\nRead the code, then answer.\n");
  await expect(owner).toHaveURL(/\/subagents\/helper\?.*sent=1/);
  expect(lastCommit(world, world.knowledge).subject).toBe("Edit subagent helper in Mixtape");
  await expect(owner.locator("dl.facts")).toContainText("sonnet");
  await expect(owner.locator("article.prose")).toContainText("Read the code, then answer.");

  const ask = owner.locator("details.confirm-remove");
  await ask.locator("summary", { hasText: "Delete subagent" }).click();
  await press(owner, ask.getByRole("button", { name: "Delete", exact: true }), /\/subagents\?.*sent=1/);
  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Delete subagent helper in Mixtape");
  expect(commit.files).toEqual(["agents/helper.md"]);
  expect(remoteHead(world, "Knowledge")).toBe(commit.sha);
  await expect(owner.locator(".flash")).toContainText("Removed from Mixtape");
  await expect(section(owner, "In Mixtape").locator("a.row", { hasText: "helper" })).toHaveCount(0);
});
