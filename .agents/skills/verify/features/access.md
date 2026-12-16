# Access: passkeys, sessions, settings and CLI tokens

## Routes
- `GET /signin`
- `POST /auth/confirm/start` (single-use sensitive-action grant; reuses active verification window unless locked/expired/Always ask — `app_signin:*` always requires a fresh tap; decision 0038)
- `POST /auth/confirm/finish`
- `POST /settings/signout-everywhere`
- `POST /settings/passkey-window` (configure sensitive-action passkey verification window: `Always ask`, `1 hour`, `8 hours`, `24 hours`, `7 days`)
- `POST /settings/passkey-lock` (immediately lock sensitive-action verification across browser & Desktop)
- `GET /setup/{token}`
- `POST /auth/enrol/start`
- `POST /auth/enrol/finish`
- `POST /auth/signin/start`
- `POST /auth/signin/finish`
- `POST /auth/signout`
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
- `POST` `/settings/connected-apps/{id}/revoke` (mounted in `mcp_oauth.rs`, not yet scanned by `feature_map.rs`)
- `GET /api/admin/machines`
- `GET /skills/{home}/{name}/edit`
- `POST /skills/{home}/{name}/edit`
- `GET /memory/{name}/edit`
- `GET /instructions/{scope}/{file}/edit`
- `GET /static/{*path}`

## Sub-features
- First run: with no passkey and the window open (`first_run_minutes`), the signed-in
  Tailscale login (or standalone `Access::PasskeyOnly` bootstrap setup link) creates the
  first passkey; `POST /auth/enrol/finish` sets the session cookie and returns `verify: true`, triggering a follow-up `SignInSync` tap whose `sign_in_with_sync` awaits Update #1 inline (when `releases.latest().is_none()`) before landing signed in on `/settings`. Afterwards `/signin` is the usual sign-in.
- First run closed: the page points to `mxtp hub setup`; enrol/start is refused (403).
- Setup link (`mxtp hub setup`): enrols a passkey on another device, works once (404
  after), lands on Settings signed in.
