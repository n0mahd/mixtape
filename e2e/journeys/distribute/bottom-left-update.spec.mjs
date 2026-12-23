// Unified bottom-left sidebar update button & popover (T-121b):
// - 100% hidden when Desktop, Hub, and staged builds are up to date.
// - Appears cleanly in expanded rail, collapsed icon-only rail, and mobile drawer when an
//   update is available or active, opening a minimal anchored popover with zero GitHub /
//   release / SHA-256 jargon.
// - Desktop lifecycle (available -> downloading -> ready_to_restart -> direct restartToUpdate())
//   works from any page without visiting /_desktop/this-machine.
// - Settings -> #updates shows calm Hub version + Check now + Update Hub / Stage updates.

import fs from "node:fs";
import path from "node:path";
import { test, expect, openNav, closeNav, withContext, watchConsole } from "../../lib/owner.mjs";
import { overrideResponse } from "../../lib/world.mjs";

const PROOF_DIR = process.env.MIXTAPE_CAPTURE_PROOF_DIR || "";

test.use({
  worldOptions: {
    tag: "bottom-left-update",
    noBuild: true,
    env: { MIXTAPE_DISABLE_UPDATE_CHECK: "1" },
  },
});
test.describe.configure({ mode: "serial" });

async function assertNoOverflow(page, label) {
  const overflow = await page.evaluate(
    () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
  );
  expect(overflow, `${label}: horizontal overflow`).toBeLessThanOrEqual(0);
}

async function assertInsideViewport(locator, label) {
  const box = await locator.boundingBox();
  expect(box, `${label}: missing bounding box`).not.toBeNull();
  const vp = await locator.page().evaluate(() => ({
    w: window.innerWidth,
    h: window.innerHeight,
  }));
  expect(box.x, `${label}: clipped left`).toBeGreaterThanOrEqual(-1);
  expect(box.y, `${label}: clipped top`).toBeGreaterThanOrEqual(-1);
  expect(box.x + box.width, `${label}: clipped right`).toBeLessThanOrEqual(vp.w + 1);
  expect(box.y + box.height, `${label}: clipped bottom`).toBeLessThanOrEqual(vp.h + 1);
  return box;
}

async function assertPopoverUnclipped(page, label) {
  const pop = page.locator("#rail-update-pop");
  const popBox = await assertInsideViewport(pop, `${label}: popover`);
  const sendBtn = pop.getByRole("button", { name: "Send to machines" });
  const btnBox = await assertInsideViewport(sendBtn, `${label}: Send to machines button`);

  // Popover must live outside #nav-rail so rail overflow/transform never clips it.
  const domCheck = await page.evaluate(() => {
    const rail = document.getElementById("nav-rail");
    const popEl = document.getElementById("rail-update-pop");
    const insideRail = !!(rail && popEl && rail.contains(popEl));
    const popOverflowX = popEl ? popEl.scrollWidth - popEl.clientWidth : 999;
    return { insideRail, popOverflowX };
  });
  expect(domCheck.insideRail, `${label}: #rail-update-pop must not be inside #nav-rail`).toBe(false);
  expect(domCheck.popOverflowX, `${label}: #rail-update-pop internal horizontal overflow`).toBeLessThanOrEqual(1);

  // "Send to machines" button must sit completely within #rail-update-pop and be hit-testable (not covered/clipped by #nav-rail).
  expect(btnBox.width, `${label}: Send to machines width`).toBeGreaterThan(20);
  expect(btnBox.height, `${label}: Send to machines height`).toBeGreaterThan(16);
  expect(btnBox.x, `${label}: Send to machines left inside popover`).toBeGreaterThanOrEqual(popBox.x - 1);
  expect(btnBox.x + btnBox.width, `${label}: Send to machines right inside popover`).toBeLessThanOrEqual(popBox.x + popBox.width + 1);
  expect(btnBox.y, `${label}: Send to machines top inside popover`).toBeGreaterThanOrEqual(popBox.y - 1);
  expect(btnBox.y + btnBox.height, `${label}: Send to machines bottom inside popover`).toBeLessThanOrEqual(popBox.y + popBox.height + 1);

  const hitOk = await page.evaluate(({ cx, cy }) => {
    const hit = document.elementFromPoint(cx, cy);
    const popEl = document.getElementById("rail-update-pop");
    return !!(hit && popEl && popEl.contains(hit));
  }, { cx: btnBox.x + btnBox.width / 2, cy: btnBox.y + btnBox.height / 2 });
  expect(hitOk, `${label}: Send to machines button covered or clipped at center`).toBe(true);
}

