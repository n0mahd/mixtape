// The MCP gateway as the owner and an agent meet it: a key set on the hub with
// `mixtape-hub keystore set`, a remote server in a signed update, an agent calling it with
// its machine's gateway token, the use log in Settings, and revoking the token from
// Machines with a passkey tap. Screens at 1280, 390 and 320 wide, light.

import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { spawn } from "node:child_process";

import { test, expect, shot, manualReview } from "../../lib/owner.mjs";
import { BIN, machine, publishDebugBuild, sandboxEnv } from "../../lib/world.mjs";
import { mixtaped, commitFiles, hubCommand, sendNow } from "../../lib/distribute.mjs";
import { pairCodeFrom } from "../../lib/screens.mjs";

test.use({ worldOptions: { tag: "gateway" } });
// Check before sending is the owner-signed Send's page: start with sync paused (decision 0108).
test.use({ sync: false });

const KEY = "test-key-not-real-0001";
// Made up; not a real credential.
const FAKE = "ghp_000000000000000000000000000000000000";

/** A stand-in MCP server that records the Authorization it was sent. */
function upstream() {
  const seen = [];
  const server = http.createServer((req, res) => {
    let body = "";
    req.on("data", (c) => (body += c));
    req.on("end", () => {
      seen.push(req.headers.authorization ?? "");
      const msg = JSON.parse(body);
      const result =
        msg.method === "tools/list"
          ? { tools: [{ name: "search", inputSchema: { type: "object" } }, { name: "delete", inputSchema: { type: "object" } }] }
          : { content: [{ type: "text", text: `called ${msg.params?.name}` }] };
      res.setHeader("content-type", "application/json");
      res.end(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result }));
    });
  });
  return new Promise((resolve) => server.listen(0, "127.0.0.1", () => resolve({ server, seen, port: server.address().port })));
}

/** `mixtape-hub keystore <args>` with `input` on standard input, as the owner types it. */
function keystore(world, input, ...args) {
  return new Promise((resolve, reject) => {
    const child = spawn(path.join(BIN, "mixtape-hub"), ["keystore", ...args], {
      env: sandboxEnv(world.home, { ...world.env, MIXTAPE_HUB_CONFIG: world.config }),
      stdio: ["pipe", "pipe", "pipe"],
    });
    let out = "";
    child.stdout.on("data", (d) => (out += d));
    child.stderr.on("data", (d) => (out += d));
    child.on("error", reject);
    child.on("close", (code) => resolve({ code, out }));
    child.stdin.end(input);
  });
}

/** Screens at 1280 and 390 wide in light and dark, plus 320 light when `narrow`. */
async function shots(owner, label, { narrow = false } = {}) {
  for (const scheme of ["light", "dark"]) {
    await owner.emulateMedia({ colorScheme: scheme });
    for (const width of [1280, 390, ...(narrow && scheme === "light" ? [320] : [])]) {
      await owner.setViewportSize({ width, height: 900 });
      await shot(owner, `${label} ${width} ${scheme}`);
    }
  }
  await owner.emulateMedia({ colorScheme: "light" });
  await owner.setViewportSize({ width: 1280, height: 900 });
}

const rpc = (id, method, params) => JSON.stringify({ jsonrpc: "2.0", id, method, ...(params ? { params } : {}) });

