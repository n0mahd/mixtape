// Installing mixtaped over SSH: only ever from the owner's own computer, with
// `mixtaped machines add` and a CLI token. The hub runs no SSH (decision "Remove SSH from
// the hub"): the Machines page offers the commands, and the old route and
// `mixtape-hub add-machine` are gone.
// The workstation's PATH starts with a fake `ssh` that runs the install command locally as
// the machine named by the target (its own HOME and hostname, systemctl shimmed).

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { machine } from "../../lib/world.mjs";
import { mixtaped, hubCommand, pairCode, publishBuild, writeExecutable, writeFakeBin } from "../../lib/distribute.mjs";

test.use({ worldOptions: { tag: "ssh", seedWith: (w) => writeFakeBin(w.root) } });

const sshLog = (world) =>
  fs.existsSync(path.join(world.root, "ssh.log")) ? fs.readFileSync(path.join(world.root, "ssh.log"), "utf8").trim().split("\n") : [];
const ledgerOf = (owner, name) =>
  owner.locator("section.ledger", { has: owner.getByRole("heading", { name, exact: true }) });

/** A workstation with a CLI token saved by `mixtaped login`, and the fake ssh to use there. */
async function workstation(world, name = "workstation") {
  const ws = machine(world, name);
  const made = await hubCommand(world, "token", name);
  expect(made.code, made.out).toBe(0);
  const command = made.out.match(/mixtaped login \S+/)[0];
  const token = made.out.match(/Token:\s+(\S+)/)[1];
  const auth = await mixtaped(ws, command.split(" ").slice(1), { input: token });
  expect(auth.code, auth.out).toBe(0);
  return { ws, fake: writeFakeBin(world.root) };
}

/** Puts a fake `curl` on every fake machine's PATH while `body` runs. */
async function withCurl(world, script, body) {
  const fake = path.join(world.root, "fakebin/machine/curl");
  writeExecutable(fake, script);
  try {
    await body();
  } finally {
    fs.rmSync(fake, { force: true });
  }
}

test("The Machines page offers SSH commands and the hub runs none", async ({ owner, world }) => {
  publishBuild(world);
  const { command } = await pairCode(owner);
  await owner.locator("details.other-ways summary").click();
  const other = owner.locator("details.other-ways");
  await expect(other.locator("pre.ink-block").first()).toHaveText(`ssh you@machine '${command}'`);
  await expect(other.locator("pre.ink-block").nth(1)).toHaveText("mixtaped machines add you@machine");
  await expect(other.locator("form")).toHaveCount(0);
  await shot(owner, "other ways: commands only");

  // The old install route is gone, signed in or not, and nothing reaches ssh.
  const before = sshLog(world).length;
  const res = await owner.request.post(`${world.url}/machines/pair/ssh`, {
    headers: { Origin: world.url },
    form: { csrf: "x", target: "verify@box" },
  });
  expect(res.status()).toBe(404);
  const cli = await hubCommand(world, "add-machine", "verify@box");
  expect(cli.code).not.toBe(0);
  expect(cli.out).toContain("the hub no longer installs over SSH");
  expect(cli.out).toContain("mixtaped machines add you@host");
  expect(sshLog(world).length).toBe(before);

  const code = await hubCommand(world, "pair-code");
  expect(code.code, code.out).toBe(0);
  expect(code.out).toMatch(new RegExp(`curl -fsSL ${world.url}/install \\| sh -s -- \\S+`));
  expect(code.out).toContain("mixtaped machines add you@machine");
});