- **Standalone `Access::PasskeyOnly` mode**: hubs initialized with `auth = "passkey"`
  (`mxtp hub init`) run fail-closed without Tailscale headers, gating browser routes behind a
  passkey session (exempting self-authenticated/public endpoints such as `/static/*`, `/sw.js`, `/favicon.ico`, `/manifest.webmanifest`, `/signin`, `/setup/*`, `/auth/*`, `/api/*`, `/gateway/*`, `/install*`, `/a/~*`, and public OAuth/Remote MCP endpoints; non-exempt `GET`/`HEAD` redirects to `/signin?next=...`, while `/ui/events` and non-`GET`/`HEAD` return `401`, HTML 404 renders minimal fail-closed frame without store reads, `first_run_minutes` is ignored so `/signin` shows `SetupRequired`, signed-out rail reads **Sign in**, and `POST /auth/signout` redirects to `/signin`). `/setup/{token}`, `/auth/signin/*`, `/auth/app/{start,poll}`, and unauthenticated `/auth/enrol/*` enforce sliding-window rate limits (`429` + `Retry-After: 60`), and `privileged_flows` (`Enrol`/`Confirm`) are stored separately from `signin_flows`.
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
- Settings (in page order): `#appearance` (**App**, phone Appearance switcher + PWA Install app), **Sync & updates** (`#sync-and-updates`: background sync pause/resume, **Auto-update tracked skills** `#auto-update-all`, **Push project repos** toggle, and **`#updates`** subsection with **Send update** when `offers_send` + 5-row update history with **Show older updates**; the pre-0108 "Send on save" switch is retired), **Passkeys** (`#passkeys`: name, added, by, last used; add a passkey; remove one — not the last: no button, plus a nudge to add a second; removing a passkey ends its sessions, calls `lock_verification()`, and revokes background sync delegation; sensitive-action verification window `Always ask` / `1 hour` / `8 hours` / `24 hours` default / `7 days` — shortening applies immediately, lengthening needs `settings:passkey-window` grant; **Lock now** / **Sign out all**), **CLI tokens** (`#cli-tokens`), **Connected apps (Remote MCP)** (`#connected-apps`: `#remote-mcp-url` + **Copy URL**, collapsible **Advanced · OAuth discovery URLs**, and Remote MCP OAuth 2.1 clients with 1-click revoke via `POST` `/settings/connected-apps/{id}/revoke`), **Dreaming** (`#dreaming`, T-107b: master `role="switch"` with `data-confirm="dream_config"` on enable and 1-click disable, 3-way `Off`/`Suggest`/`On` segmented radios for Memory/Instructions/Skills with progressive-enhancement autosave, `[data-dream-all-off]` pause notice, schedule/session-threshold/machine/agent selectors with `(installed)`/`(not installed)` annotations loaded via `s.machine_facts()` rather than `s.snapshot()`, explicit **Save**, and recent run history; CLI/API parity via `GET`/`PATCH` `/api/admin/dream` and `mxtp dream configure`, see `memory.md`), **Subagents** (`#subagents`), **Cookies** (`#browser-signins`), **Artifacts** (`#artifacts`), and **Gateway use** (`#gateway-log`).
- Desktop & iOS app auth: `passkey.js` detects both `MixtapeDesktop/` and `MixtapeIOS/` user agents. Newer builds injecting `window.__MIXTAPE_NATIVE_PASSKEY__` complete passkey sign-in, enrolment, and confirmations natively in-app (with an in-Settings `[data-desktop-passkey]` prompt/status/upgrade row, plus a Linux `[data-desktop-install-helper]` **Enable Fingerprint / Touch ID** action when using the encrypted-vault fallback). Without a local native passkey, `passkey.js` rewrites the sign-in button to **Sign in through your browser** using the 6-digit browser hand-off (`/auth/app/start` → `/auth/app/approve/{id}`, 5-min TTL, single-use, always requiring a fresh tap), while `form[data-confirm]` actions either receive an immediate grant during the shared verification window or use the inline `/auth/app/confirm/*` 6-digit hand-off.
- CLI tokens: create in Settings (shown once as stacked `mxtp login <hub>` with **Copy** and the token with **Copy token**; the token is pasted at the hidden prompt, never put on a command line) or on host via `mxtp hub token <name>` + `mxtp login <hub-url> [token]`; listed after reload without the secret, works on `/api/admin/machines`, inline `<details>` **Revoke** → **Confirm revoke** (`aria-label="Confirm revoke <name>"`) → `401`; a blank name is refused with a reason. Sessions persist across hub restarts in `<state>/sessions.json` (mode `0600`).

## How to get to it (user POV)
Left side banner footer: **Sign in to edit** (or **Sign in** in `PasskeyOnly`) / **Settings** / **Sign out**; on a phone the
same controls live inside the collapsible left drawer (with a quick **Sign in** link in the
mobile top bar when signed out). Setup link from `mxtp hub setup` on the hub; CLI token from Settings or `mxtp hub token <name>`.

## Driving it with control-mixtape

Preconditions:

- Run `.agents/skills/verify/bin/control-mixtape launch --run-id access-check` (enrols the first passkey `"Verify passkey"` and lands signed in) and `.agents/skills/verify/bin/control-mixtape doctor --run-id access-check`.

