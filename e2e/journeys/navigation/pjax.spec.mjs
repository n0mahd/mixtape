// Zero-reload <main> navigation (PJAX) and in-memory hover/pointerdown prefetch.
// Verifies that navigating across Hub sections keeps the persistent left rail, the single
// /ui/events SSE stream, and #rail-update alive with zero extra /updates/status fetches,
// zero console/CSP errors, clean Back/Forward history, cache invalidation on mutation,
// safe fallback for pages requiring unloaded/page-bound scripts, and zero-JS parity.

import { test, expect, withContext, allowConsole } from "../../lib/owner.mjs";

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

test("single-request navigation on /, /machines, /agents, /artifacts, /board and no-op active /board self-click", async ({ owner }) => {
  const counts = { "/": 0, "/machines": 0, "/agents": 0, "/artifacts": 0, "/board": 0 };
  const uiEvents = [];
  let counting = false;
  owner.on("request", (req) => {
    if (req.method() !== "GET") return;
    const pathname = new URL(req.url()).pathname;
    if (pathname === "/ui/events") uiEvents.push(pathname);
    if (!counting) return;
    if (pathname in counts) counts[pathname]++;
  });

  await owner.goto("/skills");
  await owner.evaluate(() => { window.__pjaxAlive = "yes"; });
  // Wait for /ui/events SSE to establish once so we can verify zero SSE teardown across PJAX swaps.
  await expect.poll(() => uiEvents.length, { timeout: 5000 }).toBe(1);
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

  // 3. /agents: PJAX swap in exactly 1 GET, zero reload, zero SSE teardown (lazy-loads agents.js).
  await clickRailLink(owner, "/agents");
  await expect(owner).toHaveURL(/\/agents$/);
  await expect(owner.locator("#main h1")).toHaveText(/Agents/i);
  expect(await owner.evaluate(() => window.__pjaxAlive), "expected PJAX swap on /agents").toBe("yes");
  expect(counts["/agents"], "expected 1 GET for /agents").toBe(1);

  // 4. /artifacts: PJAX swap in exactly 1 GET, zero reload, zero SSE teardown (lazy-loads artifacts.js).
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
  expect(await owner.evaluate(() => window.__pjaxAlive), "expected PJAX swap on /artifacts").toBe("yes");
  expect(counts["/artifacts"], "expected 1 GET for /artifacts").toBe(1);
  expect(uiEvents.length, "PJAX swaps across /, /machines, /agents, /artifacts must not tear down SSE").toBe(1);

  // 5. /artifacts/{slug} detail pages must still do full navigation for iframe CSP isolation.
  allowConsole(owner, /404|Failed to load resource/i);
  await owner.evaluate(() => {
    const a = document.createElement("a");
    a.id = "pjax-artifact-detail-link";
    a.href = "/artifacts/pjax-iframe-isolation-check";
    a.textContent = "Artifact detail";
    document.getElementById("main").appendChild(a);
  });
  await owner.locator("#pjax-artifact-detail-link").click();
  await expect(owner).toHaveURL(/\/artifacts\/pjax-iframe-isolation-check$/);
  expect(await owner.evaluate(() => window.__pjaxAlive), "/artifacts/{slug} must do full nav for iframe CSP").toBeUndefined();

  // 6. /board: direct full navigation in exactly 1 GET (skipped before PJAX fetch).
  await owner.evaluate(() => { window.__preBoardAlive = "yes"; });
  await clickRailLink(owner, "/board");
  await expect(owner).toHaveURL(/\/board$/);
  expect(await owner.evaluate(() => window.__preBoardAlive), "/board should do full nav").toBeUndefined();
  expect(counts["/board"], "expected 1 GET for /board (no PJAX double-fetch)").toBe(1);

  // 7. Active self-click on /board is a no-op (0 extra requests, no reload).
  await owner.evaluate(() => { window.__boardSelfAlive = "yes"; });
  await clickRailLink(owner, "/board");
  await owner.waitForTimeout(200);
  expect(await owner.evaluate(() => window.__boardSelfAlive), "active /board self-click must not reload").toBe("yes");
  expect(counts["/board"], "active /board self-click must issue 0 extra requests").toBe(1);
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

test("idle rail warm-up aborts immediately on /signin redirect or error without draining remaining rail links", async ({ owner, browser }, testInfo) => {
  const railSections = new Set(["/", "/instructions", "/memory", "/hooks", "/mcp", "/machines", "/settings", "/cookies", "/subagents"]);

  // 1. Expired session redirecting to /signin aborts warm-up immediately.
  await withContext(
    browser,
    {
      ...testInfo.project.use,
      baseURL: new URL(owner.url()).origin,
      storageState: await owner.context().storageState(),
    },
    async ({ context, page }) => {
      const redirectWarms = [];
      await page.route("**/*", async (route) => {
        const req = route.request();
        const pathname = new URL(req.url()).pathname;
        if (req.method() === "GET" && railSections.has(pathname)) {
          redirectWarms.push(pathname);
          await route.fulfill({
            status: 302,
            headers: { location: "/signin?next=" + encodeURIComponent(pathname) },
          });
          return;
        }
        await route.continue();
      });

      await page.goto("/skills");
      await expect(page.locator("#main h1")).toHaveText(/Skills/i);
      // Expire the session cookie so following 302 -> /signin lands on the real /signin page.
      await context.clearCookies();

      const eligibleRailCount = await page.evaluate(() => {
        const skip = ["/skills", "/board", "/artifacts", "/signin", "/signout"];
        const seen = new Set();
        document.querySelectorAll("#nav-rail a[href]").forEach((a) => {
          const href = a.getAttribute("href") || "";
          if (href.startsWith("/") && !skip.some((p) => href === p || href.startsWith(p + "/"))) {
            seen.add(href);
          }
        });
        return seen.size;
      });
      expect(eligibleRailCount).toBeGreaterThanOrEqual(5);

      await expect.poll(() => redirectWarms.length, { timeout: 5000 }).toBeGreaterThanOrEqual(1);
      await page.waitForTimeout(700);
      expect(redirectWarms.length, `warm-up should abort on /signin redirect instead of draining rail (${redirectWarms.join(", ")})`).toBeLessThanOrEqual(2);
      expect(redirectWarms.length).toBeLessThan(eligibleRailCount);
    },
  );

  // 2. Hub 500 error aborts warm-up immediately.
  allowConsole(owner, /500|Failed to load resource/i);
  const errorWarms = [];
  const errorHandler = async (route) => {
    const req = route.request();
    const pathname = new URL(req.url()).pathname;
    if (req.method() === "GET" && railSections.has(pathname)) {
      errorWarms.push(pathname);
      await route.fulfill({
        status: 500,
        contentType: "text/plain; charset=utf-8",
        body: "hub unhealthy",
      });
      return;
    }
    await route.continue();
  };
  await owner.route("**/*", errorHandler);
  try {
    await owner.goto("/skills");
    await expect(owner.locator("#main h1")).toHaveText(/Skills/i);

    await expect.poll(() => errorWarms.length, { timeout: 5000 }).toBeGreaterThanOrEqual(1);
    await owner.waitForTimeout(700);
    expect(errorWarms.length, `warm-up should abort on 500 error instead of draining rail (${errorWarms.join(", ")})`).toBeLessThanOrEqual(2);
  } finally {
    await owner.unroute("**/*", errorHandler);
  }
});

test("stale cached PJAX hit never rewinds body[data-ui-gen], lastKnownGen, or live #nav-rail Board badge", async ({ owner }) => {
  const gets = { "/skills": 0, "/memory": 0 };
  let uiEvents = 0;
  owner.on("request", (req) => {
    if (req.method() !== "GET") return;
    const p = new URL(req.url()).pathname;
    if (p === "/ui/events") uiEvents++;
    if (p in gets) gets[p]++;
  });

  await owner.goto("/instructions");
  await expect(owner.locator("#main h1")).toHaveText(/Instructions/i);
  await owner.evaluate(() => { window.__pjaxAlive = "yes"; });

  const genN = await owner.evaluate(() => parseInt(document.body.getAttribute("data-ui-gen") || "0", 10));
  expect(Number.isFinite(genN) && genN > 0).toBe(true);
  const genNext = genN + 1;

  // Wait for idle rail warm-up and initial deferred /ui/events SSE frame at gen N so the
  // initial gen N SSE frame cannot race with our synthetic gen N+1 board event below.
  await expect.poll(() => gets["/skills"], { timeout: 6000 }).toBe(1);
  await expect.poll(() => gets["/memory"], { timeout: 6000 }).toBe(1);
  await expect.poll(() => uiEvents, { timeout: 5000 }).toBeGreaterThanOrEqual(1);
  await owner.waitForTimeout(200);

  // Intercept GET / so navigating to / returns fresh gen N+1 HTML with an updated
  // #nav-rail /board badge ("2") and updated hub status dot class.
  const homeHandler = async (route) => {
    const req = route.request();
    const u = new URL(req.url());
    if (req.method() !== "GET" || u.pathname !== "/") {
      await route.continue();
      return;
    }
    const resp = await route.fetch();
    let html = await resp.text();
    html = html.replace(/data-ui-gen="[0-9]+"/, `data-ui-gen="${genNext}"`);
    html = html.replace(
      /(<a\b[^>]*href="\/board"[^>]*>)([\s\S]*?)(<\/a>)/,
      (_m, open, inner, close) => {
        const cleaned = inner.replace(/<span class="nav-badge"[^>]*>[\s\S]*?<\/span>/g, "");
        return `${open}${cleaned}<span class="nav-badge" aria-label="2 waiting on you">2</span>${close}`;
      },
    );
    await route.fulfill({
      status: resp.status(),
      headers: resp.headers(),
      body: html,
    });
  };
  await owner.route("**/*", homeHandler);

  try {
    // Board SSE at gen N+1 advances lastKnownGen and evicts / while leaving /skills and /memory warm at gen N.
    await owner.evaluate((next) => {
      document.dispatchEvent(new CustomEvent("mixtape:ui-event", {
        detail: { gen: next, topic: "board", resumed: false },
      }));
    }, genNext);

    // Navigate to /: fetches fresh gen N+1 HTML and updates live shell chrome + Board badge.
    await clickRailLink(owner, "/");
    await expect(owner).toHaveURL(/\/$/);
    expect(await owner.evaluate(() => window.__pjaxAlive)).toBe("yes");
    await expect(owner.locator("body")).toHaveAttribute("data-ui-gen", String(genNext));
    await expect(owner.locator('#nav-rail a[href="/board"] .nav-badge')).toHaveText("2");

    // Click warm /skills (cached at stale gen N): 0 extra network GETs, and neither
    // body[data-ui-gen] nor the live #nav-rail Board badge may rewind!
    const skillsBefore = gets["/skills"];
    await clickRailLink(owner, "/skills");
    await expect(owner).toHaveURL(/\/skills$/);
    await expect(owner.locator("#main h1")).toHaveText(/Skills/i);
    expect(await owner.evaluate(() => window.__pjaxAlive)).toBe("yes");
    expect(gets["/skills"], "expected warm cache hit on /skills").toBe(skillsBefore);
    await expect(owner.locator("body")).toHaveAttribute("data-ui-gen", String(genNext));
    await expect(owner.locator('#nav-rail a[href="/board"] .nav-badge')).toHaveText("2");

    // Prove lastKnownGen also did not rewind to genN: a non-board SSE event at genNext
    // must be treated as unchanged (no-op) and keep /memory warm in cache.
    const memoryBefore = gets["/memory"];
    await owner.evaluate((next) => {
      document.dispatchEvent(new CustomEvent("mixtape:ui-event", {
        detail: { gen: next, topic: "all", resumed: false },
      }));
    }, genNext);
    await clickRailLink(owner, "/memory");
    await expect(owner).toHaveURL(/\/memory$/);
    await expect(owner.locator("#main h1")).toHaveText(/Memory/i);
    expect(gets["/memory"], "lastKnownGen must not rewind (genNext event should not wipe /memory)").toBe(memoryBefore);
    await expect(owner.locator("body")).toHaveAttribute("data-ui-gen", String(genNext));
    await expect(owner.locator('#nav-rail a[href="/board"] .nav-badge')).toHaveText("2");
  } finally {
    await owner.unroute("**/*", homeHandler);
  }
});

test("data-base prefixed LocalMode PJAX swaps <main>, preserves BASE in pushState, and subscribes SSE to BASE/ui/events", async ({ owner }) => {
  const BASE = "/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef";
  const ssePaths = [];
  const fetchedPaths = [];

  await owner.goto("/skills");
  const assets = await owner.evaluate(() => ({
    css: document.querySelector('link[rel="stylesheet"][href*="mixtape.css"]')?.getAttribute("href") || "",
    js: document.querySelector('script[src*="mixtape.js"]')?.getAttribute("src") || "",
  }));

  const makeLocalPage = (section, title) => `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>${title} · Mixtape</title>
<link rel="stylesheet" href="${BASE}${assets.css}">
<script src="${BASE}${assets.js}"></script>
</head>
<body data-base="${BASE}" data-ui-gen="5">
<div class="frame">
  <header class="mobile-bar">
    <button type="button" class="rail-toggle" aria-label="Open navigation" aria-expanded="false" aria-controls="nav-rail"></button>
    <a class="brand" href="${BASE}/">MIXTAPE</a>
  </header>
  <nav id="nav-rail" class="rail" aria-label="Mixtape sections">
    <div class="rail-inner">
      <div class="rail-head"><a class="brand" href="${BASE}/">MIXTAPE</a></div>
      <ul class="nav">
        <li><a href="${BASE}/skills"${section === "/skills" ? ' class="active" aria-current="page"' : ""}>Skills</a></li>
        <li><a href="${BASE}/memory"${section === "/memory" ? ' class="active" aria-current="page"' : ""}>Memory</a></li>
        <li><a href="${BASE}/hooks"${section === "/hooks" ? ' class="active" aria-current="page"' : ""}>Hooks</a></li>
      </ul>
      <div class="rail-foot">
        <span class="live-pill" data-sync="synced"><span class="led live"></span><span class="label">Local · Online</span></span>
      </div>
    </div>
  </nav>
  <main id="main"><div class="page-inner"><h1>${title}</h1><a id="skip-signin-link" href="${BASE}/signin">Sign in</a></div></main>
</div>
</body>
</html>`;

  const localRouteHandler = async (route) => {
    const req = route.request();
    const u = new URL(req.url());
    if (!u.pathname.startsWith(BASE)) {
      await route.continue();
      return;
    }
    const stripped = u.pathname.slice(BASE.length) || "/";
    if (stripped.startsWith("/static/")) {
      const resp = await route.fetch({ url: u.origin + stripped });
      await route.fulfill({ response: resp });
      return;
    }
    if (stripped === "/ui/events") {
      ssePaths.push(u.pathname);
      await route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        headers: { "Cache-Control": "no-store" },
        body: 'event: state\ndata: {"gen":5}\n\n',
      });
      return;
    }
    fetchedPaths.push(u.pathname);
    if (stripped === "/") {
      await route.fulfill({ status: 200, contentType: "text/html; charset=utf-8", body: makeLocalPage("/", "Home") });
      return;
    }
    if (stripped === "/skills") {
      await route.fulfill({ status: 200, contentType: "text/html; charset=utf-8", body: makeLocalPage("/skills", "Skills") });
      return;
    }
    if (stripped === "/memory") {
      await route.fulfill({ status: 200, contentType: "text/html; charset=utf-8", body: makeLocalPage("/memory", "Memory") });
      return;
    }
    if (stripped === "/hooks") {
      await route.fulfill({ status: 200, contentType: "text/html; charset=utf-8", body: makeLocalPage("/hooks", "Hooks") });
      return;
    }
    if (stripped === "/signin") {
      await route.fulfill({ status: 200, contentType: "text/html; charset=utf-8", body: "<!doctype html><html><body><h1>Signin full nav</h1></body></html>" });
      return;
    }
    await route.fulfill({ status: 404, contentType: "text/plain", body: "not found" });
  };

  await owner.route("**/*", localRouteHandler);
  try {
    await owner.goto(`${BASE}/skills`);
    await expect(owner.locator("#main h1")).toHaveText("Skills");
    await owner.evaluate(() => { window.__localPjaxAlive = "yes"; });

    // Wait for SSE to connect to BASE + "/ui/events".
    await expect.poll(() => ssePaths.length, { timeout: 5000 }).toBeGreaterThanOrEqual(1);
    expect(ssePaths[0]).toBe(`${BASE}/ui/events`);

    // PJAX-navigate to BASE + "/memory": zero reload, BASE preserved in URL.
    await clickRailLink(owner, `${BASE}/memory`);
    await expect(owner).toHaveURL(new RegExp(`${BASE}/memory$`));
    await expect(owner.locator("#main h1")).toHaveText("Memory");
    expect(await owner.evaluate(() => window.__localPjaxAlive)).toBe("yes");

    // PJAX-navigate to BASE + "/hooks" then Back to BASE + "/memory".
    await clickRailLink(owner, `${BASE}/hooks`);
    await expect(owner).toHaveURL(new RegExp(`${BASE}/hooks$`));
    await expect(owner.locator("#main h1")).toHaveText("Hooks");
    expect(await owner.evaluate(() => window.__localPjaxAlive)).toBe("yes");

    await owner.goBack();
    await expect(owner).toHaveURL(new RegExp(`${BASE}/memory$`));
    await expect(owner.locator("#main h1")).toHaveText("Memory");
    expect(await owner.evaluate(() => window.__localPjaxAlive)).toBe("yes");

    // Skip-prefix under BASE (BASE + "/signin") must force a full browser navigation.
    await Promise.all([
      owner.waitForNavigation(),
      owner.locator("#skip-signin-link").click(),
    ]);
    await expect(owner).toHaveURL(new RegExp(`${BASE}/signin$`));
    expect(await owner.evaluate(() => window.__localPjaxAlive)).toBeUndefined();
  } finally {
    await owner.unroute("**/*", localRouteHandler);
  }
});

