// The one-line install (`curl <hub>/install | sh -s -- <code>`):
// 1. With no builds in dist/, /install refuses cleanly, while Machines and pair-code still issue
//    pairing codes for Mixtape Desktop, iPhone QR, and `mxtp pair`.
// 2. With only another architecture's build, the script refuses cleanly without spending the code.
// 3. A tampered binary download fails SHA-256 verification and leaves the machine/code untouched.
// 4. With the genuine debug build, the script verifies checksums, installs, pairs, runs the
//    first pass before Done, and configures the systemd timer and wake listener.

import crypto from "node:crypto";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { BIN, REPO, hubCli, machine, overrideResponse, rawRequest } from "../../lib/world.mjs";
import { installHarnesses, mxtp, pairCode, publishRealBuild, runAsMachine, sendNow, writeFakeBin } from "../../lib/distribute.mjs";

test.use({ worldOptions: { tag: "install", noBuild: true } });
test.describe.configure({ mode: "serial" });

const ARCH = { x64: "x86_64", arm64: "aarch64" }[os.arch()] ?? os.arch();
const OTHER = ARCH === "x86_64" ? "aarch64" : "x86_64";
const NO_BUILDS = "No mxtp builds on this hub yet.";
const sha256 = (bytes) => crypto.createHash("sha256").update(bytes).digest("hex");

function expectNothingInstalled(m) {
  for (const rel of [
    ".local/bin/mxtp",
    ".config/mixtape/client.toml",
    ".config/systemd/user/mxtp.service",
    ".config/systemd/user/mxtp.timer",
    ".config/systemd/user/mxtp-wake.service",
    ".fake-loginctl.log",
  ])
    expect(m.exists(rel), `${rel} on ${m.name}`).toBe(false);
  if (m.exists(".fake-systemctl.log")) {
    const calls = m.read(".fake-systemctl.log").trim().split("\n").filter(Boolean);
    expect(calls, `.fake-systemctl.log on ${m.name}`).toEqual(["systemctl --user show-environment"]);
  }
}

test("with no build, /install refuses while Add a machine and pair-code still issue pairing codes", async ({ owner, world }) => {
  const res = await fetch(`${world.url}/install`);
  expect(res.status).toBe(200);
  const script = await res.text();
  expect(script).toContain(NO_BUILDS);
  let ran;
  try {
    execFileSync("sh", ["-c", script], { encoding: "utf8", stdio: "pipe" });
  } catch (e) {
    ran = e;
  }
  expect(ran?.status, "the script exits 1").toBe(1);
  expect(`${ran?.stdout}${ran?.stderr}`).toContain(NO_BUILDS);

  const cliOut = hubCli(world, "pair-code");
  expect(cliOut).toContain("mxtp pair ");
  expect(cliOut).toContain(NO_BUILDS);

  await owner.goto("/machines");
  const addBtn = owner.getByRole("button", { name: "Add a machine" });
  await expect(addBtn).toBeVisible();
  await addBtn.click();
  await expect(owner.locator("[data-pair-code]")).toBeVisible();
  await expect(owner.locator("[data-pair-hub]")).toHaveText(world.url);
  await expect(owner.locator("details.other-ways")).toHaveCount(0);
  const terminal = owner.locator("details.pair-terminal");
  await terminal.locator("summary").click();
  await expect(terminal.locator("pre.ink-block")).toContainText(`mxtp pair ${world.url} `);
  await expect(terminal).toContainText("dist/");
  await shot(owner, "no build: pairing code works, curl install scoped");
});

