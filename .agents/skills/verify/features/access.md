# Access: passkeys, sessions, settings and CLI tokens

## Routes
- `GET /signin`
- `POST /auth/confirm/start` (single-use sensitive-action grant; reuses active verification window unless locked/expired/Always ask — `app_signin:*` always requires a fresh tap; decision 0038)
- `POST /auth/confirm/finish`
- `POST /settings/signout-everywhere`
- `POST /settings/passkey-window` (configure sensitive-action passkey verification window: Always ask, 1h, 8h, 24h, 7d)
- `POST /settings/passkey-lock` (immediately lock sensitive-action verification across browser & Desktop)
- `GET /setup/{token}`
- `POST /auth/enrol/start`
- `POST /auth/enrol/finish`
- `POST /auth/signin/start`
- `POST /auth/signin/finish`
- `POST /auth/signout`
- `GET /auth/recovery` (unauthenticated one-time passkey recovery code form; `no-store`, `NoCompress`, isolated `30/min` rate limit)
- `POST /auth/recovery/redeem` (same-origin unauthenticated one-time code redemption; mints a 15-minute single-use `/setup/{token}` link and redirects `303`, never signs in directly; identical generic error on unconfigured/wrong/malformed/used; isolated `5/15m` per-IP + `20/15m` global rate limits)
- `POST /auth/recovery/generate` (owner passkey session + CSRF + fresh-tap `recovery_generate` grant; generates 6 printable 128-bit Crockford Base32 one-time recovery codes, invalidating any prior set, rendered once with `no-store` and `NoCompress`)
- `POST /auth/recovery/revoke` (owner passkey session + CSRF + fresh-tap `recovery_revoke` grant; revokes all stored recovery codes and redirects `303` to `/settings#passkeys`)
- `POST /auth/app/start` (the desktop/iOS app's sign-in through the browser)
- `POST /auth/app/poll`
- `GET /auth/app/approve/{id}`
- `POST /auth/app/approve/{id}`
- `POST /auth/app/confirm/start` (desktop/iOS app sensitive-action confirmation; immediate grant during active verification window or browser code hand-off when locked/expired)
- `POST /auth/app/confirm/poll`
- `GET /auth/app/confirm/{id}`
- `POST /auth/app/confirm/{id}`
- `GET /settings`
- `POST /settings`
- `POST /settings/dream`
- `POST /settings/keys/{id}/remove`
- `POST /settings/tokens`
- `POST /settings/tokens/{id}/remove`
- `GET /settings/tunnel/status` (passkey-authenticated read-only, secret-free live outbound tunnel telemetry, `no-store`, `NoCompress`)
- `POST /settings/tunnel` (live runtime outbound tunnel apply/origin migration; requires session + CSRF + fresh-tap `tunnel_config` passkey confirmation, `no-store`, `NoCompress`)
- `POST /settings/tunnel/disconnect` (1-click outbound tunnel disconnect; requires session + CSRF only, no passkey tap)
- `GET /api/ui/csrf` (passkey-authenticated masked CSRF + unified `AuthState`, `no-store`, `NoCompress`)
- `GET /api/ui/screen` (passkey-authenticated declarative `core/ui.Screen` JSON for all 13 Hub surfaces, `no-store`, `NoCompress`)
- `POST /api/ui/action` (CSRF-checked & passkey edit-unlock gated JSON mutations, `lock_edit`, `board_reply`, `unlock_edit` handoff)
- `GET /api/ui/send/review/{id}` (passkey-authenticated, same-origin, session-bound 10-min TTL structured JSON Send Update review payload; marks `shown=true` only after all guards pass, `Cache-Control: no-store`, `Pragma: no-cache`, `NoCompress`)
- `GET /api/admin/machines`
- `GET /skills/{home}/{name}/edit`
- `POST /skills/{home}/{name}/edit`
- `GET /memory/{name}/edit`
- `GET /instructions/{scope}/{file}/edit`
- `GET /static/{*path}`

## Sub-features
- First run: with no passkey and the window open (`first_run_minutes`), the signed-in
  Tailscale login (or standalone `Access::PasskeyOnly` bootstrap setup link) creates the
  first passkey; `sign_in_with_sync` runs inline on enrolment/sign-in so Update #1 is sent
  and awaited before landing signed in. Afterwards `/signin` is the usual sign-in.
- First run closed: the page points to `mxtp hub setup`; enrol/start is refused (403).
- Setup link (`mxtp hub setup`): enrols a passkey on another device, works once (404
  after), lands on Settings signed in.
- **Passkey recovery codes**: `/signin` links to `/auth/recovery` (`Lost your passkey? Use a recovery code`, alongside a collapsible `Advanced CLI` disclosure for `mxtp hub setup`). Signed-in owners generate 6 printable one-time 128-bit Crockford Base32 codes via `POST /auth/recovery/generate` (requires fresh passkey tap `recovery_generate`, stored as per-code salted SHA-256 hashes in `0600` `<state>/recovery-codes.json`, shown once with `Cache-Control: no-store` and `NoCompress`, Print + clipboard-gated Copy all) or revoke all codes via `POST /auth/recovery/revoke` (fresh passkey tap `recovery_revoke`). Redeeming a code at `POST /auth/recovery/redeem` verifies in constant time under an exclusive file lock, burns the code atomically before redirecting `303` to a single-use 15-minute `/setup/{token}` link (never minting a session cookie directly), returns identical generic errors across unconfigured/wrong/malformed/used inputs, and enforces isolated `5/15m` per-IP + `20/15m` global rate limits (`429`, `Retry-After: 900`).
- **Standalone `Access::PasskeyOnly` mode**: hubs initialized with `auth = "passkey"`
  (`mxtp hub init`) run fail-closed without Tailscale headers, gating every route behind a
  passkey session (`GET`/`HEAD` redirects to `/signin?next=...`, `/ui/events` and non-GET return `401`, HTML 404 renders minimal fail-closed frame without store reads, `first_run_minutes` is ignored so `/signin` shows `SetupRequired`, signed-out rail reads **Sign in**, and `POST /auth/signout` redirects to `/signin`). Unauthenticated `/auth/*` and `/setup/*` endpoints enforce sliding-window rate limits (`429` + `Retry-After: 60`), and `privileged_flows` (`Enrol`/`Confirm`) are stored separately from `signin_flows`.
- **Localhost vs HTTPS session cookie & HSTS**: over `http://localhost[:port]`
  the hub issues a non-`Secure` `mixtape=` (`HttpOnly; SameSite=Strict`) session cookie and omits
  `Strict-Transport-Security` so local macOS/Linux hubs work cleanly in Safari/WebKit/WKWebView;
  over HTTPS it issues `__Host-mixtape; Secure; HttpOnly; SameSite=Strict` and sends HSTS.
- Sign out (rail) and sign in (passkey); a cancelled prompt shows "The passkey prompt was
  closed. Try again." and a retry works; `next` returns the owner where they were going.
- Signed out: every page reads (in `auth = "tailscale"` mode); Settings and editors
  redirect to `/signin`; a save posted without a session is refused (403) and changes
  nothing.
- Read-only hub (no `public_url`): no sign-in control, no pencils; `/signin`, `/settings`
  and the edit routes are 404.
- Settings: `#appearance` (phone Appearance switcher + PWA Install app), **Sync & updates** (`#sync-and-updates`, background sync pause/resume, push project repos toggle, skill auto-update default; the pre-0108 "Send on save" switch is retired), passkey list (name, added, by, last used), add a passkey (another authenticator), remove one (not the last: no button, plus a nudge to add a second; removing a passkey ends its sessions, calls `lock_verification()`, and revokes background sync delegation), sensitive-action verification window (`Always ask` / `1h` / `8h` / `24h` default / `7d`; shortening applies immediately, lengthening needs `settings:passkey-window` grant) & **Lock now** / **Sign out all**, **Connected apps** (`#connected-apps`, Remote MCP OAuth 2.1 clients with 1-click revoke via `POST` `/settings/connected-apps/{id}/revoke`), Cookies/Artifacts feature switches, `#gateway-log` (**Gateway use**), and CLI tokens.
- Desktop & iOS app auth: `passkey.js` detects both `MixtapeDesktop/` and `MixtapeIOS/` user agents. Newer builds injecting `window.__MIXTAPE_NATIVE_PASSKEY__` complete passkey sign-in, enrolment, and confirmations natively in-app (with an in-Settings `[data-desktop-passkey]` prompt/status/upgrade row). Without a local native passkey, Sign in uses the 6-digit browser hand-off (`/auth/app/start` → `/auth/app/approve/{id}`, 5-min TTL, single-use, always requiring a fresh tap), while `form[data-confirm]` actions either receive an immediate grant during the shared verification window or use the inline `/auth/app/confirm/*` 6-digit hand-off.
- CLI tokens: create in Settings (shown once as `mxtp login <hub>` and the token beside it, each with a Copy button; the token is pasted at the hidden prompt, never put on a command line) or on host via `mxtp hub token <name>` + `mxtp login <hub-url> [token]`; listed after reload without the secret, works on `/api/admin/machines`, inline `<details>` **Revoke** → **Confirm revoke `<name>`** → `401`; a blank name is refused with a reason. Sessions persist across hub restarts in `<state>/sessions.json` (mode `0600`).

## How to get to it (user POV)
Left side banner footer: **Sign in to edit** (or **Sign in** in `PasskeyOnly`) / **Settings** / **Sign out**; on a phone the
same controls live inside the collapsible left drawer (with a quick **Sign in** link in the
mobile top bar when signed out). Setup link from `mxtp hub setup` on the hub; CLI token from Settings or `mxtp hub token <name>`.

## Driving it with control-mixtape

Preconditions:

- Run `control-mixtape launch --run-id access-check` and `control-mixtape doctor --run-id access-check` (enrols the first passkey and lands signed in).

- **Confirm Settings, passkey state, and Lock now.** Run `control-mixtape browser --run-id access-check goto /settings` and `control-mixtape browser --run-id access-check snapshot --aria --path access/settings.aria.txt`. The page shows the enrolled `Verify passkey` entry and **Sync & updates** in the `Synced` (`Syncing automatically`) state. Click **Lock now** (`click --role button --name "Lock now" --exact`) and wait for `"Locked — next sensitive action will ask for your passkey"`.
- **Sign out and verify read-only gate.** Run `control-mixtape browser --run-id access-check click --role button --name "Sign out" --exact --wait-nav`, then `control-mixtape browser --run-id access-check goto /settings`. The browser redirects to `/signin?next=/settings`.
- **Verify setup link & CLI token via `mxtp hub`.** Run `control-mixtape hub-cli --run-id access-check -- setup` (prints one-time setup URL) and `control-mixtape hub-cli --run-id access-check -- token verify-cli` (mints a one-time CLI token).
- **Proof.** Capture desktop and phone screenshots via `control-mixtape browser --run-id access-check screenshot --path access/signin-desktop.png --viewport desktop` and `--viewport phone` (`horizontalOverflow: false`, `errors: []`).

## Journeys
`e2e/journeys/access/access.spec.mjs` (serial, one hub with no passkey at start):
- Sign out everywhere ends every session, this one too (a second browser with the synced passkey is signed out as well)
- adding a passkey, removing one and creating a CLI token each go through `/auth/confirm/*` (immediate grant inside verification window or confirm tap when locked/expired); `swapAuthenticator` brings in the new device only once the enrolment starts
- first run: the owner creates the first passkey
- the rail offers Settings and Sign out, then Sign in
- signed out, the owner reads everything but saves nothing
- a cancelled passkey prompt says so, and trying again works
- a setup link adds a passkey from another device, once
- Settings adds a passkey and removes others, never the last
- the settings switches save and change what Save does
- a CLI token is shown once, works, and stops working when revoked
- the desktop app signs in with a code the browser approves with a tap

`e2e/journeys/security/enrolment.spec.mjs`: a closed first run points to `mxtp hub setup`,
and its link works. `e2e/journeys/access/readonly.spec.mjs`: a read-only hub shows everything
and offers no way to change it.

## Evidence
Screenshots of each state (first run, closed, setup link, cancelled prompt, settings with
1/2/3 passkeys, token shown once / listed / revoked). The virtual authenticators'
credential counts; HTTP status of the CLI token before and after revoking; 403 bodies.

## Gaps
- Removing the last passkey through the UI is impossible by design (no button); the
  server's "That's your only passkey" refusal isn't driven.
- Browser E2E journeys do not yet drive `POST /settings/passkey-window`, `POST /settings/passkey-lock`, `POST /auth/app/confirm/start`, standalone `Access::PasskeyOnly` browser flows, or `429` auth rate limits (all covered in Rust tests `passkey_only_tests.rs`, `edit/tests/confirm.rs`, and `edit/tests/local_http.rs`); first-run expiry while open can use `restartHubWithClock` / `advanceClock` in `e2e/lib/security.mjs`.

## Gotchas
- When the verification window is locked, expired, or set to `Always ask`, adding a passkey is two ceremonies (confirm with an enrolled passkey, then register the new one); within an active verification window `/auth/confirm/start` returns `{ grant }` immediately. Chrome won't choose between two virtual authenticators, so `swapAuthenticator` swaps devices at `/auth/enrol/start`.
- A credential copied into a second authenticator keeps its own signature counter; sync the counter back after using it (as a synced passkey does), or the hub refuses the older count as a clone.
- "Sign out" also matches Settings' "Sign out all": use `exact: true`.
- `enrol: false` worlds are separate workers: keep one file per world option set.
- A virtual authenticator can't enrol a second passkey for the same user (the hub
  excludes existing credentials): use another context (setup link) or
  `swapAuthenticator()` from `e2e/lib/catalog.mjs`.
- First-run enrolment lands on `/settings`.
