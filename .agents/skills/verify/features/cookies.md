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
- **Off by default**: Settings → Cookies (`#browser-signins`, switch button `Sync browser sign-ins Off`/`On` + **Open Cookies** link when enabled). Turning on (`cookies_on`), widening to blocklist (`cookies_blocklist`), and **Revoke all…** (`cookies_revoke_all`) require a single-use passkey confirmation grant from `/auth/confirm/start` (reusing the owner's active verification window — default 24h — unless locked via Settings → **Lock now** or expired, and handing off via `/auth/app/confirm/...` in Mixtape Desktop). Turning off needs no grant, empties the vault, sets every machine's role to Off, purges discovered browser domains, preserves policy rules for re-enable, and answers every sync `enabled: false` with `delete: ["all"]`. `/cookies` while off is one sheet, "Cookies are off", with **Turn on…** when signed in or **Sign in** (`/signin?next=/cookies`) when signed out. While on, the side banner shows Cookies in the primary striped section right after MCP / Subagents (before the Machines divider) wearing the magenta stripe, and Home shows a magenta-striped Cookies tile (decision 0115).
- **Two keys & machine readiness**: capture needs the owner's role on `/cookies` (**Shares sign-ins** or **Both**, wire `source`/`both`) and the machine's own consent (`consent.source` in its sync); injection needs **Receives sign-ins** or **Both** (wire `sink`/`both`) and is hub-controlled. The Machines sheet shows each machine's consent, readiness hints (missing consent, keyring issue, `no_browsers`, generic undecryptable counts, dedicated browser needed; shared remote sink hints consolidate into `#signin-shared-hints`), browser picker for signed-in viewers on source machines (`page.signed_in && m.is_source() && m.browsers.len() > 1`, falling back to static `Any browser` when `<= 1` choice; Off and Sink-only rows omit it), and inline Mixtape Desktop action buttons (`Share sign-ins from this machine` / `Open synced browser` → `/_desktop/this-machine#browser-signins`) strictly when `User-Agent` carries both `MixtapeDesktop/2+` and `MixtapeClient/<matching-id>`.
- **Policy & context-aware domain form**: **Only allowed sites** (default, wire `allowlist`, nothing syncs until a site is allowed) or **All except blocked** (wire `blocklist`). Widening policy from allowlist to blocklist requires a `cookies_blocklist` confirmation grant. The domain input accepts bare domains or full URLs (stripping leading `www.`) and switches by both mode and active tab (`#signin-search` + `#signin-tabs`: `Synced`/`Not synced`/`Blocked`/`All`, defaulting to `Synced` when kept domains exist): in Allowlist mode on non-Blocked tabs it renders **Allow website** (`action="/browser-signins/keep"`) + secondary **Block** (`formaction="/browser-signins/revoke"`); in Blocklist mode or on the **Blocked** tab (`show=revoked`) it renders **Block website**. The hub's own host and `__Host-mixtape` are refused in both (locked chip displays the hub host with both in its tooltip). Per-domain rows support **Allow**, **Block** (confirm warns the session stays valid at the site until signed out there), **Remove** (`POST /browser-signins/remove`, shown when `r.has_rule`, deleting explicit rules and purging unkept cookies), and per-cookie Allow/Block in the drawer. **Revoke all…** requires `cookies_revoke_all` and also resets policy mode to Allowlist.
- **Sinks**: `since` → only domains changed since, plus tombstones; a new sink, one with `since > generation`, or one behind the 30-day / 1,000-tombstone floor gets `full: true`. A source never gets its own domains back.
- **Wire**: `POST /api/cookies/sync` takes a client token, at most 4 MiB, 5,000 cookies over 2,000 domains (`partial: true` for single-site Safari pushes); never compressed, `Cache-Control: no-store`. The policy route with `?v=<version>` answers 304 when unchanged.
- **CLI**: local commands `mxtp cookies [status [--json]] | enable --source|--sink [--browser <browser[:profile]>]... [--cdp-port N] | disable [--source|--sink] | doctor | sync | launch [--browser B] [--port N] [--url U] | discover [--json]` (no CLI token needed; bare `mxtp cookies` defaults to local `status`); hub admin commands `mxtp cookies list [--domain D] [--json] | revoke <domain> [--name N --path P] | off` + `revoke-all` (prints hub URL) via `/api/admin/cookies*` (no keep, turn-on, or revoke-all with a CLI token alone).
- **Zero-decryption browser discovery (T-108f)**: `mxtp cookies discover [--json]` reads distinct hostnames read-only from Chromium/Firefox SQLite stores and macOS Safari `Cookies.binarycookies` without decrypting cookies or touching OS keychains (refusing symlinks and excluding banking, password-manager, government, partitioned/container, internal, and blocklisted sites; capped at 200 domains/machine). When both `[cookies] source = true` and hub policy confirms `enabled: true`, `mxtp` reports `cookie_domains_discovered` in `POST /api/report` (not `/api/cookies/sync`) and the hub persists them in both modes; presentation on `/cookies` (**From your browsers**, `#signin-discovered` with machine badges `.badge.badge-muted`, browser chips `.chip`, 1-click **Add** / **Sign in to add**) and `GET /api/admin/cookies/discovered` are Allowlist-mode only. Turning Cookies off via UI or CLI purges discovered domains immediately.
- **Home**: renders the magenta-striped **Cookies** tile while enabled on a writable hub (see Gaps regarding the Blocklist-mode `"N new domains seen"` notice).

## How to get to it (user POV)
- Left side banner → **Settings** → **Cookies** (**Sync browser sign-ins** switch, passkey confirmation grant).
- Once enabled: left side banner → **Cookies** (magenta stripe, after MCP / Subagents) or the magenta-striped **Cookies** tile on Home.
- Terminal: `mxtp cookies enable|disable|status|discover|list|sync|doctor|launch|revoke|revoke-all|off`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`.agents/skills/verify/bin/control-mixtape launch --run-id cookies-check`) and `.agents/skills/verify/bin/control-mixtape doctor --run-id cookies-check` passed.

