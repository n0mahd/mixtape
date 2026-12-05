// Two machines made from one image both call themselves `ubuntu` and run as the same
// account (decision "Machine identity on pairing"). Pairing the second never unpairs the
// first: the hub keeps it beside the first as ubuntu-2, both take updates and report, and
// Machines shows both. Pairing one of them again replaces only its own entry and keeps what
// it had applied.

import { test, expect, shot } from "../../lib/owner.mjs";
import { machine } from "../../lib/world.mjs";
import { mixtaped, pairCode, sendNow, updateCount } from "../../lib/distribute.mjs";
import { clientRow, noSideScroll } from "../../lib/day.mjs";

test.use({ worldOptions: { tag: "same-name" } });
test.beforeEach(({}, info) => test.skip(info.project.name !== "desktop", "nothing here depends on the width"));

const clientToken = (m) => m.read(".config/mixtape/client.toml").match(/token = "([0-9a-f]{64})"/)[1];
const appliedOn = (m) => JSON.parse(m.read(".local/state/mixtape-client/state.json")).last_applied;

/** Pairs `m` as the machine `ubuntu`, whatever its home is called. */
async function pairAsUbuntu(owner, world, m) {
  const { code } = await pairCode(owner);
  const r = await mixtaped(m, ["pair", world.url, code, "--machine", "ubuntu"]);
  expect(r.code, r.out).toBe(0);
  return r;
}

/** The first update the machines take, and update `k` counted from it. */
let first = 1;
const u = (k) => first + k - 1;

test("two machines called ubuntu both stay paired; pairing one again replaces only itself", async ({ owner, world }) => {
  const a = machine(world, "image-a");
  const b = machine(world, "image-b");
  expect((await pairAsUbuntu(owner, world, a)).out).toMatch(/^Paired ubuntu \(/);
  const tokenA = clientToken(a);
  // The second one isn't the first pairing again: it is kept beside it, under its own name.
  expect((await pairAsUbuntu(owner, world, b)).out).toMatch(/^Paired ubuntu-2 \(/);
  expect(b.read(".config/mixtape/client.toml")).toContain('machine = "ubuntu-2"');

  await sendNow(owner);
  first = await updateCount(owner);
  for (const m of [a, b]) {
    const r = await mixtaped(m, ["run"]);
    expect(r.code, r.out).toBe(0);
    expect(r.out).toContain(`Update ${u(1)} is applied.`);
  }
  await owner.goto("/machines");
  await expect(clientRow(owner, "ubuntu").locator(".row-desc.ok")).toHaveText(new RegExp(`^Update ${u(1)}, up to date · seen just now$`));
  await expect(clientRow(owner, "ubuntu-2").locator(".row-desc.ok")).toHaveText(new RegExp(`^Update ${u(1)}, up to date · seen just now$`));
  await noSideScroll(owner);
  await shot(owner, "machines: two machines called ubuntu, both reporting");

  // The first pairs again from the same login: its own entry is replaced, and only that.
  expect((await pairAsUbuntu(owner, world, a)).out).toMatch(/^Paired ubuntu \(/);
  const old = await fetch(`${world.url}/api/release`, { headers: { authorization: `Bearer ${tokenA}` } });
  expect(old.status, "its old token stops working").toBe(401);
  expect(appliedOn(a), "it keeps the update it had applied").toBe(first);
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
    await expect(clientRow(owner, name).locator(".row-desc.ok")).toHaveText(new RegExp(`^Update ${u(1)}, up to date`));
  await shot(owner, "machines: ubuntu paired again, ubuntu-2 untouched");
});
