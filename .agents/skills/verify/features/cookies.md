# Cookie sync

Source machines send the sign-in cookies of sites the owner keeps; the hub seals each
domain's cookies in its vault (`<state>/cookies/vault/<hash>.age`, encrypted to the
keystore identity); sink machines get them back to inject into their browser (decision
0110). Values never appear on a page, in the CLI's JSON, in `index.json`, in a file name
or in a log line.

## Routes
- `GET /cookies`
- `GET /_desktop/this-machine` (native "This machine" tab in `MixtapeDesktop/2+` with `window.__MIXTAPE_DESKTOP__` bridge; plain-English fallback in regular browsers)
- `GET /cookies/d/{domain}/drawer` (alias: `GET /browser-signins/d/{domain}/drawer`)
- `POST /settings/cookies` (alias: `POST /settings/browser-signins`)
- `POST /cookies/keep` (alias: `POST /browser-signins/keep`)
- `POST /cookies/remove` (alias: `POST /browser-signins/remove`)
- `POST /cookies/revoke` (alias: `POST /browser-signins/revoke`)
- `POST /cookies/revoke-all` (alias: `POST /browser-signins/revoke-all`)
- `POST /cookies/policy` (alias: `POST /browser-signins/policy`)
- `POST /cookies/machines/{id}/role` (alias: `POST /browser-signins/machines/{id}/role`)
- `GET /api/cookies/policy`
- `POST /api/cookies/sync`
- `GET /api/cookies/domains` (client token, metadata only — zero cookie values)
- `GET /api/admin/cookies`
- `GET /api/admin/cookies/discovered`
- `POST /api/admin/cookies/revoke`
- `POST /api/admin/cookies/off`

The `/browser-signins/*` and `/settings/browser-signins` aliases are what the rendered HTML
forms and drawers target so browser cookie-banner blockers don't hide Mixtape's own controls.

## Sub-features
- **Off by default**: Settings → Cookies (`#browser-signins`, switch accessible name **Sync browser sign-ins**). Turning on (`cookies_on`), widening to blocklist (`cookies_blocklist`), and **Revoke all…** (`cookies_revoke_all`) require a single-use passkey confirmation grant from `/auth/confirm/start` (reusing the owner's active verification window — default 24h — unless locked via Settings → **Lock now** or expired, and handing off via `/auth/app/confirm/...` in Mixtape Desktop). Turning off needs no grant, empties the vault, sets every machine's role to Off, and answers every sync `enabled: false` with `delete: ["all"]` (CLI `POST /api/admin/cookies/off` also calls `ClearCookieDomainsDiscovered()`; see Gaps for UI toggle parity). `/cookies` while off is one sheet, "Cookies are off", with **Turn on…**. While on, the side banner shows Cookies in the primary striped section right after MCP (before the Machines divider) wearing the magenta stripe, and Home shows a magenta-striped Cookies tile (decision 0115).
- **Two keys & machine readiness**: capture needs the owner's role on `/cookies` (**Shares sign-ins** or **Both**, wire `source`/`both`) and the machine's own consent (`consent.source` in its sync); injection needs **Receives sign-ins** or **Both** (wire `sink`/`both`) and is hub-controlled (`Receiving sign-ins` badge). The Machines sheet shows calm headless sink status (`Waiting to inject · <Browser>`, `Injected <rel> · <Browser>`, `Browser not listening` via `data-sink-status`), dual desktop/headless launcher commands (`mxtp cookies launch` + `mxtp cookies launch --headless` inside `.cli-disclosure`), `"Open it in Mixtape Desktop → This machine on desktop, or run it headless on servers."` hint copy, readiness hints (shared remote sink hints consolidate into `#signin-shared-hints`), browser picker when >1 browser is reported, and inline Mixtape Desktop action buttons (`Share sign-ins from this machine` / `Open synced browser` → `/_desktop/this-machine#browser-signins`) strictly when `User-Agent` carries both `MixtapeDesktop/2+` and `MixtapeClient/<matching-id>`.
- **Policy & context-aware domain form**: **Only allowed sites** (default, wire `allowlist`, nothing syncs until a site is allowed) or **All except blocked** (wire `blocklist`). Widening policy from allowlist to blocklist requires a `cookies_blocklist` confirmation grant. The domain input accepts bare domains or full URLs (stripping leading `www.`) and switches by both mode and active tab: in Allowlist mode on non-Blocked tabs it renders **Allow website** (`action="/browser-signins/keep"`) + secondary **Block** (`formaction="/browser-signins/revoke"`); in Blocklist mode or on the **Blocked** tab (`show=revoked`) it renders **Block website**. The hub's own host and `__Host-mixtape` are refused in both, shown as a locked chip. Per-domain rows support **Allow**, single inline **Block** (`<details class="confirm-remove">` hiding its trigger when open with JS active; warns the session stays valid at the site until signed out there), immediate **Remove** (`POST /browser-signins/remove`, deleting explicit rules and purging unkept cookies), and per-cookie Allow/Block in the drawer. **Revoke all…** requires `cookies_revoke_all`.
- **Sinks, Ardia headless launcher & cookie-blind browser MCP**: `since` → only domains changed since, plus tombstones; a new sink, or one behind the 30-day / 1,000-tombstone floor, gets `full: true`. A source never gets its own domains back. `mxtp cookies launch` supports Chrome, Chromium, Brave, Edge, and **Ardia** (`--browser ardia`, `--headless`, opt-in Linux `--no-sandbox`). `mxtp cookies browser-mcp` runs a pure-Go cookie-blind, zero-JS-execution MCP server over stdio or HTTP (`--listen`, `--auth-token-file`, `--cdp-port`, `--state-file`, `--hub-host`) with 8 tools (`browser_navigate`, `browser_snapshot`, `browser_click`, `browser_fill`, `browser_press_key`, `browser_scroll`, `browser_screenshot`, `browser_status`) over UID-checked loopback CDP (closed allowlist, zero `Runtime.*`/`Network.*`/`Storage.*`/`Debugger.*`).
- **Wire**: `POST /api/cookies/sync` takes a client token, at most 4 MiB, 5,000 cookies over 2,000 domains; never compressed, `Cache-Control: no-store`. `GET /api/cookies/policy?v=<version>` answers 304 when unchanged; `GET /api/cookies/domains` returns metadata only (`enabled`, `policy_version`, `domains[]`, zero values).
- **CLI**: local commands `mxtp cookies enable|disable|status|doctor|sync|launch|discover|browser-mcp` (no CLI token needed); hub admin commands `mxtp cookies list|revoke|off` + `revoke-all` (prints hub URL) via `/api/admin/cookies*` (no keep, turn-on, or revoke-all with a CLI token alone).
- **Zero-decryption browser discovery (T-108f, Allowlist mode only)**: `mxtp cookies discover [--json]` reads distinct hostnames read-only from Chromium/Firefox/Ardia SQLite stores and macOS Safari `Cookies.binarycookies` without decrypting cookies or touching OS keychains (refusing symlinks and excluding banking, password-manager, government, partitioned/container, internal, and blocklisted sites; capped at 200 domains/machine). When `[cookies] source = true`, `mxtp` reports `cookie_domains_discovered` in `POST /api/report` (the hub strips it when cookies are off). In Allowlist mode, `/cookies` renders the collapsible **From your browsers** (`#signin-discovered`) picker with machine pills, browser badges, 1-click **Add** (or **Sign in to add** when signed out), mirrored by `GET /api/admin/cookies/discovered`.
- **New-domains tab filter**: `/cookies?show=new` filters newly seen domains in blocklist mode.

## How to get to it (user POV)
- Left side banner → **Settings** → **Cookies** (**Sync browser sign-ins** switch, passkey confirmation grant).
- Once enabled: left side banner → **Cookies** (magenta stripe, after MCP) or the magenta-striped **Cookies** tile on Home.
- Terminal: `mxtp cookies enable|disable|status|discover|list|sync|doctor|launch|browser-mcp|revoke|revoke-all|off`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`control-mixtape launch --run-id cookies-check`) and `control-mixtape doctor --run-id cookies-check` passed.