test("mixtaped machines add installs and pairs over the workstation's own ssh", async ({ owner, world }) => {
  publishBuild(world);
  const { ws, fake } = await workstation(world);
  const m = machine(world, "box");
  const add = await mixtaped(ws, ["machines", "add", "verify@box"], { path: fake.bin });
  test.info().attach("mixtaped machines add", { body: add.out });
  expect(add.code, add.out).toBe(0);
  expect(add.out).toContain("Installing mixtaped on verify@box over SSH");
  expect(add.out).toContain("Installed and paired on verify@box.");

  // The far side runs under `sh -c` whatever the login shell (fish included), downloads the
  // script to a file and runs it only if curl succeeded: never `curl | sh`, where a failed
  // download still exits 0.
  const line = sshLog(world).at(-1);
  const match = line.match(
    new RegExp(
      `^-o ConnectTimeout=10 -o StrictHostKeyChecking=accept-new -- verify@box sh -c 't=\\$\\(mktemp\\) \\|\\| exit 1; curl -fsSL "\\$1/install" -o "\\$t" && sh "\\$t" "\\$2"; s=\\$\\?; rm -f "\\$t"; exit \\$s' sh '${world.url}' '(\\S+)'$`,
    ),
  );
  expect(match, line).not.toBeNull();
  expect(m.read(".config/mixtape/client.toml")).toContain('machine = "box"');
  expect(m.exists(".local/bin/mixtaped")).toBe(true);
  expect((await mixtaped(m, ["status"])).out).toContain("Machine: box");

  // The code it used is spent: it can't pair another login.
  const again = await mixtaped(machine(world, "late"), ["pair", world.url, match[1], "--machine", "late"]);
  expect(again.code, again.out).not.toBe(0);

  const list = await mixtaped(ws, ["machines", "list"]);
  expect(list.out).toContain("box  (1 paired)");
  await owner.goto("/machines");
  await expect(ledgerOf(owner, "box").locator(".ledger-sum")).toHaveText("1 paired");
  await shot(owner, "box paired from a workstation");
});

test("mixtaped machines add says why an install failed and never calls it installed", async ({ world }) => {
  publishBuild(world);
  const { ws, fake } = await workstation(world);

  // A bad address never reaches ssh.
  const before = sshLog(world).length;
  const bad = await mixtaped(ws, ["machines", "add", "-oProxyCommand=x"], { path: fake.bin });
  expect(bad.code).not.toBe(0);
  expect(bad.out).toContain("isn't an SSH address");
  expect(sshLog(world).length, "a bad address never reaches ssh").toBe(before);

  // A machine ssh can't reach.
  const ghost = await mixtaped(ws, ["machines", "add", "verify@ghost"], { path: fake.bin });
  expect(ghost.code).not.toBe(0);
  expect(ghost.out).toContain("Could not resolve hostname ghost");
  expect(ghost.out).toContain("ssh to verify@ghost failed (exit 255)");

  // A download that fails on the machine.
  const offline = machine(world, "offline");
  await withCurl(world, `#!/bin/sh\necho "curl: (7) Failed to connect to the hub: Connection refused" >&2\nexit 7\n`, async () => {
    const r = await mixtaped(ws, ["machines", "add", "verify@offline"], { path: fake.bin });
    expect(r.code).not.toBe(0);
    expect(r.out).toContain("the install on verify@offline failed");
    expect(r.out).not.toContain("Installed and paired");
  });
  expect(offline.exists(".config/mixtape/client.toml"), "nothing was paired").toBe(false);
  expect(offline.exists(".local/bin/mixtaped")).toBe(false);

  // An install that exits cleanly without pairing: curl "downloads" an empty script.
  machine(world, "hollow");
  await withCurl(world, `#!/bin/sh\nwhile [ "$1" != -o ]; do shift; done\n: > "$2"\n`, async () => {
    const r = await mixtaped(ws, ["machines", "add", "verify@hollow"], { path: fake.bin });
    expect(r.code).not.toBe(0);
    expect(r.out).toContain("the install on verify@hollow finished without pairing with the hub");
    expect(r.out).not.toContain("Installed and paired");
  });
  const list = await mixtaped(ws, ["machines", "list"]);
  expect(list.out).not.toContain("offline");
  expect(list.out).not.toContain("hollow");
});
