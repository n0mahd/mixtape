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
- `GET /api/admin/cookies`
- `GET /api/admin/cookies/discovered`
- `POST /api/admin/cookies/revoke`
- `POST /api/admin/cookies/off`

The `/browser-signins/*` and `/settings/browser-signins` aliases are what the rendered HTML
forms and drawers target so browser cookie-banner blockers don't hide Mixtape's own controls.

## Sub-features
- **Off by default**: Settings → Cookies switch. On needs a fresh passkey tap
  (`cookies_on`); off needs none, empties the vault, sets every machine's role to Off and
  answers every sync `enabled: false` with `delete: ["all"]`. `/cookies` while off is one
  sheet, "Cookies are off", with Turn on…. While on, the side banner shows Cookies in the
  primary striped section right after MCP / Subagents (before the Machines divider) wearing
  the magenta stripe, and Home shows a magenta-striped Cookies tile (decision 0115).
- **Two keys & machine readiness**: capture needs the owner's role on `/cookies`
  (**Shares sign-ins** or **Both**, wire `source`/`both`) and the machine's own consent
  (`consent.source` in its sync); injection needs **Receives sign-ins** or **Both**
  (wire `sink`/`both`) and is hub-controlled. The Machines sheet shows each machine's
  consent, readiness hints (missing consent, keyring issue, dedicated browser needed), and
  inline Mixtape Desktop action buttons when viewed inside `MixtapeDesktop/2+`.
- **Policy & context-aware domain form**: **Only allowed sites** (default, wire `allowlist`,
  nothing syncs until a site is allowed) or **All except blocked** (wire `blocklist`).
  Widening policy from allowlist to blocklist requires a fresh passkey confirmation gate
  (`cookies_blocklist`). The domain input form is context-aware (submitting via `formaction`
  for Allow vs Block according to the active mode and normalizing leading `www.` prefixes).
  The hub's own host and `__Host-mixtape` are refused in both, shown as a locked chip.
  Allow / Block per domain (Block's confirm says the session stays valid at the site
  until the owner signs out there) and per cookie in the drawer. Revoke all needs a fresh
  tap (`cookies_revoke_all`).
- **Sinks**: `since` → only domains changed since, plus tombstones; a new sink, or one
  behind the 30-day / 1,000-tombstone floor, gets `full: true`. A source never gets its
  own domains back.
- **Wire**: `POST /api/cookies/sync` takes a client token, at most 4 MiB, 5,000 cookies
  over 2,000 domains; never compressed, `Cache-Control: no-store`.
  The policy route with `?v=<version>` answers 304 when unchanged.
- **CLI**: `mxtp cookies enable|disable|status|discover|list|sync|doctor|launch|revoke|revoke-all|off` (admin API covers metadata list, discovered domains, revoke, and off; no keep, turn-on, or revoke-all with a CLI token alone).
- **Zero-decryption browser discovery**: sharing machines with local source consent (`[cookies] source = true`) report bounded, sanitized domain names (and browser slugs) read read-only without decrypting cookies or touching OS keychains, excluding banking, password-manager, government, internal, and blocklisted sites. On `/cookies`, the collapsible **From your browsers** picker surfaces non-allowlisted sites with machine pills, browser badges, 1-click **Add** (or **Sign in to add** when signed out). Turning Cookies off purges discovered domains immediately.
- **Home**: "N new domains seen on <machine>" in To review → `/cookies?show=new`.

## How to get to it (user POV)
- Left side banner → **Settings** → **Cookies** switch (turn on with a fresh passkey tap).
- Once enabled: left side banner → **Cookies** (magenta stripe, after MCP / Subagents) or the magenta-striped **Cookies** tile on Home.
- Terminal: `mxtp cookies enable|disable|status|list|sync|doctor|launch|revoke|revoke-all|off`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`control-mixtape launch --run-id cookies-check`) and `control-mixtape doctor --run-id cookies-check` passed.

- **Confirm off-by-default state.** Run `control-mixtape browser --run-id cookies-check goto /cookies` and `control-mixtape browser --run-id cookies-check snapshot --aria --path cookies/off.aria.txt`. The page renders a single "Cookies are off" sheet with a **Turn on…** control; the side banner hides Cookies.
- **Capture proof.** Run `control-mixtape browser --run-id cookies-check screenshot --path cookies/off-desktop.png --viewport desktop` and `--viewport phone` (`horizontalOverflow: false`, `errors: []`).
- **Full capture/vault/injection verification.** Run `cd e2e && npx playwright test journeys/cookies/cookies.spec.mjs` to exercise passkey enablement, source upload, vault encryption, real Chromium sink injection, revoke, and disable.

## Journeys
`e2e/journeys/cookies/cookies.spec.mjs`:
- `cookies: off by default, turned on with a passkey, kept, injected into a real Chromium, revoked, off again`
`e2e/journeys/cookies/discover.spec.mjs`:
- `cookies zero-decryption browser discovery picker and artifacts import parity`

## Evidence
Screenshots of `/cookies` (off, on, kept domains, machine roles, drawer, revoked) at desktop and phone widths; encrypted vault files under `<state>/cookies/vault/*.age` (verified never plaintext); real Chromium sink cookie jar before and after injection/revocation; zero cookie values in HTML, CLI JSON, `index.json`, or `hub.log`.

## Gaps
- iOS Safari Web Extension sync (`ios/MixtapeExtension/`) is verified via Xcode unit tests (`ios/MixtapeTests/`) rather than Linux Playwright.

## Gotchas
- Rendered HTML forms target `/browser-signins/*` and `/settings/browser-signins` aliases so browser cookie-banner blockers don't hide Mixtape's controls.
- Turning Cookies off empties `<state>/cookies/vault/` and resets every machine role to Off; re-enabling requires a fresh passkey tap (`cookies_on`).
