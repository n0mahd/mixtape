# Visual regression

Every screen looks as approved (`documents/design.md`: Mixtape's Tactile Studio UI, with the cassette emblem and `Alfa Slab One` wordmark in the persistent left rail / mobile top bar on every page and uppercase `24px` `Alfa Slab One` section mastheads / calm `24px` `Inter` detail headings) at desktop and phone width, in the light theme (warm paper `#F5F2EB`) and the dark theme (near black `#0D0C10`), and the System / Light / Dark switch in the rail (plus Settings' phone-only Appearance segmented control) picks between them.

For non-Hub visual gates (all equally mandatory before marking a PR Ready or merging), see:
- [Mixtape Desktop](./desktop.md) (`desktop/` — real-display window captures, native `/_desktop/this-machine`, tray Home/Reload & stuck-document recovery, macOS `1024px` HIG icon)
- [T3 Code Overlay](./t3-overlay.md) (`internal/overlay/` — real T3 Code `t3code://app` top-left brand button, Home Work Board stage, docked pill & drawer captures)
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
- `GET /subagents`
- `GET /subagents/{name}`
- `GET /subagents/new`
- `GET /machines`
- `POST /machines/pair`
- `GET /agents`
- `GET /agents/{slug}`
- `GET /routines`
- `GET /settings`
- `GET /skills/tidy`
- `GET /signin`
- `GET /setup/{token}`
- `GET /static/{path...}`

