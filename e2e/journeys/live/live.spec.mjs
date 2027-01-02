// Full read-only live dogfood suite for a deployed Mixtape Hub.
//
// Guarantees strict read-only safety: `page.route` aborts every non-GET/HEAD request,
// so this suite can never mutate live hub state. Exercises all 16 top-level routes plus
// discovered real detail pages across Desktop (1440x900) and Phone (390x844) in both
// Light and Dark themes, runs read-only interactive checks (Board tabs, <details> drawers,
// live search filters, PJAX nav + Back/Forward without double-fetches, 10s /ui/events SSE
// idle watch), and prints a structured latency / HTML-KB / DOM-node / h1 report.
//
// Runs only when MIXTAPE_LIVE_URL (or legacy MIXTAPE_VERIFY_LIVE) is set:
//   cd e2e && MIXTAPE_LIVE_URL=https://<hub> npx playwright test journeys/live/live.spec.mjs

import { test as base, expect } from "@playwright/test";
import { LIVE_SCREENS } from "../../lib/screens.mjs";

const LIVE = process.env.MIXTAPE_LIVE_URL || process.env.MIXTAPE_VERIFY_LIVE;
const test = base;
test.skip(!LIVE, "set MIXTAPE_LIVE_URL (or MIXTAPE_VERIFY_LIVE) to a deployed hub's address to run this");
test.use({ baseURL: LIVE, ignoreHTTPSErrors: false, serviceWorkers: "block" });

const VIEWPORTS = {
  desktop: { width: 1440, height: 900 },
  phone: { width: 390, height: 844 },
};
const SCHEMES = ["light", "dark"];
const DETAIL_PARENTS = new Set(["/skills", "/instructions", "/memory", "/artifacts"]);
const DETAIL_EXCLUDED_EXACT = new Set([
  "/skills/updates",
  "/skills/add-github",
  "/skills/new",
  "/skills/tidy",
  "/memory/confirm",
  "/memory/new",
  "/artifacts/domains",
  "/artifacts/new",
]);
const PJAX_SAFE_RAIL_ROUTES = ["/instructions", "/memory", "/hooks", "/mcp", "/machines", "/agents"];

async function installReadOnlyGuard(page) {
  const refused = [];
  const consoleErrors = [];
  const pageErrors = [];
  const httpErrors = [];

  await page.addInitScript(() => {
    window.__liveCspViolations = [];
    window.addEventListener("securitypolicyviolation", (ev) => {
      window.__liveCspViolations.push(
        `${ev.effectiveDirective || ev.violatedDirective}: ${ev.blockedURI || "inline"}`,
      );
    });
  });

  await page.route("**/*", (route) => {
    const req = route.request();
    const method = req.method().toUpperCase();
    if (method !== "GET" && method !== "HEAD") {
      refused.push(`${method} ${req.url()}`);
      return route.abort();
    }
    return route.continue();
  });

  page.on("console", (msg) => {
    if (msg.type() === "error") consoleErrors.push(msg.text());
  });
  page.on("pageerror", (err) => {
    pageErrors.push(err?.message ?? String(err));
  });
  page.on("response", (res) => {
    if (res.status() >= 400) {
      httpErrors.push(`${res.status()} ${res.request().method()} ${res.url()}`);
    }
  });

  return { refused, consoleErrors, pageErrors, httpErrors };
}

async function collectCspViolations(page) {
  return page.evaluate(() => (Array.isArray(window.__liveCspViolations) ? [...window.__liveCspViolations] : []));
}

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

async function discoverDetailHref(page, parentPath) {
  const hrefs = await page.locator(`#main a[href^="${parentPath}/"]`).evaluateAll((els) =>
    els.map((el) => el.getAttribute("href") || ""),
  );
  for (const raw of hrefs) {
    if (!raw || raw.startsWith("#")) continue;
    let pathname = raw;
    try {
      pathname = new URL(raw, page.url()).pathname;
    } catch {
      continue;
    }
    if (!pathname.startsWith(`${parentPath}/`)) continue;
    if (DETAIL_EXCLUDED_EXACT.has(pathname)) continue;
    if (pathname.endsWith("/edit") || pathname.endsWith("/new") || pathname.endsWith("/bundle.zip")) continue;
    return pathname;
  }
  return null;
}