test("An agent reaches a keyed server through the gateway; the owner sees it and revokes the token", async ({ owner, world }, info) => {
  test.skip(info.project.name !== "desktop", "one run covers every width");
  await owner.emulateMedia({ colorScheme: "light" });
  const up = await upstream();

  // The owner stores the key on the hub. It is never echoed.
  const set = await keystore(world, `${KEY}\n`, "set", "search");
  expect(set.code, set.out).toBe(0);
  expect(set.out).toContain("Stored search");
  expect(set.out).not.toContain(KEY);

  // A remote server in mcp.toml, sent in a signed update.
  commitFiles(world, world.knowledge, {
    "mcp.toml": `version = 1\n[servers.search]\nkind = "remote"\nurl = "http://127.0.0.1:${up.port}/mcp"\nkey = "search"\ntools = ["search"]\n`,
  }, "A keyed search server");
  // The check before sending shows the server with its key's name only.
  manualReview(owner);
  try {
    await owner.goto("/settings");
    await owner.locator("#updates").getByRole("button", { name: "Send update" }).click();
    await owner.waitForURL(/\/send\/review\//);
    const server = owner.locator("li", { hasText: "search" }).first();
    await expect(server).toContainText("search from the hub's keystore");
    await expect(server).toContainText("Gateway address and token file");
    expect(await owner.content()).not.toContain(KEY);
    await shots(owner, "check page with a keyed server");
    await owner.locator("section[data-pending] [data-action='send']").click();
    await owner.waitForURL(/flash=sent/);
  } finally {
    manualReview(owner, false);
  }

  // A paired machine's mixtaped gets its gateway token with its own client token.
  // Paired with a code from `mixtape-hub pair-code`, as the owner can on the hub.
  publishDebugBuild(world);
  const issuedCode = await hubCommand(world, "pair-code");
  expect(issuedCode.code, issuedCode.out).toBe(0);
  const laptop = machine(world, "laptop");
  const paired = await mixtaped(laptop, ["pair", world.url, pairCodeFrom(issuedCode.out), "--machine", "laptop"]);
  expect(paired.code, paired.out).toBe(0);
  const client = fs.readFileSync(path.join(laptop.home, ".config/mixtape/client.toml"), "utf8");
  const clientToken = client.match(/token = "([0-9a-f]{64})"/)[1];
  const issued = await fetch(`${world.url}/api/gateway/token`, { method: "POST", headers: { authorization: `Bearer ${clientToken}` } });
  expect(issued.status).toBe(200);
  const { token, url } = await issued.json();
  expect(url).toBe(`${world.url}/gateway/`);

  // The agent: the list is filtered, an allowed call goes through with the key added on
  // the hub, a refused one never reaches the server.
  const agent = (body) =>
    fetch(`${url}search`, { method: "POST", headers: { authorization: `Bearer ${token}`, "content-type": "application/json", accept: "application/json, text/event-stream" }, body });
  const list = await (await agent(rpc(1, "tools/list"))).text();
  expect(list).toContain("search");
  expect(list).not.toContain("delete");
  expect(await (await agent(rpc(2, "tools/call", { name: "search", arguments: { q: "mixtape" } }))).text()).toContain("called search");
  const refused = await (await agent(rpc(3, "tools/call", { name: "delete", arguments: {} }))).text();
  expect(refused).toContain("doesn't allow");
  expect(up.seen.length).toBe(2);
  expect(up.seen.every((a) => a === `Bearer ${KEY}`)).toBe(true);

  // Settings → MCP gateway use summary, plus /mcp/activity full table.
  await owner.goto("/settings#gateway-log");
  const log = owner.locator("#gateway-log");
  await expect(log.getByRole("heading", { name: "Gateway use" })).toBeVisible();
  await expect(log).toContainText("2 recent calls · 1 allowed, 1 denied");
  await expect(log).toContainText("delete");
  await expect(log).toContainText("Denied");
  await log.scrollIntoViewIfNeeded();
  await shots(owner, "gateway use log", { narrow: true });
  expect(await owner.content()).not.toContain(KEY);
  await log.getByRole("link", { name: /Open activity log/ }).click();
  await owner.waitForURL(/\/mcp\/activity/);
  await expect(owner.locator("table.activity-table tbody tr")).toHaveCount(2);
  await expect(owner.locator("table.activity-table tbody tr").first()).toContainText("delete");
  await expect(owner.locator("table.activity-table tbody tr").first()).toContainText("Denied");

  // Machines: the client's gateway line, and Revoke behind a passkey tap.
  await owner.goto("/machines");
  const row = owner.locator(".gateway-row", { hasText: "Gateway token · " });
  await expect(row).toBeVisible();
  await row.scrollIntoViewIfNeeded();
  await shots(owner, "machines gateway token", { narrow: true });
  await row.locator("summary", { hasText: "Revoke" }).click();
  await row.locator("form button", { hasText: "Revoke" }).click();
  await owner.waitForURL(/flash=revoked/);
  await expect(owner.getByText("Gateway token revoked.", { exact: true })).toBeVisible();
  await expect(owner.locator(".gateway-row", { hasText: "Gateway token revoked" })).toBeVisible();
  await shots(owner, "gateway token revoked", { narrow: true });

  expect((await agent(rpc(4, "tools/list"))).status).toBe(401);
  const again = await fetch(`${world.url}/api/gateway/token`, { method: "POST", headers: { authorization: `Bearer ${clientToken}` } });
  expect(again.status).toBe(403);
  expect(await owner.content()).not.toContain(token.slice(4));

  // The key is in no file but the keystore's encrypted ones.
  const hits = [];
  const walk = (dir) => {
    for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
      const p = path.join(dir, e.name);
      if (e.isDirectory()) walk(p);
      else if (e.isFile() && fs.readFileSync(p).includes(KEY)) hits.push(p);
    }
  };
  walk(world.root);
  expect(hits).toEqual([]);
  up.server.close();
});

