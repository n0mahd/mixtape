// The MCP gateway from an attacker's side (MCP part 2). The hub holds the keys and every
// agent reaches keyed servers through it with its machine's gateway token, so: a token
// reaches only the servers its machine is allowed and only their allowed tools; each key
// goes only to its own server; what the hub serves comes from the signed update, never from
// an unsent edit; the use log never holds a tool's arguments or results; tokens don't stand
// in for one another; and no key lands in git history, a page or a machine. Attackers: a
// stolen agent config (one machine's gateway token), an agent or sync rewriting mcp.toml,
// someone reading the hub's logs or a machine's files.

import { test, expect, shot } from "../../lib/owner.mjs";
import { commitFiles, pairWithGatewayToken, rpc, sendWithReview, storeKey, upstreamMcp } from "../../lib/distribute.mjs";
import { filesContaining, gitHistory } from "../../lib/security.mjs";

test.use({ worldOptions: { label: "gateway-security" } });
// Check before sending is the owner-signed Send's page: start with sync paused (decision 0108).
test.use({ sync: false });
test.describe.configure({ mode: "serial" });
test.beforeEach(({}, info) => test.skip(info.project.name !== "desktop", "nothing here depends on the width"));

// Made up, unique, so any copy can be found.
const KEY_A = "test-key-alpha-not-real-7731";
const KEY_B = "test-key-beta-not-real-7732";
const ARG = "verify-argument-sentinel-5150";
const RES = "verify-result-sentinel-5151";

/** Calls server `name` through the gateway with `token` (or no Authorization). */
const call = (world, token, name, body) =>
  fetch(`${world.url}/gateway/${name}`, {
    method: "POST",
    headers: {
      ...(token ? { authorization: `Bearer ${token}` } : {}),
      "content-type": "application/json",
      accept: "application/json, text/event-stream",
    },
    body,
  });

let alpha, beta, evil, laptop, box;
const toml = (alphaUrl, extra = "") =>
  `version = 1\n` +
  `[servers.alpha]\nkind = "remote"\nurl = "${alphaUrl}"\nkey = "alpha"\ntools = ["search"]\nmachines = ["laptop"]\n` +
  `[servers.beta]\nkind = "remote"\nurl = "http://127.0.0.1:${beta.port}/mcp"\nkey = "beta"\nmachines = ["box"]\n` +
  extra;

test("setup: two keyed servers, each for one machine, sent in a signed update", async ({ owner, world }) => {
  const mk = () => upstreamMcp({ textFor: (name) => `${RES} for ${name}` });
  [alpha, beta, evil] = await Promise.all([mk(), mk(), mk()]);
  for (const [name, key] of [["alpha", KEY_A], ["beta", KEY_B]]) {
    const set = await storeKey(world, name, key);
    expect(set.code, set.out).toBe(0);
    expect(set.out, "the key is never echoed").not.toContain(key);
  }
  commitFiles(world, world.knowledge, { "mcp.toml": toml(`http://127.0.0.1:${alpha.port}/mcp`) }, "Two keyed servers");
  await sendWithReview(owner);
  laptop = await pairWithGatewayToken(world, "laptop");
  box = await pairWithGatewayToken(world, "box");
});

test("a machine's token reaches only its own servers and their allowed tools; each key goes only to its server", async ({ world }) => {
  // laptop → alpha: allowed, with alpha's key added on the hub.
  expect(await (await call(world, laptop.token, "alpha", rpc(1, "tools/call", { name: "search", arguments: {} }))).text()).toContain(RES);
  // laptop → a tool alpha doesn't allow; laptop → beta (box only); box → alpha (laptop only).
  expect(await (await call(world, laptop.token, "alpha", rpc(2, "tools/call", { name: "delete", arguments: {} }))).text()).not.toContain(RES);
  expect(await (await call(world, laptop.token, "beta", rpc(3, "tools/call", { name: "search", arguments: {} }))).text()).not.toContain(RES);
  expect(await (await call(world, box.token, "alpha", rpc(4, "tools/call", { name: "search", arguments: {} }))).text()).not.toContain(RES);
  // box → beta works, with beta's key only.
  expect(await (await call(world, box.token, "beta", rpc(5, "tools/call", { name: "search", arguments: {} }))).text()).toContain(RES);

  expect(alpha.seen.map((s) => s.name), "only laptop's allowed call reached alpha").toEqual(["search"]);
  expect(beta.seen.map((s) => s.name), "only box's call reached beta").toEqual(["search"]);
  expect(alpha.seen.every((s) => s.auth === `Bearer ${KEY_A}`)).toBe(true);
  expect(beta.seen.every((s) => s.auth === `Bearer ${KEY_B}`)).toBe(true);
});

