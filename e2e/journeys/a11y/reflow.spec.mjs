// Reflow (WCAG 1.4.10): at 1280, 390 and 320 CSS px wide and at 200% zoom, no screen
// scrolls sideways and no control is cut off at the edge; the phone top bar shows every
// section with targets at least 32px wide, and the appearance switch is in Settings. 200% zoom of the desktop window is the same CSS width
// as half of it; on a phone 200% would be ~206px, below the 320px WCAG floor.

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
        // The top bar scrolls on its own; "the top bar shows every section" covers it.
        for (const c of await clipped(owner)) if (!c.startsWith("nav ")) problems.push(`${screen.path}: ${c}`);
        // A machine's Remove confirmation opens in place; it has to fit too.
        const remove = owner.locator("section.ledger details.confirm-remove > summary").first();
        if (await remove.count()) {
          await remove.click();
          await expect(owner.locator('section.ledger details.confirm-remove[open] .confirm-box button[type="submit"]')).toBeVisible();
          await shot(owner, `${screen.name} remove asked at ${zoom}`);
          for (const c of await clipped(owner)) if (!c.startsWith("nav ")) problems.push(`${screen.path} (Remove asked): ${c}`);
        }
      }
    } finally {
      await owner.setViewportSize(full);
    }
    expect(problems).toEqual([]);
  });
}

for (const width of [412, 390, 360, 320]) {
  test(`the top bar shows every section, each target at least 32px wide, at ${width}px`, async ({ owner }, info) => {
    test.skip(width === 412 && info.project.name !== "phone", "412px is the phone project's own width");
    const full = info.project.use.viewport;
    await owner.setViewportSize({ width, height: 640 });
    try {
      await owner.goto("/skills");
      await settle(owner);
      await shot(owner, `top bar at ${width}px`);
      const bar = owner.locator("nav.rail");
      for (const name of ["Mixtape home", "Skills", "Instructions", "Memory", "Hooks", "MCP", "Machines", "Settings", "Sign out"]) {
        const target = bar.getByRole(name === "Sign out" ? "button" : "link", { name });
        await expect(target, `${name} in the top bar`).toBeVisible();
        const box = await target.boundingBox();
        expect(box.width, `${name} is at least 32px wide`).toBeGreaterThanOrEqual(32);
      }
      const cut = (await clipped(owner)).filter((c) => c.startsWith("nav "));
      expect(cut).toEqual([]);
      // The bar itself has no hidden overflow to scroll to.
      expect(await bar.evaluate((e) => e.scrollWidth - e.clientWidth), "the top bar scrolls sideways").toBe(0);
      expect((await sideways(owner)).scroll).toBeLessThanOrEqual(width);
      // The appearance switch is in Settings instead, as a segmented control.
      await expect(bar.getByRole("button", { name: "Light theme" })).toBeHidden();
      await owner.goto("/settings");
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

test("the top bar keeps Settings and Sign out unclipped with 12 icons (Subagents + Cookies + Artifacts enabled) at 390px and 320px", async ({ owner }, info) => {
  test.skip(info.project.name !== "phone", "mobile top bar check");
  const full = info.project.use.viewport;
  try {
    // Turn on Subagents, Cookies (passkey confirm), and Artifacts in Settings so all 12 nav items appear.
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
    const bar = owner.locator("nav.rail");
    await expect(bar.locator(".nav > li")).toHaveCount(9);

    for (const [width, height] of [
      [390, 844],
      [360, 640],
      [320, 568],
    ]) {
      await owner.setViewportSize({ width, height });
      await settle(owner);
      // Brand, Settings, and Sign out must remain fully visible and unclipped at every width.
      for (const name of ["Mixtape home", "Settings", "Sign out"]) {
        const target = bar.getByRole(name === "Sign out" ? "button" : "link", { name });
        await expect(target, `${name} at ${width}px`).toBeVisible();
        const box = await target.boundingBox();
        expect(box.width, `${name} width at ${width}px`).toBeGreaterThanOrEqual(32);
        expect(box.x, `${name} left at ${width}px`).toBeGreaterThanOrEqual(-1);
        expect(box.x + box.width, `${name} right at ${width}px`).toBeLessThanOrEqual(width + 1);
      }
      // At 390px all 12 icons fit simultaneously without even scrolling .nav.
      if (width >= 390) {
        const navOverflow = await bar.locator(".nav").evaluate((e) => e.scrollWidth - e.clientWidth);
        expect(navOverflow, `nav overflow at ${width}px`).toBe(0);
      }
      // Every section link is reachable (scrolling .nav if needed at <= 360px).
      for (const name of ["Subagents", "Cookies", "Artifacts"]) {
        const link = bar.getByRole("link", { name });
        await link.scrollIntoViewIfNeeded();
        await expect(link, `${name} reachable at ${width}px`).toBeVisible();
      }
      expect(await bar.evaluate((e) => e.scrollWidth - e.clientWidth), `rail overflow at ${width}px`).toBe(0);
      expect((await sideways(owner)).scroll, `page overflow at ${width}px`).toBeLessThanOrEqual(width);
    }
  } finally {
    await owner.setViewportSize(full);
  }
});
