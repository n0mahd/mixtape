// Managing machines from a workstation & installing over SSH:
// - CLI tokens made in Settings (or `mixtape-hub token`), saved via `mxtp login` (stdin),
//   driving `mxtp machines list/track/remove/add` and `mxtp pair-code`, and revocation.
// - The hub runs no SSH itself (decision "Remove SSH from the hub"): Machines offers commands
//   only, `/machines/pair/ssh` is 404, and `mixtape-hub add-machine` refuses.
// - `mxtp machines add` installs over the workstation's own ssh and reports failure modes honestly.

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { machine } from "../../lib/world.mjs";
import { createCliToken, hubCommand, mixtaped, pairCode, pairMachine, writeExecutable, writeFakeBin } from "../../lib/distribute.mjs";

test.use({ worldOptions: { tag: "cli", seedWith: (w) => writeFakeBin(w.root) } });
test.describe.configure({ mode: "serial" });

const sshLog = (world) =>
  fs.existsSync(path.join(world.root, "ssh.log")) ? fs.readFileSync(path.join(world.root, "ssh.log"), "utf8").trim().split("\n") : [];
const ledgerOf = (owner, name) =>
  owner.locator("section.ledger", { has: owner.getByRole("heading", { name, exact: true }) });

async function workstation(world, name = "workstation2") {
  const ws = machine(world, name);
  const made = await hubCommand(world, "token", name);
  expect(made.code, made.out).toBe(0);
  const login = made.out.match(/mixtaped login \S+/)[0];
  const token = made.out.match(/Token:\s+(\S+)/)[1];
  expect(made.out).not.toMatch(/mixtaped (auth|login) \S+ \S+/);
  expect((await mixtaped(ws, login.split(" ").slice(1), { input: token })).code).toBe(0);
  return { ws, fake: writeFakeBin(world.root) };
}

async function withCurl(world, script, body) {
  const fake = path.join(world.root, "fakebin/machine/curl");
  writeExecutable(fake, script);
  try {
    await body();
  } finally {
    fs.rmSync(fake, { force: true });
  }
}

