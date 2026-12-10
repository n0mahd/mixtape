// Skills: the list, its filter and pickers, each kind of skill's page, and editing a skill
// so that exactly one commit lands in the repo that owns it.

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot, allowConsole, openNav, closeNav } from "../../lib/owner.mjs";
import { git } from "../../lib/world.mjs";
import {
  atHead,
  handCommit,
  handEdit,
  lastCommit,
  openEditor,
  saveText,
} from "../../lib/catalog.mjs";

const skillMd = (name, description, body) => `---\nname: ${name}\ndescription: ${description}\n---\n# ${name}\n\n${body}\n`;
const REFUSED = /status of 409 \(Conflict\)/;
const title = (page) => page.locator("header.masthead h1");
const rowNames = (page, section) => page.locator(`section#${section} .row-name`);

test("the list shows every global skill, and the filter narrows it", async ({ owner }) => {
  await owner.goto("/");
  await openNav(owner);
  await owner.locator("nav.rail").getByRole("link", { name: "Skills" }).click();
  await expect(owner.getByRole("heading", { level: 1, name: "Skills" })).toBeVisible();
  await expect(owner.locator(".title-totals")).toContainText("3 skills");
  await expect(rowNames(owner, "global")).toHaveCount(3);
  expect((await rowNames(owner, "global").allInnerTexts()).sort()).toEqual(["deploy", "pdf-tools", "review"]);
  await shot(owner, "skills list");

  // A row opens inline (its drawer fetched as it opens) to show where the skill lives and a
  // link to read it.
  const deploy = owner.locator('li[data-row="private/deploy"] > details.row');
  await deploy.locator(":scope > summary").click();
  await expect(deploy.locator(".drawer")).toContainText("~/Knowledge/skills/deploy/SKILL.md · 1 more file");
  await expect(deploy.getByRole("link", { name: "Read the skill" })).toHaveAttribute("href", "/skills/private/deploy");
  await shot(owner, "deploy row open");

  const filter = owner.getByLabel("Filter skills");
  await filter.fill("pdf");
  await expect(owner).toHaveURL(/[?&]q=pdf/);
  await expect(rowNames(owner, "global")).toHaveText(["pdf-tools"]);
  await shot(owner, "filtered to pdf");

  // The filter matches descriptions too.
  await filter.fill("correctness");
  await expect(rowNames(owner, "global")).toHaveText(["review"]);

  await filter.fill("no-such-skill");
  await expect(owner.locator("section#global .empty")).toHaveText("No skill here matches.");
  await shot(owner, "filter matches nothing");

  await filter.fill("");
  await expect(rowNames(owner, "global")).toHaveCount(3);
});

test("Showing picks a project's skills; non-switchable machine renders as muted context", async ({ owner }) => {
  await owner.goto("/skills");
  await expect(owner.locator("#machine-pick")).toHaveCount(0);
  await expect(owner.locator(".scope-machine")).toHaveText("verify-hub");

  await owner.getByLabel("Scope").selectOption("shop");
  await expect(owner).toHaveURL(/[?&]scope=shop/);
  await expect(owner.locator("section#project h2")).toHaveText("This project");
  await expect(rowNames(owner, "project")).toHaveText(["stock"]);
  // Global skills still show under the project, numbered after it.
  await expect(owner.locator("section#global .num")).toHaveText("II");
  await expect(rowNames(owner, "global")).toHaveCount(3);
  await expect(owner.locator(".title-totals")).toContainText("4 skills");
  // Scoped sections keep the project as the owner moves between them.
  await openNav(owner);
  await expect(owner.getByRole("link", { name: "Instructions" }).first()).toHaveAttribute("href", "/instructions?scope=shop");
  await closeNav(owner);
  await shot(owner, "skills for shop");

  const stock = owner.locator('li[data-row="shop/stock"] > details.row');
  await stock.locator(":scope > summary").click();
  await expect(stock.locator(".drawer")).toContainText("~/Projects/shop/.agents/skills/stock/SKILL.md");

  // An unknown project falls back to Global.
  await owner.goto("/skills?scope=no-such-project");
  await expect(owner.getByLabel("Scope").locator("option:checked")).toHaveText("Global");
  await expect(owner.locator("section#project")).toHaveCount(0);

  await owner.getByLabel("Scope").selectOption("global");
  await expect(owner.locator("section#project")).toHaveCount(0);
});

