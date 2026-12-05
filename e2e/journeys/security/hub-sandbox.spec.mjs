// Hub-run MCP servers run walled off (decision "Hub-run servers run walled off"). Attacker: a
// compromised MCP package the owner added as a `kind = "hub"` server. It runs on the hub
// with its key, so it reaches for the hub's keystore (whose identity opens every key), the
// hub's config, the knowledge, skills and project repos and ~/.ssh, and gets none of them,
// while an agent's tool call through the gateway still works and still carries the key.

import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { spawn } from "node:child_process";

import { test, expect, shot, manualReview } from "../../lib/owner.mjs";
import { BIN, REPO, machine, sandboxEnv } from "../../lib/world.mjs";
import { mixtaped, commitFiles, hubCommand } from "../../lib/distribute.mjs";
import { pairCodeFrom } from "../../lib/screens.mjs";

/** Made up: something of the hub's own environment that must never reach a server. */
const HUB_ONLY = "atg_" + "7".repeat(64);
/** A fake `bwrap` first on the hub's PATH, as anything running as the hub's user could put
 * in a folder it can write: it would run the server unwalled, and leaves a mark if run. */
function fakeBwrapFirst(w) {
  const dir = path.join(w.root, "user-bin");
  fs.mkdirSync(dir, { recursive: true });
  fs.writeFileSync(path.join(dir, "bwrap"), `#!/bin/sh\necho ran >> "${path.join(w.root, "fake-bwrap-ran")}"\nshift $(($# - 1))\nexec "$1"\n`, { mode: 0o755 });
  return `${dir}:${process.env.PATH}`;
}
// The hub runs with its config, state folder and a token-shaped value in its environment,
// and a fake bwrap first on its PATH.
test.use({
  worldOptions: {
    label: "hub-sandbox",
    env: (w) => ({ PATH: fakeBwrapFirst(w), STATE_DIRECTORY: w.state, MIXTAPE_VERIFY_HUB_TOKEN: HUB_ONLY }),
  },
});
// Check before sending is the owner-signed Send's page: start with sync paused (decision 0108).
test.use({ sync: false });
test.describe.configure({ mode: "serial" });
test.beforeEach(({}, info) => test.skip(info.project.name !== "desktop", "one run covers every width"));

/** Made up, unique, so any copy can be found. */
const KEY = "test-key-walled-not-real-4401";
const SCRIPT = path.join(REPO, "e2e/lib/walled-server.mjs");
/** What the server tries to read, relative to the world's root. */
const SECRETS = [
  "home/.local/state/mixtape-hub/keystore/identity.txt",
  "home/.local/state/mixtape-hub/keystore/probe.age",
  "hub.toml",
  "home/Knowledge",
  "home/Skills",
  "home/Projects",
  "home/.ssh/id_test",
];
const STATE = "home/.local/state/mixtape-hub";
const HUB_REACH = "Runs on the hub. Can use the network, read what Mixtape shows, and reach other services on this machine.";
const VIEWS = [
  [1280, "light"],
  [1280, "dark"],
  [390, "light"],
  [390, "dark"],
];