/** Files under `dir` holding `needle`. */
function holding(dir, needle) {
  const hits = [];
  const walk = (d) => {
    for (const e of fs.readdirSync(d, { withFileTypes: true })) {
      const p = path.join(d, e.name);
      if (e.isDirectory()) walk(p);
      else if (e.isFile() && fs.readFileSync(p).includes(needle)) hits.push(p);
    }
  };
  walk(dir);
  return hits;
}

test("Keys are set on the MCP page behind a tap, and a keyed server is brought in with its key", async ({ owner, world }, info) => {
  test.skip(info.project.name !== "desktop", "one run covers every width");
  await owner.emulateMedia({ colorScheme: "light" });

  // The Keys section and the remote server's row.
  await owner.goto("/mcp");
  const keys = owner.locator("#keys");
  await expect(keys.locator("#key-search")).toBeVisible();
  await owner.locator("#server-search > details > summary").click();
  await expect(owner.locator("#server-search")).toContainText("Remote");
  await shots(owner, "mcp keys and a remote server");

  // Add a key: a write-only field, saved after a passkey tap; never shown again.
  await keys.locator("summary", { hasText: "Add secret" }).click();
  const add = keys.locator("form.key-form");
  await add.getByLabel("Name").fill("notes");
  await add.getByLabel("Value").fill("test-key-not-real-0003");
  await shots(owner, "mcp add a key");
  await add.getByRole("button", { name: "Save" }).click();
  await owner.waitForURL(/key=set/);
  await expect(owner.getByText("Secret notes saved. It is never shown again.")).toBeVisible();
  expect(await owner.content()).not.toContain("test-key-not-real-0003");
  await shots(owner, "mcp key saved");

  // Replace a key.
  const search = keys.locator("#key-search");
  await search.locator("summary", { hasText: "Replace" }).click();
  await search.getByPlaceholder("New value").fill("test-key-not-real-0004");
  await shots(owner, "mcp replace a key");
  await search.getByRole("button", { name: "Save" }).click();
  await owner.waitForURL(/key=replaced/);
  expect(await owner.content()).not.toContain("test-key-not-real-0004");

  // Bring in a server Pi has on the hub's machine, with its key in env.
  const pi = path.join(world.home, ".pi/agent/mcp.json");
  fs.mkdirSync(path.dirname(pi), { recursive: true });
  fs.writeFileSync(pi, JSON.stringify({ mcpServers: { github: { command: "github-mcp", env: { GITHUB_TOKEN: FAKE } }, notes: { command: "notes" } } }, null, 2));
  await owner.goto("/mcp#outside-mixtape");
  const outside = owner.locator("#outside-mixtape li", { hasText: "github" });
  await outside.locator("details.row > summary").click();
  await outside.getByRole("link", { name: "Import github with its key" }).click();
  await owner.waitForURL(/\/mcp\/bring-in\/key/);
  for (const step of ["Store the key", "Add to mcp.toml", "Remove", "Keep a copy"]) await expect(owner.getByText(step)).toBeVisible();
  expect(await owner.content()).not.toContain(FAKE);
  await shots(owner, "bring in with its key");
  await owner.getByRole("button", { name: "Move the key" }).click();
  await owner.waitForURL((u) => u.pathname === "/mcp");
  await owner.goto("/mcp");
  await expect(owner.locator("#key-github")).toBeVisible();
  await expect(owner.locator("#server-github")).toContainText("Hub");
  expect(await owner.content()).not.toContain(FAKE);
  await shots(owner, "mcp after bring in");
  const left = JSON.parse(fs.readFileSync(pi, "utf8"));
  expect(Object.keys(left.mcpServers)).toEqual(["notes"]);
  for (const k of [FAKE, "test-key-not-real-0003", "test-key-not-real-0004"]) expect(holding(world.root, k)).toEqual([]);
});

