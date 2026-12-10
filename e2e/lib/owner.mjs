// The owner in a real browser: a Chromium context with a virtual passkey authenticator
// (CDP WebAuthn), so enrolment, sign-in and signing an update run the real ceremonies.
// Also the evidence helpers every journey uses.

import path from "node:path";
import { test as base, devices, expect } from "@playwright/test";
import { createWorld, destroyWorld } from "./world.mjs";

/** Adds a virtual authenticator to `page`, optionally holding credentials from another. */
export async function addAuthenticator(page, credentials = []) {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("WebAuthn.enable", { enableUI: false });
  const { authenticatorId } = await cdp.send("WebAuthn.addVirtualAuthenticator", {
    options: {
      protocol: "ctap2",
      transport: "internal",
      hasResidentKey: true,
      hasUserVerification: true,
      isUserVerified: true,
      automaticPresenceSimulation: true,
    },
  });
  for (const credential of credentials)
    await cdp.send("WebAuthn.addCredential", { authenticatorId, credential });
  // Methods read `this.authenticatorId`, which a journey may replace (swapAuthenticator).
  return {
    cdp,
    authenticatorId,
    async credentials() {
      return (await cdp.send("WebAuthn.getCredentials", { authenticatorId: this.authenticatorId })).credentials;
    },
    /** Makes the next ceremony fail as if the owner cancelled the prompt. */
    refuse(on = true) {
      return cdp.send("WebAuthn.setUserVerified", { authenticatorId: this.authenticatorId, isUserVerified: !on });
    },
  };
}

/** Collects console errors, page errors and CSP violations; journeys assert none. */
export function watchConsole(page) {
  const problems = [];
  page.on("console", (m) => {
    if (m.type() === "error") problems.push(`console: ${m.text()}`);
  });
  page.on("pageerror", (e) => problems.push(`pageerror: ${e.message}`));
  return problems;
}

const allowed = new WeakMap();

/**
 * Lets the current test expect console lines matching `patterns` on `page`, such as the
 * "Failed to load resource ... 409" Chrome logs when the hub answers a refused save.
 */
export function allowConsole(page, ...patterns) {
  allowed.set(page, [...(allowed.get(page) ?? []), ...patterns]);
}

/** A named full-page screenshot attached to the test report: one per meaningful state. */
export async function shot(page, label) {
  const info = base.info();
  const n = String(info.attachments.filter((a) => a.name.startsWith("step ")).length + 1).padStart(2, "0");
  const slug = label.replace(/[^a-z0-9]+/gi, "-").replace(/^-|-$/g, "").toLowerCase() || "root";
  const file = info.outputPath(`${n}-${slug}.png`);
  await page.screenshot({ path: file, fullPage: true });
  await info.attach(`step ${n}: ${label}`, { path: file, contentType: "image/png" });
}

/**
 * Decision 0040: an update that adds or changes hooks (or trusted passkeys) first shows
 * "Check before sending". By default the owner looks at it (a screenshot in the report)
 * and confirms with Send, so journeys about something else go through it as the owner
 * would. Journeys about the page itself call `manualReview(page)` and drive it by hand.
 */
function autoReview(page) {
  page.on("load", async () => {
    if (page.__manualReview) return;
    let url;
    try {
      url = new URL(page.url());
    } catch {
      return;
    }
    if (!url.pathname.startsWith("/send/review/")) return;
    try {
      await shot(page, "check before sending");
      await page.locator("section[data-pending] [data-action='send']").click();
    } catch {
      // The page moved on (closed, or the journey drove it); nothing to confirm.
    }
  });
}

/** Lets a journey drive "Check before sending" itself. */
export function manualReview(page, on = true) {
  page.__manualReview = on;
}

/**
 * Enrols the first passkey through the first-run screen. The page then checks the new
 * passkey once (the sign-in tap), which turns background sync on (decision 0108).
 */
export async function enrolFirstRun(page, world, name = "Verify laptop") {
  await page.goto(`${world.url}/signin`);
  await page.getByPlaceholder(/Laptop, phone/).fill(name);
  await page.getByRole("button", { name: "Create passkey" }).click();
  await page.waitForURL((u) => !u.pathname.startsWith("/signin"));
}

/**
 * Pause sync from Settings, for journeys about the owner-signed Send (the path while
 * sync is paused) rather than background sync.
 */
async function pauseSyncAtStart(page) {
  await page.goto("/settings#sync");
  await page.locator("#sync").getByRole("button", { name: "Pause sync" }).click();
  await page.locator('#sync[data-sync="paused"]').waitFor();
}

/** Signs in with the passkey the authenticator already holds. */
export async function signIn(page, world, next = "/") {
  await page.goto(`${world.url}/signin?next=${encodeURIComponent(next)}`);
  await page.getByRole("button", { name: /Sign in with a passkey/ }).click();
  await page.waitForURL((u) => !u.pathname.startsWith("/signin"));
}

