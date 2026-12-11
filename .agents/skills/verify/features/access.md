# Access: passkeys, sessions, settings and CLI tokens

## Routes
- `GET /signin`
- `POST /auth/confirm/start` (a fresh tap before adding or removing a passkey or creating a CLI token; decision 0038)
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
- `POST /auth/app/start` (the desktop app's sign-in through the browser)
- `POST /auth/app/poll`
- `GET /auth/app/approve/{id}`
- `POST /auth/app/approve/{id}`
- `POST /auth/app/confirm/start` (desktop app fresh-tap confirmation through the browser)
- `POST /auth/app/confirm/poll`
- `GET /auth/app/confirm/{id}`
- `POST /auth/app/confirm/{id}`
- `GET /settings`
- `POST /settings`
- `POST /settings/keys/{id}/remove`
- `POST /settings/tokens`
- `POST /settings/tokens/{id}/remove`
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
- **Standalone `Access::PasskeyOnly` mode**: hubs initialized with `auth = "passkey"`
  (`mxtp hub init`) run fail-closed without Tailscale headers, gating every route behind a
  passkey session (except public discovery/pairing/setup links).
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
- Settings: passkey list (name, added, by, last used), add a passkey (another
  authenticator), remove one (not the last: no button, plus a nudge to add a second); a
  removed passkey can't sign in; **Sync & updates** (`#sync-and-updates`, background sync
  pause/resume, push project repos toggle, skill auto-update default; the pre-0108 "Send on
  save" switch is retired), **Connected apps** (`#connected-apps`, Remote MCP OAuth 2.1
  clients with 1-click revoke via `POST` `/settings/connected-apps/{id}/revoke`), passkey
  verification window & Lock now, Cookies/Subagents/Artifacts feature switches, and CLI
  tokens.
- Desktop app sign-in: in a webview whose user agent carries `MixtapeDesktop/`, Sign in
  shows a six-digit code and opens `/auth/app/approve/{id}` in the system browser; the
  signed-in owner sees the same code there and approves with a fresh tap; the app then
  lands on `next` signed in. The link works once and expires after five minutes; other taps
  in the app open their page in the browser.
- CLI tokens: create (shown once as `mxtp login <hub>` and the token beside it, each with
  a Copy button; the token is pasted at the hidden prompt, never put on a command line), listed
  after reload without the secret, works on `/api/admin/machines`, revoke → 401; a blank
  name is refused with a reason. Sessions persist across hub restarts in `<state>/sessions.json`
  (mode `0600`).

## How to get to it (user POV)
Left side banner footer: **Sign in to edit** / **Settings** / **Sign out**; on a phone the
same controls live inside the collapsible left drawer (with a quick **Sign in** link in the
mobile top bar when signed out). Setup link from `mxtp hub setup` on the hub.

## Driving it with control-mixtape

Preconditions:

- Run `control-mixtape launch --run-id access-check` and `control-mixtape doctor --run-id access-check` (enrols the first passkey and lands signed in).

- **Confirm Settings & passkey state.** Run `control-mixtape browser --run-id access-check goto /settings` and `control-mixtape browser --run-id access-check snapshot --aria --path access/settings.aria.txt`. The page shows the enrolled `Verify passkey` entry and **Background sync** in the `Synced` state.
- **Sign out and verify read-only gate.** Run `control-mixtape browser --run-id access-check click --role button --name "Sign out" --exact`, then `control-mixtape browser --run-id access-check goto /settings`. The browser redirects to `/signin?next=%2Fsettings`.
- **Verify CLI token via `mxtp hub`.** Run `control-mixtape hub-cli --run-id access-check -- setup` to verify a one-time setup URL is printed cleanly.
- **Proof.** Capture desktop and phone screenshots via `control-mixtape browser --run-id access-check screenshot --path access/signin-desktop.png --viewport desktop` and `--viewport phone` (`horizontalOverflow: false`, `errors: []`).

## Journeys
`e2e/journeys/access/access.spec.mjs` (serial, one hub with no passkey at start):
- Sign out everywhere ends every session, this one too (a second browser with the synced passkey is signed out as well)
- adding a passkey, removing one and creating a CLI token each go through the confirm tap (`/auth/confirm/*`) first; `swapAuthenticator` brings in the new device only once the enrolment starts
- first run: the owner creates the first passkey
- the rail offers Settings and Sign out, then Sign in
- signed out, the owner reads everything but saves nothing
- a cancelled passkey prompt says so, and trying again works
- a setup link adds a passkey from another device, once
- Settings adds a passkey and removes others, never the last
- the settings switches save and change what Save does
- a CLI token is shown once, works, and stops working when revoked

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
- The first-run window expiring while the page is open isn't driven (needs a 1-minute wait).

## Gotchas
- Since decision 0038 adding a passkey is two ceremonies: confirm with an enrolled passkey, then register the new one. Chrome won't choose between two virtual authenticators, so `swapAuthenticator` swaps devices at `/auth/enrol/start`.
- A credential copied into a second authenticator keeps its own signature counter; sync the counter back after using it (as a synced passkey does), or the hub refuses the older count as a clone.
- "Sign out" also matches Settings' "Sign out all": use `exact: true`.
- `enrol: false` worlds are separate workers: keep one file per world option set.
- A virtual authenticator can't enrol a second passkey for the same user (the hub
  excludes existing credentials): use another context (setup link) or
  `swapAuthenticator()` from `e2e/lib/catalog.mjs`.
- After `swapAuthenticator().restore()` the `auth` fixture's `refuse()` points at the old
  authenticator; do refusals first.
- First-run enrolment lands on /settings.
- the desktop app signs in with a code the browser approves with a tap
