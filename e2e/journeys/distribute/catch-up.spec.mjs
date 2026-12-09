// A machine paired while background sync signs the newest update (decision "Bootstrap from
// the newest owner-signed update"). A delegated update can't be a machine's first, so the
// hub hands a new machine the newest update the owner's passkey signed, and mixtaped takes
// the delegated one on top in the same run: one `mixtaped run`, no passkey tap, and the
// machine is on the newest. Pairing it again keeps what it applied.

import fs from "node:fs";
import { test, expect, shot } from "../../lib/owner.mjs";
import { machine } from "../../lib/world.mjs";
import { openEditor, saveText } from "../../lib/catalog.mjs";
import { copy, mixtaped, pairCode, pairMachine, sendNow, updateCount } from "../../lib/distribute.mjs";
import { clientRow, noSideScroll, served, taps } from "../../lib/day.mjs";

test.use({ worldOptions: { tag: "catch-up" } });
test.describe.configure({ mode: "serial" });
test.beforeEach(({}, info) => test.skip(info.project.name !== "desktop", "nothing here depends on the width"));
test.setTimeout(120000);

const NOTE =
  "---\nname: user-tz\ndescription: The owner's time zone\nmetadata:\n  type: user\n  host: all\n---\nEastern. Caught up in one run.\n";
const appliedOn = (m) => JSON.parse(m.read(".local/state/mixtape-client/state.json")).last_applied;

test("a machine paired during background sync takes the owner's update, then the newest, in one run with no tap", async ({ owner, world, auth }) => {
  const first = machine(world, "first");
  await pairMachine(owner, world, first);
  // The world's new mixtaped build waits for the owner: Send update is the one tap, and
  // that update is the newest the owner's passkey signed.
  let before = await taps(auth);
  await sendNow(owner);
  expect(await taps(auth), "the owner's update takes one tap").toBe(before + 1);
  const owned = await updateCount(owner);
  const next = owned + 1;
  expect((await mixtaped(first, ["run"])).out).toContain(`Update ${owned} is applied.`);

  // Background sync is on: a routine save becomes the next update, which only the
  // delegation signs.
  before = await taps(auth);
  await owner.goto("/memory/user-tz");
  await openEditor(owner, "user-tz");
  await saveText(owner, NOTE);
  await expect(owner).toHaveURL(/sent=1/);
  await expect.poll(() => updateCount(owner), { timeout: 15_000 }).toBe(next);
  expect((await served(world, first)).by, "the newest is the delegation's").toBe("delegation");

  // A brand-new machine: the hub hands it the owner's update first, and one run ends on
  // the newest.
  const fresh = machine(world, "fresh");
  await pairMachine(owner, world, fresh);
  const start = await served(world, fresh);
  expect([start.number, start.by], "a new machine starts from the owner's update").toEqual([owned, "passkey"]);
  const r = await mixtaped(fresh, ["run"]);
  test.info().attach("mixtaped run on fresh", { body: r.out });
  expect(r.code, r.out).toBe(0);
  expect(r.out).toContain(`Update ${owned} is applied.`);
  expect(r.out).toContain(`Update ${next} is applied.`);
  expect(r.out).not.toContain("refused");
  expect(appliedOn(fresh)).toBe(next);
  expect(fs.readFileSync(copy(fresh, "knowledge/memory/user-tz.md"), "utf8")).toBe(NOTE);
  expect(await taps(auth), "no passkey tap for any of it").toBe(before);

  // The machine already on the owner's update takes the newest straight away.
  const r1 = await mixtaped(first, ["run"]);
  expect(r1.code, r1.out).toBe(0);
  expect(r1.out).toContain(`Update ${next} is applied.`);
  expect(r1.out).not.toContain(`Update ${owned} is applied.`);

  await owner.goto("/machines");
  for (const name of ["first", "fresh"])
    await expect(clientRow(owner, name).locator(".row-desc.ok")).toHaveText(new RegExp(`^Update ${next}, up to date · seen just now$`));
  await noSideScroll(owner);
  await shot(owner, "machines: a machine paired during background sync is up to date");

  // Paired again with the same hub, it keeps what it applied and has nothing to do.
  await pairMachine(owner, world, fresh);
  expect(appliedOn(fresh)).toBe(next);
  const again = await mixtaped(fresh, ["run"]);
  expect(again.code, again.out).toBe(0);
  expect(again.out).not.toContain("is applied.");
  await owner.goto("/machines");
  await expect(clientRow(owner, "fresh")).toHaveCount(1);
  await expect(clientRow(owner, "fresh").locator(".row-desc.ok")).toHaveText(new RegExp(`^Update ${next}, up to date`));
  expect(await taps(auth)).toBe(before);
});

test("two machines called ubuntu both stay paired; pairing one again replaces only itself", async ({ owner, world }) => {
  const clientToken = (m) => m.read(".config/mixtape/client.toml").match(/token = "([0-9a-f]{64})"/)[1];
  const pairAsUbuntu = async (m) => {
    const { code } = await pairCode(owner);
    const r = await mixtaped(m, ["pair", world.url, code, "--machine", "ubuntu"]);
    expect(r.code, r.out).toBe(0);
    return r;
  };
  const a = machine(world, "image-a");
  const b = machine(world, "image-b");
  expect((await pairAsUbuntu(a)).out).toMatch(/^Paired ubuntu \(/);
  const tokenA = clientToken(a);
  expect((await pairAsUbuntu(b)).out).toMatch(/^Paired ubuntu-2 \(/);
  expect(b.read(".config/mixtape/client.toml")).toContain('machine = "ubuntu-2"');

  const latest = await updateCount(owner);
  for (const m of [a, b]) {
    const r = await mixtaped(m, ["run"]);
    expect(r.code, r.out).toBe(0);
    expect(r.out).toContain(`Update ${latest} is applied.`);
  }
  await owner.goto("/machines");
  await expect(clientRow(owner, "ubuntu").locator(".row-desc.ok")).toHaveText(new RegExp(`^Update ${latest}, up to date · seen just now$`));
  await expect(clientRow(owner, "ubuntu-2").locator(".row-desc.ok")).toHaveText(new RegExp(`^Update ${latest}, up to date · seen just now$`));
  await noSideScroll(owner);
  await shot(owner, "machines: two machines called ubuntu, both reporting");

  // Re-pairing ubuntu replaces only its own entry and keeps what it had applied.
  expect((await pairAsUbuntu(a)).out).toMatch(/^Paired ubuntu \(/);
  const old = await fetch(`${world.url}/api/release`, { headers: { authorization: `Bearer ${tokenA}` } });
  expect(old.status, "its old token stops working").toBe(401);
  expect(appliedOn(a), "it keeps the update it had applied").toBe(latest);
  for (const m of [a, b]) {
    const r = await mixtaped(m, ["run"]);
    expect(r.code, `${m.name} is still paired: ${r.out}`).toBe(0);
    expect(r.out).not.toContain("isn't paired");
    expect(r.out, "nothing to apply again").not.toContain("is applied.");
  }
  await owner.goto("/machines");
  await expect(clientRow(owner, "ubuntu")).toHaveCount(1);
  await expect(clientRow(owner, "ubuntu-2")).toHaveCount(1);
  for (const name of ["ubuntu", "ubuntu-2"])
    await expect(clientRow(owner, name).locator(".row-desc.ok")).toHaveText(new RegExp(`^Update ${latest}, up to date`));
  await shot(owner, "machines: ubuntu paired again, ubuntu-2 untouched");
});
