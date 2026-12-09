// The Machines page: one "Add a machine" command, removing machines (with a confirmation),
// unpairing a client, whose token then stops working, and only agents listed (not the
// T3 Code and Herdr hosts).

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { hubCli, machine } from "../../lib/world.mjs";
import { addMachineSection, mxtp, installHarnesses, pairCode, pairMachine, sendNow } from "../../lib/distribute.mjs";

test.use({ worldOptions: { tag: "machines" } });

const ledgerOf = (owner, name) =>
  owner.locator("section.ledger", { has: owner.getByRole("heading", { name, exact: true }) });

test("Add a machine shows one install command that works once", async ({ owner, world }) => {
  await owner.goto("/machines");
  await expect(ledgerOf(owner, "verify-hub").locator(".badge")).toHaveText("Hub");
  await expect(ledgerOf(owner, "laptop").locator(".ledger-sum")).toHaveText("Not paired yet");
  await expect(owner.locator("pre.ink-block"), "no command until the owner asks for one").toHaveCount(0);
  await expect(owner.locator("details.other-ways"), "Other ways come with a command").toHaveCount(0);
  await shot(owner, "machines before pairing");

  const { command, code } = await pairCode(owner);
  expect(command).toBe(`curl -fsSL ${world.url}/install | sh -s -- ${code}`);
  const section = addMachineSection(owner);
  await expect(section.locator(".copy-btn")).toHaveAttribute("data-copy", command);
  await expect(section.getByText("Single-use, valid for 15 minutes. Appears below once it finishes.")).toBeVisible();
  await expect(owner.locator("form.setting-row[action='/machines/pair']"), "the button gives way to the command").toHaveCount(0);
  // The SSH variant and `mxtp machines add` wait, closed, under Other ways; the hub
  // runs no SSH itself, so there is no form there.
  const other = owner.locator("details.other-ways");
  await expect(other).not.toHaveAttribute("open", "");
  await expect(other.locator("pre.ink-block").first()).toBeHidden();
  await shot(owner, "pairing command");
  await other.locator("summary").click();
  await expect(other.locator("pre.ink-block")).toHaveText([`ssh you@machine '${command}'`, "mxtp machines add you@machine"]);
  await expect(other.locator(".copy-btn").first()).toHaveAttribute("data-copy", `ssh you@machine '${command}'`);
  await expect(other.locator(".copy-btn").nth(1)).toHaveAttribute("data-copy", "mxtp machines add you@machine");
  await expect(other.locator("form")).toHaveCount(0);
  await shot(owner, "pairing command, other ways open");

  const second = await pairCode(owner);
  expect(second.code, "each press gives a fresh code").not.toBe(code);

  const a = machine(world, "first");
  const ok = await mxtp(a, ["pair", world.url, code, "--machine", "first"]);
  expect(ok.code, ok.out).toBe(0);
  const b = machine(world, "second");
  const again = await mxtp(b, ["pair", world.url, code, "--machine", "second"]);
  expect(again.code).not.toBe(0);
  expect(again.out).toContain("That pairing code is wrong, has expired or was already used");
  expect(b.exists(".config/mixtape/client.toml")).toBe(false);

  const wrongHub = await mxtp(b, ["pair", world.url.replace("localhost", "127.0.0.1"), second.code, "--machine", "second"]);
  expect(wrongHub.out, "a wrong address is refused before the code is spent").toContain(`This hub's address is ${world.url}`);
  expect((await mxtp(b, ["pair", world.url, second.code, "--machine", "second"])).code).toBe(0);

  await owner.goto("/machines");
  await expect(ledgerOf(owner, "first").locator(".ledger-sum")).toHaveText("1 paired");
  // Background sync sent update 1 when the passkey was checked; first hasn't taken it yet.
  await expect(ledgerOf(owner, "first").locator(".client-row")).toContainText("Hasn't applied an update");
  await expect(ledgerOf(owner, "first").locator('[data-copy="mxtp run"]')).toBeVisible();
  await expect(owner.getByRole("link", { name: "Refresh status" })).toBeVisible();
  await shot(owner, "two machines paired");
});

test("Removing a machine asks first, then forgets it", async ({ owner }) => {
  // laptop is on the hub's list (the world tracks it) but not paired.
  await owner.goto("/machines");
  const ledger = ledgerOf(owner, "laptop");
  await expect(ledger.locator(".ledger-sum")).toHaveText("Not paired yet");
  await expect(ledgerOf(owner, "verify-hub").locator("details.confirm-remove"), "the hub can't be removed").toHaveCount(0);
  const confirm = ledger.locator("details.confirm-remove");
  await confirm.locator("summary[aria-label='Remove laptop']").click();
  await expect(confirm.locator(".confirm-text")).toHaveText("Remove laptop?");
  await shot(owner, "laptop remove asked");
  await confirm.getByRole("button", { name: "Remove", exact: true }).click();
  await expect(owner.getByRole("heading", { name: "laptop", exact: true })).toHaveCount(0);
  await owner.reload();
  await expect(owner.getByRole("heading", { name: "laptop", exact: true }), "forgotten for good").toHaveCount(0);
  await shot(owner, "laptop forgotten");
});

