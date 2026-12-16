# Accessibility

Every screen passes axe-core with no serious or critical violations in both colour schemes
at 1280, 390 and 320 CSS px, works by keyboard alone with a visible focus ring at those
widths, names every control, and reflows at 1280, 390 and 320 CSS px and 200% zoom
without sideways scrolling.

## Routes
- `GET /`
- `GET /board`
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
- `GET /subagents`
- `GET /subagents/{name}`
- `GET /subagents/new`
- `GET /cookies`
- `GET /artifacts`
- `GET /artifacts/{slug}`
- `GET /artifacts/domains`
- `GET /_desktop/this-machine`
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
  scrolling (`sticky-aside.spec.mjs`: tall detail asides scroll cleanly, in-aside `(i)` popovers stay within bounds, narrow/phone views stack statically), and
  the PR #81 mobile top bar + collapsible left drawer (`≤720px`) at 412, 390, 360 and 320px: collapsed
  by default with zero overflow, setting `inert` / `aria-hidden` on background content and
  trapping `Tab` inside the open drawer, accessible `(i)` info tooltips, closing cleanly on backdrop tap, Escape, or nav click (plus CSS no-JS stacked fallback and `prefers-reduced-motion: reduce`).
- Additional keyboard & ARIA controls: Markdown editor `role="tablist"` (`ArrowLeft`/`ArrowRight` moves tabs, with switching to `edit` focusing the textarea; `Ctrl/Cmd+S` saves), `Escape` clearing `[data-filter-list]`, closing `details.confirm-remove`, and closing `/artifacts/{slug}` collapsible `[data-art-upload-panel]` (restoring focus), optimistic `.opt-status` (`role="status" aria-live="polite"` + `Dismiss` button, plus focus restoration by `aria-label` after fragment swaps), Board native `<dialog id="board-lightbox">` and `role="status" aria-live="polite"` toast, `/settings#dreaming` `role="radiogroup"` segmented controls + live regions (`[data-dream-status]` `aria-live="polite"`, `[data-dream-all-off]`/`[data-dream-agent-warn]` `role="status"`, `[data-error]` `role="alert"`), styled HTML 404 (`not_found.html`, `section[aria-labelledby="not-found-head"]` + **Back to Home**), global `prefers-reduced-motion: reduce` (including `.board-led.pulse` and `.opt-status`), Artifacts keyboard-activatable drop zone, and Mixtape Desktop updater UI (`[data-desktop-update-dot]` dynamically updating the `"This machine"` rail link's `href`/`title`/`aria-label`, `/_desktop/this-machine` `<section id="app-updates">`, and unpaired Desktop `<section id="app-updates-bar">`).

## How to get to it (user POV)
Any page; Tab from the address bar. Skills → a row → Read the skill → Edit → Save.

## Journeys
- `e2e/journeys/a11y/axe.spec.mjs`: `axe: all signed-in screens (<scheme>)` (20 `SCREENS`), `axe: sign-in (light and dark)`, `axe: front, first run (light and dark)` (plus spot `AxeBuilder` checks in `e2e/journeys/distribute/background-sync.spec.mjs`).
- `e2e/journeys/a11y/keyboard.spec.mjs`: `Tab reaches the skip link, the nav and the page, with a visible focus ring, at <1280|390|320>px`, `a skill is opened, edited and saved by keyboard alone`, `a passkey sign-in is started by keyboard alone`, `every nav item and icon button has an accessible name`, `Settings and sign-out can be reached from every page`, `an (i) opens by keyboard, one at a time, closes on Escape, and stays on screen at 390px`, `mobile drawer makes background inert while open, traps Tab inside #nav-rail, and clears on close or desktop widen`.
- `e2e/journeys/a11y/reflow.spec.mjs`: `reflow at <200%|1280px|390px|320px>`, `the mobile top bar and collapsible left drawer work cleanly at <412|390|360|320>px` (`inert`/`aria-hidden`, Escape/backdrop/nav close, Settings `#appearance`), and the full-menu mobile drawer check (Subagents + Cookies + Artifacts enabled — currently **10 `.nav > li` / 13 items** including `Board`, see Gaps).
- `e2e/journeys/a11y/sticky-aside.spec.mjs`: tall sticky detail asides scroll cleanly, in-aside `(i)` popovers stay inside bounds, and narrow/phone views stack cleanly.
- `e2e/journeys/visual/theme.spec.mjs`: `the theme switch is reachable and named on every width`.

## Evidence
Per-step screenshots (`results/<test>/NN-*.png`): focus states (skip link, nav link, first control in main, Save), reflow screens at `200%`, `1280px`, `390px`, and `320px`, and `sticky-aside.spec.mjs` captures. In `axe.spec.mjs`, screenshots and JSON violation attachments are emitted only when a serious/critical violation is found (0 attachments when clean). The keyboard save asserts the new commit and file contents in `~/Knowledge`.

## Gaps
- **Known E2E test drift (outside `.agents/skills/verify/`)**: adding unconditional `Board` at the top of `#nav-rail .nav` increased the full-menu count from `9` to `10` `.nav > li` (13 total items), causing `e2e/journeys/a11y/reflow.spec.mjs:175` (`toHaveCount(9)`) to fail live on `[phone]` and leaving `"Board"` omitted from `reflow.spec.mjs:106,114,192` (plus stale `"all 12 items"` title at `:157`) and `SECTIONS` in `keyboard.spec.mjs:12`.
- **Known product a11y gaps**:
  - `crates/mixtape-web/templates/base.html:49` sets `aria-label="{{ n.label }}"` on each nav `<a>`, overriding its inner `.nav-badge` `aria-label="{{ n.badge }} waiting on you"` (hiding badge counts from the link's accessible name and placing `aria-label` on a role-less `<span>`).
  - `crates/mixtape-web/templates/board.html:11` puts `aria-label="Filter work board"` on a generic `<div>` with no `role` (missed by axe since `/board` is not in `SCREENS`), and `board.html:223-238` places `<button type="button" class="meta-preview">` inside `<summary class="ws-row">` (nested interactive control when workstreams have previews).
  - Mixtape Desktop updater UI: `desktop/ui/app.css:749-751` reduced-motion rule omits `*::after` (leaving `.switch-track::after` animated), `desktop/ui/app.js:1070-1080` (`focusAppUpdates`) and `:1139` (`syncCard`) scroll with `behavior: "smooth"` unconditionally without moving keyboard focus, `#app-updates` hash focus on `/_desktop/this-machine` highlights/scrolls without moving keyboard focus, and `#tm-updates-pill`/`#tm-updates-desc` (`desktop_this_machine.html`) and `#app-updates-pill`/`#app-updates-desc` (`desktop/ui/index.html`) lack `aria-live` regions.
- Newer screens (`/board`, `/artifacts`, `/artifacts/{slug}`, `/artifacts/domains`, `/cookies`, `/proposals`, `/skills/new`, `/skills/updates`, `/skills/add-github`, `/mcp/new`, `/mcp/activity`, `/_desktop/this-machine`, styled HTML 404, and `/settings#dreaming` in its enabled state) are not yet in `SCREENS` (`e2e/lib/screens.mjs`) for automated axe/reflow/keyboard sweeps, and no Playwright a11y test runs the mobile nav fallback with `javaScriptEnabled: false`.
- No screen-reader run (NVDA/VoiceOver); axe and accessible names stand in for it.
- 200% zoom is emulated as half the CSS width, not real browser zoom. On a phone, 200% is ~206px, below WCAG's 320px floor, so it's skipped there.
- No known axe violations are marked (`KNOWN` in `axe.spec.mjs` is empty; `.section-head .num` spans stay hidden via `display: none`, though `send_review.html` omits `aria-hidden="true"` and `artifacts_domains.html` renders `<span class="num" aria-hidden="true">` inside `<h3>` outside `.section-head`).
- Hover colours aren't checked (axe reads the resting state).
- Focus-ring nuance: `.art-drop:focus-visible`, `.search:focus`, `.script-text:focus`, `.inline-reply input[type="text"]:focus`, `.editor textarea:focus`, `.instr-text:focus`, and `.file-form textarea:focus` set `outline: none` and rely on border/background cues rather than the global `2px solid var(--accent)` outline (not caught yet because `/artifacts` and `/board` are not in `SCREENS` and `keyboard.spec.mjs` does not assert `.ring` on filter/editor inputs).

## Gotchas
- Chromium lays out the content of a closed `<details>` when asked for its box, so the reflow check skips controls whose `checkVisibility()` is false. Otherwise the Machines page's hidden Remove confirmation reads as cut off at 320 px. The check opens one Remove confirmation on Machines and measures it open instead. The same goes for screenshot masks: mask only the visible element, or the hidden one's box covers the page.
- An axe test is marked as an expected failure only when every serious or critical violation matches a known bug (rule and element) in `KNOWN`. Anything new fails it. When a bug is fixed, delete its entry.
- The keyboard save uses `pdf-tools`, so the axe and visual screens of `deploy` don't change.
- The phone (Pixel 7) project still takes keyboard input; Tab order is the same.
- The widths are set with `setViewportSize` inside the test and put back in `finally`: the owner's page is shared by the other journeys on the worker.
- On narrow viewports (`≤720px`, matching `@media (max-width: 720px)` in `mixtape.css` and `mixtape.js`), navigation lives inside the collapsible mobile drawer opened from the top bar's menu toggle; open the drawer before querying rail links such as Settings or Sign out.