/** Opens the mobile navigation drawer when on a phone viewport (<= 720px); no-op on desktop. */
export async function openNav(page) {
  const toggle = page.locator(".rail-toggle");
  if (await toggle.isVisible()) {
    if ((await toggle.getAttribute("aria-expanded")) !== "true") await toggle.click();
    await expect(page.locator("#nav-rail")).toBeVisible();
    await expect.poll(() => page.locator("#nav-rail").evaluate((el) => el.getBoundingClientRect().left)).toBeGreaterThanOrEqual(-1);
  }
}

/** Closes the mobile navigation drawer when open on a phone viewport; no-op on desktop. */
export async function closeNav(page) {
  if ((await page.locator("html").getAttribute("data-nav-open")) === "true") {
    await page.keyboard.press("Escape");
    await expect(page.locator("html")).not.toHaveAttribute("data-nav-open", "true");
  }
}

/** Opens a throwaway browser context + page, runs `fn({ context, page })`, and always closes it. */
export async function withContext(browser, opts, fn) {
  const { cookies, ...contextOpts } = opts ?? {};
  const context = await browser.newContext(contextOpts);
  try {
    if (cookies) await context.addCookies(cookies);
    const page = await context.newPage();
    return await fn({ context, page });
  } finally {
    await context.close();
  }
}

/**
 * Captures desktop (1440x900) and phone (390x844) screenshots across light and dark
 * color schemes for each view (`{ name, url, afterGoto? }`), checking zero horizontal
 * overflow and zero phone console errors.
 */
export async function captureViewportSchemes(owner, browser, world, info, { dir, views, filterProblems = () => true }) {
  const desktopSize = owner.viewportSize();
  await owner.setViewportSize({ width: 1440, height: 900 });
  try {
    await withContext(
      browser,
      {
        ...devices["Pixel 7"],
        baseURL: world.url,
        viewport: { width: 390, height: 844 },
        storageState: await owner.context().storageState(),
      },
      async ({ page: phonePage }) => {
        const phoneProblems = watchConsole(phonePage);
        for (const [label, page] of [
          ["desktop", owner],
          ["phone", phonePage],
        ]) {
          for (const scheme of ["light", "dark"]) {
            await page.emulateMedia({ colorScheme: scheme });
            for (const view of views) {
              await page.goto(view.url);
              await page.evaluate(() => document.fonts.ready);
              if (view.afterGoto) await view.afterGoto(page);
              const file = path.join(dir, `${view.name}-${label}-${scheme}.png`);
              await page.screenshot({ path: file, fullPage: true });
              await info.attach(`${view.name} ${label} ${scheme}`, { path: file, contentType: "image/png" });
              const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
              expect(overflow, `${view.name} ${label} ${scheme}: horizontal overflow`).toBeLessThanOrEqual(0);
            }
          }
          await page.emulateMedia({ colorScheme: null });
        }
        expect(phoneProblems.filter(filterProblems), "no console errors on the phone").toEqual([]);
      },
    );
  } finally {
    await owner.setViewportSize(desktopSize);
  }
}

/**
 * Test with one world per spec file (serial), and `owner`: a page signed in with a fresh
 * passkey, with background sync on (the enrolment's check turns it on). Use
 * `test.use({ worldOptions: {...} })` to change how the world starts,
 * `test.use({ enrol: false })` to start signed out with no passkey, and
 * `test.use({ sync: false })` to start with sync paused (Send is then one tap per update).
 */
export const test = base.extend({
  worldOptions: [{}, { option: true, scope: "worker" }],
  enrol: [true, { option: true, scope: "worker" }],
  sync: [true, { option: true, scope: "worker" }],
  world: [
    async ({ worldOptions }, use, workerInfo) => {
      const w = await createWorld(`${workerInfo.project.name}-w${workerInfo.workerIndex}`, worldOptions);
      await use(w);
      await destroyWorld(w);
    },
    { scope: "worker", timeout: 60000 },
  ],
  // One browser context and passkey per worker, so journeys in a file share a session.
  ownerSession: [
    async ({ browser, world, enrol, sync }, use, workerInfo) => {
      const context = await browser.newContext({
        ...workerInfo.project.use,
        baseURL: world.url,
        ...(process.env.MIXTAPE_VERIFY_VIDEO === "1" ? { recordVideo: { dir: `${world.root}/video` } } : {}),
      });
      const page = await context.newPage();
      autoReview(page);
      const problems = watchConsole(page);
      const auth = await addAuthenticator(page);
      if (enrol) await enrolFirstRun(page, world);
      if (enrol && !sync) await pauseSyncAtStart(page);
      await use({ context, page, auth, problems });
      await context.close();
    },
    { scope: "worker", timeout: 60000 },
  ],
  owner: async ({ ownerSession }, use) => {
    ownerSession.problems.length = 0;
    await use(ownerSession.page);
    const ok = allowed.get(ownerSession.page) ?? [];
    allowed.delete(ownerSession.page);
    const problems = ownerSession.problems.filter((p) => !ok.some((r) => r.test(p)));
    expect(problems, "no console errors or CSP violations").toEqual([]);
  },
  auth: async ({ ownerSession }, use) => use(ownerSession.auth),
});

export { expect };
