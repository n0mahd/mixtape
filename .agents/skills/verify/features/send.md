# Send (updates)

Saved changes become a numbered update (decisions 0019, 0024). Since decision 0108 the
owner's passkey is checked once, and background sync then signs and sends every saved
change on its own; an owner-signed Send remains for when sync is paused or a new passkey
list or mxtp build waits. The UI says "update", never "release".

## Routes
- `POST /send/review` (no-JS: builds the pending update and goes to its check page)
- `GET /send/review/{id}` ("Check before sending", decision 0040)
- `GET /api/ui/send/review/{id}` (UI JSON review payload for native Desktop Send Update modal; same-origin, session-bound 10-min TTL, `no-store`/`NoCompress`, sets `pr.shown = true`)
- `GET /send/check` (Local Mixtape check-code landing)
- `POST /api/ui/action` (`send_update` returns `403 passkey_required` + `send_review_url` pointing to `/settings#updates` to trigger Desktop review modal)
- `GET /api/pending`
- `GET /api/release`
- `GET /api/events` (SSE instant wake stream for paired machines)
- `GET /api/admin/sync`
- `POST /api/admin/sync/pause`
- `POST /api/admin/sync/lock`
- `GET /`
- `GET /settings`
- `POST /send/start`
- `POST /send/finish`
- `POST /delegation/start`
- `POST /delegation/finish`
- `POST /delegation/revoke`
- `POST /settings/sync/pause`
- `GET /delegation/status`
- `GET /releases`
- `GET /memory/{name}/edit`
- `POST /memory/{name}/edit`

## Sub-features
- Background sync (decision 0108): the first passkey's enrolment runs the sign-in tap at
  once (`FlowSignInSync`), signing a full-scope, never-expiring hybrid post-quantum
  `Ed25519 + ML-DSA-87` delegation (`delegation.json`, mode `0600`), awaiting Update #1 inline on a brand-new hub (`wr.Releases.Latest() == nil`), and coalescing subsequent saves via `hubapi.NudgeSync` (`internal/hubapi/distribute.go`) with no tap. Home shows no Send while sync is on.