async function inspectCurrentRoute(page, routePath, { isDesktop, scheme, wallMs }) {
  await expect(page.locator("#main"), `${routePath} (${scheme}): #main visible`).toBeVisible();

  await page.evaluate(
    () => document.fonts.ready.then(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))),
  );

  if (isDesktop) {
    const railWidth = await page.locator(".rail").evaluate((el) => el.getBoundingClientRect().width);
    expect.soft(railWidth, `${routePath} (${scheme}): desktop left side-rail width 180-240px`).toBeGreaterThanOrEqual(180);
    expect.soft(railWidth, `${routePath} (${scheme}): desktop left side-rail width 180-240px`).toBeLessThanOrEqual(240);
  } else {
    await expect.soft(page.locator(".rail-toggle"), `${routePath} (${scheme}): phone .rail-toggle visible`).toBeVisible();
    const banner = page.locator(".board-overview-banner");
    if ((await banner.count()) > 0 && (await banner.first().isVisible())) {
      const box = await banner.first().boundingBox();
      expect.soft(box?.height ?? 0, `${routePath} (${scheme}): phone .board-overview-banner height <= 220px`).toBeLessThanOrEqual(220);
    }
  }

  const metrics = await page.evaluate((fallbackMs) => {
    const overflowX = document.documentElement.scrollWidth > document.documentElement.clientWidth;
    const h1Els = Array.from(document.querySelectorAll("h1"));
    const h1Count = h1Els.length;
    const h1Text = (h1Els[0]?.textContent || "").trim().replace(/\s+/g, " ");

    const failedFonts = [];
    if (document.fonts) {
      for (const f of document.fonts) {
        if (f.status === "error") failedFonts.push(`${f.family} (${f.weight} ${f.style})`);
      }
    }

    const brokenImages = [];
    for (const img of document.querySelectorAll("img")) {
      const r = img.getBoundingClientRect();
      if (!r.width && !r.height) continue;
      if (!img.complete || img.naturalWidth === 0) {
        brokenImages.push(img.getAttribute("src") || "<img without src>");
      }
    }

    const nav = performance.getEntriesByType("navigation")[0];
    const navLoad = nav && nav.loadEventEnd > 0 ? Math.round(nav.loadEventEnd) : fallbackMs;
    const ttfb = nav && nav.responseStart > 0 ? Math.round(nav.responseStart) : fallbackMs;
    const decodedBytes =
      nav && typeof nav.decodedBodySize === "number" && nav.decodedBodySize > 0
        ? nav.decodedBodySize
        : new TextEncoder().encode(document.documentElement.outerHTML).length;
    const htmlKB = Math.round((decodedBytes / 1024) * 10) / 10;
    const domNodes = document.getElementsByTagName("*").length;

    return {
      overflowX,
      h1Count,
      h1Text,
      failedFonts,
      brokenImages,
      latencyMs: navLoad,
      ttfbMs: ttfb,
      htmlKB,
      domNodes,
    };
  }, wallMs);

  expect.soft(metrics.overflowX, `${routePath} (${scheme}): zero horizontal overflow`).toBe(false);
  expect.soft(metrics.h1Count, `${routePath} (${scheme}): at most one <h1>`).toBeLessThanOrEqual(1);
  expect.soft(metrics.failedFonts, `${routePath} (${scheme}): zero broken fonts`).toEqual([]);
  expect.soft(metrics.brokenImages, `${routePath} (${scheme}): zero broken images`).toEqual([]);

  const csp = await collectCspViolations(page);
  expect.soft(csp, `${routePath} (${scheme}): zero CSP violations`).toEqual([]);

  return metrics;
}

function formatReportTable(projectName, rows) {
  const header = [
    "ROUTE".padEnd(36),
    "TTFB(ms)".padStart(8),
    "LOAD(ms)".padStart(8),
    "HTML(KB)".padStart(9),
    "NODES".padStart(7),
    "H1#",
    "H1",
  ].join("  ");
  const rule = "-".repeat(header.length);
  const lines = [`\n[live-report:${projectName}]`, header, rule];
  for (const r of rows) {
    const label = r.finalPath && r.finalPath !== r.route ? `${r.route} -> ${r.finalPath}` : r.route;
    lines.push(
      [
        label.padEnd(36),
        String(r.ttfbMs).padStart(8),
        String(r.latencyMs).padStart(8),
        r.htmlKB.toFixed(1).padStart(9),
        String(r.domNodes).padStart(7),
        String(r.h1Count).padStart(3),
        r.h1Text.slice(0, 48),
      ].join("  "),
    );
  }
  return lines.join("\n");
}

