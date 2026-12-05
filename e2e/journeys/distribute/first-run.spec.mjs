// Get started on Home: a new hub's four steps (a passkey, something in Mixtape, a paired
// machine, a first update), each done through the real UI, and the checklist gone once
// all four are. Starts signed out with no passkey, in the first-run window.

import { test, expect, shot } from "../../lib/owner.mjs";
import { machine } from "../../lib/world.mjs";
import { pairMachine } from "../../lib/distribute.mjs";

test.use({ worldOptions: { tag: "first-run" }, enrol: false });

const getStarted = (page) => page.locator("section.get-started");
const step = (page, title) => getStarted(page).locator("li", { hasText: title });

test("Get started leads a new hub through its steps and is gone once it is set up", async ({ owner, world }) => {
  await owner.goto("/");
  const start = getStarted(owner);
  await expect(start.getByRole("heading", { name: "Get started" })).toBeVisible();
  await expect(start.locator(".section-head .count")).toHaveText("1 of 4");
  // The seed store holds things already, so bringing in is done; the passkey leads.
  await expect(step(owner, "Import what's here").getByRole("img", { name: "Done" })).toBeVisible();
  const passkey = step(owner, "Add your passkey").getByRole("link", { name: "Create passkey" });
  await expect(passkey).toHaveClass(/button-ink/);
  await expect(start.locator(".button-ink"), "one solid button").toHaveCount(1);
  await expect(step(owner, "Send your first update")).toContainText("Needs your passkey");
  await expect(start.locator("[data-action=send]")).toHaveCount(0);
  await shot(owner, "get started on a new hub");

  await passkey.click();
  await owner.getByPlaceholder(/Laptop, phone/).fill("Verify laptop");
  await owner.getByRole("button", { name: "Create passkey" }).click();
  // A new passkey lands on Settings, where passkeys are listed; then back to Home.
  await owner.waitForURL((u) => u.pathname === "/settings");
  await owner.goto("/");
  await expect(start.locator(".section-head .count")).toHaveText("2 of 4");
  await expect(step(owner, "Add your passkey")).toContainText("Added");
  // Add a machine comes first, so it has the solid button; Send is plain.
  await expect(step(owner, "Add a machine").getByRole("link", { name: "Add" })).toHaveClass(/button-ink/);
  await expect(step(owner, "Send your first update")).toContainText("One passkey tap signs it");
  // The first Send is Get started's: To review doesn't offer it too.
  await expect(owner.locator('[data-action="send"]')).toHaveCount(1);
  await expect(owner.getByText("Nothing has been sent to your machines yet")).toHaveCount(0);
  await shot(owner, "get started with the passkey added");

  await step(owner, "Send your first update").getByRole("button", { name: "Send" }).click();
  await owner.waitForURL(/\/\?sent=1/);
  await expect(owner.locator(".flash")).toHaveText("Sent");
  await expect(step(owner, "Send your first update")).toContainText("Update 1 sent");
  await expect(start.locator(".section-head .count")).toHaveText("3 of 4");
  await expect(owner.locator("section[data-passkey]"), "nothing left to send").toHaveCount(0);
  await shot(owner, "get started after the first update");

  await pairMachine(owner, world, machine(world, "laptop"));
  await owner.goto("/");
  await expect(start, "gone once the hub is set up").toHaveCount(0);
  await expect(owner.locator("nav.rail")).toBeVisible();
  await expect(owner.locator(".tiles .tile")).toHaveCount(5);
  await shot(owner, "home once set up");
});