async function setScheme(page, scheme) {
  await page.emulateMedia({ colorScheme: scheme });
  await page.evaluate((mode) => {
    try { localStorage.setItem("mixtape.theme", mode); } catch (_) {}
    document.documentElement.setAttribute("data-theme", mode);
    document.querySelectorAll("[data-theme-pick]").forEach((b) => {
      b.setAttribute("aria-pressed", b.getAttribute("data-theme-pick") === mode ? "true" : "false");
    });
  }, scheme);
}

async function saveProof(page, name, fullPage = false) {
  if (!PROOF_DIR) return;
  fs.mkdirSync(PROOF_DIR, { recursive: true });
  await page.evaluate(() => document.fonts.ready);
  await page.screenshot({ path: path.join(PROOF_DIR, name), fullPage });
}

function jsonResponder(payload) {
  return (_req, res) => {
    res.writeHead(200, { "content-type": "application/json", "cache-control": "no-store" });
    res.end(JSON.stringify(payload));
  };
}

test("bottom-left update button stays hidden when up to date and Settings has zero GitHub jargon", async ({ owner }, info) => {
  const statusDone = owner.waitForResponse((r) => r.url().endsWith("/updates/status") && r.status() === 200);
  await owner.goto("/");
  await statusDone;
  await openNav(owner);
  await expect(owner.locator("#rail-update")).toBeHidden();
  await expect(owner.locator("[data-desktop-update-dot]")).toHaveCount(0);
  await closeNav(owner);
  await assertNoOverflow(owner, "home up-to-date");

  if (PROOF_DIR && info.project.name === "desktop") {
    const prev = owner.viewportSize();
    await owner.setViewportSize({ width: 1280, height: 800 });
    try {
      await setScheme(owner, "light");
      await saveProof(owner, "desktop-light-up-to-date.png");
      await setScheme(owner, "dark");
      await saveProof(owner, "desktop-dark-up-to-date.png");
    } finally {
      await setScheme(owner, "light");
      await owner.setViewportSize(prev);
    }
  }

  await owner.goto("/settings#updates");
  await expect(owner.locator("#rail-update")).toBeHidden();
  const updatesBox = owner.locator("#updates");
  await expect(updatesBox).toContainText("Mixtape Hub");
  await expect(updatesBox.getByRole("button", { name: "Check now" })).toBeVisible();
  const updatesText = await updatesBox.innerText();
  expect(updatesText.toLowerCase()).not.toContain("github");
  expect(updatesText.toLowerCase()).not.toContain("release notes");
  await assertNoOverflow(owner, "settings up-to-date");
});