- **Confirm off-by-default state.** Run `control-mixtape browser --run-id cookies-check goto /cookies` and `control-mixtape browser --run-id cookies-check snapshot --aria --path cookies/off.aria.txt`. The page renders a single "Cookies are off" sheet with a **Turn on…** control; the side banner hides Cookies.
- **Capture proof & check local discovery CLI.** Run `control-mixtape browser --run-id cookies-check screenshot --path cookies/off-desktop.png --viewport desktop` and `--viewport phone` (`horizontalOverflow: false`, `errors: []`), and verify `mxtp cookies discover --json` returns `zero_decryption: true`.
- **Full capture/vault/injection & T-108f discovery verification.** Run `cd e2e && npx playwright test journeys/cookies/cookies.spec.mjs journeys/cookies/discover.spec.mjs` to exercise passkey confirmation, source upload, vault encryption, real Chromium sink injection, revoke, disable, and the zero-decryption **From your browsers** picker.

## Journeys
`e2e/journeys/cookies/cookies.spec.mjs`:
- `cookies: off by default, turned on with a passkey, kept, injected into a real Chromium, revoked, off again`
`e2e/journeys/cookies/discover.spec.mjs`:
- `cookies zero-decryption browser discovery picker and artifacts import parity`

## Evidence
Screenshots of `/cookies` (off, on, kept domains, machine roles, drawer, revoked, and `#signin-discovered` **From your browsers** picker in Light & Dark) at desktop and phone widths; `mxtp cookies discover --json` & `GET /api/admin/cookies/discovered` output; encrypted vault files under `<state>/cookies/vault/*.age` (verified never plaintext); real Chromium sink cookie jar before and after injection/revocation; zero cookie values in HTML, CLI JSON, `index.json`, or `hub.log`.

## Gaps
- iOS Safari Web Extension sync (`ios/MixtapeExtension/`) is verified via Xcode unit tests (`ios/MixtapeTests/`) rather than Linux Playwright.
- Known UI parity gap: `handleCookiesToggle` turning Cookies off via the web UI does not call `ClearCookieDomainsDiscovered()` (unlike `HandleAdminCookiesOff` via CLI), though discovered domains remain hidden while cookies are off.

## Gotchas
- Rendered HTML forms target `/browser-signins/*` and `/settings/browser-signins` aliases so browser cookie-banner blockers don't hide Mixtape's controls.
- Turning Cookies off empties `<state>/cookies/vault/` and resets every machine role to Off; re-enabling requires a `cookies_on` confirmation grant (fresh tap when verification is locked/expired).