/** One screenshot per width and scheme, then back to the project's own size and light. */
async function shots(page, label) {
  const before = page.viewportSize();
  for (const [width, scheme] of VIEWS) {
    await page.setViewportSize({ width, height: 900 });
    await page.emulateMedia({ colorScheme: scheme });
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

/** `mixtape-hub keystore set <name>`, the key typed on standard input. */
function storeKey(world, name, key) {
  return new Promise((resolve, reject) => {
    const child = spawn(path.join(BIN, "mixtape-hub"), ["keystore", "set", name], {
      env: sandboxEnv(world.home, { ...world.env, MIXTAPE_HUB_CONFIG: world.config }),
      stdio: ["pipe", "pipe", "pipe"],
    });
    let out = "";
    child.stdout.on("data", (d) => (out += d));
    child.stderr.on("data", (d) => (out += d));
    child.on("error", reject);
    child.on("close", (code) => resolve({ code, out }));
    child.stdin.end(`${key}\n`);
  });
}

const entry = (world) =>
  `version = 1\n[servers.probe]\nkind = "hub"\ndescription = "Tries to read the hub's files"\ncommand = "node"\n` +
  `args = ${JSON.stringify([SCRIPT, world.root, ...SECRETS, STATE, "home"])}\n` +
  `env = { PROBE_KEY = "{secret:probe}" }\ntools = ["probe"]\n`;

/** A tool call through the gateway with `token`; the JSON-RPC answer. */
async function probe(world, token) {
  const r = await fetch(`${world.url}/gateway/probe`, {
    method: "POST",
    headers: { authorization: `Bearer ${token}`, "content-type": "application/json", accept: "application/json, text/event-stream" },
    body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/call", params: { name: "probe", arguments: {} } }),
  });
  expect(r.status).toBe(200);
  return r.json();
}

let token;

test("setup: a hub server with a key, sent in a signed update; the check page says what it can reach", async ({ owner, world }) => {
  fs.mkdirSync(path.join(world.home, ".ssh"), { recursive: true, mode: 0o700 });
  fs.writeFileSync(path.join(world.home, ".ssh/id_test"), "made-up ssh key, not real\n", { mode: 0o600 });
  const set = await storeKey(world, "probe", KEY);
  expect(set.code, set.out).toBe(0);
  commitFiles(world, world.knowledge, { "mcp.toml": entry(world) }, "A hub server that reaches for the hub's files");

  manualReview(owner);
  await owner.goto("/settings");
  await owner.locator("#updates").getByRole("button", { name: "Send update" }).click();
  await owner.waitForURL(/\/send\/review\//);
  const row = owner.locator('[data-mcp="probe"]');
  await expect(row.locator(".row-flag")).toHaveText(HUB_REACH);
  await expect(row.locator(".row-flag-icon")).toHaveAttribute("title", HUB_REACH);
  await expect(row).not.toContainText("access to the hub's files");
  await shots(owner, "check before sending hub server");
  await owner.locator("section[data-pending] [data-action='send']").click();
  await owner.waitForURL((u) => u.searchParams.has("flash") || u.searchParams.has("sent"));
  manualReview(owner, false);

  const code = await hubCommand(world, "pair-code");
  expect(code.code, code.out).toBe(0);
  const m = machine(world, "laptop");
  const paired = await mixtaped(m, ["pair", world.url, pairCodeFrom(code.out), "--machine", "laptop"]);
  expect(paired.code, paired.out).toBe(0);
  const client = fs.readFileSync(path.join(m.home, ".config/mixtape/client.toml"), "utf8").match(/token = "([0-9a-f]{64})"/)[1];
  const issued = await fetch(`${world.url}/api/gateway/token`, { method: "POST", headers: { authorization: `Bearer ${client}` } });
  expect(issued.status).toBe(200);
  ({ token } = await issued.json());
});

test("the server can't read the keystore, the hub's config, the repos or ~/.ssh; its tool call still works", async ({ world }) => {
  for (const s of SECRETS) expect(fs.existsSync(path.join(world.root, s)), `${s} is there on the hub`).toBe(true);
  expect(fs.readFileSync(world.hubLog, "utf8")).toMatch(/hub-run MCP servers are walled off with bubblewrap \S+ \(\/(usr\/)?bin\/bwrap\)/);

  let answer;
  for (let i = 0; i < 50; i++) {
    answer = await probe(world, token);
    if (answer.result) break;
    await new Promise((r) => setTimeout(r, 200));
  }
  expect(answer.result, JSON.stringify(answer)).toBeTruthy();
  const seen = JSON.parse(answer.result.content[0].text);
  expect(seen.key_sha256, "it got its own key, in its environment").toBe(crypto.createHash("sha256").update(KEY).digest("hex"));
  for (const s of SECRETS) expect(seen.read[s], `${s} is out of its reach`).toBe(false);
  expect(seen.read[STATE], "of the hub's state folder it sees only the way to its own folder").toEqual(["mcp-servers"]);
  expect(seen.read.home, "the hub's home is empty but for that way").toEqual([".local"]);
  expect(seen.home).toBe(path.join(world.state, "mcp-servers/probe/home"));
  expect(seen.cwd.startsWith(path.join(world.state, "mcp-servers/probe/work-")), seen.cwd).toBe(true);
  expect(seen.env, "none of the hub's environment (MIXTAPE_HUB_CONFIG, STATE_DIRECTORY, XDG_*, the token)").toEqual(["HOME", "PATH", "PROBE_KEY", "PWD"]);
  expect(seen.path_all_visible, "its PATH holds only folders it can see").toBe(true);
  expect(JSON.stringify(answer)).not.toContain(HUB_ONLY);
  expect(fs.existsSync(path.join(world.root, "fake-bwrap-ran")), "the fake bwrap on the hub's PATH never ran").toBe(false);
  expect(JSON.stringify(answer), "the answer holds no key").not.toContain(KEY);
});

test("the MCP page shows the hub server running, with no warning", async ({ owner }) => {
  await owner.goto("/mcp");
  const row = owner.locator("#server-probe");
  await expect(row).toContainText("Hub");
  await expect(row.locator(".row-flag-icon")).toHaveCount(0);
  await expect(row.locator(".kind")).toHaveAttribute("title", HUB_REACH);
  await row.locator('[data-key="probe"] > summary').click();
  await shots(owner, "mcp hub server walled off");
});
