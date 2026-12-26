# Accessibility

Every screen passes axe-core with no serious or critical violations in both colour schemes
at 1280, 390 and 320 CSS px, works by keyboard alone with a visible focus ring at those
widths, names every control, and reflows at 1280, 390 and 320 CSS px and 200% zoom
without sideways scrolling.

## Routes
- `GET /{$}` (`GET /`)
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
- `GET /hooks/new`
- `GET /hooks/{scope}/{name}/edit`
- `GET /mcp`
- `GET /cookies`
- `GET /machines`
- `GET /settings`
- `GET /skills/tidy`
- `GET /signin`
- `POST /auth/signin/start`
- `POST /auth/signin/finish`
- `POST /send/start`
- `POST /send/finish`
- `GET /static/{path...}`

## Sub-features
- axe on all 17 signed-in screens (`SCREENS` in `e2e/lib/screens.mjs`, including `hook-new`,
  `hook-edit`, Memory's Select mode, its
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
  scrolling (`sticky-aside.spec.mjs`: tall detail asides scroll cleanly, in-aside `(i)` popovers stay within bounds, narrow/phone views stack statically), and
  the PR #81 mobile top bar + collapsible left drawer (`≤720px`) at 412, 390, 360 and 320px: collapsed
  by default with zero overflow, setting `inert` / `aria-hidden` on background content and
  trapping `Tab` inside the open drawer, accessible `(i)` info tooltips, closing cleanly on backdrop tap, Escape, or nav click (plus CSS no-JS stacked fallback and `prefers-reduced-motion: reduce`).
- Additional keyboard & ARIA controls: Markdown editor `role="tablist"` (`ArrowLeft`/`ArrowRight` + `Ctrl/Cmd+S`), `Escape` clearing `[data-filter-list]`, shared inline `details.confirm-remove` (`_confirm_remove.html`: trigger hidden when open under JS, **Cancel** `[data-close-details]` and `Escape` close & restore focus to `<summary>` via `mixtape.js`; note `artifact.html` and `artifacts_domains.html` still use `window.confirm` via `data-art-confirm`), Board `role="tablist"`, deck controls, mobile filter toggle, toast live region, Quote & Cite controls (`aria-label="Dismiss quote prompt"`, `aria-label="Remove quote"`, `aria-label="Attached quotes"`, `role="alert"` error box), native `<dialog id="board-lightbox">`, and Artifacts keyboard-activatable drop zone.

## How to get to it (user POV)
Any page; Tab from the address bar. Skills → a row → Read the skill → Edit → Save.

## Journeys
- `e2e/journeys/a11y/axe.spec.mjs`: `axe: all signed-in screens (<scheme>)` (17 `SCREENS`), `axe: sign-in (light and dark)`, `axe: front, first run (light and dark)` (plus spot `AxeBuilder` checks in `e2e/journeys/distribute/background-sync.spec.mjs`).
- `e2e/journeys/a11y/keyboard.spec.mjs`: `Tab reaches the skip link, the nav and the page, with a visible focus ring, at <1280|390|320>px`, `a skill is opened, edited and saved by keyboard alone`, `a passkey sign-in is started by keyboard alone`, `every nav item and icon button has an accessible name`, `Settings and sign-out can be reached from every page`, `an (i) opens by keyboard, one at a time, closes on Escape, and stays on screen at 390px`, `mobile drawer makes background inert while open, traps Tab inside #nav-rail, and clears on close or desktop widen`.
- `e2e/journeys/a11y/reflow.spec.mjs`: `reflow at <200%|1280px|390px|320px>`, `the mobile top bar and collapsible left drawer work cleanly at <412|390|360|320>px` (`inert`/`aria-hidden`, Escape/backdrop/nav close, Settings `#appearance`), and the full-menu mobile drawer check (Cookies + Artifacts enabled — **10 `.nav > li` / 13 items** including conditional `Board` and `Agents`, already updated to `toHaveCount(10)` at line 174).
- `e2e/journeys/a11y/sticky-aside.spec.mjs`: tall sticky detail asides scroll cleanly, in-aside `(i)` popovers stay inside bounds, and narrow/phone views stack cleanly.
- `e2e/journeys/visual/theme.spec.mjs`: `the theme switch is reachable and named on every width`.

## Evidence
Per-step screenshots (`results/<test>/NN-*.png`): focus states (skip link, nav link, first control in main, Save), reflow screens at `200%`, `1280px`, `390px`, and `320px`, and `sticky-aside.spec.mjs` captures. In `axe.spec.mjs`, screenshots and JSON violation attachments are emitted only when a serious/critical violation is found (0 attachments when clean). The keyboard save asserts the new commit and file contents in `~/Knowledge`.

## Gaps
- **Known live failure / E2E drift (outside `.agents/skills/verify/`)**:
  - `e2e/journeys/a11y/reflow.spec.mjs:141` (`expect(owner).toHaveURL(/\/settings$/)`) currently fails across mobile widths because clicking the `Settings` rail link while already on `/settings#sync` retains `#sync` under PJAX.
  - `e2e/journeys/a11y/keyboard.spec.mjs:12` `SECTIONS` (`["Skills", "Instructions", "Memory", "Hooks", "MCP", "Machines"]`) omits both `"Board"` and `"Agents"` (as well as optional `"Cookies"` and `"Artifacts"`).
- Newer screens (`EXTRA_SCREENS` `/board`, `/agents`, `/artifacts`, `/cookies`, `/skills/updates`, `/mcp/activity`, plus `/agents/{slug}`, `/routines`, `/artifacts/{slug}`, `/artifacts/domains`, `/proposals`, `/skills/new`, `/skills/add-github`, `/mcp/new`, `/_desktop/this-machine`) are not yet in `SCREENS` (`e2e/lib/screens.mjs`) for automated axe/reflow/keyboard sweeps, and no Playwright a11y test runs the mobile nav fallback with `javaScriptEnabled: false`. Board's Quote & Cite trigger currently activates from text selection only (no non-selection keyboard trigger), and `board.js` binds `ArrowLeft`/`ArrowRight` to deck stepping rather than the `role="tablist"` tabs.
- No screen-reader run (NVDA/VoiceOver); axe and accessible names stand in for it.
- 200% zoom is emulated as half the CSS width, not real browser zoom. On a phone, 200% is ~206px, below WCAG's 320px floor, so it's skipped there.
- No known axe violations are marked (`KNOWN` in `axe.spec.mjs` is empty; `.num` spans remain hidden via CSS `display: none`).
- Hover colours aren't checked (axe reads the resting state).

## Gotchas
- Chromium lays out the content of a closed `<details>` when asked for its box, so the reflow check skips controls whose `checkVisibility()` is false. Otherwise the Machines page's hidden Remove confirmation reads as cut off at 320 px. The check opens one Remove confirmation on Machines and measures it open instead. The same goes for screenshot masks: mask only the visible element, or the hidden one's box covers the page.
- An axe test is marked as an expected failure only when every serious or critical violation matches a known bug (rule and element) in `KNOWN`. Anything new fails it. When a bug is fixed, delete its entry.
- The keyboard save uses `pdf-tools`, so the axe and visual screens of `deploy` don't change.
- The phone (Pixel 7) project still takes keyboard input; Tab order is the same.
- The widths are set with `setViewportSize` inside the test and put back in `finally`: the owner's page is shared by the other journeys on the worker.
- On narrow viewports (`≤720px`, matching `@media (max-width: 720px)` in `mixtape.css` and `mixtape.js`), navigation lives inside the collapsible mobile drawer opened from the top bar's menu toggle; open the drawer before querying rail links such as Settings or Sign out.