test("all 16 routes + discovered detail pages render cleanly across Light & Dark (read-only)", async ({ page }, info) => {
  test.setTimeout(180000);
  const isDesktop = info.project.name !== "phone";
  await page.setViewportSize(isDesktop ? VIEWPORTS.desktop : VIEWPORTS.phone);

  const guard = await installReadOnlyGuard(page);
  const discoveredDetails = new Set();
  const reportRows = [];

  for (const scheme of SCHEMES) {
    await page.emulateMedia({ colorScheme: scheme });

    for (const screen of LIVE_SCREENS) {
      const t0 = Date.now();
      const res = await page.goto(screen.path, { waitUntil: "load" });
      const wallMs = Date.now() - t0;
      expect(res, `${screen.path} (${scheme}): response`).toBeTruthy();
      expect(res.status(), `${screen.path} (${scheme}): HTTP 200`).toBe(200);

      const metrics = await inspectCurrentRoute(page, screen.path, { isDesktop, scheme, wallMs });
      if (scheme === "light") {
        reportRows.push({ route: screen.path, finalPath: new URL(page.url()).pathname, ...metrics });
        if (DETAIL_PARENTS.has(screen.path)) {
          const href = await discoverDetailHref(page, screen.path);
          if (href) discoveredDetails.add(href);
        }
      }
    }

    for (const detailPath of discoveredDetails) {
      const t0 = Date.now();
      const res = await page.goto(detailPath, { waitUntil: "load" });
      const wallMs = Date.now() - t0;
      expect(res, `${detailPath} (${scheme}): response`).toBeTruthy();
      expect(res.status(), `${detailPath} (${scheme}): HTTP 200`).toBe(200);

      const metrics = await inspectCurrentRoute(page, detailPath, { isDesktop, scheme, wallMs });
      if (scheme === "light") {
        reportRows.push({ route: detailPath, finalPath: new URL(page.url()).pathname, ...metrics });
      }
    }
  }

  console.log(formatReportTable(info.project.name, reportRows));
  await info.attach(`live-report-${info.project.name}`, {
    body: JSON.stringify(
      {
        project: info.project.name,
        viewport: isDesktop ? VIEWPORTS.desktop : VIEWPORTS.phone,
        routes: reportRows,
      },
      null,
      2,
    ),
    contentType: "application/json",
  });

  expect(guard.refused, "strict read-only: zero non-GET/HEAD requests").toEqual([]);
  expect(guard.consoleErrors, "zero console errors").toEqual([]);
  expect(guard.pageErrors, "zero page errors").toEqual([]);
  expect(guard.httpErrors, "zero 4xx/5xx HTTP responses").toEqual([]);
});

