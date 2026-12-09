// Accessibility: axe-core on every screen in the light and dark themes, at 1280 CSS px
// (desktop) and at 390 and 320 CSS px (phone). Serious and critical violations fail;
// lesser ones are attached to the report for reading.

import AxeBuilder from "@axe-core/playwright";
import { test, expect, shot } from "../../lib/owner.mjs";
import { createWorld, destroyWorld } from "../../lib/world.mjs";
import { SCHEMES, SCREENS, settle, strangerPage, screensSeed } from "../../lib/screens.mjs";

test.use({ worldOptions: { purpose: "a11y", seedWith: screensSeed } });
test.setTimeout(90000);

// Known product bugs, by axe rule and the elements it flags. When every serious or critical
// violation on a screen is one of these, the test is marked as an expected failure with
// the bug annotated; any other violation fails it outright. The assertion never changes.
// Empty while Mixtape has none. Entry shape: { rule, target: /selector/, bug: "what and where" }.
const KNOWN = [];

/** Serious and critical violations on the page as it is now; attaches details on violation. */
async function audit(page, label) {
  const result = await new AxeBuilder({ page }).analyze();
  const found = [];
  for (const v of result.violations.filter((v) => v.impact === "serious" || v.impact === "critical"))
    for (const n of v.nodes) found.push({ rule: v.id, target: n.target.join(" "), text: `${label}: ${v.impact} ${v.id}: ${v.help} — ${n.target.join(" ")}` });
  if (found.length) {
    await shot(page, `axe violation ${label}`);
    await test.info().attach(`axe ${label}`, {
      body: JSON.stringify(result.violations, null, 2),
      contentType: "application/json",
    });
  }
  return found;
}

/**
 * Fails on any violation found at any width. When every one is a KNOWN bug, the test is
 * marked as an expected failure with the bugs annotated, so it flips the day they're fixed.
 */
function verdict(found) {
  const bugs = new Set();
  const unknown = found.filter((f) => {
    const k = KNOWN.find((b) => b.rule === f.rule && b.target.test(f.target));
    if (k) bugs.add(k.bug);
    return !k;
  });
  if (found.length && !unknown.length) {
    for (const description of bugs) test.info().annotations.push({ type: "bug", description });
    test.fail();
  }
  expect(found.map((f) => f.text)).toEqual([]);
}

/** The CSS widths each project audits at. */
const WIDTHS = { desktop: [1280], phone: [390, 320] };

for (const scheme of SCHEMES) {
  test(`axe: all signed-in screens (${scheme})`, async ({ owner }, info) => {
    const full = info.project.use.viewport;
    const found = [];
    try {
      await owner.emulateMedia({ colorScheme: scheme });
      for (const width of WIDTHS[info.project.name]) {
        await owner.setViewportSize({ width, height: full.height });
        for (const screen of SCREENS) {
          await owner.goto(screen.path);
          await settle(owner);
          found.push(...(await audit(owner, `${screen.name} (${scheme}) at ${width}px`)));
        }
      }
    } finally {
      await owner.setViewportSize(full);
    }
    verdict(found);
  });
}

test("axe: sign-in (light and dark)", async ({ owner, browser, world }, info) => {
  const s = await strangerPage(browser, world, info);
  const found = [];
  try {
    for (const scheme of SCHEMES) {
      await s.page.emulateMedia({ colorScheme: scheme });
      for (const width of WIDTHS[info.project.name]) {
        await s.page.setViewportSize({ width, height: info.project.use.viewport.height });
        await s.page.goto("/signin");
        await settle(s.page);
        found.push(...(await audit(s.page, `sign-in (${scheme}) at ${width}px`)));
      }
    }
    verdict(found);
  } finally {
    await s.context.close();
  }
});

// A new hub with no passkey: Home's Get started, signed out (one fresh world for both schemes).
test("axe: front, first run (light and dark)", async ({ browser }, info) => {
  const fresh = await createWorld(`${info.project.name}-axe-first-run`, { firstRunMinutes: 30 });
  const s = await strangerPage(browser, fresh, info);
  const found = [];
  try {
    for (const scheme of SCHEMES) {
      await s.page.emulateMedia({ colorScheme: scheme });
      for (const width of WIDTHS[info.project.name]) {
        await s.page.setViewportSize({ width, height: info.project.use.viewport.height });
        await s.page.goto("/");
        await expect(s.page.getByRole("heading", { name: "Get started" })).toBeVisible();
        await settle(s.page);
        found.push(...(await audit(s.page, `front, first run (${scheme}) at ${width}px`)));
      }
    }
    verdict(found);
  } finally {
    await s.context.close();
    await destroyWorld(fresh);
  }
});