## Sub-features
- Each screen in light and dark: front (Get started at 2 of 3), front on a new hub with no
  passkey (`front-first-run`), skills list, skills with a drawer open, skill detail,
  instructions list and detail, memory list, memory with Select on, the memory confirm page
  (two notes), memory detail, hooks, `hook-new`, `hook-edit`, MCP, `subagents`,
  `subagent-detail`, `subagent-new`, machines, machines with a pairing command, settings,
  the edit page, Tidy up (shop's copy of pdf-tools), plus `/board` + `/` `.board-overview-banner` (`e2e/journeys/board.spec.mjs`), `/agents` + `/agents/{slug}` (always-visible unstriped **Agents** rail item; zero standalone `Routines` rail entry), and the styled Tactile Studio **Not found** (`404`, `internal/webviews/templates/not_found.html`) page (`internal/web/` + `control-mixtape` Light/Dark inspection).
- Sign-in in each mode: passkey sign-in, setup link (`mxtp hub setup`), first run (no
  passkey, window open), closed (no passkey, window over).
- **Bottom-left update popover & collapsed rail (T-148)**: `#rail-update` button sits in the rail footer while `#rail-update-pop` renders outside `#nav-rail` (`position: fixed; left: 12px; bottom: 54px; z-index: 75`) so `.rail`'s `overflow-y: auto` never clips it across expanded rail, desktop collapsed icon-only rail (`html[data-rail-collapsed="true"]`), and phone drawer (`e2e/journeys/distribute/bottom-left-update.spec.mjs`).
- **Mobile top bar, collapsible drawer & skill-row alignment (`<= 720px`, PR #81 & #249)**: drawer collapsed by default on narrow viewports with full labels and theme switch inside when opened (plus Settings' phone-only `.segmented` Appearance switcher); mobile skill rows align `.marks.all`, `.row-switch-slot`, `.chev`, and `.row-switch` cleanly along the top line (`mixtape.css`).
- **PJAX persistent-rail navigation**: zero-reload `<main>` swaps (`mixtape.js`, updating rail `aria-current="page"` and `main[data-stripe]` while keeping `#nav-rail`, `/ui/events` SSE, and `#rail-update` alive, with `PJAX_LOADABLE_SCRIPTS` for `agents.js`/`artifacts.js`; `e2e/journeys/navigation/pjax.spec.mjs`).
- The System / Light / Dark switch: uses CSS `light-dark()` tokens alongside paired `@media (prefers-color-scheme: dark)` + `:root[data-theme="dark"]` overrides for `--ground` and `--*-shadow` tokens; each press sets `data-theme` on `<html>` (System removes it) and `aria-pressed`, the ground really changes (`#F5F2EB` ↔ `#0D0C10`), and the choice survives a reload and other pages (`localStorage` `mixtape.theme`). Dark picked and a dark device give identical colour tokens.
- Structure: the Tactile Studio design's fixed points (204px brushed-plate left side banner with persistent cassette mark + `Alfa Slab One` wordmark, 3px five-colour top trim, 8 spectral nav stripe tokens `--stripe-{board,skills,instructions,memory,hooks,mcp,subagents,cookies}`, warm paper `#F5F2EB` / dark `#0D0C10` ground, `24px` uppercase `Alfa Slab One` mastheads / `24px` calm `Inter` `h1.detail-title`, beveled `linear-gradient` hardware-key buttons, 8px sheets, pill switches, segmented filters, red `!`) as computed styles at 1280px, plus zero machine-identity leaks.

## How to get to it (user POV)
The 204px left side banner (desktop) or collapsible left drawer opened from the mobile top bar (phone) for each section; Add a machine on Machines; `/signin` signed out; the setup link the hub prints; any unmatched browser URL for styled 404.

## Journeys
- `e2e/journeys/visual/screens.spec.mjs`: `<screen> (<scheme>)` (covering all 20 screens including `hook-new`, `hook-edit`, `subagents`, `subagent-detail`, `subagent-new`), `front: first run (<scheme>)`, `skills with a drawer open`, `machines with a pairing command`, `sign-in: passkey`, `sign-in: setup link`, `sign-in: first run`, `sign-in: closed`.
- `e2e/journeys/visual/theme.spec.mjs`: `System, Light and Dark each apply and are remembered (device in <light|dark>)`, `the theme switch is reachable and named on every width`, `Dark picked and a dark device give the same colours`.
- `e2e/journeys/visual/structure.spec.mjs`: `the stylesheet has no @media nested in @media`, `desktop styles apply and no baselined screen leaks machine identity` (computed styles of known controls at 1280px in light mode — 204px brushed-plate left side banner, persistent rail `.brand-word` in `Alfa Slab One`, `24px` uppercase `Alfa Slab One` section `h1` and calm `Inter` `h1.detail-title`, beveled `linear-gradient` buttons, 8px sheets, pill switches, segmented filters, red `!`, plain notices — plus assertion that no screen leaks host/user/home/`world.root`).
- `e2e/journeys/board.spec.mjs`: 19 non-baselined visual proof PNGs under `target/verify/board-proof/` (`overview-banner-desktop-light.png` + 10 desktop `v2-{needs,running,activity,done,plain}-desktop-{light,dark}.png` + 8 phone `v2-{needs,running,activity,done}-phone-{light,dark}.png`).
- `e2e/journeys/distribute/bottom-left-update.spec.mjs`: unclipped `#rail-update-pop` proof across expanded rail, collapsed rail, and phone drawer.
- `e2e/journeys/navigation/pjax.spec.mjs`: persistent-rail PJAX swap and stripe updates.

## Evidence
- Pixels: `toHaveScreenshot` with `maxDiffPixelRatio: 0` (`e2e/playwright.config.mjs`). Exact comparison is stable over repeated runs with 4 workers.
- Words: each screen's text in light (`<screen>.txt`, port and dates normalised, masked parts as `[masked]`), so any wording change fails with the exact line in the diff.
Baselines live in `e2e/baselines/{desktop,phone}/journeys/visual/screens.spec.mjs/` (**75 total files per project**: 54 `.png` + 21 `.txt`). A failing comparison attaches expected, actual and diff to the report.

## Gaps
- Real devices and Safari/Firefox rendering: Chromium only.
- Hover states aren't captured.
- Baselines are taken in the device's scheme (System); Light and Dark picked by hand are checked by `theme.spec.mjs` through tokens and the ground colour, not pixels.
- Newer Hub UI screens (`/board`, `/agents`, `/routines`, `/skills/updates`, `/mcp/activity`, styled `not_found.html` 404, `/artifacts`, `/cookies`, `/_desktop/this-machine`, `/oauth/authorize`, `/memory#dreaming`) are not yet in `SCREENS` / `e2e/baselines/`.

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
