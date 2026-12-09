// Memory: list and filters, host notes, [[wiki]] links and backlinks, editing, duplicating,
// and deleting one note or several via Select mode + confirm page.

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { atHead, lastCommit, openEditor, saveText } from "../../lib/catalog.mjs";
import { commitSeed, commitsSince, press, remoteHead, write } from "../../lib/library.mjs";

test.describe.configure({ mode: "serial" });

const title = (page) => page.locator("header.masthead h1");
const names = (page) => page.locator("#results .row-name");
const mixtapeNames = (page) => page.locator("#in-mixtape .row-name");
const noteOnDisk = (world, n) => fs.existsSync(path.join(world.knowledge, "memory", `${n}.md`));
const note = (name, description, type, host, body) =>
  `---\nname: ${name}\ndescription: ${description}\nmetadata:\n  type: ${type}\n  host: ${host}\n---\n${body}\n`;

test("the list filters by text, host and kind", async ({ owner }) => {
  await owner.goto("/");
  await owner.getByRole("link", { name: "Memory" }).first().click();
  await expect(title(owner)).toHaveText("Memory");
  await expect(owner.locator(".title-totals")).toContainText("3 notes");
  await expect.poll(async () => (await names(owner).allInnerTexts()).sort()).toEqual(["disk", "user-tz", "verify-outcomes"]);
  // A note kept for one machine says which.
  await expect(owner.locator("a.row", { hasText: "disk" }).locator(".row-meta")).toHaveText("laptop");
  await expect(owner.locator("a.row", { hasText: "user-tz" }).locator(".row-kind")).toHaveText("user");
  await shot(owner, "memory list");

  await owner.getByLabel("Filter memory").fill("time zone");
  await expect(names(owner)).toHaveText(["user-tz"]);
  await shot(owner, "filtered by text");
  await owner.getByLabel("Filter memory").fill("");
  await expect(names(owner)).toHaveCount(3);

  await owner.getByLabel("Host").selectOption("laptop");
  await expect(names(owner)).toHaveText(["disk"]);
  await expect(owner).toHaveURL(/[?&]host=laptop/);
  await shot(owner, "laptop notes");

  await owner.getByLabel("Host").selectOption("shared");
  await expect.poll(async () => (await names(owner).allInnerTexts()).sort()).toEqual(["user-tz", "verify-outcomes"]);

  await owner.locator("label.tab", { hasText: "feedback" }).click();
  await expect(names(owner)).toHaveText(["verify-outcomes"]);
  await shot(owner, "shared feedback");

  await owner.getByLabel("Host").selectOption("laptop");
  await expect(owner.locator("#results .empty")).toHaveText("No note matches.");
  await shot(owner, "no note matches");

  await owner.getByLabel("Host").selectOption("all");
  await owner.locator("label.tab", { hasText: "All" }).click();
  await expect(names(owner)).toHaveCount(3);
});

test("a project with no notes says so", async ({ owner }) => {
  await owner.goto("/memory");
  await owner.getByLabel("Scope").selectOption("shop");
  await expect(owner).toHaveURL(/[?&]scope=shop/);
  await expect(owner.locator("#results .empty")).toHaveText("No memory for this project yet.");
  // Host notes belong to the store, so a project has no host picker.
  await expect(owner.getByLabel("Host")).toHaveCount(0);
  await shot(owner, "shop memory");
});

test("wiki links resolve, navigate and show backlinks", async ({ owner }) => {
  await owner.goto("/memory");
  await owner.locator("a.row", { hasText: "user-tz" }).click();
  await expect(title(owner)).toHaveText("user-tz");
  await expect(owner.locator(".lede")).toHaveText("The owner's time zone");
  const facts = owner.locator("dl.facts");
  await expect(facts).toContainText("user");
  await expect(facts).toContainText("all");
  await expect(facts).toContainText("~/Knowledge/memory/user-tz.md");
  const aside = owner.locator("aside");
  await expect(aside.getByRole("link", { name: "verify-outcomes" })).toBeVisible();
  await shot(owner, "user-tz");

  // [[verify-outcomes]] in the text is a link to that note.
  await owner.locator("article.prose").getByRole("link", { name: "verify-outcomes" }).click();
  await expect(owner).toHaveURL(/\/memory\/verify-outcomes$/);
  await expect(title(owner)).toHaveText("verify-outcomes");
  await expect(owner.locator("article.prose strong")).toHaveText("Why:");
  await expect(owner.locator("aside h2", { hasText: "Linked from" })).toBeVisible();
  await shot(owner, "verify-outcomes with backlink");
  await aside.getByRole("link", { name: "user-tz" }).click();
  await expect(owner).toHaveURL(/\/memory\/user-tz$/);

  expect((await owner.request.get("/memory/no-such-note")).status()).toBe(404);
});

