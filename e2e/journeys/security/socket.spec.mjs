// Identity and the Unix socket trust boundary:
// 1. Every route requires an allowed Tailscale login (exact match, case-sensitive).
// 2. A stranger's login is refused and a browser can't forge the owner's login through the proxy.
// 3. The socket (0600) and its folder (0700) are closed to other users, and an open folder stops startup.
// 4. The hub believes Tailscale-User-Login only from tailscaled's uid (serve_uid, root by default).

import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { BIN, OWNER, rawRequest, sandboxEnv, startHub, stopHub } from "../../lib/world.mjs";
import { request } from "../../lib/security.mjs";

test.use({ worldOptions: { label: "socket" }, enrol: false });
test.describe.configure({ mode: "serial" });

const REFUSAL = "Mixtape is open only to its owner's Tailscale login.";
const PATHS = ["/", "/skills", "/settings", "/signin", "/static/mixtape.css", "/install", "/api/release", "/no-such-page"];

test("no Tailscale login or a differing login is refused on every route, and the socket is private", async ({ world }) => {
  expect(fs.statSync(world.socket).mode & 0o777).toBe(0o600);
  expect(fs.statSync(path.dirname(world.socket)).mode & 0o777).toBe(0o700);

  for (const p of PATHS) {
    const res = await rawRequest(world, { path: p });
    expect(res.status, p).toBe(403);
    expect(res.body).toContain(REFUSAL);
    expect(res.headers["content-security-policy"], p).toBeTruthy();
  }
  for (const p of ["/auth/signin/start", "/api/pair", "/settings/tokens"]) {
    const res = await rawRequest(world, { method: "POST", path: p, headers: { "content-type": "application/json" }, body: "{}" });
    expect(res.status, p).toBe(403);
  }
  for (const login of ["Owner@github", "owner@GitHub", "owner@github.evil", "owner", "owner@github,owner@github", ""]) {
    const res = await rawRequest(world, { path: "/", headers: { "tailscale-user-login": login } });
    expect(res.status, JSON.stringify(login)).toBe(403);
  }
});

test("a stranger's login is refused on every route and can't forge the owner's login through the proxy", async ({ world, browser }, info) => {
  const prev = world.login;
  world.login = "stranger@github";
  const context = await browser.newContext({
    ...info.project.use,
    extraHTTPHeaders: { "Tailscale-User-Login": OWNER },
  });
  try {
    for (const p of PATHS) {
      const res = await request(world, { path: p });
      expect(res.status, p).toBe(403);
      expect(res.body).toContain(REFUSAL);
    }
    const page = await context.newPage();
    const res = await page.goto(world.url + "/skills");
    expect(res.status()).toBe(403);
    await expect(page.locator("body")).toContainText(REFUSAL);
    await shot(page, "stranger refused and forged login header replaced by proxy");

    const raw = await request(world, { path: "/", headers: { "Tailscale-User-Login": OWNER } });
    expect(raw.status).toBe(403);
    const enrol = await request(world, {
      method: "POST",
      path: "/auth/enrol/start",
      headers: { "content-type": "application/json", origin: world.url, "Tailscale-User-Login": OWNER, "content-length": "0" },
    });
    expect(enrol.status).toBe(403);
    const store = path.join(world.state, "passkeys.json");
    const keys = fs.existsSync(store) ? JSON.parse(fs.readFileSync(store, "utf8")).keys : [];
    expect(keys).toEqual([]);
  } finally {
    await context.close();
    world.login = prev;
  }
});

test("an open socket folder stops the hub from starting", async ({ world }) => {
  await stopHub(world);
  const config = fs.readFileSync(world.config, "utf8");
  try {
    for (const mode of [0o755, 0o770, 0o701, 0o707]) {
      const dir = fs.mkdtempSync(path.join(world.runtime, "o-"));
      fs.chmodSync(dir, mode);
      const alt = path.join(world.root, `hub-${mode.toString(8)}.toml`);
      fs.writeFileSync(alt, config.replace(/^socket = .*$/m, `socket = "${dir}/hub.sock"`));
      const r = spawnSync(path.join(BIN, "mixtape-hub"), [], {
        env: sandboxEnv(world.home, { MIXTAPE_HUB_CONFIG: alt }),
        encoding: "utf8",
        timeout: 15000,
      });
      expect(r.status, `mode ${mode.toString(8)}: ${r.stderr}`).toBe(1);
      expect(r.stderr).toContain("must belong to this user and be closed to others (chmod 700)");
    }
  } finally {
    fs.rmSync(world.socket, { force: true });
    await startHub(world);
  }
  expect((await request(world, { path: "/" })).status).toBe(200);
});

test("a local process can't claim the owner's login on the socket", async ({ world }) => {
  const forged = { "tailscale-user-login": OWNER };
  const attempts = [
    { path: "/" },
    { path: "/settings" },
    { path: "/install" },
    { path: "/api/release" },
    { method: "POST", path: "/auth/signin/start", headers: { "content-type": "application/json" }, body: "{}" },
  ];
  expect((await rawRequest(world, { path: "/", headers: forged })).status).toBe(200);

  await stopHub(world);
  const config = fs.readFileSync(world.config, "utf8");
  try {
    fs.writeFileSync(world.config, config.replace(/^serve_uid = .*\n/m, ""));
    await startHub(world);
    for (const a of attempts) {
      const res = await rawRequest(world, { ...a, headers: { ...a.headers, ...forged } });
      expect(res.status, `${a.method ?? "GET"} ${a.path}`).toBe(403);
      expect(res.body).toContain("Mixtape answers only requests that come through tailscale serve.");
    }
    const viaProxy = await fetch(`${world.url}/`);
    expect(viaProxy.status).toBe(403);
    const log = fs.readFileSync(world.hubLog, "utf8");
    expect(log).toContain(`refused a request from user id ${process.getuid()}: only tailscaled (user id 0)`);
  } finally {
    await stopHub(world);
    fs.writeFileSync(world.config, config);
    await startHub(world);
  }
  expect((await rawRequest(world, { path: "/", headers: forged })).status).toBe(200);
});