test("bottom-left update button and popover work for Hub updates, collapsed rail, phone drawer, and Settings", async ({ owner, world, browser }, info) => {
  const restore = overrideResponse(
    world,
    "/updates/status",
    jsonResponder({
      state: "available",
      current_version: "0.1.4",
      latest_version: "0.1.5",
      checked_at_unix: Math.floor(Date.now() / 1000),
      can_self_update_hub: true,
      can_stage_clients: true,
      hub_managed_reason: null,
      staged_targets: [],
      error: null,
      builds_waiting: 1,
    }),
  );

  try {
    await owner.goto("/");
    await openNav(owner);

    const trigger = owner.locator("#rail-update-btn");
    const pop = owner.locator("#rail-update-pop");
    await expect(trigger).toBeVisible();
    await expect(trigger).toHaveAttribute("data-state", "available");
    await expect(trigger).toContainText("Update");
    await expect(pop).toBeHidden();

    // Open anchored popover
    await trigger.click();
    await expect(pop).toBeVisible();
    await expect(trigger).toHaveAttribute("aria-expanded", "true");
    await expect(pop).toContainText("Mixtape Hub v0.1.5 is ready");
    await expect(pop.getByRole("button", { name: "Update" })).toBeVisible();
    await expect(pop).toContainText("Machine updates ready");
    await expect(pop.getByRole("button", { name: "Send to machines" })).toBeVisible();

    const popText = (await pop.innerText()).toLowerCase();
    expect(popText).not.toContain("github");
    expect(popText).not.toContain("release");
    expect(popText).not.toContain("sha-256");

    await assertPopoverUnclipped(owner, "popover open");
    await assertNoOverflow(owner, "home popover open");

    // Escape closes popover first and restores focus to trigger
    await owner.keyboard.press("Escape");
    await expect(pop).toBeHidden();
    await expect(trigger).toHaveAttribute("aria-expanded", "false");
    await expect(trigger).toBeFocused();

    // Re-open and close on outside click
    await trigger.click();
    await expect(pop).toBeVisible();
    if (info.project.name === "desktop") {
      await owner.locator("#main").click({ position: { x: 40, y: 40 } });
      await expect(pop).toBeHidden();
    } else {
      await owner.locator("#nav-rail .rail-head").click();
      await expect(pop).toBeHidden();
      await closeNav(owner);
    }

    // Desktop-only visual proof captures (desktop 1280x800, collapsed rail, phone 390x844, Settings)
    if (info.project.name === "desktop") {
      const prev = owner.viewportSize();
      await owner.setViewportSize({ width: 1280, height: 800 });
      try {
        for (const scheme of ["light", "dark"]) {
          await setScheme(owner, scheme);
          await expect(pop).toBeHidden();
          await assertNoOverflow(owner, `desktop ${scheme} pill`);
          await saveProof(owner, `desktop-${scheme}-update-pill.png`);

          await trigger.click();
          await expect(pop).toBeVisible();
          await assertPopoverUnclipped(owner, `desktop ${scheme} popover`);
          await saveProof(owner, `desktop-${scheme}-popover.png`);
          await owner.keyboard.press("Escape");
          await expect(pop).toBeHidden();

          // Collapsed icon-only rail
          await owner.evaluate(() => document.documentElement.setAttribute("data-rail-collapsed", "true"));
          await expect(trigger).toBeVisible();
          await assertInsideViewport(trigger, `collapsed ${scheme} icon`);
          await assertNoOverflow(owner, `collapsed ${scheme}`);
          await saveProof(owner, `desktop-${scheme}-collapsed-rail.png`);

          // Popover also stays unclipped & inside viewport when opened from collapsed rail
          await trigger.click();
          await expect(pop).toBeVisible();
          await assertPopoverUnclipped(owner, `collapsed ${scheme} popover`);
          await owner.keyboard.press("Escape");
          await expect(pop).toBeHidden();
          await owner.evaluate(() => document.documentElement.removeAttribute("data-rail-collapsed"));
        }

        // Settings #updates light & dark
        await owner.goto("/settings#updates");
        const updatesBox = owner.locator("#updates");
        await expect(updatesBox).toContainText("Mixtape Hub v0.1.5 is ready.");
        await expect(updatesBox.getByRole("button", { name: "Update Hub to v0.1.5" })).toBeVisible();
        await expect(updatesBox.getByRole("button", { name: "Check now" })).toBeVisible();
        for (const scheme of ["light", "dark"]) {
          await setScheme(owner, scheme);
          await owner.locator("#updates").scrollIntoViewIfNeeded();
          await assertNoOverflow(owner, `settings ${scheme}`);
          await saveProof(owner, `settings-updates-${scheme}.png`);
        }

        // Phone 390x844 (closed drawer + open drawer with popover)
        const storageState = await owner.context().storageState();
        await withContext(
          browser,
          { baseURL: world.url, viewport: { width: 390, height: 844 }, storageState },
          async ({ page: phone }) => {
            const phoneProblems = watchConsole(phone);
            await phone.goto("/");
            for (const scheme of ["light", "dark"]) {
              await setScheme(phone, scheme);
              await closeNav(phone);
              await expect(phone.locator("#nav-rail")).toBeHidden();
              await assertNoOverflow(phone, `phone ${scheme} closed`);
              await saveProof(phone, `phone-${scheme}-closed.png`);

              await openNav(phone);
              const pTrigger = phone.locator("#rail-update-btn");
              const pPop = phone.locator("#rail-update-pop");
              await expect(pTrigger).toBeVisible();
              await pTrigger.click();
              await expect(pPop).toBeVisible();
              await assertPopoverUnclipped(phone, `phone ${scheme} drawer popover`);
              await assertNoOverflow(phone, `phone ${scheme} drawer open`);
              await saveProof(phone, `phone-${scheme}-drawer-open.png`);
              await phone.keyboard.press("Escape");
              await expect(pPop).toBeHidden();
              await closeNav(phone);
            }
            expect(phoneProblems, "no console errors on phone").toEqual([]);
          },
        );
      } finally {
        await setScheme(owner, "light");
        await owner.setViewportSize(prev);
      }
    }
  } finally {
    restore();
  }
});

