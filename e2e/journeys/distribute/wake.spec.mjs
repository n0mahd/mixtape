// mixtaped wake (decision "Instant sync wake over server-sent events"): a paired machine
// holds `GET /api/events` open and starts a pass the moment the hub stores a newer update,
// so a Save reaches it in seconds instead of at the timer's next minute. Nobody runs
// `mixtaped run` by hand here after the first update: the listener (`--trigger=exec`, which
// starts `mixtaped run` as its own child) does. Unpairing the machine ends its stream at
// once, and the listener then hears 401 and waits to be paired again.
//
// Everything runs for real: the hub, mixtaped and its listener, the passkey ceremonies (a
// virtual authenticator) and the files mixtaped writes in the machine's home.

import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { BIN, machine, sandboxEnv } from "../../lib/world.mjs";
import { openEditor, saveText } from "../../lib/catalog.mjs";
import { copy, installHarnesses, mixtaped, pairMachine, pauseSync, resumeSync, sendNow, updateCount } from "../../lib/distribute.mjs";
import { skillMd } from "../../lib/library.mjs";
import { clientRow, ledgerOf, noSideScroll, served, taps } from "../../lib/day.mjs";

test.use({ worldOptions: { tag: "wake" } });
test.describe.configure({ mode: "serial" });
test.setTimeout(120000);

/** How soon after Save the machine must have the change on disk. */
const CONVERGE_MS = 5000;

let roamer;
let wake;
/** When the listener last started a pass (it starts at most one every 5 seconds). */
let lastPass = 0;

/** `mixtaped wake --trigger=exec` as machine `m`, in the background, with its output kept. */
function startWake(m) {
  const child = spawn(path.join(BIN, "mixtaped"), ["wake", "--trigger=exec"], {
    env: sandboxEnv(m.home),
    stdio: ["ignore", "pipe", "pipe"],
    // Its own process group, so stopping it stops the passes it started too.
    detached: true,
  });
  let out = "";
  child.stdout.on("data", (d) => (out += d));
  child.stderr.on("data", (d) => (out += d));
  return {
    out: () => out,
    stop: () =>
      new Promise((resolve) => {
        if (child.exitCode !== null || child.signalCode !== null) return resolve();
        child.once("exit", resolve);
        try {
          process.kill(-child.pid, "SIGTERM");
        } catch {
          child.kill("SIGTERM");
        }
      }),
  };
}

/** The update `m` last applied, from its own state file. */
const lastApplied = (m) => JSON.parse(m.read(".local/state/mixtape-client/state.json")).last_applied;

/**
 * The skill as the machine's copy holds it; "" for the moment a pass has moved the old copy
 * aside and not yet checked out the new one.
 */
function pdfTools(m) {
  try {
    return fs.readFileSync(copy(m, "knowledge/skills/pdf-tools/SKILL.md"), "utf8");
  } catch (e) {
    if (e.code === "ENOENT") return "";
    throw e;
  }
}

/**
 * Saves pdf-tools with `line` in its body and checks the machine has it on disk within
 * five seconds of the save, with nothing but the listener running there. Returns the
 * update's number.
 */
/**
 * Saves pdf-tools with `line` and waits for the listening machine to have it. Background
 * sync sends the save; while sync is `paused`, the owner's Send update does (one tap), and
 * the time is measured from that.
 */
async function saveAndConverge(owner, line, { paused = false } = {}) {
  // The listener starts at most one pass every 5 seconds; give the last one its gap so the
  // time measured is the wake's, not the cooldown's.
  const gap = 5200 - (Date.now() - lastPass);
  if (gap > 0) await new Promise((r) => setTimeout(r, gap));
  const before = await updateCount(owner);
  await owner.goto("/skills/private/pdf-tools");
  await openEditor(owner, "pdf-tools");
  await saveText(owner, skillMd("pdf-tools", "Read and merge PDF files", line));
  if (paused) {
    await expect(owner).not.toHaveURL(/sent=1/);
    await sendNow(owner);
  } else {
    await expect(owner).toHaveURL(/\/skills\/private\/pdf-tools\?.*sent=1/);
  }
  const saved = Date.now();
  await expect
    .poll(() => pdfTools(roamer), { timeout: CONVERGE_MS, intervals: [50] })
    .toContain(line);
  const took = Date.now() - saved;
  lastPass = Date.now();
  test.info().annotations.push({ type: "converged", description: `${took} ms after Save` });
  expect(took).toBeLessThanOrEqual(CONVERGE_MS);
  const n = before + 1;
  await expect.poll(() => updateCount(owner)).toBe(n);
  await expect.poll(() => lastApplied(roamer), { timeout: CONVERGE_MS }).toBe(n);
  return n;
}

