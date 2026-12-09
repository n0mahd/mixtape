// Visual regression: every screen at desktop and phone width, in the day and night
// editions, compared with the committed baselines in e2e/baselines/. Text that changes per
// run (dates, ports, one-time codes) is masked. Update with --update-snapshots after an
// intended design change, then look at every changed image before committing it.
// No `stylePath`: Playwright injects it as an inline <style>, which the hub's CSP blocks
// (and the owner fixture fails on the violation). `animations: "disabled"` in the config
// already stops transitions.

import { test, expect } from "../../lib/owner.mjs";
import { createWorld, destroyWorld, hubCli } from "../../lib/world.mjs";
import { SCHEMES, SCREENS, masks, quietSync, settle, setupLinkFrom, strangerPage, screensSeed } from "../../lib/screens.mjs";

// Its own world, so journeys in other files can't change what these screens show.
test.use({ worldOptions: { purpose: "visual", seedWith: screensSeed } });

const snap = (page, name, mask = []) =>
  expect(page).toHaveScreenshot(name, { fullPage: true, mask });

/**
 * The screen's words, as a text baseline beside the pixels: a changed sentence moves only a
 * few hundred pixels of a full page, which a pixel check can let through. Masked parts and
 * what changes per run (the port, dates) are replaced with placeholders.
 */
async function words(page, name, maskSelectors = []) {
  const text = await page.evaluate((sels) => {
    const main = document.querySelector("#main") ?? document.body;
    const clone = main.cloneNode(true);
    for (const sel of sels) for (const el of clone.querySelectorAll(sel)) el.textContent = "[masked]";
    return clone.textContent;
  }, maskSelectors);
  const normal = text
    .replace(/localhost:\d+/g, "localhost:PORT")
    .replace(/\d{4}-\d{2}-\d{2}/g, "DATE")
    .replace(/\b\d{1,2} (Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)\b/g, "DATE")
    .split("\n")
    .map((l) => l.trim().replace(/\s+/g, " "))
    .filter(Boolean)
    .join("\n");
  expect(normal + "\n").toMatchSnapshot(`${name}.txt`);
}

for (const scheme of SCHEMES) {
  for (const screen of SCREENS) {
    test(`${screen.name} (${scheme})`, async ({ owner }) => {
      await owner.emulateMedia({ colorScheme: scheme });
      const res = await owner.goto(screen.path);
      expect(res.status()).toBe(200);
      await quietSync(owner);
      await settle(owner);
      await snap(owner, `${screen.name}-${scheme}.png`, masks(owner, screen));
      if (scheme === "light") await words(owner, screen.name, screen.mask);
    });
  }

  test(`skills with a drawer open (${scheme})`, async ({ owner }) => {
    await owner.emulateMedia({ colorScheme: scheme });
    await owner.goto("/skills");
    await owner.locator("summary", { hasText: "deploy" }).click();
    await expect(owner.getByRole("link", { name: "Read the skill" }).first()).toBeVisible();
    await settle(owner);
    await snap(owner, `skills-open-${scheme}.png`);
  });

  test(`machines with a pairing command (${scheme})`, async ({ owner }) => {
    await owner.emulateMedia({ colorScheme: scheme });
    await owner.goto("/machines");
    await owner.getByRole("button", { name: "Add a machine" }).click();
    await expect(owner.getByRole("heading", { name: "Add a machine" })).toBeVisible();
    await settle(owner);
    // The command and QR code hold the hub's port and a one-time code. Only the shown
    // command: the ssh variant sits in the closed Other ways, and a mask over its (hidden)
    // box would cover the machine list.
    await snap(owner, `machines-pair-${scheme}.png`, [
      owner.locator("section.section .code-row pre"),
      owner.locator(".pair-qr-frame"),
    ]);
  });

  // `owner` enrols the world's passkey, so the stranger gets the sign-in screen.
  test(`sign-in: passkey (${scheme})`, async ({ owner, browser, world }, info) => {
    const s = await strangerPage(browser, world, info);
    await s.page.emulateMedia({ colorScheme: scheme });
    await s.page.goto("/signin");
    await expect(s.page.getByRole("button", { name: /Sign in with a passkey/ })).toBeVisible();
    await settle(s.page);
    await snap(s.page, `signin-passkey-${scheme}.png`);
    expect(s.problems).toEqual([]);
    await s.context.close();
  });

  test(`sign-in: setup link (${scheme})`, async ({ browser, world }, info) => {
    const link = setupLinkFrom(hubCli(world, "setup"));
    const s = await strangerPage(browser, world, info);
    await s.page.emulateMedia({ colorScheme: scheme });
    await s.page.goto(link);
    await expect(s.page.getByRole("button", { name: "Create passkey" })).toBeVisible();
    await settle(s.page);
    await snap(s.page, `signin-setup-link-${scheme}.png`);
    expect(s.problems).toEqual([]);
    await s.context.close();
  });

  // A new hub, no passkey yet: Home's Get started and /signin (first-run and closed).
  // Two fresh worlds shared across light and dark instead of six separate world boots.
}

test.describe("signed-out fresh hub screens", () => {
  let firstRun;
  let closed;
  test.beforeAll(async ({}, info) => {
    const [r1, r2] = await Promise.allSettled([
      createWorld(`${info.project.name}-front-first-run`, { firstRunMinutes: 30 }),
      createWorld(`${info.project.name}-signin-closed`, { firstRunMinutes: 0 }),
    ]);
    if (r1.status === "fulfilled") firstRun = r1.value;
    if (r2.status === "fulfilled") closed = r2.value;
    if (r1.status === "rejected") throw r1.reason;
    if (r2.status === "rejected") throw r2.reason;
  });
  test.afterAll(async () => {
    await Promise.all([destroyWorld(firstRun), destroyWorld(closed)]);
  });

  for (const scheme of SCHEMES) {
    test(`front: first run (${scheme})`, async ({ browser }, info) => {
      const s = await strangerPage(browser, firstRun, info);
      try {
        await s.page.emulateMedia({ colorScheme: scheme });
        await s.page.goto("/");
        await expect(s.page.getByRole("link", { name: "Create passkey" })).toBeVisible();
        await settle(s.page);
        await snap(s.page, `front-first-run-${scheme}.png`);
        if (scheme === "light") await words(s.page, "front-first-run");
        expect(s.problems).toEqual([]);
      } finally {
        await s.context.close();
      }
    });

    for (const [mode, getWorld, handle] of [
      ["first run", () => firstRun, "Create passkey"],
      ["closed", () => closed, null],
    ]) {
      test(`sign-in: ${mode} (${scheme})`, async ({ browser }, info) => {
        const s = await strangerPage(browser, getWorld(), info);
        try {
          await s.page.emulateMedia({ colorScheme: scheme });
          await s.page.goto("/signin");
          if (handle) await expect(s.page.getByRole("button", { name: handle })).toBeVisible();
          else await expect(s.page.getByText("mxtp hub setup", { exact: true })).toBeVisible();
          await settle(s.page);
          // The first-run note counts down minutes.
          await snap(s.page, `signin-${mode.replace(" ", "-")}-${scheme}.png`, [s.page.locator(".editor-note")]);
          expect(s.problems).toEqual([]);
        } finally {
          await s.context.close();
        }
      });
    }
  }
});
