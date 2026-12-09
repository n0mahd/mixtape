// The one-line install refuses what it can't vouch for. The script the hub serves carries
// the SHA-256 of each build; the attacker sits between the machine and the hub and
// answers the binary download only (`overrideResponse` at the test proxy) with other
// bytes. The script runs for real on a fake machine whose systemctl and loginctl are
// shims, and is judged by what it does (exit status, files, the pairing code), not its
// text, which is free to change.

import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { BIN, machine, overrideResponse } from "../../lib/world.mjs";
import { installHarnesses, pairCode, publishBuild, runAsMachine, writeFakeBin } from "../../lib/distribute.mjs";

test.use({ worldOptions: { tag: "install-checks", noBuild: true } });
test.describe.configure({ mode: "serial" });

const ARCH = { x64: "x86_64", arm64: "aarch64" }[os.arch()] ?? os.arch();
const OTHER = ARCH === "x86_64" ? "aarch64" : "x86_64";

/** Nothing of an install is on the machine: no binary, no pairing, no units, no service changes. */
function expectNothingInstalled(m) {
  for (const rel of [
    ".local/bin/mxtp",
    ".local/bin/mixtaped",
    ".config/mixtape/client.toml",
    ".config/systemd/user/mixtaped.service",
    ".config/systemd/user/mixtaped.timer",
    ".config/systemd/user/mixtaped-wake.service",
    ".fake-loginctl.log",
  ])
    expect(m.exists(rel), `${rel} on ${m.name}`).toBe(false);
  // The install script runs a read-only `systemctl --user show-environment` pre-flight
  // before downloading; no enable/start/daemon-reload call may happen.
  if (m.exists(".fake-systemctl.log")) {
    const calls = m.read(".fake-systemctl.log").trim().split("\n").filter(Boolean);
    expect(calls, `.fake-systemctl.log on ${m.name}`).toEqual(["systemctl --user show-environment"]);
  }
}

async function machinesShowNoClient(owner, name) {
  await owner.goto("/machines");
  await expect(owner.getByRole("heading", { name, exact: true })).toHaveCount(0);
}

test("a hub with a build for another architecture only says so, and spends nothing", async ({ owner, world }) => {
  // The owner has published only the other architecture's build.
  const dist = path.join(world.state, "dist");
  fs.mkdirSync(dist, { recursive: true, mode: 0o700 });
  fs.copyFileSync(path.join(BIN, "mxtp"), path.join(dist, `mxtp-linux-${OTHER}`));
  const fake = writeFakeBin(world.root);
  const m = machine(world, "otherarch");
  installHarnesses(m, ["claude"]);

  const { command } = await pairCode(owner);
  await shot(owner, "pairing command shown");
  const r = await runAsMachine(fake, m, command);
  test.info().attach("install output", { body: r.out });
  expect(r.code, r.out).not.toBe(0);
  expect(r.out).toContain(`This hub has no mixtaped build for linux on ${ARCH}.`);
  expectNothingInstalled(m);
  await machinesShowNoClient(owner, "otherarch");
  await shot(owner, "machines: nothing paired after the refused install");

  // Once the owner publishes this architecture's build, the same command works: the code
  // was never spent.
  publishBuild(world);
  const again = await runAsMachine(fake, m, command);
  expect(again.code, again.out).toBe(0);
  expect(again.out).toContain("Paired otherarch");
});

test("the script refuses a tampered mixtaped download and leaves the machine and its code untouched", async ({ owner, world }) => {
  const { file } = publishBuild(world);
  const fake = writeFakeBin(world.root);
  const m = machine(world, "tampered");
  installHarnesses(m, ["claude"]);
  const { command } = await pairCode(owner);

  // The attacker's binary: it would leave a mark if it ever ran, and would pair under
  // its own name.
  const marker = path.join(m.home, "attacker-ran");
  const evil = `#!/bin/sh\necho owned > "${marker}"\nexit 0\n`;
  const download = `/install/mxtp-linux-${ARCH}`;
  const served = [];
  const restore = overrideResponse(world, download, (req, res) => {
    served.push(req.url);
    res.writeHead(200, { "content-type": "application/octet-stream" }).end(evil);
  });
  let r;
  try {
    r = await runAsMachine(fake, m, command);
  } finally {
    restore();
  }
  test.info().attach("install output (tampered)", { body: r.out });
  expect(served, "the attacker answered the download").toEqual([download]);
  expect(r.code, r.out).not.toBe(0);
  // The machine owner is told the download didn't match (sha256sum's own words today).
  expect(r.out).toMatch(/did not match|didn't match|does not match|checksum/i);
  expect(r.out).not.toContain("Paired");
  expect(r.out).not.toContain("Done.");
  expect(fs.existsSync(marker), "the tampered binary never ran").toBe(false);
  expectNothingInstalled(m);
  await machinesShowNoClient(owner, "tampered");
  await shot(owner, "machines: nothing paired after the tampered download");

  // The genuine download with the same command: the code still pairs.
  const ok = await runAsMachine(fake, m, command);
  test.info().attach("install output (genuine)", { body: ok.out });
  expect(ok.code, ok.out).toBe(0);
  expect(ok.out).toContain("Paired tampered");
  expect(fs.readFileSync(path.join(m.home, ".local/bin/mxtp")).equals(fs.readFileSync(file))).toBe(true);
  expect(m.read(".config/mixtape/client.toml")).toContain('machine = "tampered"');
  await owner.goto("/machines");
  await expect(owner.getByRole("heading", { name: "tampered", exact: true })).toBeVisible();
  await shot(owner, "machines: paired with the genuine build");
});
