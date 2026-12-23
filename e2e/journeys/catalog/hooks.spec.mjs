// Hooks, folding sections, and the hook editor:
// - Mixtape's own hooks with manifest facts; outside hooks + live filter; signed-out view.
// - Section folding on Hooks and Memory (persisted in sessionStorage; filter re-opens Memory).
// - New hook (Preview + secret refusal + Create), Edit hook (keeps script filename), Delete hook.

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot, allowConsole, withContext } from "../../lib/owner.mjs";
import { atHead, lastCommit, section, title } from "../../lib/catalog.mjs";
import { press, remoteHead } from "../../lib/library.mjs";

test.use({ worldOptions: { tag: "hooks" } });
test.describe.configure({ mode: "serial" });

const REFUSED = /status of 409 \(Conflict\)/;
const foldToggles = (s) => s.locator(":scope > .section-head [data-fold-toggle]");
const foldBody = (s) => s.locator(":scope > .section-body");

async function expectOpen(s, open) {
  await expect(foldBody(s)).toBeVisible({ visible: open });
  for (const t of await foldToggles(s).all()) await expect(t).toHaveAttribute("aria-expanded", String(open));
}

test("hooks in Mixtape show their manifest; none outside", async ({ owner }) => {
  await owner.goto("/");
  await owner.getByRole("link", { name: "Hooks" }).first().click();
  await expect(title(owner)).toHaveText("Hooks");
  await expect(owner.locator(".title-totals")).toContainText("1 in Mixtape · 0 outside");
  const mixtape = section(owner, "In Mixtape");
  const row = mixtape.locator("details.row", { hasText: "no-rm" });
  await expect(row.locator(".row-flag")).toHaveCount(0);
  await row.locator(":scope > summary").click();
  await expect(row.locator(".drawer-desc")).toHaveText("Block rm -rf");
  const facts = row.locator("dl.facts");
  await expect(facts).toContainText("before a tool runs");
  await expect(facts).toContainText("Global");
  await expect(facts).toContainText("Bash");
  await expect(facts).toContainText("check.sh · 10s");
  await expect(facts).toContainText("every agent with this event");
  await expect(facts).toContainText("~/Knowledge/hooks/no-rm/hook.toml");
  await expect(section(owner, "Outside Mixtape").locator(".empty")).toHaveText(
    "No agent on this machine has hooks of its own.",
  );
  await expect(owner.locator(".edit-button")).toHaveCount(0);
  await shot(owner, "hooks");
});

test("Hooks and Memory sections fold on their own, stay folded, and filtering opens Memory", async ({ owner }) => {
  try {
    await owner.goto("/hooks");
    const mixtape = section(owner, "In Mixtape");
    const outside = section(owner, "Outside Mixtape");
    await expectOpen(mixtape, true);
    await expectOpen(outside, true);
    await expect(mixtape.locator("details.row", { hasText: "no-rm" })).toBeVisible();

    await mixtape.locator(".section-toggle").click();
    await expectOpen(mixtape, false);
    await expectOpen(outside, true);
    await expect(mixtape.locator("details.row", { hasText: "no-rm" })).toBeHidden();
    await expect(mixtape.locator(".count")).toHaveText("1");
    await shot(owner, "In Mixtape folded");

    await outside.getByRole("button", { name: "Collapse or expand Outside Mixtape" }).click();
    await expectOpen(outside, false);
    await owner.reload();
    await expectOpen(section(owner, "In Mixtape"), false);
    await expectOpen(section(owner, "Outside Mixtape"), false);
    await shot(owner, "both folded after a reload");

    await section(owner, "In Mixtape").getByRole("button", { name: "Collapse or expand In Mixtape" }).click();
    await expectOpen(section(owner, "In Mixtape"), true);
    await expectOpen(section(owner, "Outside Mixtape"), false);
    await owner.goto("/");
    await owner.goto("/hooks");
    await expectOpen(section(owner, "In Mixtape"), true);
    await expectOpen(section(owner, "Outside Mixtape"), false);

    await owner.goto("/memory");
    const notes = section(owner, "In Mixtape");
    await expectOpen(notes, true);
    await notes.locator(".section-toggle").click();
    await expectOpen(notes, false);
    await expect(notes.locator(".row-name", { hasText: "verify-outcomes" })).toBeHidden();
    await owner.reload();
    await expectOpen(section(owner, "In Mixtape"), false);
    await shot(owner, "memory folded");

    await owner.getByLabel("Filter memory").fill("verify");
    await expect(owner).toHaveURL(/[?&]q=verify/);
    await expectOpen(section(owner, "In Mixtape"), true);
    await expect(section(owner, "In Mixtape").locator(".row-name")).toHaveText(["verify-outcomes"]);
    await shot(owner, "filter opens it");
  } finally {
    await owner.evaluate(() => sessionStorage.clear());
  }
});

