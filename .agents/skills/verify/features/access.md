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
- `POST /signout` (alias)
- `POST /auth/app/start` (the desktop/iOS app's sign-in through the browser)
- `POST /auth/app/poll`
- `GET /auth/app/approve/{id}`
- `POST /auth/app/approve/{id}`
- `GET /app-signin`
- `GET /app-signin/{id}`
- `POST /app-signin/{id}`
- `POST /auth/app/confirm/start` (desktop/iOS app sensitive-action confirmation; immediate grant during active verification window or browser code hand-off when locked/expired)
- `POST /auth/app/confirm/poll`
- `GET /auth/app/confirm/{id}`
- `POST /auth/app/confirm/{id}`
- `GET /confirm`
- `GET /confirm/{id}`
- `POST /confirm/{id}`
- `GET /passkeys`
- `GET /passkeys/{rest...}`
- `POST /passkeys/{id}/remove`
- `GET /settings`
- `POST /settings`
- `POST /settings/sync/pause`
- `POST /settings/dream`
- `POST /settings/cookies`
- `POST /settings/browser-signins`
- `POST /settings/artifacts`
- `POST /settings/artifacts/public`
- `POST /settings/connected-apps/{id}/revoke`
- `POST /routines/settings`
- `POST /settings/keys/{id}/remove`
- `POST /settings/tokens`
- `POST /settings/tokens/{id}/remove`
- `GET /api/admin/machines`
- `GET /skills/{home}/{name}/edit`
- `POST /skills/{home}/{name}/edit`
- `GET /memory/{name}/edit`
- `POST /memory/{name}/edit`
- `GET /instructions/{scope}/{file}/edit`
- `POST /instructions/{scope}/{file}/edit`
- `GET /edit/{rest...}`
- `GET /library`
- `GET /manifest.webmanifest`
- `HEAD /manifest.webmanifest`
- `GET /sw.js`
- `HEAD /sw.js`
- `GET /static/{path...}`
- `HEAD /static/{path...}`

## Sub-features
- First run: with no passkey and the window open (`first_run_minutes`), the signed-in
  Tailscale login (or standalone `hubapi.AccessModePasskeyOnly` bootstrap setup link) creates the
  first passkey; `handleEnrolFinish` triggers `passkey.js` `FlowSignInSync` sign-in, and `handleSignInFinish` runs `hubapi.TryAutoRelease` inline when `wr.Releases.Latest() == nil` (sending Update #1 before landing signed in) or nudges background sync thereafter. Afterwards `/signin` is the usual sign-in.
- First run closed: the page points to `mxtp hub setup`; enrol/start is refused (403).
- Setup link (`mxtp hub setup`): enrols a passkey on another device, works once (404
  after), lands on Settings signed in.
- **Standalone `hubapi.AccessModePasskeyOnly` mode**: hubs initialized with `auth = "passkey"`
  (`mxtp hub init`) run fail-closed without Tailscale headers, gating every route behind a
  passkey session (`GET`/`HEAD` redirects `303` to `/signin?next=...`, `/ui/events` and non-GET return `401`, `first_run_minutes` is ignored so `/signin` shows `SignInModeSetupRequired`, signed-out rail reads **Sign in**, and `POST /auth/signout` redirects to `/signin`). Unauthenticated `/setup/{token}`, `/auth/enrol/{start,finish}`, `/auth/signin/{start,finish}`, `/auth/app/{start,poll}`, and `/auth/app/confirm/{start,poll}` enforce sliding-window rate limits (`429` + `Retry-After: 60`), and `privFlows` (`Enrol`/`Confirm`) are stored separately from `signInFlows`.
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
- Settings: `#appearance` (phone Appearance switcher + PWA Install app), **Sync & updates** (`#sync-and-updates`, `#sync` background sync pause/resume, push project repos toggle, skill auto-update default; `#updates` Hub self-updater `[data-hub-updates]` + `POST /send/review`, complemented by persistent bottom-left `#rail-update` popover in `base.html`), `#passkeys` (name, added, by, last used; add/remove — never the last), sensitive-action verification window (`Always ask` / `1h` / `8h` / `24h` default / `7d`; shortening applies immediately, lengthening needs `settings:passkey-window` grant) & **Lock now** / **Sign out all**, `#cli-tokens`, **Connected apps** (`#connected-apps`, Remote MCP OAuth 2.1 clients with 1-click revoke via `POST /settings/connected-apps/{id}/revoke`), `#dreaming` (3-way `Off`/`Suggest`/`On` scopes; turning off skips confirmation), `#browser-signins` (Cookies), `#artifacts` (custom domains / public listener / storage), `#t3-routines` (**T3 Code tasks** backup toggle), and `#gateway-log` (**Gateway use**). (Subagents is retired; `#work-board` lives at `/_desktop/this-machine#work-board`, not `/settings`.)
- Desktop & iOS app auth: `passkey.js` detects both `MixtapeDesktop/` and `MixtapeIOS/` user agents. Newer builds injecting `window.__MIXTAPE_NATIVE_PASSKEY__` complete passkey sign-in, enrolment, and confirmations natively in-app (with an in-Settings `[data-desktop-passkey]` prompt/status/upgrade row). Without a local native passkey, Sign in uses the 6-digit browser hand-off (`/auth/app/start` → `/auth/app/approve/{id}`, 5-min TTL, single-use, always requiring a fresh tap), while `form[data-confirm]` actions either receive an immediate grant during the shared verification window or use the inline `/auth/app/confirm/*` 6-digit hand-off.
- CLI tokens: create in Settings (shown once as `mxtp login <hub>` and the token beside it, each with a Copy button) or on host via `mxtp hub token <name>` + `mxtp login <hub-url> [token]`; listed after reload without the secret, works on `/api/admin/machines`, inline `<details class="confirm-remove">` **Revoke** → **Confirm revoke `<name>`** → `401`; HTML `required` blocks empty submit client-side and whitespace-only returns `?flash=token_name` refusal. Sessions persist across hub restarts in `<state>/sessions.json` (mode `0600`).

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
- Browser E2E journeys do not yet drive `POST /settings/passkey-window`, `POST /settings/passkey-lock`, `POST /auth/app/confirm/start`, standalone `hubapi.AccessModePasskeyOnly` browser flows, or `429` auth rate limits (covered in Go tests `internal/web/web_test.go`, `internal/webauth/auth_test.go`, `internal/webauth/sse_test.go`, and `internal/hubapi/state_and_security_test.go`); first-run expiry while open can use `restartHubWithClock` / `advanceClock` in `e2e/lib/security.mjs`.
- Known product/Go parity gaps observed during audit (do not paper over):
  - `handleRemoveKey` (`internal/web/board_cookies_machines_settings.go`) removes the passkey and ends its sessions, but does not call `Auth.LockVerification()` or `Delegation.Revoke()`.
  - `confirmDream = "dream_config"` (`internal/web/auth_handlers.go`) mismatches `case "dream":` in `webauth.DescribeAction` (`internal/webauth/app_signin.go`), causing Dreaming browser hand-offs to show generic confirmation copy.
  - `POST /settings/connected-apps/{id}/revoke` redirects without `?flash=app_revoked`.

## Gotchas
- When the verification window is locked, expired, or set to `Always ask`, adding a passkey is two ceremonies (confirm with an enrolled passkey, then register the new one); within an active verification window `/auth/confirm/start` returns `{ grant }` immediately. Chrome won't choose between two virtual authenticators, so `swapAuthenticator` swaps devices at `/auth/enrol/start`.
- A credential copied into a second authenticator keeps its own signature counter; sync the counter back after using it (as a synced passkey does), or the hub refuses the older count as a clone.
- "Sign out" also matches Settings' "Sign out all": use `exact: true`.
- `enrol: false` worlds are separate workers: keep one file per world option set.
- A virtual authenticator can't enrol a second passkey for the same user (the hub
  excludes existing credentials): use another context (setup link) or
  `swapAuthenticator()` from `e2e/lib/catalog.mjs`.
- First-run enrolment lands on `/settings`.