test("each kind of skill has its own page", async ({ owner }) => {
  await owner.goto("/skills");
  await owner.locator('li[data-row="private/deploy"] > details.row > summary').click();
  await owner.getByRole("link", { name: "Read the skill" }).first().click();
  await expect(owner).toHaveURL(/\/skills\/private\/deploy$/);
  await expect(title(owner)).toHaveText("deploy");
  await expect(owner.locator(".lede")).toHaveText("Ship the app to production");
  await expect(owner.locator("article.prose")).toContainText("Run the deploy script.");
  const facts = owner.locator("dl.facts");
  await expect(facts).toContainText("Global, private");
  await expect(facts).toContainText("~/Knowledge/skills/deploy/SKILL.md");
  await expect(owner.locator(".file-tree")).toContainText("scripts/run.sh");
  await shot(owner, "private skill page");

  await owner.goto("/skills/public/review");
  await expect(facts).toContainText("Global, public");
  await expect(facts).toContainText("~/Skills/review/SKILL.md");
  await shot(owner, "public skill page");

  await owner.goto("/skills/shop/stock");
  await expect(facts).toContainText("The shop repo");
  await expect(facts).toContainText("~/Projects/shop/.agents/skills/stock/SKILL.md");
  await shot(owner, "project skill page");

  await owner.getByRole("link", { name: "All skills" }).click();
  await expect(owner).toHaveURL(/\/skills$/);

  const missing = await owner.request.get("/skills/private/no-such-skill");
  expect(missing.status()).toBe(404);
  expect(await missing.text()).toContain("Not in the mixtape.");
});

test("saving a private skill commits it to Knowledge and sends it", async ({ owner, world }) => {
  const rel = "skills/deploy/SKILL.md";
  const before = lastCommit(world, world.knowledge).sha;
  // The owner has an unrelated hand edit open in the same repo: Mixtape must leave it alone.
  handEdit(path.join(world.knowledge, "AGENTS.md"), "# Global agent instructions\n\nWork in progress.\n");

  await owner.goto("/skills/private/deploy");
  const editor = await openEditor(owner, "deploy");
  await expect(editor).toHaveValue(/Run the deploy script\./);
  await expect(owner.locator(".editor-bar")).toContainText("~/Knowledge/skills/deploy/SKILL.md");
  await expect(owner.locator(".editor-note")).toHaveText("Saving commits to the knowledge repo and syncs it to your machines.");
  await shot(owner, "editing deploy");

  const text = skillMd("deploy", "Ship the app to production", "Run the deploy script, then watch the logs for five minutes.");
  await saveText(owner, text);
  await expect(owner).toHaveURL(/\/skills\/private\/deploy\?saved=[0-9a-f]+.*sent=1/);
  await expect(owner.locator(".flash")).toHaveText("Saved");
  await expect(owner.locator("article.prose")).toContainText("watch the logs for five minutes");
  await shot(owner, "deploy saved and sent");

  const commit = lastCommit(world, world.knowledge);
  expect(commit.sha).not.toBe(before);
  expect(commit.subject).toBe("Edit skill deploy in Mixtape");
  expect(commit.files).toEqual([rel]);
  expect(atHead(world, world.knowledge, rel)).toContain("watch the logs for five minutes");
  // Background sync pushed Knowledge to its remote, just after the save answered.
  await expect.poll(() => git(world, path.join(world.remotes, "Knowledge.git"), "rev-parse", "main")).toBe(commit.sha);
  expect(git(world, world.knowledge, "rev-parse", "origin/main")).toBe(commit.sha);
  // The owner's hand edit is still there, uncommitted.
  expect(git(world, world.knowledge, "status", "--porcelain", "AGENTS.md")).toBe("M AGENTS.md");
  git(world, world.knowledge, "checkout", "--", "AGENTS.md");
});

