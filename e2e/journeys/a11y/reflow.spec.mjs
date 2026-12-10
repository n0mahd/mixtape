// Reflow (WCAG 1.4.10): at 1280, 390 and 320 CSS px wide and at 200% zoom, no screen
// scrolls sideways and no control is cut off at the edge; on phones (<= 720px) a compact
// mobile top bar opens the full Tactile Studio left navigation drawer with every section,
// Sync, Settings, Sign out, and the 3-way Appearance switch. 200% zoom of the desktop
// window is the same CSS width as half of it; on a phone 200% would be ~206px, below the
// 320px WCAG floor.

import { test, expect, shot } from "../../lib/owner.mjs";
import { SCREENS, settle, screensSeed } from "../../lib/screens.mjs";

test.use({ worldOptions: { purpose: "a11y", seedWith: screensSeed } });

/** Visible controls that stick out past the left or right edge of the window. */
const clipped = (page) =>
  page.evaluate(() => {
    const out = [];
    for (const el of document.querySelectorAll("a, button, input, select, textarea, summary")) {
      const r = el.getBoundingClientRect();
      // checkVisibility() is false inside a closed <details>: Chromium still lays that
      // content out when asked for its box, but nobody can see or reach it.
      if (!r.width || !r.height || getComputedStyle(el).visibility === "hidden" || !el.checkVisibility()) continue;
      if (el.closest(".sr, .skip")) continue;
      if (r.left < -1 || r.right > innerWidth + 1)
        out.push(`${el.closest(".rail") ? "nav " : ""}${el.tagName.toLowerCase()} "${(el.getAttribute("aria-label") || el.textContent).trim().slice(0, 40)}" at ${Math.round(r.left)}–${Math.round(r.right)} of ${innerWidth}`);
    }
    return out;
  });

const sideways = (page) =>
  page.evaluate(() => ({ scroll: document.documentElement.scrollWidth, client: document.documentElement.clientWidth }));

/** Each width, and the project it runs on (both when unset). */
const ZOOMS = [
  { zoom: "200%", project: "desktop" },
  { zoom: "1280px", project: "desktop" },
  { zoom: "390px", project: "phone" },
  { zoom: "320px" },
];

for (const { zoom, project } of ZOOMS) {
  test(`reflow at ${zoom}`, async ({ owner }, info) => {
    const full = info.project.use.viewport;
    test.skip(!!project && info.project.name !== project, `${zoom} is checked on the ${project} project (200% of a phone is ~206px, below the 320px WCAG floor)`);
    const width = zoom === "200%" ? Math.floor(full.width / 2) : parseInt(zoom, 10);
    await owner.setViewportSize({ width, height: zoom === "200%" ? Math.floor(full.height / 2) : zoom === "1280px" ? 900 : 640 });
    const problems = [];
    try {
      for (const screen of SCREENS) {
        await owner.goto(screen.path);
        await settle(owner);
        await shot(owner, `${screen.name} at ${zoom}`);
        const { scroll, client } = await sideways(owner);
        if (scroll > client) problems.push(`${screen.path}: page scrolls sideways (${scroll} > ${client})`);
        for (const c of await clipped(owner)) problems.push(`${screen.path}: ${c}`);
        // A machine's Remove confirmation opens in place; it has to fit too.
        const remove = owner.locator("section.ledger details.confirm-remove > summary").first();
        if (await remove.count()) {
          await remove.click();
          await expect(owner.locator('section.ledger details.confirm-remove[open] .confirm-box button[type="submit"]')).toBeVisible();
          await shot(owner, `${screen.name} remove asked at ${zoom}`);
          for (const c of await clipped(owner)) problems.push(`${screen.path} (Remove asked): ${c}`);
        }
      }
    } finally {
      await owner.setViewportSize(full);
    }
    expect(problems).toEqual([]);
  });
}