- **Sync & updates** in Settings (`#sync-and-updates`, showing update history 5 rows at a time + `"Show older updates (N remaining)"`, passkey/auto-sync provenance — note: `UpdateHistoryRow.Summary` is not currently populated by `ProjectSettingsUpdates`/`renderSettings` — and **Send update** when paused or when a new passkey list, trusted-key recovery, or mxtp build waits; To review's `Sync` group also surfaces it); one passkey tap signs update N. `handleSendFinish` (`internal/web/home_handlers.go`) enforces 10-min TTL + session binding, unshown-review refusal (`403`), signature verification, and monotonic WebAuthn `sign_count` (`ExtractAssertionSignCount` + `RecordAssertionUse` → `403` on `ErrSignCountReplay`).
- **Native Desktop Send Update review modal (`desktop/internal/nativeui/send_review_modal.go`)**: triggered when `POST /api/ui/action` (`send_update`) returns `403 passkey_required` with `send_review_url`. Drives `POST /send/start` → `GET /api/ui/send/review/{id}` (structured review cards `Builds`/`Passkeys`/`Hooks`/`MCP servers`/`Flagged`/`Others` + spaced 4-byte code pill `A1B2 C3D4`) → `POST /send/start` with `pending` → native passkey assertion → `POST /send/finish`, with primary CTA **Sign & Send** (or **Refresh & sign again** / **Enroll this device** / **Review & sign in browser**).
- Send pushes Knowledge first when it has unpushed commits; public skills are never pushed.
- Nothing new: no tap, no new update; `handleSendStart` compares `pr.manifestBytes` against `wr.Releases.Latest()` via `hubapi.ManifestEqualContent` and returns `{"nothing": true, "message": "Your machines already have everything."}` when content matches.
- Passkey prompt closed: closing the passkey prompt on **Send update** (Settings `#updates` or Home `NeedsTap`) sends nothing and shows `"The passkey prompt was closed. Try again."`; closing on **Resume sync** shows `"The passkey prompt was closed, so sync stays paused."`. Under decision 0108, saves while paused commit directly (`?saved=<sha>`, flash `"Saved and committed as <sha>."`) with no passkey prompt until the owner uses **Send update** or **Resume sync**.
- SSE instant wake (`GET /api/events`): paired machines authenticate with their client Bearer token to hold an SSE stream (`event: release`, `data: {"latest":N}` on connect and every stored update; 25s keepalive; `WakeMaxPerClient = 4`, `WakeMaxOpen = 64`; closes immediately on unpair/re-pair/shutdown).
- Public skills with unpushed commits: "Public skills reach your machines after you push
  them." Once the owner pushes by hand, Home counts the change and Send carries it.
- Check before sending also lists every MCP server in `mcp.toml` that is added, changed, or removed (`ReviewMCPChanges` triggers `Review.NeedsLook()` whenever `len(r.MCP) > 0`; `buildSendReviewPayload` emits `Facts` for added `remote`/`hub` servers and a masked `Diff` for `local`/changed/removed servers, with secret-looking env values masked to `••••`).
- Background sync (`hubapi.runAutoReleaseRound`) and `hubapi.HandleSendStart`/`HandleSendFinish` check `mcp.toml` at HEAD and unpushed commits for keys (`checkKnowledgeMCPKeys`/`checkMCPKeys`) before pushing. *(Product gap: `webMux` `handleSendStart`/`handleSendFinish` in `internal/web/home_handlers.go` shadow `apiMux` and do not currently invoke `checkKnowledgeMCPKeys`, and `catalog.InlineCode` is not currently wired into `internal/store/review*.go`.)*
- Settings → **Sync & updates** lists "Update N · date · passkey name", newest first (auto-synced background updates show "· Auto-synced").
- Background sync delegation (`POST /delegation/start` — Resume or Turn on, always passing `nil` TTL — `POST /delegation/finish`, Pause through
  `POST /settings/sync/pause` or `POST /delegation/revoke`, `GET /delegation/status` with
  `never_expires`, `paused`, and `post_quantum`): full-scope hybrid `Ed25519 + ML-DSA-87`
  delegation, so machines take every content and config change and refuse
  only a changed passkey list or mxtp build
  (`internal/signer/delegation.go`). Legacy `KeyAlgES256` and unknown algorithms are refused on load (`OpenDelegationStore` still accepts legacy `KeyAlgEdDSA` delegations without `PQSecretKey`).
- `/releases` redirects to Settings → Updates (`/settings#updates`).
- The check page also opens when the update carries a new or changed file the content
  scanner flags, or that is too large to check ("Not scanned: too large"), in a
  **Flagged** section: each file with the red `!`, its path and a few words; its lines
  (where, what, why; never the secret) behind the row's expand. Send still works.

- **Background sync** (signed-in owner): the sync key in the rail footer
  (`a.live-pill[data-sync]`, `synced` | `syncing` | `held` | `paused` | `off`, to
  `/settings#sync`) reads **Synced**, **Syncing…**, **Not synced** (`held`), or **Paused** (`paused`/`off`); Settings' `#sync[data-sync]` block inside **Sync & updates** (`#sync-and-updates`) has **Pause sync** while on and **Resume sync** / **Turn on background sync** otherwise (checking WebAuthn `signCount` against regression on `/delegation/finish`), its (i) listing what syncs on its own and what always asks for a passkey. Home's To review shows a sync row when paused (`data-sync-notice="paused"`, **Resume**), off (`off`), or a boundary waits (`needs-tap`, **Send update**). Signed-out visitors see none of it.

## How to get to it (owner's view)
Any edit page → Save (background sync sends it). Settings → **I Sync & updates** (`#sync`) → **Pause sync** / **Resume sync** / **Turn on background sync**. While paused, or when background sync holds a change for a tap (the rail key reads **Not synced**): Settings → **I Sync & updates** (`#updates`) → **Send update**, or Home → To review → **Send update**.

## Journeys
`e2e/journeys/distribute/send.spec.mjs`:
- Check before sending gates outside hooks (no challenge from `/send/start` until the page was served) and signs only what the page showed (late hooks wait for their own check)
- Send (sync paused) pushes Knowledge and signs the next update
- a save while sync is paused waits, with no tap, until Send update
- Send with nothing new asks for no tap and adds no update
- Closing the passkey prompt sends nothing
- Public skills reach machines only after the owner pushes them
- the old Releases page leads to Settings → Updates

Also covered by `e2e/journeys/distribute/first-run.spec.mjs`, `wake.spec.mjs` (SSE `GET /api/events` instant wake), `self-update.spec.mjs`, and every other distribute journey (`sendNow` in `e2e/lib/distribute.mjs`).

## Evidence
- Screenshots: home with changes waiting / after sending, settings lists the update,
  editing a memory note / saved, then sent, passkey prompt closed, public
  skills note.
- Side effects: the Knowledge bare remote's `main` equals the local HEAD after Send; the
  Skills bare remote is unchanged until the owner pushes; the virtual authenticator's
  sign count goes up by exactly one per send (zero for nothing new); hub log line
  `update N signed and sent`.

`e2e/journeys/distribute/background-sync.spec.mjs`:
- first run: enrolling the first passkey and its one check turn sync on (Synced on the
  sync key); a memory save, a hook with its script and an MCP server each become the next
  update with no tap (the virtual passkey's sign count doesn't move)
- Pause sync: the key reads Paused, a save waits and Home offers Resume; signing in again
  keeps it paused; Resume is one tap and sends what waited
- a closed passkey prompt on Resume leaves it paused and says so in place

`e2e/journeys/day-in-the-life/multi-machine-day.spec.mjs` (two paired machines, real
mxtp, sign counts checked at every step):
- two machines pair and take the newest update; the one tap is Send update for the
  world's new mxtp build, and both show up to date
- background sync is on from the first check: the sync key reads Synced, Home shows no Send
- a skill edit, the global AGENTS.md, a memory note brought in, a skill turned off for
  Claude Code and a new hook each become a delegation-signed update with no tap and apply
  on workstation while laptop stays off
- Pause: a save waits on the hub with no tap; Resume on Home is one tap, and the update it
  sends carries `delegations_not_before`, which workstation keeps
- laptop comes back six updates behind, catches up in one run and keeps its hand edit to
  Mixtape's copy in `~/.local/state/mixtape-client/replaced` ("Kept 1 local edit")
- a machine paired during background sync takes the owner's update, then the newest, in
  one run (`e2e/journeys/distribute/catch-up.spec.mjs`). `handleSendFinish` `sign_count` replay protection and `GET /api/ui/send/review/{id}` guards/parity are verified in `internal/web/home_handlers_test.go`.

## Gaps
- Concurrent multi-tab sends (`ceremoniesPerSession = 4` delegation ceremony cap in `internal/signer/delegation.go`) are unit-tested rather than driven across multiple browser tabs in Playwright.

## Gotchas
- Every world publishes an mxtp build to the hub's `dist`, so after enrolment Update 1
  is background sync's (no builds) and the first `sendNow` taps Send update for Update 2.
  Read update numbers from Settings; never assume "Update 1".
- Background sync picks up a commit made outside the hub within a few seconds (the
  watcher polls the refs every 2 s); `sendNow` waits for it rather than pressing anything.
- A first owner-signed update lists every hook, so after a worker restarts (a failed test gives a fresh world) the next Send update shows the check page again.
- Hook scripts must be committed executable (`git update-index --chmod=+x`), or mxtp skips them and the page flags them; `seed.mjs` commits `*.sh` as 0755.
- With nothing new, Send update answers "Your machines already have everything." in place, with no navigation.
- The hub reuses a read of the store for 3 s; after a commit made by hand outside Mixtape,
  wait 3 s before expecting Home's "N changes" count to move (Send itself invalidates).
- `auth.refuse()` must be undone in a `finally`, or every later tap in the worker fails.
- Update numbers are shared by every test in a file (one world per worker): read the count
  from Settings first instead of assuming update 1.
