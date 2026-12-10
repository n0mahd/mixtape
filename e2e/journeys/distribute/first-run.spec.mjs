// Get started on Home: a new hub's three steps (a passkey checked once, which turns on
// background sync and sends the first update; something in Mixtape; a paired machine),
// each done through the real UI, and the checklist gone once all three are (decision
// 0108). Starts signed out with no passkey, in the first-run window.

import { test, expect, shot, openNav, closeNav } from "../../lib/owner.mjs";
import { machine } from "../../lib/world.mjs";
import { pairMachine, updateCount } from "../../lib/distribute.mjs";

test.use({ worldOptions: { tag: "first-run" }, enrol: false });

const getStarted = (page) => page.locator("section.get-started");
const step = (page, title) => getStarted(page).locator("li", { hasText: title });

test("Get started leads a new hub through its steps and is gone once it is set up", async ({ owner, world, auth }) => {
  await owner.goto("/");
  const start = getStarted(owner);
  await expect(start.getByRole("heading", { name: "Get started" })).toBeVisible();
  await expect(start.locator(".section-head .count")).toHaveText("1 of 3");
  // The seed store holds things already, so bringing in is done; the passkey leads.
  await expect(step(owner, "Import what's here").getByRole("img", { name: "Done" })).toBeVisible();
  const passkey = step(owner, "Add your passkey").getByRole("link", { name: "Create passkey" });
  await expect(passkey).toHaveClass(/button-ink/);
  await expect(start.locator(".button-ink"), "one solid button").toHaveCount(1);
  await expect(step(owner, "Add your passkey")).toContainText("Check it once and everything syncs on its own");
  await expect(owner.locator("[data-action=send]")).toHaveCount(0);
  await shot(owner, "get started on a new hub");

  await passkey.click();
  await owner.getByPlaceholder(/Laptop, phone/).fill("Verify laptop");
  await owner.getByRole("button", { name: "Create passkey" }).click();
  // A new passkey lands on Settings, where passkeys are listed, after its one check: that
  // tap signed in and turned background sync on.
  await owner.waitForURL((u) => u.pathname === "/settings");
  const [credential] = await auth.credentials();
  // The virtual authenticator counts the creation too: created (1), then checked once (2).
  expect(credential.signCount, "created, then checked once").toBe(2);
  await expect(owner.locator('#sync[data-sync]')).not.toHaveAttribute("data-sync", /paused|off/);
  await expect(owner.locator("a.live-pill")).toContainText(/Synced|Syncing/);
  // The first update went out on its own, signed by background sync.
  await expect.poll(() => updateCount(owner)).toBe(1);
  await owner.goto("/");
  await expect(start.locator(".section-head .count")).toHaveText("2 of 3");
  await expect(step(owner, "Add your passkey")).toContainText("Added · syncing in the background");
  // Add a machine is all that's left, with the solid button; there is no Send.
  await expect(step(owner, "Add a machine").getByRole("link", { name: "Add" })).toHaveClass(/button-ink/);
  await expect(owner.locator('[data-action="send"]')).toHaveCount(0);
  await expect(owner.locator("[data-sync-notice]")).toHaveCount(0);
  await shot(owner, "get started with the passkey added");

  await pairMachine(owner, world, machine(world, "laptop"));
  await owner.goto("/");
  await expect(start, "gone once the hub is set up").toHaveCount(0);
  await openNav(owner);
  await expect(owner.locator("nav.rail")).toBeVisible();
  await closeNav(owner);
  await expect(owner.locator(".tiles .tile")).toHaveCount(5);
  expect((await auth.credentials())[0].signCount, "no tap after the first check").toBe(2);
  await shot(owner, "home once set up");
});
