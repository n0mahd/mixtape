# Accessibility

Every screen passes axe-core with no serious or critical violations in both colour schemes
at 1280, 390 and 320 CSS px, works by keyboard alone with a visible focus ring at those
widths, names every control, and reflows at 1280, 390 and 320 CSS px and 200% zoom
without sideways scrolling.

## Routes
- `GET /`
- `GET /skills`
- `GET /skills/{home}/{name}`
- `GET /skills/{home}/{name}/edit`
- `POST /skills/{home}/{name}/edit`
- `GET /instructions`
- `GET /instructions/{scope}/{file}`
- `GET /memory`
- `GET /memory/confirm`
- `GET /memory/{name}`
- `GET /hooks`
- `GET /mcp`
- `GET /machines`
- `GET /settings`
- `GET /skills/tidy`
- `GET /signin`
- `POST /auth/signin/start`
- `POST /auth/signin/finish`
- `POST /send/start`
- `POST /send/finish`
- `GET /static/{*path}`

## Sub-features
- axe on all 20 signed-in screens (`SCREENS` in `e2e/lib/screens.mjs`, including `hook-new`,
  `hook-edit`, `subagents`, `subagent-detail`, `subagent-new`, Memory's Select mode, its
  confirm page, and Tidy up) plus `front-first-run` and sign-in, light and dark, at 1280
  (desktop) and at 390 and 320 (phone).
- Keyboard, at 1280, 390 and 320: Tab from the top reaches the skip link, every nav section,
  the System / Light / Dark buttons, then the page's controls; Enter on the skip link lands
  in main; focus rings are visible.
- Keyboard: open a skill's drawer, follow "Read the skill", Edit, type, Save (which also
  sends, with background sync or passkey tap), and the commit lands in the knowledge repo.
- Keyboard: start a passkey sign-in from a signed-out browser.
- Every visible nav link, button and `role=img` has an accessible name.
- Settings and sign-out reachable from every page (both widths).
- Reflow at 200% and 1280px (desktop), 390px (phone) and 320px (both), sticky detail aside
  scrolling (`sticky-aside.spec.mjs` when tall detail asides exceed viewport height), and
  the PR #81 mobile top bar + collapsible left drawer at 412, 390, 360 and 320px: collapsed
  by default with zero overflow, setting `inert` / `aria-hidden` on background content and
  trapping `Tab` inside the open drawer, accessible `(i)` info tooltips, and no-JS fallback
  navigation, closing cleanly on backdrop tap, Escape, or nav click.

## How to get to it (user POV)
Any page; Tab from the address bar. Skills → a row → Read the skill → Edit → Save.

## Journeys
- `e2e/journeys/a11y/axe.spec.mjs`: `axe: <screen> (<scheme>)` (20 screens + `front-first-run`), `axe: sign-in (<scheme>)`.
- `e2e/journeys/a11y/keyboard.spec.mjs`: `Tab reaches the skip link, the nav and the page,
  with a visible focus ring, at <1280|390|320>px`, `a skill is opened, edited and saved by keyboard alone`,
  `a passkey sign-in is started by keyboard alone`, `every nav item and icon button has an
  accessible name`, `Settings and sign-out can be reached from every page`.
- `e2e/journeys/a11y/reflow.spec.mjs`: `reflow at <200%|1280px|390px|320px>`,
  `the mobile top bar and collapsible left drawer work cleanly at <412|390|360|320>px`
  (including `inert`/`aria-hidden`, `Tab` trap, `(i)` tooltip, and no-JS fallback),
  and the 12-item (Subagents + Cookies + Artifacts) mobile drawer check.
- `e2e/journeys/a11y/sticky-aside.spec.mjs`: tall sticky detail asides scroll cleanly
  without trapping bottom controls off-screen.
- `e2e/journeys/visual/theme.spec.mjs`: `the theme switch is reachable and named on every
  width`.

## Evidence
Per-step screenshots (`results/<test>/NN-*.png`): each screen per scheme, the focus states
(skip link, nav link, first control in main, Save), every screen at 200% and 320px. Axe
results for each screen are attached as JSON. The keyboard save asserts the new commit
and file contents in `~/Knowledge`.

## Gaps
- No screen-reader run (NVDA/VoiceOver); axe and accessible names stand in for it.
- 200% zoom is emulated as half the CSS width, not real browser zoom. On a phone, 200% is
  ~206px, below WCAG's 320px floor, so it's skipped there.
- No known product bugs are marked any more (`KNOWN` in axe.spec.mjs is empty). Fixed on
  28 November 2026 with the owner's redesign and its follow-up: the numerals are gone;
  `ul.agent-states`; **All on / All off** now named "All on: every skill in Global"
  (2.5.3); muted text, warn notices, the Hub badge and dark mode's filled buttons
  brought to 4.5:1 (tokens `--muted`, `--problem`, dark `--accent`, and the button and
  problem fills behind their text); the phone top bar fits with the theme switch.
- Hover colours aren't checked (axe reads the resting state).

## Gotchas
- Chromium lays out the content of a closed `<details>` when asked for its box, so the
  reflow check skips controls whose `checkVisibility()` is false. Otherwise the Machines
  page's hidden Remove confirmation reads as cut off at 320 px. The check opens one
  Remove confirmation on Machines and measures it open instead. The same goes for
  screenshot masks: mask only the visible element, or the hidden one's box covers the page.
- An axe test is marked as an expected failure only when every serious or critical
  violation matches a known bug (rule and element) in `KNOWN`. Anything new fails it.
  When a bug is fixed, delete its entry.
- The keyboard save uses `pdf-tools`, so the axe and visual screens of `deploy` don't change.
- The phone (Pixel 7) project still takes keyboard input; Tab order is the same.
- The widths are set with `setViewportSize` inside the test and put back in `finally`: the
  owner's page is shared by the other journeys on the worker.
- On narrow viewports (`≤768px`), navigation lives inside the collapsible mobile drawer
  opened from the top bar's menu toggle (replacing the retired icon-only bottom/side rail);
  open the drawer before querying rail links such as Settings or Sign out.