test("read-only interactive flows: Board tabs, drawers, live filters, PJAX Back/Forward, and 10s SSE idle watch", async ({ page }, info) => {
  test.setTimeout(120000);
  const isDesktop = info.project.name !== "phone";
  await page.setViewportSize(isDesktop ? VIEWPORTS.desktop : VIEWPORTS.phone);
  await page.emulateMedia({ colorScheme: "light" });

  const guard = await installReadOnlyGuard(page);

  // 1. Board tabs & activity/details drawers (if present).
  const boardRes = await page.goto("/board", { waitUntil: "load" });
  expect(boardRes?.status(), "/board status").toBe(200);
  const boardTabs = page.locator('[data-board-tab][role="tab"]');
  const boardTabCount = await boardTabs.count();
  if (boardTabCount > 0) {
    for (let i = 0; i < boardTabCount; i++) {
      const tab = boardTabs.nth(i);
      if (!(await tab.isVisible())) continue;
      await tab.click();
      await expect(tab).toHaveAttribute("aria-selected", "true");
    }
    const firstTab = boardTabs.first();
    if (await firstTab.isVisible()) {
      await firstTab.click();
      await expect(firstTab).toHaveAttribute("aria-selected", "true");
    }
  }
  const boardDetails = page.locator("#main details > summary").first();
  if ((await boardDetails.count()) > 0 && (await boardDetails.isVisible())) {
    const parent = boardDetails.locator("..");
    const wasOpen = await parent.evaluate((el) => el.hasAttribute("open"));
    await boardDetails.click();
    expect(await parent.evaluate((el) => el.hasAttribute("open"))).toBe(!wasOpen);
    await boardDetails.click();
    expect(await parent.evaluate((el) => el.hasAttribute("open"))).toBe(wasOpen);
  }

  // 2. <details> drawer & live search filter on /skills (GET-only).
  await page.goto("/skills", { waitUntil: "load" });
  const skillSummary = page.locator("#main details > summary").first();
  if ((await skillSummary.count()) > 0 && (await skillSummary.isVisible())) {
    const drawer = skillSummary.locator("..");
    const wasOpen = await drawer.evaluate((el) => el.hasAttribute("open"));
    await skillSummary.click();
    expect(await drawer.evaluate((el) => el.hasAttribute("open"))).toBe(!wasOpen);
    await skillSummary.click();
    expect(await drawer.evaluate((el) => el.hasAttribute("open"))).toBe(wasOpen);
  }

  const liveQuery = page.locator('#main form[data-live] input[name="q"]');
  if ((await liveQuery.count()) > 0 && (await liveQuery.isVisible())) {
    await liveQuery.fill("zz-live-probe");
    await expect(page).toHaveURL(/[?&]q=zz-live-probe/);
    await expect(page.locator("#main")).toBeVisible();
    await liveQuery.fill("");
    await expect(page).not.toHaveURL(/zz-live-probe/);
    await expect(page.locator("#main")).toBeVisible();
  }

  // Client-side filter input check on /hooks (if present).
  await page.goto("/hooks", { waitUntil: "load" });
  const clientFilter = page.locator("input[data-filter-list]").first();
  if ((await clientFilter.count()) > 0 && (await clientFilter.isVisible())) {
    await clientFilter.fill("zz-live-probe");
    await expect(clientFilter).toHaveValue("zz-live-probe");
    await clientFilter.fill("");
    await expect(clientFilter).toHaveValue("");
  }

  // 3. PJAX navigation + Back/Forward without double-fetches on PJAX-safe routes.
  const pjaxGetCounts = Object.fromEntries(PJAX_SAFE_RAIL_ROUTES.map((r) => [r, 0]));
  let countPjax = false;
  page.on("request", (req) => {
    if (!countPjax || req.method() !== "GET") return;
    try {
      const p = new URL(req.url()).pathname;
      if (p in pjaxGetCounts) pjaxGetCounts[p]++;
    } catch {}
  });

  await page.goto("/skills", { waitUntil: "load" });
  await page.evaluate(() => {
    window.__livePjaxAlive = "yes";
    document.dispatchEvent(new CustomEvent("mixtape:ui-event", { detail: { gen: 999999999, resumed: false } }));
  });
  countPjax = true;

  const visitedPjax = [];
  for (const href of PJAX_SAFE_RAIL_ROUTES) {
    const link = page.locator(`#nav-rail a[href="${href}"], #nav-rail a[href^="${href}?"]`).first();
    if ((await link.count()) === 0) continue;
    await openNavIfMobile(page);
    await link.click();
    await expect(page).toHaveURL(new RegExp(`${href}(\\?|$)`));
    await expect(page.locator("#main")).toBeVisible();
    expect(await page.evaluate(() => window.__livePjaxAlive), `no full reload on PJAX ${href}`).toBe("yes");
    expect(pjaxGetCounts[href], `zero double-fetches on PJAX ${href}`).toBeLessThanOrEqual(1);
    visitedPjax.push(href);
  }
  countPjax = false;

  if (visitedPjax.length >= 2) {
    const prevHref = visitedPjax[visitedPjax.length - 2];
    const lastHref = visitedPjax[visitedPjax.length - 1];
    await page.goBack();
    await expect(page).toHaveURL(new RegExp(`${prevHref}(\\?|$)`));
    expect(await page.evaluate(() => window.__livePjaxAlive), "no full reload on Back").toBe("yes");
    await page.goForward();
    await expect(page).toHaveURL(new RegExp(`${lastHref}(\\?|$)`));
    expect(await page.evaluate(() => window.__livePjaxAlive), "no full reload on Forward").toBe("yes");
  }

  // 4. 10s /ui/events SSE idle watch with 0 reconnects and 0 reloads.
  let sseRequests = 0;
  let sseConnected = 0;
  let sseConnectedSinceNav = 0;
  let lastHomeActivityAt = 0;
  let watchingIdle = false;
  let idleSseRequests = 0;
  let mainFrameNavs = 0;
  let onHome = false;
  const onHomeNav = (frame) => {
    if (frame === page.mainFrame()) {
      try {
        if (new URL(frame.url()).pathname === "/") {
          onHome = true;
          sseConnectedSinceNav = 0;
          lastHomeActivityAt = Date.now();
          if (watchingIdle) mainFrameNavs++;
        }
      } catch {}
    }
  };
  const onSseRequest = (req) => {
    if (!onHome) return;
    try {
      if (new URL(req.url()).pathname === "/ui/events") {
        sseRequests++;
        lastHomeActivityAt = Date.now();
        if (watchingIdle) idleSseRequests++;
      }
    } catch {}
  };
  const onSseResponse = (res) => {
    if (!onHome) return;
    try {
      if (new URL(res.url()).pathname === "/ui/events" && res.status() === 200) {
        sseConnected++;
        sseConnectedSinceNav++;
        lastHomeActivityAt = Date.now();
      }
    } catch {}
  };
  page.on("framenavigated", onHomeNav);
  page.on("request", onSseRequest);
  page.on("response", onSseResponse);
  try {
    await page.goto("/", { waitUntil: "load" });
    // Wait for the current / document's /ui/events stream to connect and settle so
    // post-restart reconnects or reloads never bleed into the 10s idle watch.
    const waitForHomeSseSettle = async () => {
      await expect.poll(() => sseConnectedSinceNav, { timeout: 15000 }).toBeGreaterThanOrEqual(1);
      await expect
        .poll(() => sseConnectedSinceNav >= 1 && Date.now() - lastHomeActivityAt >= 1500, { timeout: 15000 })
        .toBe(true);
    };

    for (let attempt = 0; attempt < 2; attempt++) {
      await waitForHomeSseSettle();
      idleSseRequests = 0;
      mainFrameNavs = 0;
      await page.evaluate(() => {
        window.__liveSseIdleAlive = "yes";
        sessionStorage.setItem("__liveSseStateTriggers", "0");
        if (!window.__liveSseTriggerHooked) {
          window.__liveSseTriggerHooked = true;
          document.addEventListener("mixtape:ui-event", (ev) => {
            const d = ev?.detail || {};
            const topic = typeof d.topic === "string" ? d.topic : "";
            if (d.initial !== true && d.unchanged !== true && topic !== "board" && topic !== "update_status") {
              const prev = Number(sessionStorage.getItem("__liveSseStateTriggers") || "0");
              sessionStorage.setItem("__liveSseStateTriggers", String(prev + 1));
            }
          });
        }
      });

      watchingIdle = true;
      try {
        await page.waitForTimeout(10000);
      } finally {
        watchingIdle = false;
      }

      // If a single legitimate live-Hub state push (e.g. a paired machine syncing right
      // after service restart) triggered one expected reload on attempt 0, let the
      // reloaded page settle and verify a clean 10s steady-state idle window.
      const stateTriggers = await page
        .evaluate(() => Number(sessionStorage.getItem("__liveSseStateTriggers") || "0"))
        .catch(() => 0);
      if (attempt === 0 && mainFrameNavs === 1 && idleSseRequests <= 1 && stateTriggers >= 1) {
        continue;
      }
      break;
    }
  } finally {
    page.off("framenavigated", onHomeNav);
    page.off("request", onSseRequest);
    page.off("response", onSseResponse);
  }

  expect(sseConnected, "10s SSE idle watch: initial /ui/events stream connected").toBeGreaterThanOrEqual(1);
  expect(sseRequests, "10s SSE idle watch: initial connect did not storm").toBeLessThanOrEqual(4);
  expect(idleSseRequests, "10s SSE idle watch: 0 reconnects").toBe(0);
  expect(mainFrameNavs, "10s SSE idle watch: 0 main-frame reloads").toBe(0);
  expect(await page.evaluate(() => window.__liveSseIdleAlive), "10s SSE idle watch: window intact").toBe("yes");

  const csp = await collectCspViolations(page);
  expect(csp, "zero CSP violations during interactive checks").toEqual([]);
  expect(guard.refused, "strict read-only: zero non-GET/HEAD requests").toEqual([]);
  expect(guard.consoleErrors, "zero console errors").toEqual([]);
  expect(guard.pageErrors, "zero page errors").toEqual([]);
  expect(guard.httpErrors, "zero 4xx/5xx HTTP responses").toEqual([]);
});
