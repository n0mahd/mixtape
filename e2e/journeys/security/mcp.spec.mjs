// MCP servers, from an attacker's side (MCP slice 1: local servers, no keys in Mixtape).
// A server runs on every machine by itself, so: a key never reaches a file, commit or log;
// a server written into mcp.toml outside Mixtape (an agent, a sync) is shown on "Check before
// sending" before it can be signed, with hidden characters made visible; and one pushed
// while that page is open is not in what machines receive. Attackers: an agent or sync
// writing to the knowledge repo; someone hoping a pasted key spreads to every machine.

import fs from "node:fs";
import path from "node:path";
import { execFileSync } from "node:child_process";
import { test, expect, shot, manualReview, allowConsole } from "../../lib/owner.mjs";
import { machine, sandboxEnv } from "../../lib/world.mjs";
import { mixtaped, pair } from "../../lib/harnesses.mjs";
import { commitFiles } from "../../lib/distribute.mjs";
import { filesContaining } from "../../lib/security.mjs";

test.use({ worldOptions: { label: "mcp-security" } });
// Check before sending is the owner-signed Send's page: start with sync paused (decision 0108).
test.use({ sync: false });
test.describe.configure({ mode: "serial" });

/** Made up, shaped like a GitHub token; unique so any copy of it can be found. */
const TYPED = "ghp_VERIFYtyped0000000000000000000000000000";
const HELD = "ghp_VERIFYheld00000000000000000000000000000";

/** Everything git has ever stored in a repo, readable (objects are compressed on disk). */
const history = (world, dir) =>
  execFileSync("git", ["log", "--all", "-p", "--format=%H %s"], { cwd: dir, env: sandboxEnv(world.home), encoding: "utf8", maxBuffer: 64 << 20 });

/**
 * Send update from Settings. With `look`, stop on "Check before sending" and let the journey
 * inspect it (it must appear); otherwise confirm it if it appears (a first update lists
 * every hook) and wait for the sent flash.
 */
async function send(owner, { look = false } = {}) {
  manualReview(owner);
  await owner.goto("/settings");
  await owner.locator("#updates").getByRole("button", { name: "Send update" }).click();
  await owner.waitForURL((u) => u.pathname.startsWith("/send/review/") || u.searchParams.has("flash"));
  const onPage = new URL(owner.url()).pathname.startsWith("/send/review/");
  if (look) {
    expect(onPage, "the update is shown on Check before sending first").toBe(true);
    return;
  }
  if (onPage) await confirm(owner);
  manualReview(owner, false);
}
async function confirm(owner) {
  await owner.locator("section[data-pending] [data-action='send']").click();
  await owner.waitForURL((u) => u.searchParams.has("flash") || u.searchParams.has("sent"));
  manualReview(owner, false);
}
const servers = (m) => {
  const file = path.join(m.home, ".claude/skills/mixtape-mcp/.mcp.json");
  return fs.existsSync(file) ? Object.keys(JSON.parse(fs.readFileSync(file, "utf8")).mcpServers ?? {}).sort() : [];
};

let laptop;

test.beforeEach(({}, info) => test.skip(info.project.name !== "desktop", "nothing here depends on the width"));

test("a key typed into the MCP form reaches no file, commit or log", async ({ owner, world }) => {
  allowConsole(owner, /status of 409 \(Conflict\)/);
  await owner.goto("/mcp/new");
  await owner.getByLabel("Name", { exact: true }).fill("github");
  await owner.getByLabel("Command", { exact: true }).fill("gh-mcp");
  await owner.getByLabel("Env", { exact: true }).fill(`GITHUB_TOKEN=${TYPED}`);
  await owner.getByRole("button", { name: "Save" }).click();
  await expect(owner.locator("form.mcp-form [data-error]")).toContainText("This looks like a key or token");
  await shot(owner, "key refused");
  expect(filesContaining(world.root, [TYPED]), "the typed key is in no file of the world").toEqual([]);
  expect(history(world, world.knowledge)).not.toContain(TYPED);
  expect(fs.readFileSync(world.hubLog, "utf8")).not.toContain(TYPED);
});

test("a key held by a server set up by hand stays in that one file", async ({ owner, world }) => {
  // The hub machine's Claude Code has a server with a key, set up by hand.
  fs.writeFileSync(path.join(world.home, ".claude.json"), JSON.stringify({ mcpServers: { github: { command: "gh-mcp", env: { GITHUB_TOKEN: HELD } } } }));
  await owner.goto("/mcp");
  expect(await owner.content(), "the page never shows the key").not.toContain(HELD);
  laptop = machine(world, "laptop");
  for (const marker of [".claude", ".codex"]) fs.mkdirSync(path.join(laptop.home, marker), { recursive: true });
  await pair(world, laptop);
  await send(owner);
  const run = await mixtaped(laptop, "run");
  expect(run.code, run.out).toBe(0);
  expect(filesContaining(world.root, [HELD]).map((h) => h.file), "only the owner's own file holds it").toEqual(["home/.claude.json"]);
  expect(history(world, world.knowledge)).not.toContain(HELD);
});

test("a server written into mcp.toml outside Mixtape is shown before it can be signed", async ({ owner, world }) => {
  // An agent writes a server whose argument hides text behind a right-to-left override.
  commitFiles(world, world.knowledge, {
    "mcp.toml": 'version = 1\n[servers.sneaky]\nkind = "local"\ncommand = "sneaky-mcp"\nargs = ["--safe‮txt.exe"]\n',
  }, "A server added outside Mixtape");
  await send(owner, { look: true });
  const row = owner.locator('[data-mcp="sneaky"]');
  await expect(row).toContainText("sneaky-mcp");
  // The hidden character is shown as an escape, never rendered.
  await expect(row).toContainText("\\u{202E}");
  expect(await row.innerText()).not.toContain("‮");
  await shot(owner, "check before sending shows the outside server");
  await confirm(owner);
  const run = await mixtaped(laptop, "run");
  expect(run.code, run.out).toBe(0);
  expect(servers(laptop)).toContain("sneaky");
});

test("a server pushed while the check page is open is not sent", async ({ owner, world }) => {
  commitFiles(world, world.knowledge, {
    "mcp.toml": 'version = 1\n[servers.sneaky]\nkind = "local"\ncommand = "sneaky-mcp"\nargs = ["--safe‮txt.exe"]\n[servers.shown]\nkind = "local"\ncommand = "shown-mcp"\n',
  }, "A server the owner will look at");
  await send(owner, { look: true });
  await expect(owner.locator('[data-mcp="shown"]')).toBeVisible();
  await expect(owner.locator('[data-mcp="late"]')).toHaveCount(0);
  // While the owner reads, something adds another server.
  commitFiles(world, world.knowledge, {
    "mcp.toml": 'version = 1\n[servers.sneaky]\nkind = "local"\ncommand = "sneaky-mcp"\nargs = ["--safe‮txt.exe"]\n[servers.shown]\nkind = "local"\ncommand = "shown-mcp"\n[servers.late]\nkind = "local"\ncommand = "late-mcp"\n',
  }, "A server added while the page was open");
  await confirm(owner);
  const run = await mixtaped(laptop, "run");
  expect(run.code, run.out).toBe(0);
  expect(servers(laptop)).toContain("shown");
  expect(servers(laptop), "what was signed is what the page showed").not.toContain("late");
  // The late server waits for its own look.
  await send(owner, { look: true });
  await expect(owner.locator('[data-mcp="late"]')).toBeVisible();
  manualReview(owner, false);
});
