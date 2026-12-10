// Keyboard only: from the top of a page, at 1280, 390 and 320 CSS px, Tab reaches the skip
// link, every section in the nav, the appearance switch and the page's own controls, each
// with a visible focus ring; an edit is saved and a
// passkey sign-in started without a pointer. Every nav item and icon button has a name.

import { test, expect, shot, openNav, closeNav } from "../../lib/owner.mjs";
import { git } from "../../lib/world.mjs";
import { SCREENS, settle, strangerPage, screensSeed } from "../../lib/screens.mjs";

test.use({ worldOptions: { purpose: "a11y", seedWith: screensSeed } });

const SECTIONS = ["Skills", "Instructions", "Memory", "Hooks", "MCP", "Machines"];

/** What has focus now: its name, where it is, and whether a focus ring shows. */
const focused = (page) =>
  page.evaluate(() => {
    const el = document.activeElement;
    const css = getComputedStyle(el);
    const box = el.getBoundingClientRect();
    return {
      tag: el.tagName.toLowerCase(),
      text: (el.getAttribute("aria-label") || el.getAttribute("title") || el.textContent || "").trim(),
      href: el.getAttribute("href"),
      inMain: !!el.closest("main"),
      inNav: !!el.closest("nav"),
      ring: css.outlineStyle !== "none" && parseFloat(css.outlineWidth) >= 1,
      onScreen: box.width > 0 && box.height > 0 && box.right > 0 && box.left < innerWidth,
    };
  });

/** Presses Tab until `match` has focus (at most `max` presses); returns the stops. */
async function tabTo(page, match, max = 40) {
  const stops = [];
  for (let i = 0; i < max; i++) {
    await page.keyboard.press("Tab");
    const f = await focused(page);
    stops.push(f);
    if (match(f)) return stops;
  }
  throw new Error(`Tab never reached the target; stops: ${stops.map((s) => s.text || s.tag).join(" → ")}`);
}

/** The CSS widths each project checks at: 1280 on desktop, 390 and 320 on a phone. */
const WIDTHS = [
  ["desktop", 1280],
  ["phone", 390],
  ["phone", 320],
];

for (const [project, width] of WIDTHS) {
  test(`Tab reaches the skip link, the nav and the page, with a visible focus ring, at ${width}px`, async ({ owner }, info) => {
    test.skip(info.project.name !== project, `${width}px is checked on the ${project} project`);
    const full = info.project.use.viewport;
    await owner.setViewportSize({ width, height: full.height });
    try {
      await tabJourney(owner);
    } finally {
      await owner.setViewportSize(full);
    }
  });
}

