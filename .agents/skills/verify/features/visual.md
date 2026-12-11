# Visual regression

Every screen looks as approved (documents/design.md: Mixtape, a quiet working UI with the
cassette emblem and slab wordmark kept for Home) at desktop and phone width, in the light
theme (warm paper) and the dark theme (near black), and the System / Light / Dark switch in
the rail picks between them.

For non-Hub visual gates (all equally mandatory before marking a PR Ready or merging), see:
- [Mixtape Desktop](./desktop.md) (`desktop/` — real-display window captures, native `/_desktop/this-machine`, macOS `1024px` HIG icon)
- [T3 Code Overlay](./t3-overlay.md) (`t3_overlay/` — real T3 Code `t3code://app` pill & drawer captures)
- [Herdr Desktop Overlay](./herdr-overlay.md) (`herdr_overlay.rs` — real Herdr `herdr-app check` & Light/Dark `herdr-app shot` captures)
- [iOS Companion & Native Hub](./ios.md) (`ios/` — Simulator/device Light & Dark captures)
- [Public site](./site.md) (`site/` — `mxtp.dev` Light & Dark desktop/phone captures)
- [Public docs](./docs.md) (`docs/` — `docs.mxtp.dev` `node docs/verify.mjs` captures)

## Routes
- `GET /`
- `GET /skills`
- `GET /skills/{home}/{name}`
- `GET /skills/{home}/{name}/edit`
- `GET /instructions`
- `GET /instructions/{scope}/{file}`
- `GET /memory`
- `GET /memory/confirm`
- `GET /memory/{name}`
- `GET /hooks`
- `GET /mcp`
- `GET /machines`
- `POST /machines/pair`
- `GET /settings`
- `GET /skills/tidy`
- `GET /signin`
- `GET /setup/{token}`
- `GET /static/{*path}`

## Sub-features
- Each screen in light and dark: front (Get started at 2 of 3), front on a new hub with no
  passkey (`front-first-run`), skills list, skills with a drawer open, skill detail,
  instructions list and detail, memory list, memory with Select on, the memory confirm page
  (two notes), memory detail, hooks, `hook-new`, `hook-edit`, MCP, `subagents`,
  `subagent-detail`, `subagent-new`, machines, machines with a pairing command, settings,
  the edit page, Tidy up (shop's copy of pdf-tools).
- Sign-in in each mode: passkey sign-in, setup link (`mxtp hub setup`), first run (no
  passkey, window open), closed (no passkey, window over).
- Mobile top bar + collapsible left drawer (PR #81): collapsed by default on narrow
  viewports, full labels and theme switch inside the drawer when opened.
- The System / Light / Dark switch: uses CSS `light-dark()` tokens; each press sets
  `data-theme` on `<html>` (System removes it) and `aria-pressed`, the ground really
  changes (`#F5F2EB` ↔ `#0D0C10`), and the choice survives a reload and other pages
  (`localStorage` `mixtape.theme`). Dark picked and a dark device give identical colour
  tokens.
- Structure: the Tactile Studio design's fixed points (204px brushed-plate left side
  banner, warm paper `#F5F2EB` / dark `#0D0C10` ground, type, sheets, buttons, switches,
  segmented filters, the red `!`) as computed styles at 1280px.

## How to get to it (user POV)
The 204px left side banner (desktop) or collapsible left drawer opened from the mobile top bar (phone) for each section; Add a machine on Machines; `/signin` signed out; the setup link the hub prints.

## Journeys
- `e2e/journeys/visual/screens.spec.mjs`: `<screen> (<scheme>)` (covering all 20 screens
  including `hook-new`, `hook-edit`, `subagents`, `subagent-detail`, `subagent-new`),
  `skills with a drawer open`, `machines with a pairing command`, `sign-in: passkey`,
  `sign-in: setup link`, `sign-in: first run`, `sign-in: closed`.
- `e2e/journeys/visual/theme.spec.mjs`: `System, Light and Dark each apply and are
  remembered (device in <light|dark>)`, `the theme switch is reachable and named on every
  width`, `Dark picked and a dark device give the same colours`.

- `e2e/journeys/visual/structure.spec.mjs`: `the stylesheet has no @media nested in @media`,
  `desktop styles apply: <screen>` (computed styles of known controls at 1280px in the
  light theme, from `documents/design.md`: 204px brushed-plate left side banner with the
  theme switch and five-stripe dashes, warm paper `#F5F2EB` ground, `Inter` UI, 22px
  titles, 8px sheets, solid ink-on-cream and problem-red buttons, pill switches, segmented
  filters, the red `!`, plain notices; Home's tape banner with the emblem and the
  `Alfa Slab One` wordmark. A control missing from a screen is skipped, except the
  always-present ones).

## Evidence
- Pixels: `toHaveScreenshot` with `maxDiffPixelRatio: 0` (playwright.config.mjs). It used to
  allow 1%, and a changed Settings sentence ("within 10 minutes" → "within a minute", 121
  pixels) passed unnoticed; exact comparison was stable over repeated runs with 4 workers.
- Words: each screen's text in light (`<screen>.txt`, port and dates normalised, masked parts
  as `[masked]`), so any wording change fails with the exact line in the diff.
Baselines in `e2e/baselines/{desktop,phone}/journeys/visual/screens.spec.mjs/*.png`
(re-recorded for the owner's redesign on 28 November 2026 and for the Tactile Studio refresh
on 4 December 2026: grain, bevels, wells, the cassette trim and the Live / Locked LED; looked
at one by one). A failing comparison attaches expected, actual and diff to the report.

## Gaps
- Real devices and Safari/Firefox rendering: Chromium only.
- Hover states aren't captured.
- Baselines are taken in the device's scheme (System); Light and Dark picked by hand are
  checked by `theme.spec.mjs` through tokens and the ground colour, not pixels.

## Gotchas
- Don't use `toHaveScreenshot({ stylePath })`: Playwright injects it as an inline
  `<style>`, the hub's CSP blocks it, and the owner fixture fails on the CSP violation.
  `animations: "disabled"` in the config already stops transitions, and masks work.
- Masked per run: dates on Settings (`.row-desc.mono`), the pairing command (port + code),
  the first-run minutes note. Paths are shown `~/`-relative, so they don't need a mask.
- The spec uses `worldOptions: { purpose: "visual", seedWith: screensSeed }` so it gets its
  own world (a Save or Send from another spec on the same worker would change the front
  page and Settings), with shop's copy of pdf-tools so Tidy up has something to show.
- `theme.spec.mjs` shares that world and the owner's page with the baselines: it removes
  `mixtape.theme` after each test, or a later screenshot comes out in the picked theme.
- `sign-in: passkey` must request `owner`, or the world has no passkey and shows first run.
- Update baselines with `--update-snapshots` only after an intended design change, and
  look at every changed image before committing.