test("saving a public skill commits to the Skills repo and never pushes it", async ({ owner, world }) => {
  const remoteBefore = git(world, path.join(world.remotes, "Skills.git"), "rev-parse", "main");
  await owner.goto("/skills/public/review");
  await openEditor(owner, "review");
  await expect(owner.locator(".editor-note")).toContainText("Mixtape never pushes it");
  await saveText(owner, skillMd("review", "Review code for correctness", "Read every changed line twice."));
  await expect(owner).toHaveURL(/\/skills\/public\/review\?saved=[0-9a-f]+&public=1/);
  await expect(owner.locator(".flash")).toHaveText("Saved. Public skills reach your machines after you push them");
  await expect(owner.locator("article.prose")).toContainText("Read every changed line twice.");
  await shot(owner, "public skill saved");

  const commit = lastCommit(world, world.publicSkills);
  expect(commit.subject).toBe("Edit skill review in Mixtape");
  expect(commit.files).toEqual(["review/SKILL.md"]);
  expect(atHead(world, world.publicSkills, "review/SKILL.md")).toContain("Read every changed line twice.");
  expect(git(world, path.join(world.remotes, "Skills.git"), "rev-parse", "main")).toBe(remoteBefore);
});

test("saving a project skill commits to the project's main", async ({ owner, world }) => {
  const shop = path.join(world.projectsDir, "shop");
  await owner.goto("/skills/shop/stock");
  await openEditor(owner, "stock");
  await expect(owner.locator(".editor-note")).toHaveText("Saving commits to shop's main branch.");
  await saveText(owner, skillMd("stock", "Count stock in the shop database", "Count twice; the database lags."));
  const sha = lastCommit(world, shop).sha;
  await expect(owner.locator(".flash")).toHaveText(`Saved and committed as ${sha.slice(0, 10)}.`);
  await expect(owner.locator("article.prose")).toContainText("Count twice; the database lags.");
  await shot(owner, "project skill saved");

  const commit = lastCommit(world, shop);
  expect(commit.subject).toBe("Edit skill stock in Mixtape");
  expect(commit.files).toEqual([".agents/skills/stock/SKILL.md"]);
  expect(git(world, shop, "branch", "--show-current")).toBe("main");
  // Pushing after save is off by default.
  expect(git(world, path.join(world.remotes, "shop.git"), "rev-parse", "main")).not.toBe(commit.sha);
});

test("saving the same text commits nothing", async ({ owner, world }) => {
  const before = lastCommit(world, world.knowledge).sha;
  await owner.goto("/skills/private/pdf-tools");
  const editor = await openEditor(owner, "pdf-tools");
  await saveText(owner, await editor.inputValue());
  await expect(owner.locator(".flash")).toHaveText("Nothing changed, so nothing was committed.");
  await shot(owner, "unchanged save");
  expect(lastCommit(world, world.knowledge).sha).toBe(before);

  // Cancel goes back without saving.
  await openEditor(owner, "pdf-tools");
  await owner.getByRole("link", { name: "Cancel" }).click();
  await expect(owner).toHaveURL(/\/skills\/private\/pdf-tools$/);
});

test("a save refuses a file with uncommitted hand edits", async ({ owner, world }) => {
  const file = path.join(world.knowledge, "skills/pdf-tools/SKILL.md");
  const before = lastCommit(world, world.knowledge).sha;
  handEdit(file, skillMd("pdf-tools", "Read and merge PDF files", "Hand edit in progress."));
  allowConsole(owner, REFUSED);

  await owner.goto("/skills/private/pdf-tools");
  await openEditor(owner, "pdf-tools");
  await saveRefused(owner, skillMd("pdf-tools", "Read and merge PDF files", "Edited in Mixtape."));
  await expect(owner.getByRole("alert")).toHaveText(
    /skills\/pdf-tools\/SKILL\.md has uncommitted changes made outside Mixtape\. Commit or discard them first; nothing changed\.$/,
  );
  // The owner's text is still in the editor, so nothing typed is lost.
  await expect(owner.getByLabel("File text")).toHaveValue(/Edited in Mixtape\./);
  await shot(owner, "refused: uncommitted changes");

  expect(lastCommit(world, world.knowledge).sha).toBe(before);
  expect(handText(file)).toContain("Hand edit in progress.");
  git(world, world.knowledge, "checkout", "--", "skills/pdf-tools/SKILL.md");
});