test("a CLI token from Settings drives mixtaped machines and pair-code, and revoking locks it out", async ({ owner, world }) => {
  const ws = machine(world, "workstation");
  const { command, token } = await createCliToken(owner, "workstation");
  await expect(owner.locator("#cli-tokens [role=status]")).toContainText("Token for workstation (shown once)");
  expect(command).toBe(`mxtp login ${world.url}`);
  await shot(owner, "cli token created");
  await owner.goto("/settings");
  await expect(owner.locator("#cli-tokens pre.ink-block"), "the token shows once").toHaveCount(0);
  await expect(owner.locator("#cli-tokens .rows")).toContainText("workstation");

  const auth = await mixtaped(ws, command.split(" ").slice(1), { input: `${token}\n` });
  expect(auth.code, auth.out).toBe(0);
  expect(auth.out).toContain(`Saved CLI token for ${world.url} (hub: verify-hub`);
  expect(fs.statSync(path.join(ws.home, ".config/mixtape/cli.toml")).mode & 0o777).toBe(0o600);

  const laptop = machine(world, "laptop");
  await pairMachine(owner, world, laptop);
  let list = await mixtaped(ws, ["machines", "list"]);
  expect(list.code, list.out).toBe(0);
  expect(list.out).toContain("verify-hub  [hub]");
  expect(list.out).toMatch(/laptop {2}\(1 paired\)\n {2}unknown {2}id=\S+ {2}hasn't applied an update/);

  expect((await mixtaped(ws, ["machines", "track", "nas"])).out).toContain("Added nas to the hub's machine list.");
  list = await mixtaped(ws, ["machines"]);
  expect(list.out).toContain("nas  (not paired yet)");
  await owner.goto("/machines");
  await expect(owner.getByRole("heading", { name: "nas", exact: true })).toBeVisible();
  await shot(owner, "nas tracked from the CLI");

  expect((await mixtaped(ws, ["machines", "remove", "nas"])).out).toContain("Removed nas from the hub's machine list.");
  const id = list.out.match(/id=(\S+)/)[1];
  expect((await mixtaped(ws, ["machines", "remove", id])).out).toContain(`Unpaired 1 client(s) matching ${id}.`);
  expect((await mixtaped(laptop, ["run"])).out).toContain("this login isn't paired with");
  const missing = await mixtaped(ws, ["machines", "remove", "nowhere"]);
  expect(missing.code).not.toBe(0);
  expect(missing.out).toContain('No machine or paired client named "nowhere"');

  const code = await mixtaped(ws, ["pair-code"]);
  expect(code.code, code.out).toBe(0);
  const install = code.out.match(/curl -fsSL \S+\/install \| sh -s -- (\S+)/);
  expect(install, code.out).not.toBeNull();
  const fresh = machine(world, "from-cli");
  expect((await mixtaped(fresh, ["pair", world.url, install[1], "--machine", "from-cli"])).code).toBe(0);

  await owner.goto("/settings#cli-tokens");
  await owner.locator("#cli-tokens summary", { hasText: "Revoke" }).click();
  await owner.getByRole("button", { name: "Confirm revoke workstation" }).click();
  await expect(owner.locator(".flash")).toHaveText("CLI token revoked.");
  await shot(owner, "cli token revoked");
  const locked = await mixtaped(ws, ["machines", "list"]);
  expect(locked.code).not.toBe(0);
  expect(locked.out).toContain("Invalid or missing CLI token");
});

test("The Machines page offers SSH commands, the hub runs no SSH, and mixtaped machines add installs over SSH", async ({ owner, world }) => {
  const { command } = await pairCode(owner);
  await owner.locator("details.other-ways summary").click();
  const other = owner.locator("details.other-ways");
  await expect(other.locator("pre.ink-block").first()).toHaveText(`ssh you@machine '${command}'`);
  await expect(other.locator("pre.ink-block").nth(1)).toHaveText("mxtp machines add you@machine");
  await expect(other.locator("form")).toHaveCount(0);
  await shot(owner, "other ways: commands only");

  const before = sshLog(world).length;
  const res = await owner.request.post(`${world.url}/machines/pair/ssh`, {
    headers: { Origin: world.url },
    form: { csrf: "x", target: "verify@box" },
  });
  expect(res.status()).toBe(404);
  const cli = await hubCommand(world, "add-machine", "verify@box");
  expect(cli.code).not.toBe(0);
  expect(cli.out).toContain("the hub no longer installs over SSH");
  expect(cli.out).toContain("mxtp machines add you@host");
  expect(sshLog(world).length).toBe(before);

  const hubCode = await hubCommand(world, "pair-code");
  expect(hubCode.code, hubCode.out).toBe(0);
  expect(hubCode.out).toMatch(new RegExp(`curl -fsSL ${world.url}/install \\| sh -s -- \\S+`));
  expect(hubCode.out).toContain("mixtaped machines add you@machine");

  const { ws, fake } = await workstation(world);
  const m = machine(world, "box");
  const add = await mixtaped(ws, ["machines", "add", "verify@box"], { path: fake.bin });
  test.info().attach("mixtaped machines add", { body: add.out });
  expect(add.code, add.out).toBe(0);
  expect(add.out).toContain("Installing mixtaped on verify@box over SSH");
  expect(add.out).toContain("Installed and paired on verify@box.");

  const line = sshLog(world).at(-1);
  const match = line.match(
    new RegExp(
      `^-o ConnectTimeout=10 -o StrictHostKeyChecking=accept-new -- verify@box sh -c 't=\\$\\(mktemp\\) \\|\\| exit 1; curl -fsSL "\\$1/install" -o "\\$t" && sh "\\$t" "\\$2"; s=\\$\\?; rm -f "\\$t"; exit \\$s' sh '${world.url}' '(\\S+)'$`,
    ),
  );
  expect(match, line).not.toBeNull();
  expect(m.read(".config/mixtape/client.toml")).toContain('machine = "box"');
  expect(m.exists(".local/bin/mxtp")).toBe(true);
  expect((await mixtaped(m, ["status"])).out).toContain("Machine: box");

  const again = await mixtaped(machine(world, "late"), ["pair", world.url, match[1], "--machine", "late"]);
  expect(again.code, again.out).not.toBe(0);
  expect((await mixtaped(ws, ["machines", "list"])).out).toContain("box  (1 paired)");
  await owner.goto("/machines");
  await expect(ledgerOf(owner, "box").locator(".ledger-sum")).toHaveText("1 paired");
  await shot(owner, "box paired from a workstation");

  // Failure modes: bad address, unreachable host, failed download, empty script.
  const sshBefore = sshLog(world).length;
  const bad = await mixtaped(ws, ["machines", "add", "-oProxyCommand=x"], { path: fake.bin });
  expect(bad.code).not.toBe(0);
  expect(bad.out).toContain("isn't an SSH address");
  expect(sshLog(world).length, "a bad address never reaches ssh").toBe(sshBefore);

  const ghost = await mixtaped(ws, ["machines", "add", "verify@ghost"], { path: fake.bin });
  expect(ghost.code).not.toBe(0);
  expect(ghost.out).toContain("Could not resolve hostname ghost");
  expect(ghost.out).toContain("ssh to verify@ghost failed (exit 255)");

  const offline = machine(world, "offline");
  await withCurl(world, `#!/bin/sh\necho "curl: (7) Failed to connect to the hub: Connection refused" >&2\nexit 7\n`, async () => {
    const r = await mixtaped(ws, ["machines", "add", "verify@offline"], { path: fake.bin });
    expect(r.code).not.toBe(0);
    expect(r.out).toContain("the install on verify@offline failed");
    expect(r.out).not.toContain("Installed and paired");
  });
  expect(offline.exists(".config/mixtape/client.toml"), "nothing was paired").toBe(false);
  expect(offline.exists(".local/bin/mixtaped")).toBe(false);

  machine(world, "hollow");
  await withCurl(world, `#!/bin/sh\nwhile [ "$1" != -o ]; do shift; done\n: > "$2"\n`, async () => {
    const r = await mixtaped(ws, ["machines", "add", "verify@hollow"], { path: fake.bin });
    expect(r.code).not.toBe(0);
    expect(r.out).toContain("the install on verify@hollow didn't pair with the hub");
    expect(r.out).not.toContain("Installed and paired");
  });
  const afterList = await mixtaped(ws, ["machines", "list"]);
  expect(afterList.out).not.toContain("offline");
  expect(afterList.out).not.toContain("hollow");
});

test("the admin API refuses calls without a CLI token", async ({ world }) => {
  const ws = machine(world, "stranger");
  fs.mkdirSync(path.join(ws.home, ".config/mixtape"), { recursive: true });
  fs.writeFileSync(path.join(ws.home, ".config/mixtape/cli.toml"), `hub = "${world.url}"\ntoken = "${"0".repeat(64)}"\n`);
  const r = await mixtaped(ws, ["machines", "list"]);
  expect(r.code).not.toBe(0);
  expect(r.out).toContain("Invalid or missing CLI token");
  const none = await mixtaped(machine(world, "nobody"), ["pair-code"]);
  expect(none.out).toContain("Create a CLI token in Settings → CLI tokens");
  for (const [method, p] of [["GET", "/api/admin/machines"], ["POST", "/api/admin/pair-code"], ["DELETE", "/api/admin/machines/laptop"]]) {
    const res = await fetch(`${world.url}${p}`, { method });
    expect(res.status, `${method} ${p}`).toBe(401);
  }
});
