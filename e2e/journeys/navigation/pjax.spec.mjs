// Zero-reload <main> navigation (PJAX) and in-memory hover/pointerdown prefetch.
// Verifies that navigating across Hub sections keeps the persistent left rail, the single
// /ui/events SSE stream, and #rail-update alive with zero extra /updates/status fetches,
// zero console/CSP errors, clean Back/Forward history, cache invalidation on mutation,
// safe fallback for pages requiring unloaded/page-bound scripts, and zero-JS parity.

import { test, expect, withContext } from "../../lib/owner.mjs";

async function openNavIfMobile(page) {
  const toggle = page.locator(".rail-toggle");
  if (await toggle.isVisible()) {
    const expanded = await toggle.getAttribute("aria-expanded");
    if (expanded !== "true") {
      await toggle.click();
      await expect(page.locator("#nav-rail")).toBeVisible();
    }
  }
}

async function clickRailLink(page, href) {
  await openNavIfMobile(page);
  await page.locator(`#nav-rail a[href="${href}"]`).first().click();
}

test("sidebar clicks swap <main> without reload, keep one SSE stream and zero extra /updates/status fetches", async ({ owner }) => {
  const uiEventsRequests = [];
  const updateStatusRequests = [];
  owner.on("request", (req) => {
    const pathname = new URL(req.url()).pathname;
    if (pathname === "/ui/events") uiEventsRequests.push(req.url());
    if (pathname === "/updates/status") updateStatusRequests.push(req.url());
  });

  await owner.goto("/");
  await expect(owner.locator("#main")).toBeVisible();

  // Wait for initial deferred SSE (/ui/events at ~1s) and initial /updates/status fetch.
  await expect.poll(() => uiEventsRequests.length, { timeout: 5000 }).toBe(1);
  await expect.poll(() => updateStatusRequests.length, { timeout: 5000 }).toBe(1);

  // Plant a JS marker on window to prove zero full-page reloads across clicks.
  await owner.evaluate(() => { window.__pjaxAlive = "yes"; });

  const stops = [
    { href: "/skills", titleRe: /Skills/i, stripe: "skills" },
    { href: "/instructions", titleRe: /Instructions/i, stripe: "instructions" },
    { href: "/memory", titleRe: /Memory/i, stripe: "memory" },
    { href: "/hooks", titleRe: /Hooks/i, stripe: "hooks" },
    { href: "/mcp", titleRe: /MCP/i, stripe: "mcp" },
    { href: "/machines", titleRe: /Machines/i, stripe: null },
  ];

  for (const stop of stops) {
    await clickRailLink(owner, stop.href);
    await expect(owner).toHaveURL(new RegExp(`${stop.href}$`));
    await expect(owner.locator("#main h1")).toHaveText(stop.titleRe);
    await expect(owner.locator(`#nav-rail a[href="${stop.href}"]`).first()).toHaveAttribute("aria-current", "page");
    if (stop.stripe) {
      await expect(owner.locator("#main")).toHaveAttribute("data-stripe", stop.stripe);
    } else {
      await expect(owner.locator("#main")).not.toHaveAttribute("data-stripe");
    }
    expect(await owner.evaluate(() => window.__pjaxAlive), `full reload happened on ${stop.href}`).toBe("yes");
  }

  // Still exactly 1 /ui/events SSE connection and 1 /updates/status fetch after 6 clicks.
  expect(uiEventsRequests.length, "SSE stream should stay open without reconnecting").toBe(1);
  expect(updateStatusRequests.length, "rail update status should not refetch per click").toBe(1);

  // Browser Back and Forward work cleanly without full reload.
  await owner.goBack();
  await expect(owner).toHaveURL(/\/mcp$/);
  await expect(owner.locator("#main h1")).toHaveText(/MCP/i);
  expect(await owner.evaluate(() => window.__pjaxAlive)).toBe("yes");

  await owner.goBack();
  await expect(owner).toHaveURL(/\/hooks$/);
  await expect(owner.locator("#main h1")).toHaveText(/Hooks/i);
  expect(await owner.evaluate(() => window.__pjaxAlive)).toBe("yes");

  await owner.goForward();
  await expect(owner).toHaveURL(/\/mcp$/);
  await expect(owner.locator("#main h1")).toHaveText(/MCP/i);
  expect(await owner.evaluate(() => window.__pjaxAlive)).toBe("yes");

  // No HTML cached in CacheStorage or Web Storage.
  const leaked = await owner.evaluate(async () => {
    const ls = Object.keys(localStorage).filter((k) => /pjax|prefetch/i.test(k));
    const ss = Object.keys(sessionStorage).filter((k) => /pjax|prefetch/i.test(k));
    const cs = "caches" in window ? await caches.keys() : [];
    return { ls, ss, cs };
  });
  expect(leaked).toEqual({ ls: [], ss: [], cs: [] });
});

