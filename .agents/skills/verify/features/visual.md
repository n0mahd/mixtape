# Visual regression

Every screen looks as approved (`documents/design.md`: Mixtape's Tactile Studio UI, with the cassette emblem and `Alfa Slab One` wordmark in the persistent left rail / mobile top bar on every page and uppercase `24px` `Alfa Slab One` section mastheads / calm `24px` `Inter` detail headings) at desktop and phone width, in the light theme (warm paper `#F5F2EB`) and the dark theme (near black `#0D0C10`), and the System / Light / Dark switch in the rail (plus Settings' phone-only Appearance segmented control) picks between them.

For non-Hub visual gates (all equally mandatory before marking a PR Ready or merging), see:
- [Mixtape Desktop](./desktop.md) (`desktop/` — `verify-desktop` paired side-by-side Web Hub vs Pure-Go Gio Desktop PNGs at `1280×760` and `720×760`, `/_desktop/this-machine`, close-to-tray + reopen)
- [T3 Code Overlay](./t3-overlay.md) (`internal/overlay/` — real T3 Code `t3code://app` tape-only cassette Home icon, shared embedded Work Board iframe, collision-free responsive pill & drawer captures)
- [Herdr Desktop Overlay](./herdr-overlay.md) (`internal/overlay/herdr.go` — real Herdr `herdr-app check` & Light/Dark `herdr-app shot` captures)
- [iOS Companion & Native Hub](./ios.md) (`ios/` — Simulator/device Light & Dark captures across Board → Hub → Safari Sync)
- [Public site](./site.md) (`site/` — `mxtp.dev` Light & Dark desktop/phone captures)
- [Public docs](./docs.md) (`docs/` — `docs.mxtp.dev` `node docs/verify.mjs` captures)

## Routes
- `GET /`
- `GET /board` (Live Work Board — covered by `e2e/journeys/board.spec.mjs` Light/Dark desktop & phone captures)
- `GET /skills`
- `GET /skills/{home}/{name}`
- `GET /skills/{home}/{name}/edit`
- `GET /instructions`
- `GET /instructions/{scope}/{file}`
- `GET /memory`
- `GET /memory/confirm`
- `GET /memory/{name}`
- `GET /hooks`
- `GET /hooks/new`
- `GET /hooks/{scope}/{name}/edit`
- `GET /mcp`
- `GET /machines`
- `POST /machines/pair`
- `GET /settings`
- `GET /skills/tidy`
- `GET /signin`
- `GET /setup/{token}`
- `GET /static/{path...}`