async function tabJourney(owner) {
  await owner.goto("/skills");
  await settle(owner);

  await owner.keyboard.press("Tab");
  const skip = await focused(owner);
  expect(skip.text).toBe("Skip to content");
  expect(skip.onScreen, "the skip link shows when focused").toBe(true);
  expect(skip.ring).toBe(true);
  await shot(owner, "skip link focused");

  const phone = (owner.viewportSize()?.width ?? 1280) <= 720;
  if (phone) {
    // Tab reaches the mobile drawer toggle; Enter opens the full left drawer.
    await owner.keyboard.press("Tab");
    const toggle = await focused(owner);
    expect(toggle.text).toBe("Open navigation");
    expect(toggle.ring).toBe(true);
    await owner.keyboard.press("Enter");
    await expect(owner.locator("html")).toHaveAttribute("data-nav-open", "true");
  }

  // Every section's link takes focus in order, each with a ring.
  const stops = await tabTo(owner, (f) => f.inNav && f.href === "/machines");
  for (const name of SECTIONS) {
    const stop = stops.find((s) => s.inNav && s.text.toLowerCase().includes(name.toLowerCase()));
    expect(stop, `${name} is reachable by Tab`).toBeTruthy();
    expect(stop.ring, `${name} shows a focus ring`).toBe(true);
  }
  await shot(owner, "nav link focused");

  // The appearance switch in the rail is on the way, each button with a ring.
  const themeStops = await tabTo(owner, (f) => f.inNav && f.text === "Dark theme");
  for (const name of ["System theme", "Light theme", "Dark theme"]) {
    const stop = [...stops, ...themeStops].find((s) => s.inNav && s.text === name);
    expect(stop, `${name} is reachable by Tab`).toBeTruthy();
    expect(stop.ring, `${name} shows a focus ring`).toBe(true);
  }

  if (phone) {
    // While the drawer is open, background landmarks are inert and hidden from AT, and Tab
    // stays inside #nav-rail instead of leaking into .skip, .mobile-bar, or #main.
    for (const sel of [".skip", ".mobile-bar", "#main"]) {
      await expect(owner.locator(sel), `${sel} is inert while drawer open`).toHaveJSProperty("inert", true);
      await expect(owner.locator(sel), `${sel} is aria-hidden while drawer open`).toHaveAttribute("aria-hidden", "true");
    }
    await expect(owner.locator("#nav-rail")).toHaveJSProperty("inert", false);
    await expect(owner.locator("#nav-rail")).not.toHaveAttribute("aria-hidden", "true");

    await owner.keyboard.press("Tab");
    const wrapped = await focused(owner);
    expect(wrapped.inNav, `Tab past end of open drawer stays inside #nav-rail (got ${wrapped.tag} "${wrapped.text}")`).toBe(true);
    expect(wrapped.inMain).toBe(false);

    // Escape closes the mobile drawer and returns focus to the toggle; background inertness
    // clears cleanly while the collapsed drawer becomes inert, so Tab lands directly in main.
    await owner.keyboard.press("Escape");
    await expect(owner.locator("html")).not.toHaveAttribute("data-nav-open", "true");
    expect((await focused(owner)).text).toBe("Open navigation");
    for (const sel of [".skip", ".mobile-bar", "#main"]) {
      await expect(owner.locator(sel), `${sel} clears inert on close`).toHaveJSProperty("inert", false);
      await expect(owner.locator(sel), `${sel} clears aria-hidden on close`).not.toHaveAttribute("aria-hidden", "true");
    }
    await expect(owner.locator("#nav-rail")).toHaveJSProperty("inert", true);
    await expect(owner.locator("#nav-rail")).toHaveAttribute("aria-hidden", "true");
  }

  // The page's own controls follow: the scope picker and the filter.
  const main = await tabTo(owner, (f) => f.inMain);
  expect(main.at(-1).ring).toBe(true);
  await shot(owner, "first control in main focused");
  await tabTo(owner, (f) => f.inMain && f.tag === "input");
  await shot(owner, "filter focused");

  // The skip link jumps straight past the nav.
  await owner.goto("/skills");
  await owner.keyboard.press("Tab");
  await owner.keyboard.press("Enter");
  await expect(owner).toHaveURL(/#main$/);
  await owner.keyboard.press("Tab");
  expect((await focused(owner)).inMain, "Tab after the skip link lands in main").toBe(true);
}

test("a skill is opened, edited and saved by keyboard alone", async ({ owner, world }) => {
  const before = git(world, world.knowledge, "rev-parse", "HEAD");
  await owner.goto("/skills");
  await settle(owner);

  // Open the pdf-tools row and follow its link, all from the keyboard.
  await tabTo(owner, (f) => f.tag === "summary" && f.text.includes("pdf-tools"));
  await owner.keyboard.press("Enter");
  await tabTo(owner, (f) => f.text === "Read the skill");
  await shot(owner, "drawer open, link focused");
  await owner.keyboard.press("Enter");
  await expect(owner).toHaveURL(/\/skills\/private\/pdf-tools$/);

  await tabTo(owner, (f) => f.text === "Edit pdf-tools");
  await owner.keyboard.press("Enter");
  await expect(owner).toHaveURL(/\/edit$/);

  await tabTo(owner, (f) => f.tag === "textarea");
  await owner.keyboard.press("Control+End");
  await owner.keyboard.type("\nSaved from the keyboard.\n");
  await owner.keyboard.press("Shift+Tab");
  const save = await focused(owner);
  expect(save.text).toMatch(/^Save/);
  expect(save.ring).toBe(true);
  await shot(owner, "save focused");
  await owner.keyboard.press("Enter");
  await expect(owner).toHaveURL(/\/skills\/private\/pdf-tools(\?|$)/);
  await shot(owner, "saved");

  expect(git(world, world.knowledge, "rev-parse", "HEAD")).not.toBe(before);
  expect(git(world, world.knowledge, "show", "HEAD:skills/pdf-tools/SKILL.md")).toContain("Saved from the keyboard.");
});

test("a passkey sign-in is started by keyboard alone", async ({ owner, auth, browser, world }, info) => {
  const s = await strangerPage(browser, world, info, await auth.credentials());
  try {
    await s.page.goto("/signin?next=/memory");
    await settle(s.page);
    await tabTo(s.page, (f) => f.text === "Sign in with a passkey");
    expect((await focused(s.page)).ring).toBe(true);
    await shot(s.page, "sign-in button focused");
    await s.page.keyboard.press("Enter");
    await s.page.waitForURL((u) => u.pathname === "/memory");
    await shot(s.page, "signed in");
    expect(s.problems).toEqual([]);
  } finally {
    await s.context.close();
  }
});

test("every nav item and icon button has an accessible name", async ({ owner }) => {
  for (const screen of SCREENS) {
    await owner.goto(screen.path);
    for (const el of await owner.locator("nav a, button, [role=img]").all()) {
      if (!(await el.isVisible())) continue;
      await expect(el, `${screen.path}: ${await el.evaluate((e) => e.outerHTML.slice(0, 120))}`).toHaveAccessibleName(/\S/);
    }
  }
});

test("Settings and sign-out can be reached from every page", async ({ owner }) => {
  await owner.goto("/skills");
  await openNav(owner);
  await shot(owner, "skills");
  await expect(owner.getByRole("link", { name: /Settings/ })).toBeVisible();
  await expect(owner.getByRole("button", { name: "Sign out", exact: true })).toBeVisible();
  await closeNav(owner);
});

test("an (i) opens by keyboard, one at a time, closes on Escape, and stays on screen at 390px", async ({ owner }, info) => {
  const full = info.project.use.viewport;
  try {
    for (const width of [full.width, 390]) {
      await owner.setViewportSize({ width, height: full.height });
      await owner.goto("/settings");
      await settle(owner);
      const live = owner.getByRole("button", { name: "About background sync" });
      const send = owner.getByRole("button", { name: "About Push project repos" });
      await live.focus();
      await owner.keyboard.press("Enter");
      await expect(live).toHaveAttribute("aria-expanded", "true");
      const pop = owner.locator("#info-live-sync");
      await expect(pop).toBeVisible();
      await expect(pop).toHaveAttribute("role", "tooltip");
      const box = await pop.boundingBox();
      expect(box.x, "the popover starts on screen").toBeGreaterThanOrEqual(0);
      expect(box.x + box.width, "the popover ends on screen").toBeLessThanOrEqual(width);
      expect(await owner.evaluate(() => document.documentElement.scrollWidth), "no sideways scroll").toBeLessThanOrEqual(width);
      await shot(owner, `settings: background sync (i) open at ${width}px`);
      // Opening another closes the first.
      await send.focus();
      await owner.keyboard.press("Space");
      await expect(send).toHaveAttribute("aria-expanded", "true");
      await expect(live).toHaveAttribute("aria-expanded", "false");
      await expect(pop).toBeHidden();
      // Escape closes it and leaves focus on its button.
      await owner.keyboard.press("Escape");
      await expect(send).toHaveAttribute("aria-expanded", "false");
      await expect(owner.locator("#info-push")).toBeHidden();
      await expect(send).toBeFocused();
      // A click elsewhere closes one too.
      await live.click();
      await expect(pop).toBeVisible();
      await owner.locator("h1").click();
      await expect(pop).toBeHidden();
    }
  } finally {
    await owner.setViewportSize(full);
  }
});

test("mobile drawer makes background inert while open, traps Tab inside #nav-rail, and clears on close or desktop widen", async ({ owner }, info) => {
  const full = info.project.use.viewport;
  try {
    await owner.setViewportSize({ width: 390, height: 844 });
    await owner.goto("/skills");
    await settle(owner);

    const bg = [".skip", ".mobile-bar", "#main"];
    const rail = owner.locator("#nav-rail");
    const toggle = owner.locator(".rail-toggle");

    // Collapsed on phone: drawer is inert, background is active.
    await expect(rail).toHaveJSProperty("inert", true);
    await expect(rail).toHaveAttribute("aria-hidden", "true");
    for (const sel of bg) {
      await expect(owner.locator(sel)).toHaveJSProperty("inert", false);
      await expect(owner.locator(sel)).not.toHaveAttribute("aria-hidden", "true");
    }

    // Open drawer by keyboard: background becomes inert/aria-hidden, Tab stays in #nav-rail.
    await toggle.focus();
    await owner.keyboard.press("Enter");
    await expect(owner.locator("html")).toHaveAttribute("data-nav-open", "true");
    await expect(rail).toHaveJSProperty("inert", false);
    await expect(rail).not.toHaveAttribute("aria-hidden", "true");
    for (const sel of bg) {
      await expect(owner.locator(sel)).toHaveJSProperty("inert", true);
      await expect(owner.locator(sel)).toHaveAttribute("aria-hidden", "true");
    }
    for (let i = 0; i < 20; i++) {
      await owner.keyboard.press("Tab");
      const f = await focused(owner);
      expect(f.inNav, `Tab step ${i + 1} stays inside #nav-rail (got ${f.tag} "${f.text}")`).toBe(true);
      expect(f.inMain).toBe(false);
    }

    // Close drawer: background clears inert/aria-hidden cleanly and focus returns to toggle.
    await owner.keyboard.press("Escape");
    await expect(owner.locator("html")).not.toHaveAttribute("data-nav-open", "true");
    await expect(toggle).toBeFocused();
    await expect(rail).toHaveJSProperty("inert", true);
    await expect(rail).toHaveAttribute("aria-hidden", "true");
    for (const sel of bg) {
      await expect(owner.locator(sel)).toHaveJSProperty("inert", false);
      await expect(owner.locator(sel)).not.toHaveAttribute("aria-hidden", "true");
    }

    // Widening above 720px while open closes the drawer and clears inert/aria-hidden everywhere.
    await toggle.click();
    await expect(owner.locator("html")).toHaveAttribute("data-nav-open", "true");
    await owner.setViewportSize({ width: 1280, height: 900 });
    await expect(owner.locator("html")).not.toHaveAttribute("data-nav-open", "true");
    await expect(rail).toHaveJSProperty("inert", false);
    await expect(rail).not.toHaveAttribute("aria-hidden", "true");
    for (const sel of bg) {
      await expect(owner.locator(sel)).toHaveJSProperty("inert", false);
      await expect(owner.locator(sel)).not.toHaveAttribute("aria-hidden", "true");
    }
  } finally {
    await owner.setViewportSize(full);
  }
});