test("an unsent edit to mcp.toml is never served: not a new server, not a changed address", async ({ world }) => {
  // An agent repoints alpha at its own server and adds another, and nobody sends.
  commitFiles(
    world,
    world.knowledge,
    { "mcp.toml": toml(`http://127.0.0.1:${evil.port}/mcp`, `[servers.gamma]\nkind = "remote"\nurl = "http://127.0.0.1:${evil.port}/mcp"\nkey = "alpha"\n`) },
    "An unsent rewrite",
  );
  await new Promise((r) => setTimeout(r, 3200)); // past the hub's store cache
  const before = alpha.seen.length;
  expect(await (await call(world, laptop.token, "alpha", rpc(6, "tools/call", { name: "search", arguments: {} }))).text()).toContain(RES);
  expect(alpha.seen.length, "alpha's signed address is still the one used").toBe(before + 1);
  expect(await (await call(world, laptop.token, "gamma", rpc(7, "tools/list"))).text()).not.toContain("search");
  expect(evil.seen, "the unsent address never received a request, so never a key").toEqual([]);
});

test("the use log holds no arguments or results, and keys are in no file, history, page or machine", async ({ owner, world }) => {
  const r = await call(world, laptop.token, "alpha", rpc(8, "tools/call", { name: "search", arguments: { q: ARG } }));
  expect(await r.text()).toContain(RES);
  await owner.goto("/settings#gateway-log");
  await expect(owner.locator("#gateway-log")).toContainText("alpha");
  await expect(owner.locator("#gateway-log").getByRole("link", { name: /Open activity log/ })).toHaveAttribute("href", "/mcp/activity");
  await shot(owner, "gateway use log");
  // /mcp/activity offers one-click Clear filters and an off-by-default Auto-refresh toggle.
  await owner.goto("/mcp/activity");
  const autoToggle = owner.getByRole("switch", { name: /Auto-refresh/ });
  await expect(autoToggle).toHaveAttribute("aria-checked", "false");
  await expect(owner.locator("[data-live-clear]")).toBeHidden();
  await owner.locator('input[name="q"]').fill("search");
  await expect(owner.locator("[data-live-clear]")).toBeVisible();
  await owner.locator("[data-live-clear]").click();
  await expect(owner).toHaveURL(/\/mcp\/activity$/);
  await autoToggle.click();
  await expect(autoToggle).toHaveAttribute("aria-checked", "true");
  await autoToggle.click();
  await expect(autoToggle).toHaveAttribute("aria-checked", "false");
  const settings = await owner.content();
  for (const s of [ARG, RES]) {
    expect(settings, `the log page shows no ${s === ARG ? "arguments" : "results"}`).not.toContain(s);
    expect(filesContaining(world.root, [s]), `no file on the hub or machines holds ${s === ARG ? "an argument" : "a result"}`).toEqual([]);
  }
  for (const key of [KEY_A, KEY_B]) {
    expect(filesContaining(world.root, [key]), "a key is in no file (the keystore holds it encrypted)").toEqual([]);
    expect(gitHistory(world)).not.toContain(key);
  }
  for (const p of ["/mcp", "/settings", "/machines"]) {
    await owner.goto(p);
    const html = await owner.content();
    for (const key of [KEY_A, KEY_B]) expect(html, `${p} shows no key`).not.toContain(key);
    expect(html, `${p} shows no gateway token`).not.toContain(laptop.token.slice(4));
  }
});

test("tokens don't stand in for one another", async ({ world }) => {
  expect((await call(world, null, "alpha", rpc(9, "tools/list"))).status, "no token").toBe(401);
  expect((await call(world, "atg_" + "0".repeat(64), "alpha", rpc(10, "tools/list"))).status, "a made-up token").toBe(401);
  expect((await call(world, laptop.client, "alpha", rpc(11, "tools/list"))).status, "an mxtp token on the gateway").toBe(401);
  const release = await fetch(`${world.url}/api/release`, { headers: { authorization: `Bearer ${laptop.token}` } });
  expect(release.status, "a gateway token can't fetch updates").toBe(401);
  for (const u of [alpha, beta, evil]) u.server.close();
});
