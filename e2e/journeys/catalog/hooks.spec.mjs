// Hooks: Mixtape's own hooks with their manifest facts, hooks an agent on the hub machine has
// of its own, listed as outside Mixtape, and deleting a Mixtape hook from its drawer.

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { SNAPSHOT_TTL_MS, lastCommit } from "../../lib/catalog.mjs";
import { press, remoteHead } from "../../lib/library.mjs";

// Its own world: it counts the seeded hooks and deletes one, so neither another journey's
// hooks nor its own deletion may cross over (worlds are per worker, not per spec file).
test.use({ worldOptions: { tag: "hooks" } });

const section = (page, name) => page.locator("section.section", { has: page.locator("h2", { hasText: name }) });

test("hooks in Mixtape show their manifest; none outside", async ({ owner }) => {
  await owner.goto("/");
  await owner.getByRole("link", { name: "Hooks" }).first().click();
  await expect(owner.locator("header.masthead h1")).toHaveText("Hooks");
  await expect(owner.locator(".title-totals")).toContainText("1 in Mixtape · 0 outside");
  const mixtape = section(owner, "In Mixtape");
  const row = mixtape.locator("details.row", { hasText: "no-rm" });
  // Rows show the name and one flag; the rest is in the drawer (782c185).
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
  // Hooks have no editor.
  await expect(owner.locator(".edit-button")).toHaveCount(0);
  await shot(owner, "hooks");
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
    await owner.waitForTimeout(SNAPSHOT_TTL_MS);
    await owner.goto("/hooks");
    await expect(owner.locator(".title-totals")).toContainText("1 in Mixtape · 1 outside");
    const row = section(owner, "Outside Mixtape").locator("details.row");
    await expect(row).toHaveCount(1);
    await expect(row.locator(".row-name")).toHaveText("~/bin/guard.sh");
    await expect(row.locator(".row-meta")).toContainText("Bash");
    await expect(row.getByRole("img")).toHaveAttribute("aria-label", /Claude/);
    await row.locator("summary").click();
    await expect(row.locator(".drawer")).toContainText("~/.claude/settings.json");
    await expect(row.locator(".drawer")).toContainText("times out after");
    // Live filter narrows across In Mixtape and Outside Mixtape; Clear restores both.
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
    await owner.waitForTimeout(SNAPSHOT_TTL_MS);
  }
});

test("signed out, a Mixtape hook has no Delete hook", async ({ browser, world }, info) => {
  const context = await browser.newContext({ ...info.project.use, baseURL: world.url });
  const page = await context.newPage();
  try {
    await page.goto("/hooks");
    await expect(page.locator("header.masthead h1")).toHaveText("Hooks");
    await expect(page.locator("details.row", { hasText: "no-rm" })).toHaveCount(1);
    await expect(page.locator("summary", { hasText: "Delete hook" })).toHaveCount(0);
    await expect(page.locator('form[action$="/delete"]')).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// Last in the file: it deletes the seed's only hook.
test("Delete hook in its drawer removes it from Mixtape in one commit", async ({ owner, world }) => {
  const before = lastCommit(world, world.knowledge).sha;
  await owner.goto("/hooks");
  const row = section(owner, "In Mixtape").locator("details.row", { hasText: "no-rm" });
  await row.locator(":scope > summary").click();
  const ask = row.locator("details.confirm-remove");
  await ask.locator("summary", { hasText: "Delete hook" }).click();
  await expect(ask.locator(".confirm-text")).toContainText("Delete no-rm?");
  await shot(owner, "delete hook asked");
  // A change to hooks goes through Check before sending (autoReview confirms it).
  await press(owner, ask.getByRole("button", { name: "Delete", exact: true }), /\/hooks\?.*sent=1/);
  await expect(owner.locator(".flash")).toContainText("Removed from Mixtape");
  await expect(section(owner, "In Mixtape").locator("details.row", { hasText: "no-rm" })).toHaveCount(0);
  await expect(owner.locator(".title-totals")).toContainText("0 in Mixtape");
  await shot(owner, "hook deleted");

  const commit = lastCommit(world, world.knowledge);
  expect(commit.sha).not.toBe(before);
  expect(commit.subject).toBe("Delete hook no-rm in Mixtape");
  expect(commit.files.sort()).toEqual(["hooks/no-rm/check.sh", "hooks/no-rm/hook.toml"]);
  expect(fs.existsSync(path.join(world.knowledge, "hooks/no-rm"))).toBe(false);
  expect(remoteHead(world, "Knowledge"), "the change was sent").toBe(commit.sha);
});