test("other-arch-only hub refuses without spending the code; tampered download is refused by SHA-256", async ({ owner, world }) => {
  // 1. Only another architecture's build exists on the hub.
  const dist = path.join(world.state, "dist");
  fs.mkdirSync(dist, { recursive: true, mode: 0o700 });
  const otherFile = path.join(dist, `mxtp-linux-${OTHER}`);
  try {
    fs.linkSync(path.join(BIN, "mxtp"), otherFile);
  } catch {
    fs.copyFileSync(path.join(BIN, "mxtp"), otherFile);
  }
  const fake = writeFakeBin(world.root);
  const other = machine(world, "otherarch");
  installHarnesses(other, ["claude"]);

  const { command: otherCmd } = await pairCode(owner);
  await shot(owner, "pairing command shown");
  const r = await runAsMachine(fake, other, otherCmd);
  test.info().attach("install output (other arch)", { body: r.out });
  expect(r.code, r.out).not.toBe(0);
  expect(r.out).toContain(`This hub has no mxtp build for linux on ${ARCH}.`);
  expectNothingInstalled(other);
  await owner.goto("/machines");
  await expect(owner.getByRole("heading", { name: "otherarch", exact: true })).toHaveCount(0);

  // Publish this architecture's real debug binary (hard-linked): the unspent code now pairs.
  const { file } = publishRealBuild(world);
  const okOther = await runAsMachine(fake, other, otherCmd);
  expect(okOther.code, okOther.out).toBe(0);
  expect(okOther.out).toContain("Paired otherarch");

  // 2. Tampered download: checksum fails, attacker binary never runs, code stays unspent.
  const tampered = machine(world, "tampered");
  installHarnesses(tampered, ["claude"]);
  const { command: tamperCmd } = await pairCode(owner);
  const marker = path.join(tampered.home, "attacker-ran");
  const evil = `#!/bin/sh\necho owned > "${marker}"\nexit 0\n`;
  const download = `/install/mxtp-linux-${ARCH}`;
  const served = [];
  const restore = overrideResponse(world, download, (req, res) => {
    served.push(req.url);
    res.writeHead(200, { "content-type": "application/octet-stream" }).end(evil);
  });
  let bad;
  try {
    bad = await runAsMachine(fake, tampered, tamperCmd);
  } finally {
    restore();
  }
  test.info().attach("install output (tampered)", { body: bad.out });
  expect(served, "the attacker answered the download").toEqual([download]);
  expect(bad.code, bad.out).not.toBe(0);
  expect(bad.out).toMatch(/did not match|didn't match|does not match|checksum/i);
  expect(bad.out).not.toContain("Paired");
  expect(bad.out).not.toContain("Done.");
  expect(fs.existsSync(marker), "the tampered binary never ran").toBe(false);
  expectNothingInstalled(tampered);
  await owner.goto("/machines");
  await expect(owner.getByRole("heading", { name: "tampered", exact: true })).toHaveCount(0);
  await shot(owner, "machines: nothing paired after the tampered download");

  // Genuine download with the same command pairs cleanly with the real binary.
  const genuine = await runAsMachine(fake, tampered, tamperCmd);
  test.info().attach("install output (genuine)", { body: genuine.out });
  expect(genuine.code, genuine.out).toBe(0);
  expect(genuine.out).toContain("Paired tampered");
  expect(sha256(fs.readFileSync(path.join(tampered.home, ".local/bin/mxtp")))).toBe(sha256(fs.readFileSync(file)));
  expect(tampered.read(".config/mixtape/client.toml")).toContain('machine = "tampered"');
  await owner.goto("/machines");
  await expect(owner.getByRole("heading", { name: "tampered", exact: true })).toBeVisible();
});

test("the script carries address, checksum and units, and installs, pairs and runs first pass on a fresh machine", async ({ owner, world }) => {
  const { arch, file } = publishRealBuild(world);
  const expectedSha = sha256(fs.readFileSync(file));
  const res = await fetch(`${world.url}/install`);
  expect(res.status).toBe(200);
  expect(res.headers.get("content-type")).toContain("text/x-shellscript");
  const script = await res.text();
  test.info().attach("install script", { body: script, contentType: "text/plain" });
  expect(script).toContain(`hub="${world.url}"`);
  expect(script).toContain(`# Usage: curl -fsSL ${world.url}/install | sh -s -- <pairing code>`);
  expect(script).toContain(`  linux-${arch}) sum=${expectedSha} ;;`);
  expect(script).toContain("systemctl --user enable --now mxtp.timer");
  expect(script).toContain("systemctl --user enable --now mxtp-wake.service");
  expect(script).toContain("loginctl enable-linger");
  expect(script).toContain(fs.readFileSync(path.join(REPO, "deploy/mxtp.service"), "utf8"));
  expect(script).toContain(fs.readFileSync(path.join(REPO, "deploy/mxtp-wake.service"), "utf8"));

  const bin = await fetch(`${world.url}/install/mxtp-linux-${arch}`);
  expect(bin.status).toBe(200);
  expect(sha256(Buffer.from(await bin.arrayBuffer()))).toBe(expectedSha);
  expect((await fetch(`${world.url}/install/mxtp-linux-sparc`)).status).toBe(404);
  expect((await fetch(`${world.url}/install/passkeys.json`)).status).toBe(404);
  expect((await rawRequest(world, { path: "/install" })).status, "only the owner's tailnet login").toBe(403);

  const fake = writeFakeBin(world.root);
  const m = machine(world, "fresh");
  installHarnesses(m, ["claude", "codex"]);
  fs.mkdirSync(path.join(m.home, "Knowledge"));
  await sendNow(owner);

  const bad = await runAsMachine(fake, m, `curl -fsSL ${world.url}/install | sh -s -- not-a-code`);
  expect(bad.code).not.toBe(0);
  expect(bad.out).toContain("expired or was already used");
  expect(m.exists(".config/mixtape/client.toml")).toBe(false);

  const { command } = await pairCode(owner);
  const r = await runAsMachine(fake, m, command);
  test.info().attach("install output", { body: r.out });
  expect(r.code, r.out).toBe(0);
  expect(r.out).toContain("Paired fresh (verify)");
  expect(r.out).toContain("What mxtp will change on this machine:");
  expect(r.out).toContain("would link ~/.claude/skills/deploy → ~/.local/share/mixtape/sources/knowledge/skills/deploy");
  expect(r.out.indexOf("Paired fresh")).toBeLessThan(r.out.indexOf("What mxtp will change"));
  expect(r.out.indexOf("What mxtp will change")).toBeLessThan(r.out.indexOf("Applied update"));
  expect(r.out).not.toContain("Apply this now");
  expect(r.out).toContain("Done. mxtp checks for updates every minute (log: journalctl --user -u mxtp).");
  expect(r.out.indexOf("Paired fresh")).toBeLessThan(r.out.indexOf("Done."));
  expect(m.link(".claude/skills/deploy"), "the first pass ran before Done").toBe(path.join(m.home, ".local/share/mixtape/sources/knowledge/skills/deploy"));

  const installed = path.join(m.home, ".local/bin/mxtp");
  expect(fs.statSync(installed).mode & 0o777).toBe(0o755);
  expect(sha256(fs.readFileSync(installed))).toBe(expectedSha);
  const config = m.read(".config/mixtape/client.toml");
  expect(config).toContain('machine = "fresh"');
  expect(config).toContain(`hub = "${world.url}"`);
  expect(config).not.toContain(path.join(m.home, "Knowledge"));
  for (const unit of ["mxtp.service", "mxtp.timer", "mxtp-wake.service"])
    expect(m.read(`.config/systemd/user/${unit}`)).toBe(fs.readFileSync(path.join(REPO, "deploy", unit), "utf8"));
  const systemctl = m.read(".fake-systemctl.log").trim().split("\n");
  expect(systemctl[0]).toBe("systemctl --user show-environment");
  expect(systemctl.slice(-3)).toEqual([
    "systemctl --user daemon-reload",
    "systemctl --user enable --now mxtp.timer",
    "systemctl --user enable --now mxtp-wake.service",
  ]);
  expect(r.out).not.toContain("Couldn't start mxtp-wake.service");
  expect(systemctl.filter((l) => / start /.test(l)), "nothing starts the service").toEqual([]);
  expect(m.read(".fake-loginctl.log").trim().split("\n")).toEqual(["loginctl enable-linger verify", "loginctl show-user verify -p Linger"]);
  expect(r.out).not.toContain("Couldn't turn on lingering");

  const run = await runAsMachine(fake, m, "$HOME/.local/bin/mxtp run");
  expect(run.code, run.out).toBe(0);
  expect(m.link(".claude/skills/deploy")).toBe(path.join(m.home, ".local/share/mixtape/sources/knowledge/skills/deploy"));
  await owner.goto("/machines");
  const ledger = owner.locator("section.ledger", { has: owner.getByRole("heading", { name: "fresh", exact: true }) });
  await expect(ledger.locator(".client-row")).toContainText("verify");
  await expect(ledger.locator(".client-row")).toContainText("up to date");
  await shot(owner, "machines: fresh installed by the script");
  expect((await mxtp(m, ["status"])).out).toContain("Machine: fresh");
});
