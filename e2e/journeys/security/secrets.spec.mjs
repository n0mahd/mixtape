// Secrets & client/CLI API tokens:
// - After a full Send, pairing, mixtaped run and CLI use, no secret sits anywhere it shouldn't
//   and state/config files stay mode 0600/0700.
// - Missing, malformed, unknown, and cross-API bearer tokens are refused on every API route.
// - Unpairing a machine or revoking a CLI token cuts off access at once while other machines stay paired.

import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { machine } from "../../lib/world.mjs";
import { createCliToken } from "../../lib/distribute.mjs";
import { mixtaped, filesContaining, ownerSecrets, pairCodeFromUi, pairedMachine, request, sendNow, unmaskCsrf } from "../../lib/security.mjs";

test.use({ worldOptions: { label: "secrets" } });
test.describe.configure({ mode: "serial" });

const s = {}; // secrets & machines the journey creates
const report = JSON.stringify({ release: 99, at: 0, harnesses: [], problems: ["forged"] });
const routes = {
  client: [
    ["GET", "/api/release"],
    ["POST", "/api/report", report],
  ],
  admin: [
    ["GET", "/api/admin/machines"],
    ["POST", "/api/admin/machines", JSON.stringify({ name: "evil" })],
    ["DELETE", "/api/admin/machines/laptop"],
    ["POST", "/api/admin/pair-code"],
  ],
};

const call = (world, [method, p, body], authorization) =>
  request(world, {
    method,
    path: p,
    headers: { ...(authorization === undefined ? {} : { authorization }), ...(body ? { "content-type": "application/json" } : {}) },
    body,
  });

test("full path: send, pair, run, and a CLI token from Settings", async ({ owner, world }) => {
  await sendNow(owner);
  s.pairing = await pairCodeFromUi(owner);
  s.laptop = await pairedMachine(world, "laptop", s.pairing);
  const run = await mixtaped(s.laptop, "run");
  expect(run.code, run.out).toBe(0);
  s.client = /token = "([0-9a-f]{64})"/.exec(s.laptop.read(".config/mixtape/client.toml"))[1];

  const { token } = await createCliToken(owner, "workstation");
  s.cli = token;
  await shot(owner, "CLI token shown once");
  const ws = machine(world, "workstation");
  const auth = await mixtaped(ws, "auth", world.url, s.cli);
  expect(auth.code, auth.out).toBe(0);
  const list = await mixtaped(ws, "machines");
  expect(list.code, list.out).toBe(0);
  expect(list.out).toContain("laptop");
  // Shown on one page view only (decision 0038): the next view of Settings doesn't show it.
  await owner.goto("/");
  await owner.goto("/settings#cli-tokens");
  await expect(owner.locator("#cli-tokens")).not.toContainText(s.cli);
  // Controls: each token works where it belongs.
  expect((await call(world, routes.client[0], `Bearer ${s.client}`)).status).toBe(200);
  expect((await call(world, routes.admin[0], `Bearer ${s.cli}`)).status).toBe(200);
});

test("no secret is written where it shouldn't be", async ({ owner, world, auth }) => {
  const [cred] = await auth.credentials();
  const priv = Buffer.from(cred.privateKey, "base64");
  const { d } = crypto.createPrivateKey({ key: priv, format: "der", type: "pkcs8" }).export({ format: "jwk" });
  const { cookie, csrf } = await ownerSecrets(owner);
  const nowhere = {
    "passkey private key (base64)": priv.toString("base64"),
    "passkey private key (base64url)": priv.toString("base64url"),
    "passkey private key (hex)": priv.toString("hex"),
    "passkey private scalar (hex)": Buffer.from(d, "base64url").toString("hex"),
    "passkey private scalar (base64url)": d,
    "session cookie": cookie.value,
    "used pairing code": s.pairing,
  };
  for (const [what, needle] of Object.entries(nowhere)) {
    expect(filesContaining(world.root, [needle]), what).toEqual([]);
  }
  expect(filesContaining(world.root, [csrf]), "a page's masked CSRF token").toEqual([]);
  expect(filesContaining(world.root, [unmaskCsrf(csrf)]).map((h) => h.file), "CSRF token").toEqual([
    "home/.local/state/mixtape-hub/sessions.json",
  ]);
  expect(fs.statSync(path.join(world.root, "home/.local/state/mixtape-hub/sessions.json")).mode & 0o777).toBe(0o600);
  const where = (needle) => filesContaining(world.root, [needle]).map((h) => h.file);
  expect(where(s.client)).toEqual(["machines/laptop/.config/mixtape/client.toml"]);
  expect(where(s.cli)).toEqual(["machines/workstation/.config/mixtape/cli.toml"]);
  for (const f of ["machines/laptop/.config/mixtape/client.toml", "machines/workstation/.config/mixtape/cli.toml"])
    expect(fs.statSync(path.join(world.root, f)).mode & 0o077, f).toBe(0);
  expect(fs.statSync(world.state).mode & 0o077).toBe(0);
  for (const f of fs.readdirSync(world.state, { recursive: true })) {
    if (f.startsWith("dist/")) continue;
    const st = fs.statSync(path.join(world.state, f));
    if (st.isFile()) expect(st.mode & 0o077, f).toBe(0);
  }
});