## Sub-features
- **Shared Tactile Studio design tokens (`internal/core/ui/tokens.json`):** single source of truth for light/dark palettes (`#F5F2EB` / `#0D0C10`), 5 brand cassette stripes, 7 section stripes (`board`, `skills`, `instructions`, `memory`, `hooks`, `mcp`, `cookies`), and layout metrics (`rail_width: 204`, `sheet_radius: 8`, `top_trim: 3`, `stripe_lamp_width: 12`, `stripe_lamp_height: 4`; note: `nativeui/chrome.go` consumes `RailWidth` while `emblem.go` mirrors `12×4dp`). Desktop also supports a collapsed icon-only rail (`html[data-rail-collapsed="true"] { --rail-w: 58px; }` in `internal/webviews/static/mixtape.css`).
- **Recent visual contracts (`internal/web/parity_contract_test.go`, `internal/ui/ui_test.go`, `internal/ui/agent_chips_test.go`, `internal/webviews/static/{mixtape,optimistic}.css`):** tight rail & bottom-right optimistic/Desktop toasts (Web `.board-toast` stays bottom-center), compact clickable `.agent-chip` harness picker (`min-height: 28px`, `14px` icon, `5px` dot), neutral clean catalog rows (zero status dots / no explainer sentence on clean `/hooks` rows), and inline `/cookies` `form.signin-add` / `FormFirst` Allow website bar.
- Each screen in light and dark: front (Get started at 2 of 3), front on a new hub with no
  passkey (`front-first-run`), skills list, skills with a drawer open, skill detail,
  instructions list and detail, memory list, memory with Select on, the memory confirm page
  (two notes), memory detail, hooks, `hook-new`, `hook-edit`, MCP, machines, machines with a pairing command, settings,
  the edit page, Tidy up (shop's copy of pdf-tools), plus `/board` + `/` `.board-overview-banner` (`e2e/journeys/board.spec.mjs`) and the styled Tactile Studio **Not found** (`404`, `internal/webviews/templates/not_found.html`) page (`internal/web/` + `control-mixtape` Light/Dark inspection).
- Sign-in in each mode: passkey sign-in, setup link (`mxtp hub setup`), first run (no
  passkey, window open), closed (no passkey, window over).
- Mobile top bar + collapsible left drawer (`<= 720px`, PR #81): collapsed by default on narrow
  viewports, full labels and theme switch inside the drawer when opened (plus Settings' phone-only `.segmented` Appearance switcher).
- The System / Light / Dark switch: uses CSS `light-dark()` tokens alongside paired `@media (prefers-color-scheme: dark)` + `:root[data-theme="dark"]` overrides for `--ground` and `--*-shadow` tokens; each press sets `data-theme` on `<html>` (System removes it) and `aria-pressed`, the ground really changes (`#F5F2EB` ↔ `#0D0C10`), and the choice survives a reload and other pages (`localStorage` `mixtape.theme`). Dark picked and a dark device give identical colour tokens.
- Structure: the Tactile Studio design's fixed points (204px brushed-plate left side banner with persistent cassette mark + `Alfa Slab One` wordmark, 3px five-colour top trim, 7 spectral nav stripe tokens `--stripe-{board,skills,instructions,memory,hooks,mcp,cookies}`, warm paper `#F5F2EB` / dark `#0D0C10` ground, `24px` uppercase `Alfa Slab One` mastheads / `24px` calm `Inter` `h1.detail-title`, beveled `linear-gradient` hardware-key buttons, 8px sheets, pill switches, segmented filters, red `!`) as computed styles at 1280px, plus zero machine-identity leaks.

## How to get to it (user POV)
The 204px left side banner (desktop) or collapsible left drawer opened from the mobile top bar (phone) for each section; Add a machine on Machines; `/signin` signed out; the setup link the hub prints; any unmatched browser URL for styled 404.

## Journeys
- `e2e/journeys/visual/screens.spec.mjs`: `<screen> (<scheme>)` (covering all 17 screens including `hook-new`, `hook-edit`), `front: first run (<scheme>)`, `skills with a drawer open`, `machines with a pairing command`, `sign-in: passkey`, `sign-in: setup link`, `sign-in: first run`, `sign-in: closed`.
- `e2e/journeys/visual/theme.spec.mjs`: `System, Light and Dark each apply and are remembered (device in <light|dark>)`, `the theme switch is reachable and named on every width`, `Dark picked and a dark device give the same colours`.
- `e2e/journeys/visual/structure.spec.mjs`: `the stylesheet has no @media nested in @media`, `desktop styles apply and no baselined screen leaks machine identity` (computed styles of known controls at 1280px in light mode — brushed-plate left side banner `180..220px`, persistent rail `.brand-word` in `Alfa Slab One`, `24px` uppercase `Alfa Slab One` section `h1` and calm `Inter` `h1.detail-title`, beveled `linear-gradient` buttons, 8px sheets, pill switches, segmented filters, red `!`, plain notices — plus assertion that no screen leaks host/user/home/`world.root`).
- `e2e/journeys/board.spec.mjs`: non-baselined visual proof PNGs under `target/verify/board-proof/` (`overview-banner-desktop-light.png`, `v2-{needs,running,activity,done,plain}-desktop-{scheme}.png`, `v2-{needs,running,activity,done}-phone-{scheme}.png`, plus mobile/embed/desktop captures).

## Evidence
- Pixels: `toHaveScreenshot` with `maxDiffPixelRatio: 0` (`e2e/playwright.config.mjs`). Exact comparison is stable over repeated runs with 4 workers.
- Words: each screen's text in light (`<screen>.txt`, port and dates normalised, masked parts as `[masked]`), so any wording change fails with the exact line in the diff.
Baselines live in `e2e/baselines/{desktop,phone}/journeys/visual/screens.spec.mjs/` (**66 files per project**: 48 `.png` + 18 `.txt`). A failing comparison attaches expected, actual and diff to the report.

## Gaps
- Real devices and Safari/Firefox rendering: Chromium only.
- Hover states aren't captured.
- Baselines are taken in the device's scheme (System); Light and Dark picked by hand are checked by `theme.spec.mjs` through tokens and the ground colour, not pixels.
- Newer Hub UI screens (`EXTRA_SCREENS`: `/board`, `/agents`, `/artifacts`, `/cookies`, `/skills/updates`, `/mcp/activity`, plus styled `not_found.html` 404, `/_desktop/this-machine`, `/oauth/authorize`, `/memory#dreaming`) are not yet in `SCREENS` / `e2e/baselines/`.

## Gotchas
- Don't use `toHaveScreenshot({ stylePath })`: Playwright injects it as an inline `<style>`, the hub's CSP blocks it, and the owner fixture fails on the CSP violation. `animations: "disabled"` in the config already stops transitions, and masks work.
- Masked per run: dates on Settings (`.row-desc.mono`), `[data-endpoint-url]` on `/mcp`, pairing values (`[data-pair-hub]`, `[data-pair-code]`, `.pair-qr-frame`) on `/machines`, and `.editor-note` on first-run/closed `/signin`. Paths are shown `~/`-relative, so they don't need a mask.
- When testing styled `404` interactively with `control-mixtape`, Chromium logs a `404 (Not Found)` console error; call `browser errors --clear` afterward before continuing the session.
- The spec uses `worldOptions: { purpose: "visual", seedWith: screensSeed }` so it gets its
  own world (a Save or Send from another spec on the same worker would change the front
  page and Settings), with shop's copy of pdf-tools so Tidy up has something to show.
- `theme.spec.mjs` shares that world and the owner's page with the baselines: it removes
  `mixtape.theme` after each test, or a later screenshot comes out in the picked theme.
- `sign-in: passkey` must request `owner`, or the world has no passkey and shows first run.
- Update baselines with `--update-snapshots` only after an intended design change, and
  look at every changed image before committing.