- **Confirm Settings, passkey state, and Lock now.** Run `.agents/skills/verify/bin/control-mixtape browser --run-id access-check goto /settings` and `.agents/skills/verify/bin/control-mixtape browser --run-id access-check snapshot --aria --path access/settings.aria.txt`. The page shows the enrolled `Verify passkey` entry and **Sync & updates** in the `Synced` (`Syncing automatically`) state. Click **Lock now** (`click --role button --name "Lock now" --exact --wait-nav`) and confirm `"Sensitive actions locked."` (`wait --text "Sensitive actions locked."`; bare `"Locked"` hits Playwright strict mode because both the flash banner and status row contain it).
- **Sign out and verify read-only gate.** Run `.agents/skills/verify/bin/control-mixtape browser --run-id access-check click --role button --name "Sign out" --exact --wait-nav`, then `.agents/skills/verify/bin/control-mixtape browser --run-id access-check goto /settings`. The browser redirects to `/signin?next=/settings`.
- **Verify setup link & CLI token via `mxtp hub`.** Run `.agents/skills/verify/bin/control-mixtape hub-cli --run-id access-check -- setup` (prints one-time setup URL) and `.agents/skills/verify/bin/control-mixtape hub-cli --run-id access-check -- token verify-cli` (mints a one-time CLI token).
- **Proof & cleanup.** Capture desktop and phone screenshots in Light & Dark via `.agents/skills/verify/bin/control-mixtape browser --run-id access-check screenshot --path access/signin-desktop-light.png --viewport desktop --theme light`, `--path access/signin-desktop-dark.png --viewport desktop --theme dark`, `--path access/signin-phone-light.png --viewport phone --theme light`, and `--path access/signin-phone-dark.png --viewport phone --theme dark` (`horizontalOverflow: false`, `errors: []`), then finish with `.agents/skills/verify/bin/control-mixtape cleanup --run-id access-check`.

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

`e2e/journeys/security/enrolment.spec.mjs`: a closed first run (including clock-advanced expiry) points to `mxtp hub setup`,
and its link works. `e2e/journeys/access/readonly.spec.mjs`: a read-only hub shows everything
and offers no way to change it. `e2e/journeys/catalog/dream.spec.mjs`: Settings → Dreaming 3-way scopes autosave, persistence across reload, all-3-Off notice, and 1-click disable. `e2e/journeys/cookies/cookies.spec.mjs`: exercises `#passkey-lock` (**Lock now**).

## Evidence
Screenshots of each state (first run, closed, setup link, cancelled prompt, settings with
1/2/3 passkeys, token shown once / listed / revoked). The virtual authenticators'
credential counts; HTTP status of the CLI token before and after revoking; 403 bodies.

## Gaps
- Removing the last passkey through the UI is impossible by design (no button); the
  server's `"That's your only passkey, so it stays."` refusal isn't driven in Playwright.
- Browser E2E journeys do not yet drive `POST /settings/passkey-window`, `POST /auth/app/confirm/start`, standalone `Access::PasskeyOnly` browser flows, `429` auth rate limits, or Remote MCP OAuth `/oauth/authorize` + Connected apps revoke (all covered in Rust tests `passkey_only_tests.rs`, `edit/tests/confirm.rs`, `edit/tests/local_http.rs`, and `tests/suite/mcp_oauth.rs`).

## Gotchas
- On `#dreaming`, changing a scope radio posts `application/x-www-form-urlencoded` form data with `Accept: application/json` to `/settings/dream`; if the verification window is locked, expired, or set to `Always ask`, the `403` answer falls back to `form.requestSubmit()` so `passkey.js` runs `dream_config` confirmation. Turning Dreaming **Off** is always 1-click without passkey re-verification.
- When the verification window is locked, expired, or set to `Always ask`, adding a passkey is two ceremonies (confirm with an enrolled passkey, then register the new one); within an active verification window `/auth/confirm/start` returns `{ grant }` immediately. Chrome won't choose between two virtual authenticators, so `swapAuthenticator` swaps devices at `/auth/enrol/start`.
- A credential copied into a second authenticator keeps its own signature counter; sync the counter back after using it (as a synced passkey does), or the hub refuses the older count as a clone.
- "Sign out" also matches Settings' "Sign out all": use `exact: true`.
- `enrol: false` worlds are separate workers: keep one file per world option set.
- A virtual authenticator can't enrol a second passkey for the same user (the hub
  excludes existing credentials): use another context (setup link) or
  `swapAuthenticator()` from `e2e/lib/catalog.mjs`.
- First-run enrolment lands on `/settings`.