test("LocalMode PJAX syncs View live on Hub link across navigations, absence, and invalid schemes", async ({ owner }) => {
  const BASE = "/fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210";
  const HUB = "https://hub.example.test";

  await owner.goto("/skills");
  const assets = await owner.evaluate(() => ({
    css: document.querySelector('link[rel="stylesheet"][href*="mixtape.css"]')?.getAttribute("href") || "",
    js: document.querySelector('script[src*="mixtape.js"]')?.getAttribute("src") || "",
  }));

  const makeLocalPage = (section, title, liveHref) => `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>${title} · Mixtape</title>
<link rel="stylesheet" href="${BASE}${assets.css}">
<script src="${BASE}${assets.js}"></script>
</head>
<body data-base="${BASE}" data-ui-gen="9">
<div class="frame">
  <header class="mobile-bar">
    <button type="button" class="rail-toggle" aria-label="Open navigation" aria-expanded="false" aria-controls="nav-rail"></button>
    <a class="brand" href="${BASE}/">MIXTAPE</a>
  </header>
  <nav id="nav-rail" class="rail" aria-label="Mixtape sections">
    <div class="rail-inner">
      <div class="rail-head"><a class="brand" href="${BASE}/">MIXTAPE</a></div>
      <ul class="nav">
        <li><a href="${BASE}/skills"${section === "/skills" ? ' class="active" aria-current="page"' : ""}>Skills</a></li>
        <li><a href="${BASE}/memory"${section === "/memory" ? ' class="active" aria-current="page"' : ""}>Memory</a></li>
        <li><a href="${BASE}/hooks"${section === "/hooks" ? ' class="active" aria-current="page"' : ""}>Hooks</a></li>
        <li><a href="${BASE}/mcp"${section === "/mcp" ? ' class="active" aria-current="page"' : ""}>MCP</a></li>
      </ul>
      <div class="rail-foot">
        <span class="live-pill" data-sync="synced"><span class="led live"></span><span class="label">Local · Online</span></span>
        ${liveHref ? `<a class="foot-link" data-live-href href="${liveHref}" title="View live on Hub" aria-label="View live on Hub"><span class="label">View live on Hub</span></a>` : ""}
        <div class="theme-switch" role="group" aria-label="Appearance"></div>
      </div>
    </div>
  </nav>
  <main id="main"><div class="page-inner"><h1>${title}</h1></div></main>
</div>
</body>
</html>`;

  const routeHandler = async (route) => {
    const u = new URL(route.request().url());
    if (!u.pathname.startsWith(BASE)) {
      await route.continue();
      return;
    }
    const stripped = u.pathname.slice(BASE.length) || "/";
    if (stripped.startsWith("/static/")) {
      const resp = await route.fetch({ url: u.origin + stripped });
      await route.fulfill({ response: resp });
      return;
    }
    if (stripped === "/ui/events") {
      await route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        headers: { "Cache-Control": "no-store" },
        body: 'event: state\ndata: {"gen":9}\n\n',
      });
      return;
    }
    if (stripped === "/skills") {
      await route.fulfill({ status: 200, contentType: "text/html; charset=utf-8", body: makeLocalPage("/skills", "Skills", `${HUB}/skills?live=1`) });
      return;
    }
    if (stripped === "/memory") {
      await route.fulfill({ status: 200, contentType: "text/html; charset=utf-8", body: makeLocalPage("/memory", "Memory", `${HUB}/memory?live=1`) });
      return;
    }
    if (stripped === "/hooks") {
      // Simulate page without View live on Hub (e.g. HubOrigin absent).
      await route.fulfill({ status: 200, contentType: "text/html; charset=utf-8", body: makeLocalPage("/hooks", "Hooks", "") });
      return;
    }
    if (stripped === "/mcp") {
      // Simulate invalid non-http(s) scheme that must be rejected and never rendered.
      await route.fulfill({ status: 200, contentType: "text/html; charset=utf-8", body: makeLocalPage("/mcp", "MCP", "javascript:alert(1)") });
      return;
    }
    await route.fulfill({ status: 404, contentType: "text/plain", body: "not found" });
  };

  await owner.route("**/*", routeHandler);
  try {
    await owner.goto(`${BASE}/skills`);
    await expect(owner.locator("#main h1")).toHaveText("Skills");
    await owner.evaluate(() => { window.__liveSyncAlive = "yes"; });

    const liveLink = owner.locator("#nav-rail .rail-foot a[data-live-href]");
    await expect(liveLink).toHaveCount(1);
    await expect(liveLink).toHaveAttribute("href", `${HUB}/skills?live=1`);

    // PJAX to /memory: View live on Hub updates href without reload.
    await clickRailLink(owner, `${BASE}/memory`);
    await expect(owner).toHaveURL(new RegExp(`${BASE}/memory$`));
    await expect(owner.locator("#main h1")).toHaveText("Memory");
    await expect(liveLink).toHaveCount(1);
    await expect(liveLink).toHaveAttribute("href", `${HUB}/memory?live=1`);
    expect(await owner.evaluate(() => window.__liveSyncAlive)).toBe("yes");

    // PJAX to /hooks (no data-live-href): link is removed cleanly.
    await clickRailLink(owner, `${BASE}/hooks`);
    await expect(owner).toHaveURL(new RegExp(`${BASE}/hooks$`));
    await expect(owner.locator("#main h1")).toHaveText("Hooks");
    await expect(liveLink).toHaveCount(0);
    expect(await owner.evaluate(() => window.__liveSyncAlive)).toBe("yes");

    // PJAX back to /skills: link is reinserted before .theme-switch with updated href.
    await clickRailLink(owner, `${BASE}/skills`);
    await expect(owner).toHaveURL(new RegExp(`${BASE}/skills$`));
    await expect(owner.locator("#main h1")).toHaveText("Skills");
    await expect(liveLink).toHaveCount(1);
    await expect(liveLink).toHaveAttribute("href", `${HUB}/skills?live=1`);
    const beforeTheme = await owner.evaluate(() => {
      const live = document.querySelector("#nav-rail .rail-foot a[data-live-href]");
      const theme = document.querySelector("#nav-rail .rail-foot .theme-switch");
      return !!(live && theme && (live.compareDocumentPosition(theme) & Node.DOCUMENT_POSITION_FOLLOWING));
    });
    expect(beforeTheme).toBe(true);
    expect(await owner.evaluate(() => window.__liveSyncAlive)).toBe("yes");

    // PJAX to /mcp (javascript: live href): rejected and removed cleanly.
    await clickRailLink(owner, `${BASE}/mcp`);
    await expect(owner).toHaveURL(new RegExp(`${BASE}/mcp$`));
    await expect(owner.locator("#main h1")).toHaveText("MCP");
    await expect(liveLink).toHaveCount(0);
    expect(await owner.evaluate(() => window.__liveSyncAlive)).toBe("yes");
  } finally {
    await owner.unroute("**/*", routeHandler);
  }
});

