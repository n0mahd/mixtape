// Doctor: the world starts, every read-only screen renders for the owner with no console
// errors, CSP violations, or horizontal overflow, and a stranger without the Tailscale
// identity is refused.

import { test, expect, shot } from "../lib/owner.mjs";
import { noSideScroll } from "../lib/day.mjs";
import { rawRequest } from "../lib/world.mjs";

const screens = [
  "/",
  "/skills",
  "/skills/updates",
  "/skills/add-github",
  "/instructions",
  "/memory",
  "/hooks",
  "/mcp",
  "/mcp/activity",
  "/cookies",
  "/machines",
  "/settings",
];

test("every screen renders", async ({ owner }) => {
  for (const p of screens) {
    const res = await owner.goto(p);
    expect(res.status(), p).toBe(200);
    await expect(owner.locator("main, #main").first()).toBeVisible();
    await noSideScroll(owner);
    await shot(owner, `screen ${p}`);
  }
});

test("no identity, no entry", async ({ world }) => {
  const res = await rawRequest(world, { path: "/" });
  expect(res.status).toBe(403);
});

test("home agent cleanup tip copies prompt and dismisses once", async ({ owner }) => {
  await owner.goto("/");
  await owner.evaluate(() => localStorage.removeItem("mixtape.homeAgentTipDismissed"));
  await owner.reload();
  try {
    const tip = owner.locator("[data-home-tip]");
    await expect(tip).toBeVisible();
    await owner.context().grantPermissions(["clipboard-read", "clipboard-write"]);
    const copyBtn = tip.locator("[data-home-tip-copy]");
    await copyBtn.click();
    await expect(copyBtn).toHaveText("Copied");
    const copied = await owner.evaluate(() => navigator.clipboard.readText());
    expect(copied).toContain("Use $mixtape to import my outside skills");

    await tip.locator("[data-home-tip-dismiss]").click();
    await expect(tip).toBeHidden();
    expect(await owner.evaluate(() => localStorage.getItem("mixtape.homeAgentTipDismissed"))).toBe("1");

    await owner.reload();
    await expect(tip).toBeHidden();
  } finally {
    await owner.evaluate(() => localStorage.removeItem("mixtape.homeAgentTipDismissed"));
  }
});