test("a host's note shows its host and file", async ({ owner }) => {
  await owner.goto("/memory?host=laptop");
  await owner.locator("a.row", { hasText: "disk" }).click();
  await expect(title(owner)).toHaveText("disk");
  const facts = owner.locator("dl.facts");
  await expect(facts.locator("dt", { hasText: "Host" }).locator("+ dd")).toHaveText("laptop");
  await expect(facts).toContainText("~/Knowledge/memory/hosts/laptop/disk.md");
  await expect(owner.locator("article.prose")).toContainText("One NVMe drive.");
  await shot(owner, "disk note");
});

test("saving a note commits it to Knowledge, and new links show", async ({ owner, world }) => {
  await owner.goto("/memory/verify-outcomes");
  const editor = await openEditor(owner, "verify-outcomes");
  await expect(editor).toHaveValue(/\*\*Why:\*\* status lies\./);
  await expect(owner.locator(".editor-bar")).toContainText("~/Knowledge/memory/verify-outcomes.md");
  await shot(owner, "editing a note");

  await saveText(
    owner,
    note(
      "verify-outcomes",
      "Verify outcomes, not status",
      "feedback",
      "all",
      "Confirm what the user sees before claiming a fix worked. Times are in [[user-tz]]; see also [[nowhere]].\n\n**Why:** status lies.",
    ),
  );
  await expect(owner).toHaveURL(/\/memory\/verify-outcomes\?saved=[0-9a-f]+.*sent=1/);
  await expect(owner.locator(".flash")).toHaveText("Saved");
  const prose = owner.locator("article.prose");
  await expect(prose.getByRole("link", { name: "user-tz" })).toHaveAttribute("href", "/memory/user-tz");
  // A link to a note that doesn't exist stays plain text, and the aside says so.
  await expect(prose).toContainText("[[nowhere]]");
  await expect(prose.getByRole("link", { name: "nowhere" })).toHaveCount(0);
  await expect(owner.locator("aside")).toContainText("nowhere (no page yet)");
  await shot(owner, "note saved with links");

  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Edit memory verify-outcomes in Mixtape");
  expect(commit.files).toEqual(["memory/verify-outcomes.md"]);
  expect(atHead(world, world.knowledge, "memory/verify-outcomes.md")).toContain("[[nowhere]]");
});

test("saving a host's note commits it under that host's folder", async ({ owner, world }) => {
  await owner.goto("/memory/disk");
  await openEditor(owner, "disk");
  await saveText(owner, note("disk", "Laptop disk layout", "reference", "laptop", "One NVMe drive, 2 TB."));
  await expect(owner.locator("article.prose")).toContainText("One NVMe drive, 2 TB.");
  await shot(owner, "host note saved");
  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Edit memory disk in Mixtape");
  expect(commit.files).toEqual(["memory/hosts/laptop/disk.md"]);
  expect(atHead(world, world.knowledge, path.posix.join("memory/hosts/laptop/disk.md"))).toContain("2 TB");
});

test("Duplicate note copies a memory note in one commit and Copy raw markdown is present", async ({ owner, world }) => {
  await owner.goto("/memory/disk");
  await expect(owner.getByRole("button", { name: "Copy raw markdown" })).toBeVisible();
  const dup = owner.locator('details[data-key="duplicate-memory"]');
  await dup.locator("summary").click();
  await dup.locator('input[name="new_name"]').fill("disk-backup");
  await dup.getByRole("button", { name: "Duplicate", exact: true }).click();
  await owner.waitForURL(/\/memory\/disk-backup(\?|$)/);
  await expect(title(owner)).toHaveText("disk-backup");
  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Duplicate memory disk as disk-backup in Mixtape");
  expect(commit.files).toEqual(["memory/hosts/laptop/disk-backup.md"]);
  expect(atHead(world, world.knowledge, "memory/hosts/laptop/disk-backup.md")).toContain("name: disk-backup");
});

