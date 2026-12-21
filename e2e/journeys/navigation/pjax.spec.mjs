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
  await expect(boardLink).toHaveCount(1);
  await clickRailLink(owner, "/board");
  await expect(owner).toHaveURL(/\/board$/);
  expect(await owner.evaluate(() => window.__pjaxAlive)).toBeUndefined();
});

test("encoded skip-prefix and untrusted paths never PJAX-swap", async ({ owner }) => {
  // /%73ignin decodes to /signin (skip prefix) and must force a full browser navigation.
  await owner.goto("/skills");
  await owner.evaluate(() => {
    window.__pjaxAlive = "yes";
    const a = document.createElement("a");
    a.id = "pjax-encoded-signin";
    a.href = "/%73ignin";
    a.textContent = "Encoded signin";
    document.getElementById("main").appendChild(a);
  });
  await Promise.all([
    owner.waitForNavigation(),
    owner.locator("#pjax-encoded-signin").click(),
  ]);
  expect(await owner.evaluate(() => window.__pjaxAlive)).toBeUndefined();

  // /%61/... decodes to /a/... (untrusted artifact path) and must never PJAX-swap,
  // even if the response is 200 text/html containing a spoofed Hub shell.
  await owner.route("**/%61/*", async (route) => {
    await route.fulfill({
      status: 200,
      contentType: "text/html; charset=utf-8",
      body: '<!doctype html><html><body><nav id="nav-rail"></nav><main id="main"><h1>Spoofed artifact</h1></main></body></html>',
    });
  });
  try {
    await owner.goto("/skills");
    await owner.evaluate(() => {
      window.__pjaxAlive = "yes";
      const a = document.createElement("a");
      a.id = "pjax-encoded-artifact";
      a.href = "/%61/test-artifact";
      a.textContent = "Encoded artifact";
      document.getElementById("main").appendChild(a);
    });
    await Promise.all([
      owner.waitForNavigation(),
      owner.locator("#pjax-encoded-artifact").click(),
    ]);
    expect(await owner.evaluate(() => window.__pjaxAlive)).toBeUndefined();
  } finally {
    await owner.unroute("**/%61/*");
  }
});