- **Confirm off-by-default state.** Run `.agents/skills/verify/bin/control-mixtape browser --run-id cookies-check goto /cookies` and `.agents/skills/verify/bin/control-mixtape browser --run-id cookies-check snapshot --aria --path cookies/off.aria.txt`. The page renders a single "Cookies are off" sheet with a **Turn on…** control; the side banner hides Cookies.
- **Capture proof & check isolated discovery CLI.** Run `.agents/skills/verify/bin/control-mixtape browser --run-id cookies-check screenshot --path cookies/off-desktop.png --viewport desktop --theme light` and `--viewport phone --theme dark` (`horizontalOverflow: false`, `errors: []`), pair a throwaway machine (`.agents/skills/verify/bin/control-mixtape pair --run-id cookies-check laptop`), and verify `.agents/skills/verify/bin/control-mixtape mxtp --run-id cookies-check laptop -- cookies discover --json` returns `zero_decryption: true` without scanning the host's real `$HOME` browsers.
- **Full capture/vault/injection & T-108f discovery verification.** Run `cd e2e && npx playwright test journeys/cookies/cookies.spec.mjs journeys/cookies/discover.spec.mjs` to exercise passkey confirmation, source upload, vault encryption, real Chromium sink injection, revoke, disable, and the zero-decryption **From your browsers** picker.

## Journeys
`e2e/journeys/cookies/cookies.spec.mjs`:
- `cookies: off by default, turned on with a passkey, kept, injected into a real Chromium, revoked, off again`
`e2e/journeys/cookies/discover.spec.mjs`:
- `cookies zero-decryption browser discovery picker and artifacts import parity`

## Evidence
Screenshots of `/cookies` (off, on, kept domains, machine roles, drawer, revoked, and `#signin-discovered` **From your browsers** picker in Light & Dark) at desktop and phone widths; `mxtp cookies discover --json` & `GET /api/admin/cookies/discovered` output; encrypted vault files under `<state>/cookies/vault/*.age` (verified never plaintext); real Chromium sink cookie jar before and after injection/revocation; zero cookie values in HTML, CLI JSON, `index.json`, or `hub.log`.

## Gaps
- **Known product bug**: in **All except blocked** (`blocklist`) mode, `crates/mixtape-web/src/cookies/pages.rs:632-634` flags a domain as `new` only when `blocklist && status == Status::NotSynced`, but `Policy::domain_status` (`crates/mixtape-core/src/cookies.rs:768-781`) returns `Status::Kept` (never `Status::NotSynced`) for unruled domains in `Mode::Blocklist`. Consequently, `"N new domains seen on <machine>"` on Home and `/cookies?show=new` are currently unreachable.
- **Known product bug (broken `#revoke-all` anchor)**: `mxtp cookies revoke-all` (`crates/mixtape-client/src/cli/mod.rs:419`) prints `{hub}/cookies#revoke-all`, but `crates/mixtape-web/templates/cookies.html:53-60` has no `id="revoke-all"` anchor (parent section is `id="policy"`).
- iOS Safari Web Extension sync (`ios/MixtapeExtension/`) is verified via Xcode unit tests (`ios/MixtapeTests/`) rather than Linux Playwright.

## Gotchas
- Rendered HTML forms target `/browser-signins/*` and `/settings/browser-signins` aliases so browser cookie-banner blockers don't hide Mixtape's controls.
- Turning Cookies off empties `<state>/cookies/vault/`, purges discovered browser domains, and resets every machine role to Off; re-enabling requires a `cookies_on` confirmation grant (fresh tap when verification is locked/expired).