test("Delete note, bulk Select + confirm page, and Cancel on confirm", async ({ owner, world }) => {
  const scratch = ["scratch-a", "scratch-b", "scratch-c", "scratch-d"];
  for (const n of scratch)
    write(path.join(world.knowledge, "memory", `${n}.md`), note(n, `A note made to be deleted (${n})`, "project", "all", "Nothing to keep."));
  commitSeed(world, world.knowledge, "Scratch notes");
  await expect
    .poll(
      async () => {
        await owner.goto("/memory");
        return mixtapeNames(owner).allInnerTexts();
      },
      { timeout: 6000, intervals: [300, 500, 1000] },
    )
    .toContain("scratch-a");

  // 1. Delete single note from its page.
  let before = lastCommit(world, world.knowledge).sha;
  await owner.goto("/memory/scratch-a");
  const remove = owner.locator("aside details.confirm-remove");
  await remove.locator("summary", { hasText: "Delete note" }).click();
  await expect(remove.locator(".confirm-text")).toContainText("Delete scratch-a?");
  await shot(owner, "delete note asked");
  await press(owner, remove.getByRole("button", { name: "Delete", exact: true }), /\/memory\?.*sent=1/);
  await expect(owner.locator(".flash")).toHaveText("Saved");
  await expect(mixtapeNames(owner)).not.toContainText(["scratch-a"]);
  await shot(owner, "scratch-a gone from the list");
  let commit = lastCommit(world, world.knowledge);
  expect(commit.sha).not.toBe(before);
  expect(commit.subject).toBe("Delete memory scratch-a in Mixtape");
  expect(commit.files).toEqual(["memory/scratch-a.md"]);
  expect(noteOnDisk(world, "scratch-a")).toBe(false);
  expect(remoteHead(world, "Knowledge"), "the change was sent").toBe(commit.sha);
  expect((await owner.request.get("/memory/scratch-a")).status()).toBe(404);

  // 2. Select mode: Select all / Clear, then pick two and confirm.
  before = lastCommit(world, world.knowledge).sha;
  await owner.goto("/memory");
  await owner.locator(".toolbar").getByRole("link", { name: "Select" }).click();
  await expect(owner).toHaveURL(/[?&]select=1/);
  const bar = owner.locator("form#bulk");
  await expect(bar.locator("[data-select-count]")).toHaveText("0 selected");
  await shot(owner, "select mode");

  await bar.getByRole("button", { name: "Select all" }).click();
  const total = await owner.locator("input.pick-box").count();
  await expect(bar.locator("[data-select-count]")).toHaveText(`${total} selected`);
  await bar.getByRole("button", { name: "Clear" }).click();
  await expect(bar.locator("[data-select-count]")).toHaveText("0 selected");

  await owner.getByRole("checkbox", { name: "Choose scratch-b" }).check();
  await owner.getByRole("checkbox", { name: "Choose scratch-c" }).check();
  await expect(bar.locator("[data-select-count]")).toHaveText("2 selected");
  await shot(owner, "two notes chosen");

  await press(owner, bar.getByRole("button", { name: "Delete", exact: true }), /\/memory\/confirm\?/);
  await expect(title(owner)).toHaveText("Delete 2 notes?");
  const listed = owner.locator("ul.confirm-list li strong");
  await expect.poll(async () => (await listed.allInnerTexts()).sort()).toEqual(["scratch-b", "scratch-c"]);
  await expect(owner.locator("ul.confirm-list")).toContainText("memory/scratch-b.md");
  await shot(owner, "confirm page");
  expect(lastCommit(world, world.knowledge).sha).toBe(before);
  expect(noteOnDisk(world, "scratch-b")).toBe(true);

  await press(owner, owner.getByRole("button", { name: "Delete 2 notes" }), /\/memory\?.*sent=1/);
  await expect(owner.locator(".flash")).toHaveText("Saved");
  await shot(owner, "two notes deleted");

  expect(commitsSince(world, world.knowledge, before)).toEqual(["Delete 2 memory notes in Mixtape"]);
  commit = lastCommit(world, world.knowledge);
  expect(commit.files.sort()).toEqual(["memory/scratch-b.md", "memory/scratch-c.md"]);
  expect(noteOnDisk(world, "scratch-b")).toBe(false);
  expect(noteOnDisk(world, "scratch-c")).toBe(false);
  for (const kept of ["scratch-d", "user-tz", "verify-outcomes"]) expect(noteOnDisk(world, kept), `${kept} kept`).toBe(true);
  expect(fs.existsSync(path.join(world.knowledge, "memory/hosts/laptop/disk.md")), "disk kept").toBe(true);
  expect(remoteHead(world, "Knowledge"), "the change was sent").toBe(commit.sha);
  await expect.poll(async () => (await mixtapeNames(owner).allInnerTexts()).sort()).toEqual([
    "disk",
    "disk-backup",
    "scratch-d",
    "user-tz",
    "verify-outcomes",
  ]);

  // 3. Cancel on the confirm page deletes nothing.
  before = lastCommit(world, world.knowledge).sha;
  await owner.goto("/memory?select=1");
  await owner.getByRole("checkbox", { name: "Choose scratch-d" }).check();
  await press(owner, owner.locator("form#bulk").getByRole("button", { name: "Delete", exact: true }), /\/memory\/confirm\?/);
  await expect(title(owner)).toHaveText("Delete 1 note?");
  await owner.getByRole("link", { name: "Cancel" }).click();
  await expect(owner).toHaveURL(/\/memory(\?|$)/);
  expect(lastCommit(world, world.knowledge).sha).toBe(before);
  expect(noteOnDisk(world, "scratch-d")).toBe(true);
});