test("mixtaped replaces a gateway token the hub no longer holds, but never a revoked one", async ({ owner, world }, info) => {
  test.skip(info.project.name !== "desktop", "nothing here depends on the width");
  await sendNow(owner);
  publishDebugBuild(world);
  const code = await hubCommand(world, "pair-code");
  expect(code.code, code.out).toBe(0);
  const desk = machine(world, "desk");
  const paired = await mixtaped(desk, ["pair", world.url, pairCodeFrom(code.out), "--machine", "desk"]);
  expect(paired.code, paired.out).toBe(0);
  const clientToken = desk.read(".config/mixtape/client.toml").match(/token = "([0-9a-f]{64})"/)[1];
  const tokenFile = ".local/state/mixtape-client/gateway/token";
  const live = async (token) =>
    (await fetch(`${world.url}/gateway/mixtape`, {
      method: "POST",
      headers: { authorization: `Bearer ${token}`, "content-type": "application/json", accept: "application/json, text/event-stream" },
      body: rpc(1, "tools/list"),
    })).status !== 401;
  const first = desk.read(tokenFile).trim();
  expect(await live(first), "pairing fetched a working token").toBe(true);

  // The hub issues another (as after its state was restored, or a second fetch): the one
  // in the files stops working, and the next run replaces it on its own.
  const other = await fetch(`${world.url}/api/gateway/token`, { method: "POST", headers: { authorization: `Bearer ${clientToken}` } });
  expect(other.status).toBe(200);
  expect(await live(first), "the token in the files is dead now").toBe(false);
  let run = await mixtaped(desk, ["run"]);
  expect(run.code, run.out).toBe(0);
  const healed = desk.read(tokenFile).trim();
  expect(healed).not.toBe(first);
  expect(await live(healed), "agents reach the gateway again").toBe(true);
  // A run with a token the hub holds leaves it alone.
  run = await mixtaped(desk, ["run"]);
  expect(desk.read(tokenFile).trim()).toBe(healed);

  // The owner revokes it on Machines (a tap): mixtaped never gets another, and says why.
  await owner.goto("/machines");
  const row = owner.locator(".gateway-row", { hasText: "Gateway token · " });
  await row.locator("summary", { hasText: "Revoke" }).click();
  await row.locator("form button", { hasText: "Revoke" }).click();
  await owner.waitForURL(/flash=revoked/);
  run = await mixtaped(desk, ["run"]);
  expect(run.out).toContain("problem: this machine's gateway token was revoked on the hub");
  expect(desk.read(tokenFile).trim(), "nothing was fetched").toBe(healed);
  expect(await live(healed)).toBe(false);
  const again = await fetch(`${world.url}/api/gateway/token`, { method: "POST", headers: { authorization: `Bearer ${clientToken}` } });
  expect(again.status, "and the hub still refuses one").toBe(403);
  await owner.goto("/machines");
  await expect(owner.locator(".client-row", { hasText: "gateway token was revoked" })).toBeVisible();
  await shot(owner, "machines: a revoked gateway token, said by the machine");
});