test("read-only Hub offers Stage updates without Hub restart", async ({ owner, world }) => {
  const restore = overrideResponse(
    world,
    "/updates/status",
    jsonResponder({
      state: "available",
      current_version: "0.1.4",
      latest_version: "0.1.5",
      checked_at_unix: Math.floor(Date.now() / 1000),
      can_self_update_hub: false,
      can_stage_clients: true,
      hub_managed_reason: "Mixtape Hub is installed in a read-only folder.",
      staged_targets: [],
      error: null,
      builds_waiting: 0,
    }),
  );

  try {
    await owner.goto("/");
    await openNav(owner);
    const trigger = owner.locator("#rail-update-btn");
    const pop = owner.locator("#rail-update-pop");
    await expect(trigger).toBeVisible();
    await trigger.click();
    await expect(pop).toBeVisible();
    await expect(pop).toContainText("Mixtape v0.1.5 is ready for your machines");
    await expect(pop.getByRole("button", { name: "Stage updates" })).toBeVisible();
    await expect(pop).toContainText("managed externally");
    await owner.keyboard.press("Escape");
    await closeNav(owner);
  } finally {
    restore();
  }
});

test("Desktop bridge flows through available -> downloading -> ready_to_restart and invokes restartToUpdate directly", async ({ owner, browser, world }) => {
  const storageState = await owner.context().storageState();
  await withContext(
    browser,
    {
      baseURL: world.url,
      viewport: { width: 1280, height: 800 },
      storageState,
    },
    async ({ page }) => {
      const problems = watchConsole(page);
      await page.addInitScript(() => {
        let current = {
          state: "available",
          current_version: "0.1.4",
          latest_version: "0.2.0",
          can_self_update: true,
          can_restart: true,
        };
        const listeners = [];
        window.__restartCalls = 0;
        window.__installCalls = 0;
        window.__MIXTAPE_DESKTOP__ = {
          getUpdateStatus: () => Promise.resolve(Object.assign({}, current)),
          onUpdateStatusChanged: (fn) => { listeners.push(fn); },
          installAppUpdate: () => {
            window.__installCalls += 1;
            current = Object.assign({}, current, { state: "downloading" });
            listeners.forEach((fn) => fn(Object.assign({}, current)));
            return new Promise((resolve) => {
              setTimeout(() => {
                current = Object.assign({}, current, { state: "ready_to_restart" });
                listeners.forEach((fn) => fn(Object.assign({}, current)));
                resolve(Object.assign({}, current));
              }, 120);
            });
          },
          restartToUpdate: () => {
            window.__restartCalls += 1;
            return Promise.resolve();
          },
        };
      });

      await page.goto("/");
      const trigger = page.locator("#rail-update-btn");
      const pop = page.locator("#rail-update-pop");
      await expect(trigger).toBeVisible();
      await expect(trigger).toHaveAttribute("data-state", "available");
      await expect(trigger).toContainText("Update");

      await trigger.click();
      await expect(pop).toBeVisible();
      await expect(pop).toContainText("Mixtape Desktop v0.2.0 is ready");

      await pop.getByRole("button", { name: "Update" }).click();
      // Transitions through Updating... to Restart to update
      await expect(trigger).toHaveAttribute("data-state", "ready_to_restart");
      await expect(trigger).toContainText("Restart to update");

      // Close popover, then click the bottom-left button directly from Home to restart
      await page.keyboard.press("Escape");
      await expect(pop).toBeHidden();
      await trigger.click();
      await expect.poll(() => page.evaluate(() => window.__restartCalls)).toBe(1);
      await expect.poll(() => page.evaluate(() => window.__installCalls)).toBe(1);
      expect(new URL(page.url()).pathname).toBe("/");
      expect(problems, "no console errors in desktop bridge flow").toEqual([]);
    },
  );
});

test("failed Check now in Settings keeps error inline without revealing bottom-left Update button", async ({ owner, world }) => {
  const restoreCheck = overrideResponse(
    world,
    "/updates/check",
    jsonResponder({
      state: "error",
      current_version: "0.1.4",
      latest_version: null,
      checked_at_unix: Math.floor(Date.now() / 1000),
      can_self_update_hub: true,
      can_stage_clients: true,
      hub_managed_reason: null,
      staged_targets: [],
      error: "No internet connection right now.",
      builds_waiting: 0,
    }),
  );

  try {
    await owner.goto("/settings#updates");
    await expect(owner.locator("#rail-update")).toBeHidden();
    const updatesBox = owner.locator("#updates");
    await updatesBox.getByRole("button", { name: "Check now" }).click();

    await expect(updatesBox.locator("[data-hub-update-error]")).toBeVisible();
    await expect(updatesBox.locator("[data-hub-update-error]")).toContainText("No internet connection right now.");
    await openNav(owner);
    await expect(owner.locator("#rail-update")).toBeHidden();
    await closeNav(owner);
  } finally {
    restoreCheck();
  }
});