for (const width of [412, 390, 360, 320]) {
  test(`the mobile top bar and collapsible left drawer work cleanly at ${width}px`, async ({ owner }, info) => {
    test.skip(width === 412 && info.project.name !== "phone", "412px is the phone project's own width");
    const full = info.project.use.viewport;
    await owner.setViewportSize({ width, height: 844 });
    try {
      await owner.goto("/skills");
      await settle(owner);
      await shot(owner, `mobile bar closed at ${width}px`);

      // 1. Default collapsed state: airy mobile top bar visible, zero overflow, #nav-rail off-canvas.
      const mobileBar = owner.locator(".mobile-bar");
      const toggle = mobileBar.getByRole("button", { name: "Open navigation" });
      await expect(mobileBar).toBeVisible();
      await expect(toggle).toBeVisible();
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
      await expect(mobileBar.getByRole("link", { name: "Mixtape home" })).toBeVisible();
      await expect(owner.locator("#nav-rail")).toBeHidden();
      expect(await clipped(owner)).toEqual([]);
      expect((await sideways(owner)).scroll).toBeLessThanOrEqual(width);

      // 2. Tap toggle: left drawer opens smoothly with full labels, stripe lamps, footer & theme switch.
      await toggle.click();
      await expect(owner.locator("html")).toHaveAttribute("data-nav-open", "true");
      await expect(owner.locator(".rail-toggle")).toHaveAttribute("aria-expanded", "true");
      await expect(mobileBar).toHaveJSProperty("inert", true);
      await expect(mobileBar).toHaveAttribute("aria-hidden", "true");
      const rail = owner.locator("#nav-rail");
      const backdrop = owner.locator(".rail-backdrop");
      await expect(rail).toBeVisible();
      await expect.poll(() => rail.evaluate((el) => el.getBoundingClientRect().left)).toBeGreaterThanOrEqual(-1);
      await expect(backdrop).toBeVisible();
      await expect(rail.getByRole("button", { name: "Close navigation" })).toBeVisible();
      await shot(owner, `mobile drawer open at ${width}px`);

      for (const name of ["Mixtape home", "Skills", "Instructions", "Memory", "Hooks", "MCP", "Machines", "Settings", "Sign out"]) {
        const target = rail.getByRole(name === "Sign out" ? "button" : "link", { name });
        await expect(target, `${name} in the open drawer`).toBeVisible();
        const box = await target.boundingBox();
        expect(box.height, `${name} is at least 32px tall`).toBeGreaterThanOrEqual(32);
        expect(box.x, `${name} stays inside viewport left`).toBeGreaterThanOrEqual(-1);
        expect(box.x + box.width, `${name} stays inside viewport right`).toBeLessThanOrEqual(width + 1);
      }
      for (const name of ["Skills", "Instructions", "Memory", "Hooks", "MCP", "Machines"]) {
        await expect(rail.locator(".nav a .label", { hasText: name })).toBeVisible();
      }
      for (const mode of ["System theme", "Light theme", "Dark theme"]) {
        await expect(rail.getByRole("button", { name: mode })).toBeVisible();
      }
      expect(await clipped(owner)).toEqual([]);
      expect((await sideways(owner)).scroll).toBeLessThanOrEqual(width);

      // 3. Escape closes the drawer and returns focus to the toggle.
      await owner.keyboard.press("Escape");
      await expect(owner.locator("html")).not.toHaveAttribute("data-nav-open", "true");
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
      await expect(rail).toBeHidden();
      await expect(toggle).toBeFocused();

      // 4. Backdrop tap closes the drawer too.
      await toggle.click();
      await expect(rail).toBeVisible();
      await expect.poll(() => rail.evaluate((el) => el.getBoundingClientRect().left)).toBeGreaterThanOrEqual(-1);
      const backdropBox = await backdrop.boundingBox();
      await backdrop.click({ position: { x: Math.floor(backdropBox.width) - 12, y: 200 } });
      await expect(rail).toBeHidden();

      // 5. Navigating via a drawer section link lands on that page with the drawer closed.
      await toggle.click();
      await rail.getByRole("link", { name: "Settings" }).click();
      await expect(owner).toHaveURL(/\/settings$/);
      await expect(rail).toBeHidden();

      // Settings still keeps its Appearance segmented control on phones too.
      const appearance = owner.locator("#appearance");
      for (const name of ["System", "Light", "Dark"]) await expect(appearance.getByRole("button", { name, exact: true })).toBeVisible();
      await appearance.getByRole("button", { name: "Dark", exact: true }).click();
      await expect(owner.locator("html")).toHaveAttribute("data-theme", "dark");
      await shot(owner, `appearance in Settings at ${width}px`);
      await appearance.getByRole("button", { name: "System", exact: true }).click();
    } finally {
      await owner.setViewportSize(full);
    }
  });
}

test("the mobile drawer shows all 12 items cleanly (Subagents + Cookies + Artifacts enabled) at 390px and 320px", async ({ owner }, info) => {
  test.skip(info.project.name !== "phone", "mobile drawer full-menu check");
  const full = info.project.use.viewport;
  try {
    // Turn on Subagents, Cookies (passkey confirm), and Artifacts in Settings so all optional sections appear.
    await owner.goto("/settings#subagents");
    await owner.locator("#subagents").getByRole("switch", { name: /Subagents/ }).click();
    await expect(owner.locator("#subagents").getByRole("switch", { name: /Subagents/ })).toHaveAttribute("aria-checked", "true");
    await owner.goto("/cookies");
    await owner.getByRole("button", { name: "Turn on…" }).click();
    await expect(owner.getByRole("heading", { name: "Machines", level: 2 })).toBeVisible();
    await owner.goto("/settings#artifacts");
    await owner.locator("#artifacts").getByRole("switch", { name: /Artifacts/ }).click();
    await expect(owner.locator("#artifacts").getByRole("switch", { name: /Artifacts/ })).toHaveAttribute("aria-checked", "true");

    await owner.goto("/skills");
    await settle(owner);
    const rail = owner.locator("#nav-rail");
    await expect(rail.locator(".nav > li")).toHaveCount(9);

    for (const [width, height] of [
      [390, 844],
      [360, 640],
      [320, 568],
    ]) {
      await owner.setViewportSize({ width, height });
      await settle(owner);
      const toggle = owner.locator(".rail-toggle");
      await expect(toggle).toBeVisible();
      await expect(rail).toBeHidden();
      expect((await sideways(owner)).scroll, `closed page overflow at ${width}px`).toBeLessThanOrEqual(width);

      await toggle.click();
      await expect(rail).toBeVisible();
      await expect.poll(() => rail.evaluate((el) => el.getBoundingClientRect().left)).toBeGreaterThanOrEqual(-1);
      for (const name of ["Mixtape home", "Skills", "Instructions", "Memory", "Hooks", "MCP", "Subagents", "Cookies", "Machines", "Artifacts", "Settings", "Sign out"]) {
        const target = rail.getByRole(name === "Sign out" ? "button" : "link", { name });
        await target.scrollIntoViewIfNeeded();
        await expect(target, `${name} in drawer at ${width}px`).toBeVisible();
        const box = await target.boundingBox();
        expect(box.x, `${name} left at ${width}px`).toBeGreaterThanOrEqual(-1);
        expect(box.x + box.width, `${name} right at ${width}px`).toBeLessThanOrEqual(width + 1);
      }
      expect((await sideways(owner)).scroll, `open page overflow at ${width}px`).toBeLessThanOrEqual(width);
      await owner.keyboard.press("Escape");
      await expect(rail).toBeHidden();
    }
  } finally {
    await owner.setViewportSize(full);
  }
});