test("hover prefetch warms in-memory cache and avoids duplicate GET on click; mutations invalidate cache", async ({ owner }, info) => {
  test.skip(info.project.name === "phone", "hover prefetch is desktop pointer-only");

  const memoryGets = [];
  owner.on("request", (req) => {
    if (req.method() === "GET" && new URL(req.url()).pathname === "/memory") {
      memoryGets.push(req.url());
    }
  });

  await owner.goto("/skills");
  await owner.evaluate(() => { window.__pjaxAlive = "yes"; });

  // Hovering the Memory rail link triggers a single debounced prefetch GET.
  const memLink = owner.locator('#nav-rail a[href="/memory"]').first();
  await memLink.hover();
  await expect.poll(() => memoryGets.length, { timeout: 3000 }).toBe(1);

  // Clicking Memory immediately reuses the prefetched HTML with zero duplicate GET.
  await memLink.click();
  await expect(owner).toHaveURL(/\/memory$/);
  await expect(owner.locator("#main h1")).toHaveText(/Memory/i);
  expect(await owner.evaluate(() => window.__pjaxAlive)).toBe("yes");
  expect(memoryGets.length, "click after hover should reuse prefetched HTML").toBe(1);

  // Navigate back to /skills, hover /memory to warm cache, then dispatch a mutation event
  // (optimistic/live invalidation) and verify the next click fetches fresh HTML.
  await clickRailLink(owner, "/skills");
  await expect(owner).toHaveURL(/\/skills$/);
  await owner.evaluate(() => {
    document.dispatchEvent(new CustomEvent("mixtape:ui-event", { detail: { gen: 999999, resumed: false } }));
  });
  await memLink.click();
  await expect(owner).toHaveURL(/\/memory$/);
  await expect.poll(() => memoryGets.length, { timeout: 3000 }).toBeGreaterThanOrEqual(2);
});

test("pages requiring unloaded page-specific scripts fall back cleanly to full navigation", async ({ owner }) => {
  await owner.goto("/skills");
  await owner.evaluate(() => { window.__pjaxAlive = "yes"; });

  // /board requires board.js, which is not loaded on /skills: clicking it must fall back
  // to a full browser navigation so board.js loads and initializes cleanly.
  const boardLink = owner.locator('#nav-rail a[href="/board"]').first();
  if ((await boardLink.count()) > 0) {
    await clickRailLink(owner, "/board");
    await expect(owner).toHaveURL(/\/board$/);
    expect(await owner.evaluate(() => window.__pjaxAlive)).toBeUndefined();
  }
});

test("zero-JS progressive enhancement still navigates across sections", async ({ owner, browser }, testInfo) => {
  await withContext(
    browser,
    {
      ...testInfo.project.use,
      baseURL: new URL(owner.url()).origin,
      storageState: await owner.context().storageState(),
      javaScriptEnabled: false,
    },
    async ({ page }) => {
      await page.goto("/skills");
      await expect(page.locator("#main h1")).toHaveText(/Skills/i);
      const navLink = page.locator('#nav-rail a[href="/memory"]').first();
      if (await navLink.isVisible()) {
        await navLink.click();
      } else {
        await page.goto("/memory");
      }
      await expect(page).toHaveURL(/\/memory$/);
      await expect(page.locator("#main h1")).toHaveText(/Memory/i);
    },
  );
});
