// The hook editor (decision "Hooks and subagents edited in the hub"): New hook from the
// Hooks page with Preview (the hook.toml to be written and the secret check), a refusal
// shown in place, Create sending through Check before sending; and Edit hook from a
// Global hook's drawer, which keeps the script's file name.

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot, allowConsole } from "../../lib/owner.mjs";
import { atHead, lastCommit } from "../../lib/catalog.mjs";
import { press, remoteHead } from "../../lib/library.mjs";

// Its own world: the hooks it creates must not reach other journeys that count the seeded
// ones (worlds are per worker, so a shared one carries them into the next spec file).
test.use({ worldOptions: { tag: "hook-editor" } });

const REFUSED = /status of 409 \(Conflict\)/;
const title = (page) => page.locator("header.masthead h1");
const section = (page, name) => page.locator("section.section", { has: page.locator("h2", { hasText: name }) });

test("New hook: Preview checks it, a key is refused, Create commits and sends", async ({ owner, world }) => {
  const before = lastCommit(world, world.knowledge).sha;
  await owner.goto("/hooks");
  await owner.getByRole("link", { name: "New hook" }).click();
  await expect(owner).toHaveURL(/\/hooks\/new$/);
  await expect(title(owner)).toHaveText("New hook");
  await shot(owner, "new hook form");

  await owner.getByLabel("Name", { exact: true }).fill("no-force-push");
  await owner.getByLabel("Description").fill("Stop git push --force");
  // Tools shows only for the tool events.
  await owner.getByText("Agent stops", { exact: true }).click();
  await expect(owner.getByLabel("Tools")).toBeHidden();
  await owner.getByText("Before a tool", { exact: true }).click();
  await expect(owner.getByLabel("Tools")).toBeVisible();
  await owner.getByLabel("Tools").fill("Bash");
  await owner.getByLabel("Timeout in seconds").fill("5");
  await expect(owner.getByLabel("Claude Code")).toBeHidden();
  await owner.getByText("Only", { exact: true }).click();
  await owner.getByLabel("Claude Code").check();
  const script = owner.getByLabel("Text");
  await script.fill("#!/bin/sh\nGITHUB_TOKEN=ghp_0123456789abcdefABCDEF0123456789abcd gh api user\n");

  // Preview: the line that holds a key, and nothing saved.
  await press(owner, owner.getByRole("button", { name: "Preview" }), /\/hooks\/new$/);
  await expect(owner.locator("[data-check='problem']")).toContainText("Line 2 of the script looks like a key");
  await expect(owner.getByLabel("Name", { exact: true })).toHaveValue("no-force-push");
  await shot(owner, "preview finds a key");

  // Create with it anyway: refused in place.
  allowConsole(owner, REFUSED);
  await owner.getByRole("button", { name: "Create" }).click();
  await expect(owner.locator("form.hook-form > [data-error]")).toContainText("looks like a key");
  expect(lastCommit(world, world.knowledge).sha, "nothing committed").toBe(before);

  await owner.getByLabel("Text").fill('#!/bin/sh\nGITHUB_TOKEN="$GH_TOKEN" gh api user >/dev/null\nexit 0\n');
  await press(owner, owner.getByRole("button", { name: "Preview" }), /\/hooks\/new$/);
  await expect(owner.locator("[data-check='clean']")).toBeVisible();
  const manifest = owner.locator("[data-preview='manifest']");
  await expect(manifest).toContainText('event = "pre-tool-use"');
  await expect(manifest).toContainText('matcher = "Bash"');
  await expect(manifest).toContainText('harnesses = ["claude-code"]');
  await shot(owner, "preview clean");

  // A new hook syncs like any save (decision 0108): no check page, no tap.
  await press(owner, owner.getByRole("button", { name: "Create" }), /\/hooks\?.*sent=1/);
  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Create hook no-force-push in Mixtape");
  expect(commit.files.sort()).toEqual(["hooks/no-force-push/hook.toml", "hooks/no-force-push/run.sh"]);
  await expect.poll(() => remoteHead(world, "Knowledge"), "the change was sent").toBe(commit.sha);
  const row = section(owner, "In Mixtape").locator("details.row", { hasText: "no-force-push" });
  await expect(row).toHaveCount(1);
  await row.locator(":scope > summary").click();
  await expect(row.locator("dl.facts")).toContainText("before a tool runs");
  await shot(owner, "hook created");
});

test("Edit hook in its drawer saves, keeping the script's file name", async ({ owner, world }) => {
  await owner.goto("/hooks");
  const row = section(owner, "In Mixtape").locator("details.row", { hasText: "no-rm" });
  await row.locator(":scope > summary").click();
  await row.getByRole("link", { name: "Edit hook" }).click();
  await expect(owner).toHaveURL(/\/hooks\/global\/no-rm\/edit$/);
  await expect(title(owner)).toHaveText("Edit no-rm");
  await expect(owner.getByLabel("Name", { exact: true })).toHaveCount(0);
  await expect(owner.locator("section:has(#hook-script) .count")).toHaveText("check.sh");
  await shot(owner, "edit hook form");

  await owner.getByLabel("Description").fill("Block rm -rf, everywhere");
  await owner.getByLabel("Script text").fill("#!/bin/sh\n# Edited in the hub.\nexit 0\n");
  await press(owner, owner.getByRole("button", { name: "Save" }), /\/hooks\?.*sent=1/);
  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Edit hook no-rm in Mixtape");
  expect(commit.files.sort()).toEqual(["hooks/no-rm/check.sh", "hooks/no-rm/hook.toml"]);
  expect(atHead(world, world.knowledge, "hooks/no-rm/check.sh")).toContain("Edited in the hub");
  expect(fs.statSync(path.join(world.knowledge, "hooks/no-rm/check.sh")).mode & 0o111).not.toBe(0);
  expect(remoteHead(world, "Knowledge")).toBe(commit.sha);
  await expect(owner.locator("details.row", { hasText: "no-rm" }).locator(".drawer-desc")).toHaveText("Block rm -rf, everywhere");
});