test.afterAll(async () => {
  await wake?.stop();
});

test("a Save reaches a listening machine within five seconds, by background sync and by passkey", async ({ owner, world, auth }) => {
  roamer = machine(world, "roamer");
  installHarnesses(roamer, ["claude"]);
  await pairMachine(owner, world, roamer);
  await sendNow(owner);
  const one = await updateCount(owner);
  const first = await mixtaped(roamer, ["run"]);
  expect(first.code, first.out).toBe(0);
  expect(first.out).toContain(`Update ${one} is applied.`);

  wake = startWake(roamer);
  await expect.poll(() => wake.out(), { timeout: 10000 }).toContain(`Listening to ${world.url} for new updates.`);
  // It hears the newest update on connect, which this machine already has: no pass.
  await new Promise((r) => setTimeout(r, 1500));
  expect(wake.out()).not.toContain("started a pass");

  // 1. A save background sync signs, with no tap.
  const tapped = await taps(auth);
  const two = await saveAndConverge(owner, "Use qpdf. Woken by the hub.");
  expect(two).toBe(one + 1);
  expect(await taps(auth), "no tap").toBe(tapped);
  expect((await served(world, roamer)).by).toBe("delegation");
  expect(roamer.link(".claude/skills/pdf-tools")).toBe(copy(roamer, "knowledge/skills/pdf-tools"));

  // 2. With sync paused, the owner's Send update signs it: one tap.
  await pauseSync(owner);
  const paused = await taps(auth);
  const three = await saveAndConverge(owner, "Use qpdf. Woken again, by the passkey.", { paused: true });
  expect(three).toBe(two + 1);
  expect(await taps(auth), "Send update took one tap").toBe(paused + 1);
  expect((await served(world, roamer)).by).toBe("passkey");
  await resumeSync(owner);

  test.info().attach("mixtaped wake output", { body: wake.out() });
  expect(wake.out().match(/started a pass/g)).toHaveLength(2);

  // The pass the listener started reported to the hub as any run does.
  await owner.goto("/machines");
  await expect(clientRow(owner, "roamer").locator(".row-desc.ok")).toHaveText(
    new RegExp(`^Update ${three}, up to date · seen just now$`),
  );
  await noSideScroll(owner);
  await shot(owner, "machines: roamer up to date with no run by hand");
});

test("unpairing the machine ends its wake stream, and the listener waits to be paired again", async ({ owner, world }) => {
  const token = roamer.read(".config/mixtape/client.toml").match(/^token = "(.+)"$/m)[1];
  const events = () => fetch(`${world.url}/api/events`, { headers: { authorization: `Bearer ${token}` } });
  // Paired: the stream opens and says the newest number first.
  const open = await events();
  expect(open.status).toBe(200);
  expect(open.headers.get("content-type")).toBe("text/event-stream");
  const reader = open.body.getReader();
  const { value } = await reader.read();
  expect(new TextDecoder().decode(value)).toMatch(/^event: release\ndata: \{"latest":\d+\}\n\n$/);

  await owner.goto("/machines");
  const ledger = ledgerOf(owner, "roamer");
  const confirm = ledger.locator(".client-row details.confirm-remove");
  await confirm.locator("summary[aria-label$=' on roamer']").click();
  const unpaired = Date.now();
  await confirm.getByRole("button", { name: "Unpair", exact: true }).click();
  await expect(owner.getByRole("heading", { name: "roamer", exact: true })).toHaveCount(0);
  await noSideScroll(owner);
  await shot(owner, "roamer unpaired while listening");

  // The open stream ends at once, not at its next keepalive.
  const end = await Promise.race([
    reader.read().then((r) => r.done),
    new Promise((r) => setTimeout(() => r("still open"), 5000)),
  ]);
  expect(end, "the stream ended").toBe(true);
  expect(Date.now() - unpaired).toBeLessThan(5000);
  // The listener lost its stream, tried again, heard 401 and says so once.
  await expect
    .poll(() => wake.out(), { timeout: 10000 })
    .toContain(`${world.url} says this login isn't paired; waiting to be paired again`);
  expect((await events()).status, "a new stream is refused").toBe(401);
  test.info().attach("mixtaped wake output", { body: wake.out() });
  expect(wake.out().match(/isn't paired/g)).toHaveLength(1);
});