test("a hand-made agent hook shows outside Mixtape", async ({ owner, world }) => {
  const claude = path.join(world.home, ".claude");
  fs.mkdirSync(claude, { recursive: true });
  fs.writeFileSync(
    path.join(claude, "settings.json"),
    JSON.stringify({
      hooks: {
        PreToolUse: [{ matcher: "Bash", hooks: [{ type: "command", command: "~/bin/guard.sh", timeout: 5 }] }],
      },
    }),
  );
  try {
    await expect
      .poll(
        async () => {
          await owner.goto("/hooks");
          return owner.locator(".title-totals").innerText();
        },
        { timeout: 6000, intervals: [300, 500, 1000] },
      )
      .toContain("1 in Mixtape · 1 outside");
    const row = section(owner, "Outside Mixtape").locator("details.row");
    await expect(row).toHaveCount(1);
    await expect(row.locator(".row-name")).toHaveText("~/bin/guard.sh");
    await expect(row.locator(".row-meta")).toContainText("Bash");
    await expect(row.getByRole("img")).toHaveAttribute("aria-label", /Claude/);
    await row.locator("summary").click();
    await expect(row.locator(".drawer")).toContainText("~/.claude/settings.json");
    await expect(row.locator(".drawer")).toContainText("times out after");
    const filter = owner.getByLabel("Filter hooks");
    const clear = owner.locator('[data-filter-clear="hooks-filter"]');
    await filter.fill("guard");
    await expect(clear).toBeVisible();
    await expect(section(owner, "In Mixtape").locator("li:not([hidden])")).toHaveCount(0);
    await expect(section(owner, "Outside Mixtape").locator("li:not([hidden])")).toHaveCount(1);
    await clear.click();
    await expect(clear).toBeHidden();
    await expect(section(owner, "In Mixtape").locator("li:not([hidden])")).toHaveCount(1);
    await shot(owner, "hook outside Mixtape");
  } finally {
    fs.rmSync(claude, { recursive: true, force: true });
  }
});

test("signed out, a Mixtape hook has no Delete hook", async ({ browser, world }, info) => {
  await withContext(browser, { ...info.project.use, baseURL: world.url }, async ({ page }) => {
    await page.goto("/hooks");
    await expect(title(page)).toHaveText("Hooks");
    await expect(page.locator("details.row", { hasText: "no-rm" })).toHaveCount(1);
    await expect(page.locator("summary", { hasText: "Delete hook" })).toHaveCount(0);
    await expect(page.locator('form[action$="/delete"]')).toHaveCount(0);
  });
});

test("New hook: Preview checks it, a key is refused, Create commits and sends", async ({ owner, world }) => {
  const before = lastCommit(world, world.knowledge).sha;
  await owner.goto("/hooks");
  await owner.getByRole("link", { name: "New hook" }).click();
  await expect(owner).toHaveURL(/\/hooks\/new$/);
  await expect(title(owner)).toHaveText("New hook");
  await shot(owner, "new hook form");

  await owner.getByLabel("Name", { exact: true }).fill("no-force-push");
  await owner.getByLabel("Description").fill("Stop git push --force");
  await owner.getByText("Agent stops", { exact: true }).click();
  await expect(owner.getByLabel("Tools")).toBeHidden();
  await owner.getByText("Before a tool", { exact: true }).click();
  await expect(owner.getByLabel("Tools")).toBeVisible();
  await owner.getByLabel("Tools").fill("Bash");
  await owner.getByLabel("Timeout in seconds").fill("5");
  await expect(owner.getByLabel("Claude Code")).toBeHidden();
  await owner.getByText("Only", { exact: true }).click();
  await owner.getByLabel("Claude Code").check();
  await owner.getByLabel("Text").fill("#!/bin/sh\nGITHUB_TOKEN=ghp_0123456789abcdefABCDEF0123456789abcd gh api user\n");

  await press(owner, owner.getByRole("button", { name: "Preview" }), /\/hooks\/new$/);
  await expect(owner.locator("[data-check='problem']")).toContainText("Line 2 of the script looks like a key");
  await expect(owner.getByLabel("Name", { exact: true })).toHaveValue("no-force-push");
  await shot(owner, "preview finds a key");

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
  await expect.poll(() => remoteHead(world, "Knowledge"), "the change was sent").toBe(commit.sha);
  await expect(owner.locator("details.row", { hasText: "no-rm" }).locator(".drawer-desc")).toHaveText("Block rm -rf, everywhere");
});

test("Delete hook in its drawer removes it from Mixtape in one commit", async ({ owner, world }) => {
  const before = lastCommit(world, world.knowledge).sha;
  await owner.goto("/hooks");
  const row = section(owner, "In Mixtape").locator("details.row", { hasText: "no-rm" });
  await row.locator(":scope > summary").click();
  const ask = row.locator("details.confirm-remove");
  const trigger = ask.locator(":scope > summary", { hasText: "Delete hook" });
  await trigger.click();
  await expect(trigger).toBeHidden();
  await expect(ask.locator(".confirm-text")).toContainText("Delete no-rm?");
  await expect(ask.getByRole("button", { name: "Cancel", exact: true })).toBeVisible();
  await expect(ask.getByRole("button", { name: /Delete/ })).toHaveCount(1);
  await shot(owner, "delete hook asked");

  // Cancel closes the confirmation and restores the Delete hook trigger.
  await ask.getByRole("button", { name: "Cancel", exact: true }).click();
  await expect(ask).not.toHaveAttribute("open", "");
  await expect(trigger).toBeVisible();

  // Reopen and confirm deletion removes the hook in one commit.
  await trigger.click();
  await expect(trigger).toBeHidden();
  await press(owner, ask.getByRole("button", { name: "Delete", exact: true }), /\/hooks\?.*sent=1/);
  await expect(owner.locator(".flash")).toContainText("Removed from Mixtape");
  await expect(section(owner, "In Mixtape").locator("details.row", { hasText: "no-rm" })).toHaveCount(0);
  await expect(owner.locator(".title-totals")).toContainText("1 in Mixtape");
  await shot(owner, "hook deleted");

  const commit = lastCommit(world, world.knowledge);
  expect(commit.sha).not.toBe(before);
  expect(commit.subject).toBe("Delete hook no-rm in Mixtape");
  expect(commit.files.sort()).toEqual(["hooks/no-rm/check.sh", "hooks/no-rm/hook.toml"]);
  expect(fs.existsSync(path.join(world.knowledge, "hooks/no-rm"))).toBe(false);
  await expect.poll(() => remoteHead(world, "Knowledge"), "the change was sent").toBe(commit.sha);
});
