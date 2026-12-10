// Structural style checks that pixels alone can miss. A baseline records whatever is on
// screen, so a stylesheet that silently stops applying on desktop (an unclosed @media
// block turns every later rule into a phone-only rule) gets blessed when baselines are
// re-recorded. These checks fail on that regardless of baselines.

import os from "node:os";
import { test, expect } from "../../lib/owner.mjs";
import { SCREENS, screensSeed } from "../../lib/screens.mjs";

test.use({ worldOptions: { purpose: "visual", seedWith: screensSeed } });

/** What would identify the machine or person running the suite (must never appear in baselines). */
const PRIVATE = [
  ["hostname", os.hostname()],
  ["OS user", os.userInfo().username],
  ["real home", os.homedir()],
  ["real home's parent", os.homedir().split("/").slice(0, -1).join("/") + "/"],
].filter(([, v]) => v && v.length > 2 && v !== "/home/");

/**
 * Computed styles every screen must have at desktop width, in the light theme, from
 * documents/design.md (Mixtape). `when` entries apply only where the control
 * exists; add one for each new kind of control (see SKILL.md, Maintain).
 */
const SANS = (s) => /^"?Inter\b/.test(s.fontFamily) && !/Alfa Slab/.test(s.fontFamily);
const SLAB = (s) => /Alfa Slab One/.test(s.fontFamily);
const ALWAYS = [
  { sel: ".rail", check: (s) => parseFloat(s.width) >= 180 && parseFloat(s.width) <= 220 && parseFloat(s.height) >= 700, what: "nav is a 204px sticky left side banner" },
  { sel: ".rail", check: (s) => s.backgroundColor === "rgb(232, 230, 224)", what: "left side banner is brushed plate (#E8E6E0)" },
  { sel: "body", check: (s) => s.backgroundColor === "rgb(245, 242, 235)", what: "body is the warm paper ground (#F5F2EB)" },
  { sel: "body", check: (s) => /radial-gradient/.test(s.backgroundImage) && !/url\(/.test(s.backgroundImage), what: "the ground's micro-grain is gradients only, no image or data: URL" },
  { sel: "body", check: SANS, what: "the working UI is sans-serif" },
  { sel: ".theme-switch", check: (s) => s.display === "grid", what: "the System / Light / Dark switch is in the side banner" },
  { sel: ".nav a", check: (s) => /flex/.test(s.display) && s.textTransform === "none" && /linear-gradient/.test(s.backgroundImage), what: "nav links are beveled hardware keys" },
  { sel: ".nav .stripe-skills", check: (s) => s.width === "12px" && s.display === "block", what: "section keys carry their 12px stripe lamp" },
  { sel: ".rail .brand-word", check: (s) => SLAB(s) && s.color === "rgb(22, 22, 26)", what: "the brand wordmark is the ink slab on light plate" },
];
const WHEN_PRESENT = [
  { sel: ".masthead h1:not(.detail-title)", check: (s) => s.fontSize === "24px" && SLAB(s) && s.textTransform === "uppercase", what: "section masthead title is a 24px uppercase Alfa Slab One h1" },
  { sel: ".masthead h1.detail-title", check: (s) => s.fontSize === "24px" && SANS(s) && s.textTransform === "none", what: "detail page title is a 24px calm Inter h1" },
  { sel: ".tile .stripe-bar", check: (s) => s.width === "28px" && s.height === "4px", what: "count tiles wear their stripe bar" },
  { sel: ".title-stripe", check: (s) => s.width === "16px" && s.height === "6px", what: "section titles carry their stripe dash" },
  { sel: ".section", check: (s) => s.borderTopLeftRadius === "8px" && s.borderTopStyle === "solid" && s.borderTopWidth === "1px", what: "sections are 8px rounded sheets with a 1px border" },
  { sel: ".section", check: (s) => /inset/.test(s.boxShadow), what: "sheets carry a top bevel and depth" },
  { sel: ".section-head .count", check: (s) => s.backgroundColor === "rgb(234, 229, 218)" && /inset/.test(s.boxShadow), what: "header counts sit in a recessed well" },
  { sel: ".live-pill", check: (s) => /flex/.test(s.display), what: "the side banner shows the Sync LED key" },
  { sel: ".section-head .num", check: (s) => s.display === "none", what: "no numerals on section heads" },
  { sel: "h2", check: (s) => SANS(s) && s.textTransform === "none" && s.fontStyle === "normal", what: "section heads are plain sans" },
  { sel: ".button-ink:not(.danger)", check: (s) => /linear-gradient/.test(s.backgroundImage) && s.color === "rgb(255, 244, 220)" && s.borderTopStyle === "solid", what: "primary buttons are dark hardware keys on cream" },
  { sel: ".button-ink.danger", check: (s) => /linear-gradient/.test(s.backgroundImage) && s.color === "rgb(255, 255, 255)", what: "destructive buttons are crimson hardware keys" },
  { sel: ".button-plain", check: (s) => s.borderTopStyle === "solid" && /linear-gradient/.test(s.backgroundImage) && s.textTransform === "none", what: "plain buttons are beveled hardware keys, sentence case" },
  { sel: ".tool", check: (s) => s.borderTopStyle === "solid" && /flex/.test(s.display), what: "toolbar tools are bordered buttons" },
  { sel: ".toggle .switch-track", check: (s) => parseFloat(s.borderTopLeftRadius) >= 9, what: "switches are pills" },
  { sel: ".toggle", check: (s) => s.borderTopStyle !== "none", what: "toggles have a border" },
  { sel: ".toggles", check: (s) => s.listStyleType === "none", what: "toggle lists have no bullets" },
  { sel: ".tabs", check: (s) => /flex/.test(s.display) && s.borderTopStyle === "solid" && s.borderTopLeftRadius === "6px", what: "grouped filters are one segmented control" },
  { sel: ".row-flag-icon", check: (s) => s.color === "rgb(186, 42, 32)", what: "problems use the red circled !" },
  { sel: ".marginalia", check: (s) => s.fontStyle === "normal" && s.textTransform === "none", what: "notices aren't italic or all-caps" },
  { sel: ".rows", check: (s) => s.listStyleType === "none", what: "rows have no bullets" },
];

test("the stylesheet has no @media nested in @media", async ({ owner }, info) => {
  test.skip(info.project.name === "phone", "the stylesheet is the same at every width");
  await owner.goto("/");
  const nested = await owner.evaluate(() => {
    const out = [];
    for (const sheet of document.styleSheets) {
      for (const rule of sheet.cssRules) {
        if (rule instanceof CSSMediaRule)
          for (const inner of rule.cssRules)
            if (inner instanceof CSSMediaRule) out.push(`${rule.conditionText} > ${inner.conditionText}`);
      }
    }
    return out;
  });
  expect(nested, "an unclosed @media block nests every later block inside it").toEqual([]);
});

test("desktop styles apply and no baselined screen leaks machine identity", async ({ owner, world }, info) => {
  test.skip(info.project.name === "phone", "this guards desktop-width styles and shared screen text");
  await owner.setViewportSize({ width: 1280, height: 900 });
  await owner.emulateMedia({ colorScheme: "light" });
  const leaked = [];
  for (const screen of SCREENS) {
    await owner.goto(screen.path);
    const html = await owner.content();
    for (const [what, value] of PRIVATE)
      if (html.includes(value)) leaked.push(`${screen.path}: ${what}`);
    if (html.includes(world.root)) leaked.push(`${screen.path}: an absolute path into the world`);

    for (const probe of [...ALWAYS, ...WHEN_PRESENT]) {
      const el = owner.locator(probe.sel).first();
      if (!(await el.count())) {
        expect(ALWAYS.includes(probe), `${probe.sel} missing on ${screen.path}`).toBe(false);
        continue;
      }
      const style = await el.evaluate((e) => {
        const s = getComputedStyle(e);
        const keys = ["width", "height", "display", "borderTopStyle", "borderTopWidth", "borderTopLeftRadius", "listStyleType", "backgroundImage", "backgroundColor", "boxShadow", "color", "fontFamily", "fontSize", "fontStyle", "textTransform"];
        return Object.fromEntries(keys.map((k) => [k, s[k]]));
      });
      expect(probe.check(style), `${probe.what} on ${screen.path}: ${JSON.stringify(style)}`).toBe(true);
    }
  }
  expect(leaked).toEqual([]);
});
