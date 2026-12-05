// A read-only look at a real, deployed hub: every screen renders for this machine's
// Tailscale login, with no console errors or CSP violations, and desktop styles applied.
// It never signs in and refuses to send anything but GET for a page, so it cannot change
// the hub. Runs only when MIXTAPE_VERIFY_LIVE is the hub's address (never written in the
// repo); screenshots of the real data stay in the run folder, which git ignores.
//
//   MIXTAPE_VERIFY_LIVE=https://<hub> npx playwright test journeys/live --project desktop

import { test as base, expect } from "@playwright/test";

const LIVE = process.env.MIXTAPE_VERIFY_LIVE;
const test = base;
test.skip(!LIVE, "set MIXTAPE_VERIFY_LIVE to a deployed hub's address to run this");
test.use({ baseURL: LIVE, ignoreHTTPSErrors: false });

const SCREENS = ["/", "/skills", "/instructions", "/memory", "/hooks", "/mcp", "/machines"];

async function readOnly(page) {
  const refused = [];
  const problems = [];
  await page.route("**/*", (route) => {
    const req = route.request();
    if (req.method() !== "GET") {
      refused.push(`${req.method()} ${req.url()}`);
      return route.abort();
    }
    return route.continue();
  });
  page.on("console", (m) => m.type() === "error" && problems.push(`console: ${m.text()}`));
  page.on("pageerror", (e) => problems.push(`pageerror: ${e.message}`));
  return { refused, problems };
}

async function shot(page, label) {
  const body = await page.screenshot({ fullPage: true });
  await test.info().attach(label, { body, contentType: "image/png" });
}

test("every screen renders, read-only and signed out", async ({ page }, info) => {
  const { refused, problems } = await readOnly(page);
  const detail = [];
  for (const path of SCREENS) {
    const res = await page.goto(path);
    expect(res.status(), path).toBe(200);
    await expect(page.locator("#main")).toBeVisible();
    if (info.project.name === "desktop") {
      const rail = await page.locator(".rail").evaluate((e) => parseFloat(getComputedStyle(e).width));
      expect(rail, `${path}: the top transport bar spans the page`).toBeGreaterThanOrEqual(600);
    }
    await shot(page, `live ${path}`);
    if (path === "/skills" || path === "/memory") {
      const first = page.locator(`#main a[href^="${path}/"]`).first();
      if (await first.count()) detail.push(await first.getAttribute("href"));
    }
  }
  for (const path of detail) {
    const res = await page.goto(path);
    expect(res.status(), path).toBe(200);
    await shot(page, `live ${path.split("/").slice(0, 2).join("/")} detail`);
  }
  expect(refused, "nothing but GET left the browser").toEqual([]);
  expect(problems, "no console errors or CSP violations").toEqual([]);
});