test("a save refuses a file that changed since the editor opened", async ({ owner, world }) => {
  const file = path.join(world.knowledge, "skills/pdf-tools/SKILL.md");
  allowConsole(owner, REFUSED);
  await owner.goto("/skills/private/pdf-tools");
  await openEditor(owner, "pdf-tools");
  await shot(owner, "editor open");

  // Meanwhile the owner edits and commits the file by hand elsewhere.
  handEdit(file, skillMd("pdf-tools", "Read and merge PDF files", "Changed by hand and committed."));
  handCommit(world, world.knowledge, "Hand edit pdf-tools", "skills/pdf-tools/SKILL.md");
  const handSha = lastCommit(world, world.knowledge).sha;

  await saveRefused(owner, skillMd("pdf-tools", "Read and merge PDF files", "Stale copy edited in Mixtape."));
  await expect(owner.getByRole("alert")).toHaveText(
    "The file changed since you opened it. Your text is below; copy what you need and reload. Nothing changed.",
  );
  await expect(owner.getByLabel("File text")).toHaveValue(/Stale copy edited in Mixtape\./);
  await shot(owner, "refused: changed meanwhile");

  expect(lastCommit(world, world.knowledge).sha).toBe(handSha);
  expect(handText(file)).toContain("Changed by hand and committed.");

  // Reloading the editor picks up the hand edit.
  await owner.goto("/skills/private/pdf-tools/edit");
  await expect(owner.getByLabel("File text")).toHaveValue(/Changed by hand and committed\./);
});

test("markdown in a skill renders inert: no script, handler or javascript: link", async ({ owner, world }) => {
  // A skill installed from somewhere else, committed by hand: Mixtape must not run it.
  const rel = "skills/untrusted/SKILL.md";
  handEdit(
    path.join(world.knowledge, rel),
    skillMd(
      "untrusted",
      "A skill from the internet",
      [
        "Safe text before.",
        "",
        "<script>alert('script')</script>",
        "",
        '<img src="/static/favicon.png" onerror="alert(\'onerror\')" alt="pic">',
        "",
        "[click me](javascript:alert('link'))",
        "",
        '<a href="javascript:alert(\'raw\')" onclick="alert(\'click\')">raw link</a>',
        "",
        "Safe text after.",
      ].join("\n"),
    ),
  );
  handCommit(world, world.knowledge, "Add untrusted skill", rel);

  const dialogs = [];
  owner.on("dialog", (d) => {
    dialogs.push(d.message());
    d.dismiss();
  });
  await expect
    .poll(async () => (await owner.request.get("/skills/private/untrusted")).status(), {
      timeout: 10_000,
      intervals: [100, 200, 500],
    })
    .toBe(200);
  await owner.goto("/skills/private/untrusted");
  const prose = owner.locator("article.prose");
  await expect(prose).toContainText("Safe text before.");
  await expect(prose).toContainText("Safe text after.");
  await expect(prose.locator("script")).toHaveCount(0);
  await expect(prose.locator("[onerror], [onclick]")).toHaveCount(0);
  await expect(prose.locator('a[href^="javascript:" i]')).toHaveCount(0);
  await expect(prose.locator("img")).toHaveCount(1);
  await shot(owner, "untrusted skill rendered");

  // Clicking what is left of the links does nothing harmful.
  for (const name of ["click me", "raw link"]) {
    const link = prose.getByText(name);
    if (await link.count()) await link.first().click();
  }
  await owner.waitForTimeout(300);
  expect(dialogs).toEqual([]);

  // The editor shows the source as text, not as markup.
  await owner.goto("/skills/private/untrusted/edit");
  await expect(owner.getByLabel("File text")).toHaveValue(/<script>alert\('script'\)<\/script>/);
  await expect(owner.locator("form.editor script")).toHaveCount(0);
  await owner.waitForTimeout(300);
  expect(dialogs).toEqual([]);
  await shot(owner, "untrusted skill in the editor");
});

const handText = (file) => fs.readFileSync(file, "utf8");

/** Saves text the hub will refuse: the page script shows why in place, with no navigation. */
async function saveRefused(page, text) {
  await page.getByLabel("File text").fill(text);
  await page.getByRole("button", { name: "Save", exact: true }).click();
}
