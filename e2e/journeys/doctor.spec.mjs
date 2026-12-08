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