test("missing, malformed, unknown and cross-API tokens are refused on every API route", async ({ world }) => {
  const clients = fs.readFileSync(path.join(world.state, "clients.json"), "utf8");
  const bad = {
    none: undefined,
    empty: "",
    "bare scheme": "Bearer ",
    "not hex": `Bearer ${"z".repeat(64)}`,
    short: `Bearer ${s.client.slice(0, 63)}`,
    long: `Bearer ${s.client}0`,
    unknown: `Bearer ${crypto.randomBytes(32).toString("hex")}`,
    basic: `Basic ${Buffer.from(`x:${s.client}`).toString("base64")}`,
    "token without scheme": s.client,
  };
  for (const route of [...routes.client, ...routes.admin]) {
    for (const [what, authorization] of Object.entries(bad)) {
      const res = await call(world, route, authorization);
      expect(res.status, `${route[0]} ${route[1]} with ${what}`).toBe(401);
    }
  }
  expect(fs.readFileSync(path.join(world.state, "clients.json"), "utf8"), "no report recorded").toBe(clients);

  for (const route of routes.admin) expect((await call(world, route, `Bearer ${s.client}`)).status, `client token on ${route[1]}`).toBe(401);
  for (const route of routes.client) expect((await call(world, route, `Bearer ${s.cli}`)).status, `CLI token on ${route[1]}`).toBe(401);
});

test("unpairing a machine and revoking a CLI token cut off access at once", async ({ owner, world }) => {
  const desk = await pairedMachine(world, "desk", await pairCodeFromUi(owner));
  await owner.goto("/machines");
  const ledger = owner.locator("section.ledger", { has: owner.getByRole("heading", { name: "laptop" }) });
  const confirm = ledger.locator(".client-row details.confirm-remove");
  await confirm.locator("summary[aria-label^='Unpair ']").click();
  await confirm.getByRole("button", { name: "Unpair", exact: true }).click();
  await expect(ledger.locator(".client-row")).toHaveCount(0);
  await shot(owner, "laptop unpaired");
  for (const route of routes.client) expect((await call(world, route, `Bearer ${s.client}`)).status, route[1]).toBe(401);
  expect((await mixtaped(s.laptop, "run")).out).toMatch(/isn't paired with/);
  // The other paired machine still works.
  const deskToken = /token = "([0-9a-f]{64})"/.exec(desk.read(".config/mixtape/client.toml"))[1];
  expect((await call(world, routes.client[0], `Bearer ${deskToken}`)).status).toBe(200);

  await owner.goto("/settings#cli-tokens");
  await owner.locator("#cli-tokens summary", { hasText: "Revoke" }).click();
  await owner.getByRole("button", { name: "Confirm revoke workstation" }).click();
  await expect(owner.getByText("CLI token revoked.")).toBeVisible();
  await shot(owner, "CLI token revoked");
  expect((await call(world, routes.admin[0], `Bearer ${s.cli}`)).status).toBe(401);
  const list = await mixtaped(machine(world, "workstation"), "machines");
  expect(list.code).not.toBe(0);
  expect(list.out).toMatch(/401/);
});
