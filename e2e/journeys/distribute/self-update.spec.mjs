// Signed self-updating mixtaped (decision "Signed self-updating mixtaped"). A machine
// installed with build A takes the owner's update that names A, and writes nothing more. The owner
// puts build B in the hub's dist folder: Home and Settings say it is ready, Check before
// sending lists it, and the passkey signs it. The machine's next run checks B's digest,
// swaps it in under ~/.local/lib/mixtape/versions/ (A kept as previous) and B runs the pass.
// Then a broken build C: the machine swaps it in, C's first run fails, B comes back on its
// own, Machines shows the fault, and the next run neither downloads nor runs C again.
//
// Builds here are small programs (the real debug mixtaped is larger than the 64 MiB a
// machine downloads), each a different file that runs the debug mixtaped, so every swap
// is a real one: real downloads from the hub, real digests, real runs.

import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { test, expect, shot, manualReview } from "../../lib/owner.mjs";
import { BIN, machine, overrideResponse, sandboxEnv } from "../../lib/world.mjs";
import { installHarnesses, pairMachine, run, sendNow, writeExecutable, updateCount } from "../../lib/distribute.mjs";
import { clientRow, noSideScroll } from "../../lib/day.mjs";

test.use({ worldOptions: { tag: "self-update" } });
test.describe.configure({ mode: "serial" });
test.setTimeout(120000);

const ARCH = { x64: "x86_64", arm64: "aarch64" }[process.arch] ?? process.arch;
const TARGET = `linux-${ARCH}`;
const sha = (text) => crypto.createHash("sha256").update(text).digest("hex");

/** A mixtaped build: a program of its own that runs the debug mixtaped. */
const build = (name, before = "") =>
  `#!/bin/sh\n# mixtaped build ${name} (verify)\n${before}exec "${path.join(BIN, "mixtaped")}" "$@"\n`;
const A = build("A");
const B = build("B");
// Starts (it answers --version) but can't run a pass.
const C = build("C", `if [ "$1" = run ]; then echo "build C can't run a pass" >&2; exit 3; fi\n`);

let m;
let dist;
const lib = (rel = "") => path.join(m.home, ".local/lib/mixtape", rel);
const installed = () => path.join(m.home, ".local/bin/mxtp");

/** `mixtaped run` as the service runs it: the installed ~/.local/bin/mixtaped. */
async function runInstalled(label) {
  const r = await run(installed(), ["run"], { env: sandboxEnv(m.home) });
  test.info().attach(`mixtaped run: ${label}`, { body: r.out });
  return r;
}

/** Every file and link under ~/.local/lib/mixtape, with what it holds or leads to. */
function libFootprint() {
  const out = [];
  const walk = (dir) => {
    if (!fs.existsSync(dir)) return;
    for (const name of fs.readdirSync(dir).sort()) {
      const p = path.join(dir, name);
      const st = fs.lstatSync(p);
      if (st.isSymbolicLink()) out.push(`${p} -> ${fs.readlinkSync(p)}`);
      else if (st.isDirectory()) walk(p);
      else out.push(`${p} ${st.mtimeMs} ${sha(fs.readFileSync(p))}`);
    }
  };
  walk(lib());
  return out;
}

const updateState = () => JSON.parse(fs.readFileSync(path.join(m.home, ".local/state/mixtape-client/update-state.json"), "utf8"));

/** The first update the machines take, and update `k` counted from it. */
let first = 1;
const u = (k) => first + k - 1;

test("a machine on the signed build writes nothing", async ({ owner, world }) => {
  dist = path.join(world.state, "dist", `mxtp-${TARGET}`);
  writeExecutable(dist, A);
  m = machine(world, "selfupdate");
  installHarnesses(m, ["claude"]);
  writeExecutable(installed(), A);
  await pairMachine(owner, world, m);
  await sendNow(owner);
  first = await updateCount(owner);

  const r = await runInstalled("the update naming build A");
  expect(r.code, r.out).toBe(0);
  expect(r.out).toContain(`Update ${u(1)} is applied.`);
  expect(fs.existsSync(lib()), "the signed build already runs: no versions folder").toBe(false);
  expect(fs.existsSync(path.join(m.home, ".local/state/mixtape-client/update-state.json"))).toBe(false);
  expect(fs.lstatSync(installed()).isFile()).toBe(true);
  const idle = await runInstalled("idle");
  expect(idle.code, idle.out).toBe(0);
  expect(idle.out.trim(), "an idle run prints nothing").toBe("");
  expect(fs.existsSync(lib())).toBe(false);
});