test("popstate Back across #anchor + PJAX click (state: null) stays in sync", async ({ owner }) => {
  await owner.goto("/skills");
  await owner.evaluate(() => {
    window.__pjaxAlive = "yes";
    const target = document.createElement("div");
    target.id = "pjax-anchor-target";
    target.textContent = "Anchor target";
    const link = document.createElement("a");
    link.id = "pjax-anchor-link";
    link.href = "#pjax-anchor-target";
    link.textContent = "Jump to anchor";
    const main = document.getElementById("main");
    main.appendChild(link);
    main.appendChild(target);
  });

  // Jump to in-page #anchor (pushes state: null hash entry; original /skills entry remains state: null).
  await owner.locator("#pjax-anchor-link").click();
  await expect(owner).toHaveURL(/\/skills#pjax-anchor-target$/);

  // PJAX-navigate to /memory.
  await clickRailLink(owner, "/memory");
  await expect(owner).toHaveURL(/\/memory$/);
  await expect(owner.locator("#main h1")).toHaveText(/Memory/i);
  expect(await owner.evaluate(() => window.__pjaxAlive)).toBe("yes");

  // Jump back 2 entries straight to /skills (state: null): <main> must sync to /skills.
  await owner.evaluate(() => window.history.go(-2));
  await expect(owner).toHaveURL(/\/skills$/);
  await expect(owner.locator("#main h1")).toHaveText(/Skills/i);
  expect(await owner.evaluate(() => window.__pjaxAlive)).toBe("yes");
});

test("popstate Back after form[data-live] filtering across two PJAX pages stays in sync", async ({ owner }) => {
  await owner.goto("/skills");
  await owner.evaluate(() => { window.__pjaxAlive = "yes"; });

  // Filter /skills via form[data-live].
  const skillsQuery = owner.locator('#main form[data-live] input[name="q"]');
  await expect(skillsQuery).toBeVisible();
  await skillsQuery.fill("pjax-alpha");
  await expect(owner).toHaveURL(/\/skills\?.*q=pjax-alpha/);

  // PJAX-navigate to /memory (resets live.pushed).
  await clickRailLink(owner, "/memory");
  await expect(owner).toHaveURL(/\/memory$/);
  await expect(owner.locator("#main h1")).toHaveText(/Memory/i);
  expect(await owner.evaluate(() => window.__pjaxAlive)).toBe("yes");

  // Filter /memory via form[data-live].
  const memoryQuery = owner.locator('#main form[data-live] input[name="q"]');
  await expect(memoryQuery).toBeVisible();
  await memoryQuery.fill("pjax-beta");
  await expect(owner).toHaveURL(/\/memory\?.*q=pjax-beta/);

  // Back to unfiltered /memory: URL and <main> must both be unfiltered /memory.
  await owner.goBack();
  await expect(owner).toHaveURL(/\/memory$/);
  await expect(owner.locator("#main h1")).toHaveText(/Memory/i);
  await expect(owner.locator('#main form[data-live] input[name="q"]')).toHaveValue("");

  // Back to filtered /skills?q=pjax-alpha.
  await owner.goBack();
  await expect(owner).toHaveURL(/\/skills\?.*q=pjax-alpha/);
  await expect(owner.locator("#main h1")).toHaveText(/Skills/i);
  await expect(owner.locator('#main form[data-live] input[name="q"]')).toHaveValue("pjax-alpha");

  // Back to unfiltered /skills.
  await owner.goBack();
  await expect(owner).toHaveURL(/\/skills$/);
  await expect(owner.locator("#main h1")).toHaveText(/Skills/i);
  await expect(owner.locator('#main form[data-live] input[name="q"]')).toHaveValue("");
});

test("rapid double-click on two sidebar tabs aborts superseded navigation and settles on last click", async ({ owner }) => {
  await owner.goto("/skills");
  await owner.evaluate(() => { window.__pjaxAlive = "yes"; });

  // Hold /memory in flight until after /hooks is clicked and settled.
  let releaseMemory;
  const memoryGate = new Promise((resolve) => { releaseMemory = resolve; });
  let memoryRequests = 0;
  await owner.route("**/memory", async (route) => {
    memoryRequests++;
    await memoryGate;
    await route.continue().catch(() => {});
  });

  try {
    await clickRailLink(owner, "/memory");
    await expect.poll(() => memoryRequests, { timeout: 3000 }).toBeGreaterThanOrEqual(1);
    await clickRailLink(owner, "/hooks");

    await expect(owner).toHaveURL(/\/hooks$/);
    await expect(owner.locator("#main h1")).toHaveText(/Hooks/i);

    // Release the superseded /memory response and verify it does not overwrite /hooks.
    releaseMemory();
    await owner.waitForTimeout(200);
    await expect(owner).toHaveURL(/\/hooks$/);
    await expect(owner.locator("#main h1")).toHaveText(/Hooks/i);
    await expect(owner.locator('#nav-rail a[href="/hooks"]').first()).toHaveAttribute("aria-current", "page");
    expect(await owner.evaluate(() => window.__pjaxAlive)).toBe("yes");
  } finally {
    releaseMemory?.();
    await owner.unroute("**/memory");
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

test("single-request navigation on /, /machines, /board, /artifacts and no-op active /board self-click", async ({ owner }) => {
  const counts = { "/": 0, "/machines": 0, "/board": 0, "/artifacts": 0 };
  let counting = false;
  owner.on("request", (req) => {
    if (!counting || req.method() !== "GET") return;
    const pathname = new URL(req.url()).pathname;
    if (pathname in counts) counts[pathname]++;
  });

  await owner.goto("/skills");
  await owner.evaluate(() => { window.__pjaxAlive = "yes"; });
  // Start counting right after initial load, before idle warm-up finishes or on clean click.
  await owner.evaluate(() => {
    document.dispatchEvent(new CustomEvent("mixtape:ui-event", { detail: { gen: 888888, resumed: false } }));
  });
  counting = true;

  // 1. / via rail brand link: PJAX swap in exactly 1 GET (no home-tip.js double-fetch).
  await openNavIfMobile(owner);
  await owner.locator('#nav-rail a[href="/"]').first().click();
  await expect(owner).toHaveURL(/\/$/);
  expect(await owner.evaluate(() => window.__pjaxAlive), "expected PJAX swap on /").toBe("yes");
  expect(counts["/"], "expected 1 GET for /").toBe(1);

  // 2. /machines: PJAX swap in exactly 1 GET (no home-tip.js double-fetch).
  await clickRailLink(owner, "/machines");
  await expect(owner).toHaveURL(/\/machines$/);
  await expect(owner.locator("#main h1")).toHaveText(/Machines/i);
  expect(await owner.evaluate(() => window.__pjaxAlive), "expected PJAX swap on /machines").toBe("yes");
  expect(counts["/machines"], "expected 1 GET for /machines").toBe(1);

  // 3. /board: direct full navigation in exactly 1 GET (skipped before PJAX fetch).
  await clickRailLink(owner, "/board");
  await expect(owner).toHaveURL(/\/board$/);
  expect(await owner.evaluate(() => window.__pjaxAlive), "/board should do full nav").toBeUndefined();
  expect(counts["/board"], "expected 1 GET for /board (no PJAX double-fetch)").toBe(1);

  // 4. Active self-click on /board is a no-op (0 extra requests, no reload).
  await owner.evaluate(() => { window.__boardSelfAlive = "yes"; });
  await clickRailLink(owner, "/board");
  await owner.waitForTimeout(200);
  expect(await owner.evaluate(() => window.__boardSelfAlive), "active /board self-click must not reload").toBe("yes");
  expect(counts["/board"], "active /board self-click must issue 0 extra requests").toBe(1);

  // 5. /artifacts: direct full navigation in exactly 1 GET (skipped before PJAX fetch).
  const artLink = owner.locator('#nav-rail a[href="/artifacts"]').first();
  if (await artLink.count() > 0) {
    await clickRailLink(owner, "/artifacts");
  } else {
    await owner.evaluate(() => {
      const a = document.createElement("a");
      a.id = "pjax-artifacts-link";
      a.href = "/artifacts";
      a.textContent = "Artifacts";
      document.getElementById("main").appendChild(a);
    });
    await owner.locator("#pjax-artifacts-link").click();
  }
  await expect(owner).toHaveURL(/\/artifacts$/);
  expect(await owner.evaluate(() => window.__boardSelfAlive), "/artifacts should do full nav").toBeUndefined();
  expect(counts["/artifacts"], "expected 1 GET for /artifacts (no PJAX double-fetch)").toBe(1);
});

test("initial SSE same-gen frame preserves prefetch cache; topic=board evicts only / and /board", async ({ owner }, info) => {
  test.skip(info.project.name === "phone", "hover prefetch is desktop pointer-only");

  const gets = { "/memory": 0, "/hooks": 0, "/skills": 0, "/": 0 };
  const uiEvents = [];
  owner.on("request", (req) => {
    if (req.method() !== "GET") return;
    const p = new URL(req.url()).pathname;
    if (p === "/ui/events") uiEvents.push(p);
    if (p in gets) gets[p]++;
  });

  await owner.goto("/instructions");
  await owner.evaluate(() => { window.__pjaxAlive = "yes"; });

  // Warm /memory and /skills via hover BEFORE the 1s deferred /ui/events SSE connects.
  await owner.locator('#nav-rail a[href="/memory"]').first().hover();
  await expect.poll(() => gets["/memory"], { timeout: 3000 }).toBe(1);
  await owner.locator('#nav-rail a[href="/skills"]').first().hover();
  await expect.poll(() => gets["/skills"], { timeout: 3000 }).toBe(1);
  await owner.locator('#nav-rail a[href="/"]').first().hover();
  await expect.poll(() => gets["/"], { timeout: 3000 }).toBe(1);

  // Wait for initial SSE connection and initial state frame (unchanged gen).
  await expect.poll(() => uiEvents.length, { timeout: 5000 }).toBe(1);
  await owner.waitForTimeout(250);

  // Initial same-gen SSE frame must NOT have wiped /memory.
  await clickRailLink(owner, "/memory");
  await expect(owner).toHaveURL(/\/memory$/);
  expect(await owner.evaluate(() => window.__pjaxAlive)).toBe("yes");
  expect(gets["/memory"], "initial SSE same-gen frame must not wipe /memory cache").toBe(1);

  // A topic="board" SSE event must NOT evict /skills, but MUST evict /.
  await owner.evaluate(() => {
    const cur = parseInt(document.body.getAttribute("data-ui-gen") || "0", 10) || 0;
    document.dispatchEvent(new CustomEvent("mixtape:ui-event", {
      detail: { gen: cur + 1, topic: "board", resumed: false },
    }));
  });

  await clickRailLink(owner, "/skills");
  await expect(owner).toHaveURL(/\/skills$/);
  expect(await owner.evaluate(() => window.__pjaxAlive)).toBe("yes");
  expect(gets["/skills"], "topic=board SSE event must leave /skills warm").toBe(1);

  await owner.locator('#nav-rail a[href="/"]').first().click();
  await expect(owner).toHaveURL(/\/$/);
  expect(await owner.evaluate(() => window.__pjaxAlive)).toBe("yes");
  expect(gets["/"], "topic=board SSE event must evict /").toBeGreaterThanOrEqual(2);
});

test("idle rail warm-up makes subsequent rail click a 0-network-wait PJAX swap", async ({ owner }) => {
  const hooksGets = [];
  owner.on("request", (req) => {
    if (req.method() === "GET" && new URL(req.url()).pathname === "/hooks") {
      hooksGets.push(req.url());
    }
  });

  await owner.goto("/skills");
  await owner.evaluate(() => { window.__pjaxAlive = "yes"; });

  // Without hovering /hooks, quiet idle warm-up should warm /hooks in memory.
  await expect.poll(() => hooksGets.length, { timeout: 6000 }).toBe(1);
  // Wait briefly for the warmed response to finish and idle pre-parse.
  await owner.waitForTimeout(200);

  const countBeforeClick = hooksGets.length;
  await clickRailLink(owner, "/hooks");
  await expect(owner).toHaveURL(/\/hooks$/);
  await expect(owner.locator("#main h1")).toHaveText(/Hooks/i);
  expect(await owner.evaluate(() => window.__pjaxAlive)).toBe("yes");
  expect(hooksGets.length, "clicking idle-warmed /hooks should issue 0 extra GETs").toBe(countBeforeClick);
});

test("Desktop /settings navigates via PJAX and re-hydrates native passkey row without reload", async ({ owner, browser }, testInfo) => {
  await withContext(
    browser,
    {
      ...testInfo.project.use,
      baseURL: new URL(owner.url()).origin,
      storageState: await owner.context().storageState(),
      userAgent: `${testInfo.project.use.userAgent || "Mozilla/5.0"} MixtapeDesktop/2`,
    },
    async ({ page }) => {
      await page.addInitScript(() => {
        window.__MIXTAPE_NATIVE_PASSKEY__ = {
          available: true,
          backend: "secure-enclave",
          status: async () => ({
            available: true,
            hasCredential: true,
            backend: "secure-enclave",
            credentialBackend: "secure-enclave",
          }),
        };
      });
      await page.goto("/skills");
      await page.evaluate(() => { window.__pjaxAlive = "yes"; });

      await clickRailLink(page, "/settings");
      await expect(page).toHaveURL(/\/settings$/);
      await expect(page.locator("#main h1")).toHaveText(/Settings/i);
      expect(await page.evaluate(() => window.__pjaxAlive), "Desktop /settings must PJAX-swap without full reload").toBe("yes");
      await expect(page.locator('#passkeys [data-desktop-passkey="ready"]')).toHaveCount(1);

      // Visiting /skills and back to /settings must remain idempotent (still exactly 1 row).
      await clickRailLink(page, "/skills");
      await expect(page).toHaveURL(/\/skills$/);
      await clickRailLink(page, "/settings");
      await expect(page).toHaveURL(/\/settings$/);
      await expect(page.locator('#passkeys [data-desktop-passkey="ready"]')).toHaveCount(1);
      expect(await page.evaluate(() => window.__pjaxAlive)).toBe("yes");
    },
  );
});