test("live mixtape:desktop-update event reveals bottom-left update button while idle on Home", async ({ owner, browser, world }) => {
  const storageState = await owner.context().storageState();
  await withContext(
    browser,
    {
      baseURL: world.url,
      viewport: { width: 1280, height: 800 },
      storageState,
    },
    async ({ page }) => {
      const problems = watchConsole(page);
      await page.addInitScript(() => {
        window.__MIXTAPE_DESKTOP__ = {
          getUpdateStatus: () => Promise.resolve({
            state: "idle",
            current_version: "0.1.4",
            latest_version: null,
            can_self_update: true,
            can_restart: false,
          }),
          installAppUpdate: () => Promise.resolve({ state: "downloading" }),
          restartToUpdate: () => Promise.resolve(),
        };
      });

      await page.goto("/");
      await expect(page.locator("#rail-update")).toBeHidden();

      await page.evaluate(() => {
        document.dispatchEvent(new CustomEvent("mixtape:desktop-update", {
          detail: {
            state: "available",
            current_version: "0.1.4",
            latest_version: "0.2.1",
            can_self_update: true,
            can_restart: false,
          },
        }));
      });

      const trigger = page.locator("#rail-update-btn");
      await expect(trigger).toBeVisible();
      await expect(trigger).toHaveAttribute("data-state", "available");
      await expect(trigger).toContainText("Update");

      await trigger.click();
      await expect(page.locator("#rail-update-pop")).toContainText("Mixtape Desktop v0.2.1 is ready");
      expect(problems, "no console errors during live desktop update push").toEqual([]);
    },
  );
});

test("in-app browser passkey hand-off renders inline in Settings #updates with data-handoff", async ({ owner, browser, world }) => {
  const restoreStatus = overrideResponse(
    world,
    "/updates/status",
    jsonResponder({
      state: "available",
      current_version: "0.1.4",
      latest_version: "0.1.5",
      checked_at_unix: Math.floor(Date.now() / 1000),
      can_self_update_hub: true,
      can_stage_clients: true,
      hub_managed_reason: null,
      staged_targets: [],
      error: null,
      builds_waiting: 0,
    }),
  );
  const restoreStart = overrideResponse(
    world,
    "/auth/app/confirm/start",
    jsonResponder({
      poll: "test-poll-secret",
      approve: `${world.url}/auth/app/confirm/test-handoff-id`,
      code: "123 456",
      summary: "Confirm updating Mixtape Hub.",
    }),
  );
  const restorePoll = overrideResponse(
    world,
    "/auth/app/confirm/poll",
    jsonResponder({ waiting: true }),
  );

  try {
    const storageState = await owner.context().storageState();
    await withContext(
      browser,
      {
        baseURL: world.url,
        viewport: { width: 1280, height: 800 },
        userAgent: "Mozilla/5.0 AppleWebKit/605.1.15 MixtapeDesktop/2",
        storageState,
      },
      async ({ page }) => {
        const problems = watchConsole(page);
        await page.goto("/settings#updates");
        const box = page.locator("[data-hub-updates]");
        await expect(box.getByRole("button", { name: "Update Hub to v0.1.5" })).toBeVisible();
        await box.getByRole("button", { name: "Update Hub to v0.1.5" }).click();

        const handoff = box.locator("[data-handoff]");
        await expect(handoff).toBeVisible();
        await expect(handoff).toContainText("123 456");
        await expect(handoff.getByRole("link", { name: "Confirm in browser" })).toBeVisible();
        await expect(box.locator("[data-hub-update-status]")).toHaveText("Confirm with your passkey in the browser…");

        // Popover also shows the hand-off message instead of Downloading update...
        await page.locator("#rail-update-btn").click();
        const pop = page.locator("#rail-update-pop");
        await expect(pop).toContainText("Confirm with your passkey in the browser…");
        await expect(pop.locator("[data-handoff]")).toBeVisible();
        await page.keyboard.press("Escape");

        await handoff.getByRole("button", { name: "Cancel" }).click();
        await expect(box.locator("[data-handoff]")).toHaveCount(0);
        expect(problems, "no console errors during inline hand-off").toEqual([]);
      },
    );
  } finally {
    restorePoll();
    restoreStart();
    restoreStatus();
  }
});