test("a new build is shown before the tap, then swapped in on the machine", async ({ owner }) => {
  writeExecutable(dist, B);
  const ready = `A new mxtp build for ${TARGET} is ready. It goes out with your next passkey-signed update.`;
  await owner.goto("/");
  await expect(owner.getByText(ready)).toBeVisible();
  await noSideScroll(owner);
  await shot(owner, "home: a new mixtaped build is ready");
  await owner.goto("/settings#updates");
  // Background sync never sends a build: Settings offers Send update for it.
  await expect(owner.locator("#updates [data-send-update]")).toContainText(ready);
  await noSideScroll(owner);
  await shot(owner, "settings: the build waits for the passkey");

  manualReview(owner);
  try {
    await owner.locator("#updates").getByRole("button", { name: "Send update" }).click();
    await owner.waitForURL(/\/send\/review\//);
    const section = owner.locator("section[data-pending]");
    await expect(section.getByRole("heading", { name: "mixtaped builds" })).toBeVisible();
    const row = section.locator(`[data-build="${TARGET}"]`);
    await expect(row).toContainText(TARGET);
    await expect(row).toContainText(`New build ${sha(B).slice(0, 12)} (was ${sha(A).slice(0, 12)})`);
    await noSideScroll(owner);
    await shot(owner, "check before sending lists the new mixtaped build");
    await section.locator("[data-action='send']").click();
    await owner.waitForURL(/flash=sent/);
  } finally {
    manualReview(owner, false);
  }

  const r = await runInstalled("the next update swaps in build B");
  expect(r.code, r.out).toBe(0);
  expect(r.out).toContain(`Update ${u(2)} is applied.`);
  const b = sha(B).slice(0, 16);
  const a = sha(A).slice(0, 16);
  expect(fs.readFileSync(lib(`versions/${b}/mxtp`), "utf8")).toBe(B);
  expect(fs.readFileSync(lib(`versions/${a}/mxtp`), "utf8"), "build A kept for rollback").toBe(A);
  for (const v of [a, b]) {
    expect(fs.statSync(lib(`versions/${v}/mxtp`)).mode & 0o777).toBe(0o755);
    expect(fs.existsSync(lib(`versions/${v}/.install-complete`))).toBe(true);
  }
  expect(fs.readlinkSync(lib("current"))).toBe(`versions/${b}/mxtp`);
  expect(fs.readlinkSync(lib("previous"))).toBe(`versions/${a}/mxtp`);
  expect(fs.readlinkSync(installed())).toBe(lib("current"));
  expect(updateState()).toMatchObject({ from_sha256: sha(A), target_sha256: sha(B), status: "ok" });
  expect(fs.statSync(path.join(m.home, ".local/state/mixtape-client/update-state.json")).mode & 0o777).toBe(0o600);

  await owner.goto("/machines");
  const client = clientRow(owner, "selfupdate");
  await expect(client).toContainText("up to date");
  await expect(client.locator(".fault, .problem-line")).toHaveCount(0);
  await noSideScroll(owner);
  await shot(owner, "machines: up to date on build B");
  await owner.goto("/");
  await expect(owner.getByText(/mixtaped build/)).toHaveCount(0);

  const footprint = libFootprint();
  const idle = await runInstalled("idle on build B");
  expect(idle.code, idle.out).toBe(0);
  expect(libFootprint(), "an idle run on the signed build writes nothing").toEqual(footprint);
});

test("a build that fails its first run is rolled back and not tried again", async ({ owner, world }) => {
  writeExecutable(dist, C);
  await sendNow(owner);

  const r = await runInstalled("the next update tries build C");
  expect(r.out).toContain("build C can't run a pass");
  expect(r.out).toContain("went back to build");
  expect(r.out).toContain(`Update ${u(3)} is applied.`);
  const b = sha(B).slice(0, 16);
  expect(fs.readlinkSync(lib("current")), "build B is back").toBe(`versions/${b}/mxtp`);
  expect(fs.readFileSync(installed(), "utf8")).toBe(B);
  expect(fs.existsSync(lib(`versions/${sha(C).slice(0, 16)}`)), "the broken build is removed").toBe(false);
  expect(updateState()).toMatchObject({ from_sha256: sha(B), target_sha256: sha(C), status: "rolled_back" });

  await owner.goto("/machines");
  const fault = clientRow(owner, "selfupdate").locator("details.fault");
  await expect(fault.locator("summary")).toContainText("New mxtp build failed here");
  await fault.locator("summary").click();
  await expect(fault.locator(".fault-detail")).toContainText(
    new RegExp(`the mixtaped build ${sha(C).slice(0, 8)} your passkey signed didn't work here`, "i"),
  );
  await expect(fault.locator(".fault-detail")).toContainText(`went back to build ${sha(B).slice(0, 8)}`);
  await noSideScroll(owner);
  await shot(owner, "machines: the broken build was rolled back");

  // The next run neither downloads nor runs C, and still says why it runs B.
  const downloads = [];
  const restore = overrideResponse(world, `/install/mxtp-${TARGET}`, (req, res) => {
    downloads.push(req.url);
    res.writeHead(200, { "content-type": "application/octet-stream" }).end(C);
  });
  const footprint = libFootprint();
  let again;
  try {
    again = await runInstalled("the next run after the rollback");
  } finally {
    restore();
  }
  expect(again.code, again.out).toBe(0);
  expect(downloads, "no download of the broken build").toEqual([]);
  expect(again.out).not.toContain("build C can't run a pass");
  expect(libFootprint()).toEqual(footprint);
  await owner.goto("/machines");
  const still = clientRow(owner, "selfupdate").locator("details.fault");
  await expect(still.locator("summary")).toContainText("New mxtp build failed here");
  if (!(await still.evaluate((el) => el.open))) await still.locator("summary").click();
  await expect(still.locator(".fault-detail")).toContainText("didn't work here");
});
