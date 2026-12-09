// Pairing codes (decision 0039): single-use, 15-minute expiry, wrong hub address doesn't
// spend the code, five wrong codes in a rolling minute rate-limit (429) even a valid code,
// and twenty wrong codes void every outstanding code.

import crypto from "node:crypto";
import { test, expect, shot, allowConsole } from "../../lib/owner.mjs";
import { machine } from "../../lib/world.mjs";
import { advanceClock, mxtp, pairCodeFromUi, pairedMachine, request, restartHubWithClock } from "../../lib/security.mjs";

test.use({ worldOptions: { label: "pairing" } });
test.describe.configure({ mode: "serial" });

const REFUSED = "That pairing code is wrong, has expired or was already used";
const TOO_MANY = "Too many wrong codes. Wait a minute and try again.";
const pairApi = (world, code, hub = world.url) =>
  request(world, {
    method: "POST",
    path: "/api/pair",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({ code, hub, machine: "intruder", user: "x" }),
  });

async function expectPairRefused(world, name, code) {
  const m = machine(world, name);
  const r = await mxtp(m, "pair", world.url, code, "--machine", name);
  expect(r.code, r.out).not.toBe(0);
  expect(r.out).toContain(REFUSED);
  expect((await mxtp(m, "status")).code, "the machine isn't paired").not.toBe(0);
}

test("five wrong codes in a minute refuse even a valid code; twenty void every code", async ({ owner, world }) => {
  allowConsole(owner, /status of 502/);
  await restartHubWithClock(world);
  const code = await pairCodeFromUi(owner);
  expect(code).toMatch(/^[0-9A-Z]{4}-[0-9A-Z]{6}$/);
  await expect(owner.getByText("Single-use, valid for 15 minutes. Appears below once it finishes.")).toBeVisible();
  await shot(owner, "pairing command");

  for (let i = 0; i < 5; i++) expect((await pairApi(world, `ZZZZ-ZZZZZ${i}`)).status).toBe(403);
  const blocked = await pairApi(world, code);
  expect(blocked.status).toBe(429);
  expect(blocked.body).toContain(TOO_MANY);

  advanceClock(world, 65);
  // Redeeming ignores case and hyphens: the code as someone might type it.
  await pairedMachine(world, "typed", code.toLowerCase().replace("-", ""));

  const before = await pairCodeFromUi(owner);
  // Four a minute, so the per-minute limit never answers first.
  for (let i = 0; i < 20; i++) {
    if (i % 4 === 0) advanceClock(world, 65);
    expect((await pairApi(world, `YYYY-YYYY${String(i).padStart(2, "0")}`)).status, `guess ${i + 1}`).toBe(403);
  }
  advanceClock(world, 65);
  expect((await pairApi(world, before)).status, "a code made before the guessing is void").toBe(403);
  const after = await pairCodeFromUi(owner);
  await pairedMachine(world, "after-void", after);
});

test("a pairing code works once, wrong codes get nothing, wrong hub address doesn't spend it, and codes expire after 15m", async ({ owner, world }) => {
  advanceClock(world, 65);
  const code = await pairCodeFromUi(owner);
  await pairedMachine(world, "laptop", code);
  await expectPairRefused(world, "replay", code);
  expect((await pairApi(world, code)).status).toBe(403);
  await owner.goto("/machines");
  await expect(owner.getByRole("heading", { name: "replay" })).toHaveCount(0);
  await expect(owner.getByRole("heading", { name: "intruder" })).toHaveCount(0);

  await expectPairRefused(world, "guess", crypto.randomBytes(32).toString("hex"));
  const wrong = await pairApi(world, "0000-000000");
  expect(wrong.status).toBe(403);
  expect(wrong.body).not.toMatch(/token/);

  advanceClock(world, 65);
  const fresh = await pairCodeFromUi(owner);
  const badHub = await pairApi(world, fresh, "https://evil.example");
  expect(badHub.status).toBe(400);
  await pairedMachine(world, "desk", fresh);

  // 15-minute expiry (decision 0034: session survives a restart too).
  allowConsole(owner, /status of 502/);
  await restartHubWithClock(world, { keepClock: true });
  const late = await pairCodeFromUi(owner);
  const inTime = await pairCodeFromUi(owner);
  advanceClock(world, 14 * 60);
  await pairedMachine(world, "in-time", inTime);
  advanceClock(world, 60 + 5);
  await expectPairRefused(world, "late", late);
});
