// MCP servers (decision 0055): the owner adds a server on the MCP page, looks
// at it on "Check before sending" and sends it; a key is refused in plain words; servers
// the hub machine's agents have outside Mixtape are listed, one brought in and one with a key
// left where it is. Screenshots at 1280 and 390 wide in light and dark, and 320 in light,
// on top of the usual ones.

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot, allowConsole } from "../../lib/owner.mjs";
import { machine } from "../../lib/world.mjs";
import { mixtaped, pair } from "../../lib/harnesses.mjs";

/** Made up, shaped like a GitHub token; not a real credential. */
const FAKE = "ghp_000000000000000000000000000000000000";
const VIEWS = [
  [1280, "light"],
  [1280, "dark"],
  [390, "light"],
  [390, "dark"],
  [320, "light"],
];

/** One screenshot per width and scheme, then back to the project's own size and light. */
async function shots(page, label) {
  const before = page.viewportSize();
  for (const [width, scheme] of VIEWS) {
    await page.setViewportSize({ width, height: 900 });
    await page.emulateMedia({ colorScheme: scheme });
    // No hover, and colour transitions done, so a shot shows the scheme as it rests.
    await page.mouse.move(0, 0);
    await page.waitForTimeout(300);
    await page.evaluate(() => document.fonts.ready);
    const scroll = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    expect(scroll, `${label} at ${width}px scrolls sideways`).toBeLessThanOrEqual(0);
    await shot(page, `${label} ${width} ${scheme}`);
  }
  await page.emulateMedia({ colorScheme: "light" });
  await page.setViewportSize(before);
}

test.describe.configure({ mode: "serial" });
test.use({ colorScheme: "light" });

test("the owner adds an MCP server and it syncs with no tap", async ({ owner }, info) => {
  test.skip(info.project.name !== "desktop", "one run covers every width");
  await owner.goto("/");
  const nav = owner.getByRole("link", { name: "MCP" }).first();
  await expect(nav).not.toHaveAttribute("data-later", "");
  await nav.click();
  await expect(owner).toHaveURL(/\/mcp$/);
  await expect(owner.locator("header.masthead h1")).toHaveText("MCP");
  await expect(owner.getByText("No MCP servers in Mixtape yet")).toBeVisible();
  await shots(owner, "mcp empty");

  await owner.getByRole("link", { name: "Add a server" }).click();
  await expect(owner).toHaveURL(/\/mcp\/new$/);
  await owner.getByLabel("Name", { exact: true }).fill("browser");
  await owner.getByLabel("Description").fill("Playwright over CDP: the machine's own browser");
  await owner.getByLabel("Command", { exact: true }).fill("npx");
  await owner.getByLabel("Arguments", { exact: true }).fill("@playwright/mcp\n--cdp-endpoint\nhttp://127.0.0.1:9222");
  await owner.getByLabel("Env", { exact: true }).fill("BROWSER_PROFILE=work");
  await owner.getByLabel("All except").check();
  await owner.getByLabel("Antigravity", { exact: true }).check();
  await shots(owner, "mcp add form");

  // A key is refused in place, in plain words, and never repeated (the refusal is a 409).
  allowConsole(owner, /status of 409 \(Conflict\)/);
  await owner.getByLabel("Env", { exact: true }).fill(`BROWSER_PROFILE=work\nGITHUB_TOKEN=${FAKE}`);
  await owner.getByRole("button", { name: "Save" }).click();
  const refusal = owner.locator("form.mcp-form [data-error]");
  await expect(refusal).toHaveText("This looks like a key or token, so it can't go in mcp.toml. Set it as a key on the MCP page and name it as {secret:<name>} in a hub or remote server.");
  expect(await owner.locator("main").innerText()).not.toContain(FAKE.slice(4));
  await shots(owner, "mcp refusal");

  // Save syncs it in the background (decision 0108): no check page, no tap.
  await owner.getByLabel("Env", { exact: true }).fill("BROWSER_PROFILE=work");
  await owner.getByRole("button", { name: "Save" }).click();
  await owner.waitForURL((u) => u.pathname === "/mcp" && u.searchParams.has("sent"));

  await owner.locator('[data-key="browser"] > summary').click();
  await expect(owner.locator('[data-key="browser"] .facts')).toContainText('BROWSER_PROFILE = "work"');
  // Live filter hides non-matching servers and Clear restores them.
  const mcpFilter = owner.getByLabel("Filter MCP servers");
  const mcpClear = owner.locator('[data-filter-clear="mcp-filter"]');
  await mcpFilter.fill("nomatch");
  await expect(mcpClear).toBeVisible();
  await expect(owner.locator("#in-mixtape ul.rows > li:not([hidden])")).toHaveCount(0);
  await mcpClear.click();
  await expect(mcpClear).toBeHidden();
  await expect(owner.locator("#in-mixtape ul.rows > li:not([hidden])")).toHaveCount(1);
  await shots(owner, "mcp list");
});

