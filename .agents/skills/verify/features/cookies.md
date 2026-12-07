# Cookie sync

Source machines send the sign-in cookies of sites the owner keeps; the hub seals each
domain's cookies in its vault (`<state>/cookies/vault/<hash>.age`, encrypted to the
keystore identity); sink machines get them back to inject into their browser (decision
0110). Values never appear on a page, in the CLI's JSON, in `index.json`, in a file name
or in a log line.

## Routes
- `GET /cookies`
- `GET /_desktop/this-machine` (fallback page when not intercepted by `MixtapeDesktop/2+`)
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
- `POST /api/admin/cookies/revoke`
- `POST /api/admin/cookies/off`

The `/browser-signins/*` and `/settings/browser-signins` aliases are what the rendered HTML
forms and drawers target so browser cookie-banner blockers don't hide Mixtape's own controls.

## Sub-features
- **Off by default**: Settings → Cookies switch. On needs a fresh passkey tap
  (`cookies_on`); off needs none, empties the vault, sets every machine's role to Off and
  answers every sync `enabled: false` with `delete: ["all"]`. `/cookies` while off is one
  sheet, "Cookies are off", with Turn on…. While on, the side banner shows Cookies in the
  primary striped section right after MCP (before the Machines divider) wearing the 5th
  stripe (cyan), and Home shows a cyan-striped Cookies tile (decision 0115).
- **Two keys**: capture needs the owner's role on `/cookies` (Source or Both) and the
  machine's own consent (`consent.source` in its sync); injection needs Sink or Both and
  `consent.sink`. The Machines sheet shows each machine's consent as muted marks.
- **Policy**: Allowlist (default, nothing syncs until a site is kept) or Blocklist.
  The hub's own host and `__Host-mixtape` are refused in both, shown as a locked chip.
  Keep / Revoke per domain (Revoke's confirm says the session stays valid at the site
  until the owner signs out there) and per cookie in the drawer. Revoke all needs a fresh
  tap (`cookies_revoke_all`).
- **Sinks**: `since` → only domains changed since, plus tombstones; a new sink, or one
  behind the 30-day / 1,000-tombstone floor, gets `full: true`. A source never gets its
  own domains back.
- **Wire**: `POST /api/cookies/sync` takes a client token, at most 4 MiB, 5,000 cookies
  over 2,000 domains; never compressed, `Cache-Control: no-store`.
  The policy route with `?v=<version>` answers 304 when unchanged.
- **CLI**: list (metadata only), revoke, off. No keep, turn-on or revoke-all with a CLI
  token.
- **Home**: "N new domains seen on <machine>" in To review → `/cookies?show=new`.