test("Unpair a client: its token stops working", async ({ owner, world }) => {
  const m = machine(world, "spare");
  installHarnesses(m, ["claude"]);
  await sendNow(owner);
  await pairMachine(owner, world, m);
  expect((await mxtp(m, ["run"])).code).toBe(0);
  const files = m.read(".claude/CLAUDE.md");

  await owner.goto("/machines");
  const ledger = ledgerOf(owner, "spare");
  await expect(ledger.locator(".client-row")).toContainText("up to date");
  // Each machine names the mxtp it runs, calmly: never in red.
  const version = ledger.locator(".client-version");
  await expect(version).toHaveText(/^mxtp \d+\.\d+\.\d+$/);
  await expect(version).toHaveClass(/\bmuted\b/);
  await expect(version).not.toHaveClass(/\bwarn\b/);
  await shot(owner, "spare paired and reporting");
  const confirm = ledger.locator(".client-row details.confirm-remove");
  await confirm.locator("summary[aria-label$=' on spare']").click();
  await expect(confirm.locator(".confirm-text")).toHaveText(/^Unpair \S+\? Its token stops working; files stay\.$/);
  await shot(owner, "spare unpair asked");
  await confirm.getByRole("button", { name: "Unpair", exact: true }).click();
  await expect(owner.getByRole("heading", { name: "spare", exact: true })).toHaveCount(0);
  await shot(owner, "spare unpaired");

  const after = await mxtp(m, ["run"]);
  test.info().attach("mxtp after unpairing", { body: after.out });
  expect(after.out).toContain("this login isn't paired with");
  expect(m.read(".claude/CLAUDE.md"), "the machine's files stay").toBe(files);
});

test("T3 Code and Herdr host agents but aren't listed as agents", async ({ owner, world }) => {
  const m = machine(world, "studio");
  installHarnesses(m, ["claude"]);
  // The folders that make mxtp see T3 Code and Herdr (Layout::marker).
  for (const dir of [".t3", ".config/herdr"]) fs.mkdirSync(path.join(m.home, dir), { recursive: true });
  await sendNow(owner);
  await pairMachine(owner, world, m);
  expect((await mxtp(m, ["run"])).code).toBe(0);

  await owner.goto("/machines");
  const ledger = ledgerOf(owner, "studio");
  await expect(ledger.locator(".client-row")).toContainText("up to date");
  const agents = ledger.locator(".agent-name");
  await expect(agents).toHaveText(["Claude"]);
  await expect(ledger).not.toContainText(/\bT3\b|Herdr/);
  // Nor on the hub's own ledger.
  await expect(ledgerOf(owner, "verify-hub")).not.toContainText(/\bT3\b|Herdr/);
  // One-time T3 Code discovery tip sits outside the ledger and stays dismissed across reloads.
  const tip = owner.locator('[data-dismiss-tip="mixtape.t3DiscoveryTipDismissed"]');
  await expect(tip).toBeVisible();
  await expect(tip).toContainText("T3 Code detected on studio");
  await shot(owner, "studio lists only its agent");
  await tip.getByRole("button", { name: "Dismiss" }).click();
  await expect(tip).toBeHidden();
  await owner.reload();
  await expect(tip).toBeHidden();
});

test("Removing a paired machine also unpairs its clients", async ({ owner, world }) => {
  const m = machine(world, "desk");
  const { code } = await pairCode(owner);
  expect((await mxtp(m, ["pair", world.url, code, "--machine", "desk"])).code).toBe(0);
  await owner.goto("/machines");
  const ledger = ledgerOf(owner, "desk");
  await expect(ledger.locator(".ledger-sum")).toHaveText("1 paired");

  const confirm = ledger.locator("details.confirm-remove").first();
  await confirm.locator("summary[aria-label='Remove desk']").click();
  await expect(confirm.locator(".confirm-text")).toHaveText("Remove desk? Paired accounts stop working; files on it stay.");
  await confirm.getByRole("button", { name: "Remove", exact: true }).click();
  await expect(owner.getByRole("heading", { name: "desk", exact: true })).toHaveCount(0);
  expect((await mxtp(m, ["run"])).out).toContain("this login isn't paired with");
});

test("The open Machines page picks up a newly paired machine without a reload", async ({ owner, world }) => {
  // The pairing code comes from the hub's CLI, so the open page is never navigated.
  const code = hubCli(world, "pair-code").match(/sh -s -- (\S+)/)[1];
  await owner.goto("/machines");
  await owner.evaluate(() => (window.__notReloaded = true));
  await expect(ledgerOf(owner, "poller").locator(".ledger-sum")).toHaveCount(0);
  await shot(owner, "machines open, poller not paired");

  const m = machine(world, "poller");
  const paired = await mxtp(m, ["pair", world.url, code, "--machine", "poller"]);
  expect(paired.code, paired.out).toBe(0);

  // The list polls /machines/list every 10 s and swaps itself in place.
  await expect(ledgerOf(owner, "poller").locator(".ledger-sum")).toHaveText("1 paired", { timeout: 20000 });
  expect(await owner.evaluate(() => window.__notReloaded)).toBe(true);
  await shot(owner, "machines updated in place");
});