test("servers outside Mixtape: one brought in, one with a key left on its machine", async ({ owner, world }, info) => {
  test.skip(info.project.name !== "desktop", "one run covers every width");
  // The hub's own agents, as the owner set them up by hand.
  fs.writeFileSync(
    path.join(world.home, ".claude.json"),
    JSON.stringify({ mcpServers: { github: { command: "gh-mcp", env: { GITHUB_TOKEN: FAKE } } } }),
  );
  fs.mkdirSync(path.join(world.home, ".codex"), { recursive: true });
  fs.writeFileSync(
    path.join(world.home, ".codex/config.toml"),
    `[mcp_servers.docs]\ncommand = "${world.home}/.local/bin/docs-mcp"\nargs = ["--stdio"]\n`,
  );
  await owner.goto("/mcp");
  const outside = owner.locator("#outside-mixtape");
  await outside.locator('[data-key="claude-code/github"] > summary').click();
  await expect(outside).toContainText("Mixtape never edits ~/.claude.json");
  await expect(outside).toContainText("GITHUB_TOKEN");
  expect(await owner.content()).not.toContain(FAKE);
  await outside.locator('[data-key="codex/docs"] > summary').click();
  await expect(outside.getByRole("button", { name: "Import" })).toHaveCount(1);
  await shots(owner, "mcp outside mixtape");

  // Background sync sends it with no check page (decision 0108).
  await outside.getByRole("button", { name: "Import" }).click();
  await owner.waitForURL((u) => u.pathname === "/mcp" && u.searchParams.has("sent"));
  await expect(owner.locator("#in-mixtape")).toContainText("docs");
  await expect(owner.locator('#outside-mixtape [data-key="codex/docs"]')).toContainText("Also in Mixtape");

  // A laptop with Claude Code and Codex applies the update; its report fills the grid.
  const laptop = machine(world, "laptop");
  for (const marker of [".claude", ".codex"]) fs.mkdirSync(path.join(laptop.home, marker), { recursive: true });
  await pair(world, laptop);
  const run = await mixtaped(laptop, "run");
  expect(run.code, run.out).toBe(0);
  const plugin = JSON.parse(fs.readFileSync(path.join(laptop.home, ".claude/skills/mixtape-mcp/.mcp.json"), "utf8"));
  expect(Object.keys(plugin.mcpServers).sort()).toEqual(["browser", "docs", "mixtape"]);
  expect(fs.readFileSync(path.join(laptop.home, ".codex/config.toml"), "utf8")).toContain("[mcp_servers.docs] # mixtape:docs");
  await owner.goto("/mcp");
  await owner.locator('[data-key="browser"] > summary').click();
  const grid = owner.locator('[data-key="browser"] table.mcp-grid');
  await expect(grid.locator('td[title="Claude Code on laptop: on"]')).toHaveCount(1);
  await expect(grid.locator('td[title="Codex on laptop: on"]')).toHaveCount(1);
  await shots(owner, "mcp list with grid");
});