test("additional PJAX-safe rail routes (/routines, /cookies, /machines, /agents, /artifacts) swap without reload or double-fetch", async ({ owner }) => {
  // Ensure Cookies is enabled so /cookies appears as a real rail link.
  await owner.goto("/cookies");
  const turnOn = owner.getByRole("button", { name: "Turn on…" });
  if ((await turnOn.count()) > 0) {
    await turnOn.click();
    await expect(owner.getByRole("heading", { name: "Machines", level: 2 })).toBeVisible();
  }

  const targets = [
    { href: "/routines", titleRe: /Routines/i },
    { href: "/cookies", titleRe: /Cookies/i },
    { href: "/machines", titleRe: /Machines/i },
    { href: "/agents", titleRe: /Agents/i },
  ];
  if ((await owner.locator('#nav-rail a[href="/artifacts"]').count()) > 0) {
    targets.push({ href: "/artifacts", titleRe: /Artifacts/i });
  }
  const counts = Object.fromEntries(targets.map((t) => [t.href, 0]));
  let counting = false;

  const onReq = (req) => {
    if (!counting || req.method() !== "GET") return;
    const pathname = new URL(req.url()).pathname;
    if (pathname in counts) counts[pathname]++;
  };
  owner.on("request", onReq);

  try {
    await owner.goto("/skills");
    await expect(owner.locator("#main h1")).toHaveText(/Skills/i);
    await owner.evaluate(() => {
      window.__pjaxExtendedAlive = "yes";
      // Evict any warmed cache entries so each click must issue exactly 1 GET (never 2).
      document.dispatchEvent(new CustomEvent("mixtape:ui-event", { detail: { gen: 777777, resumed: false } }));
    });
    counting = true;

    for (const stop of targets) {
      await clickRailLink(owner, stop.href);
      await expect(owner).toHaveURL(new RegExp(`${stop.href}$`));
      await expect(owner.locator("#main h1")).toHaveText(stop.titleRe);
      await expect(owner.locator(`#nav-rail a[href="${stop.href}"]`).first()).toHaveAttribute("aria-current", "page");
      expect(await owner.evaluate(() => window.__pjaxExtendedAlive), `full reload happened on ${stop.href}`).toBe("yes");
      expect(counts[stop.href], `expected exactly 1 GET (zero double-fetch) on ${stop.href}`).toBe(1);
    }

    // Back and Forward across the last two stops keep the page alive.
    const prevStop = targets[targets.length - 2];
    const prevPrevStop = targets[targets.length - 3];
    await owner.goBack();
    await expect(owner).toHaveURL(new RegExp(`${prevStop.href}$`));
    await expect(owner.locator("#main h1")).toHaveText(prevStop.titleRe);
    expect(await owner.evaluate(() => window.__pjaxExtendedAlive)).toBe("yes");

    await owner.goBack();
    await expect(owner).toHaveURL(new RegExp(`${prevPrevStop.href}$`));
    await expect(owner.locator("#main h1")).toHaveText(prevPrevStop.titleRe);
    expect(await owner.evaluate(() => window.__pjaxExtendedAlive)).toBe("yes");

    await owner.goForward();
    await expect(owner).toHaveURL(new RegExp(`${prevStop.href}$`));
    await expect(owner.locator("#main h1")).toHaveText(prevStop.titleRe);
    expect(await owner.evaluate(() => window.__pjaxExtendedAlive)).toBe("yes");
  } finally {
    owner.off("request", onReq);
  }
});
