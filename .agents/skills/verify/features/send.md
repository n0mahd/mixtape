# Send (updates)

Saved changes become a numbered update (decisions 0019, 0024). Since decision 0108 the
owner's passkey is checked once, and background sync then signs and sends every saved
change on its own; an owner-signed Send remains for when sync is paused or a new passkey
list or mxtp build waits. The UI says "update", never "release".

## Routes
- `POST /send/review` (no-JS: builds the pending update and goes to its check page)
- `GET /send/review/{id}` ("Check before sending", decision 0040)
- `GET /send/check` (Local Mixtape check-code landing)
- `GET /api/pending`
- `GET /api/release`
- `GET /api/events` (SSE instant wake stream for paired machines)
- `GET /ui/events` (owner-only SSE live-refresh stream; excludes `/send/check` and `/send/review/{id}`)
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
  once (`sign_in_with_sync`), signing a full-scope, never-expiring hybrid post-quantum
  `Ed25519 + ML-DSA-87` delegation (`post_quantum`, with startup keystore PQ upgrade to
  `ML-KEM-768 + X25519`), awaiting Update #1 inline on a brand-new hub (`latest().is_none()`), and coalescing subsequent saves via `distribute::worker` (pages, CLI, `/gateway/mixtape`, outside commits picked up by the 2s ref watcher, failed-push exponential retry `30s`..`15m`, hooks, MCP servers, scripts) with no tap. Home shows no Send while sync is on.
- **I Sync & updates** in Settings (`#sync-and-updates`, showing update history 5 rows initially + `"Show older updates (N remaining)"` revealing 10 more rows at a time, commit summaries, passkey/auto-sync provenance, and **Send update** when paused or when a new passkey list, trusted-key recovery, or mxtp build waits; To review's `Sync` group also surfaces it); one passkey tap signs update N. Newly enrolled passkeys are excluded from `allowCredentials` (`passkeyNote`) and rejected by `/send/finish` until an already-trusted key signs their introduction (`distribute/trust.rs`).
- `/send/start` never pushes before the passkey tap; `/send/finish` verifies the passkey signature first, then pushes only the pinned Knowledge commit (when ahead of upstream) before storing the update; public skills are never pushed.
- Nothing new: no tap, no new update; Settings says "Your machines have every saved change".
  Nothing is new only when the newest update carries a trusted owner passkey signature AND matches the current `projects`, `delegations_not_before`, and `client_builds`: after an
  update background sync's delegation signed (or an untrusted owner key, or changed builds/projects/revocation epoch), Send signs the same content again as the
  next number (one tap), so machines can catch up.
- Passkey prompt closed: closing the passkey prompt on **Send update** (Settings `#updates` or Home `NeedsTap`) sends nothing and shows `"The passkey prompt was closed. Try again."`; closing on **Resume sync**, **Resume**, **Turn on background sync**, **Turn on sync**, or **Turn on** shows `"The passkey prompt was closed, so sync stays paused."`. Under decision 0108, saves while paused commit directly (`?saved=<sha>`, flash `"Saved and committed as <sha>."`) with no passkey prompt until the owner uses **Send update** or **Resume sync**.
- **Check before sending & Local Mixtape check-code (`GET /send/check`, `POST /send/review`, `GET /send/review/{id}`, `GET /api/pending`)**: `GET /send/check` ("Check on a machine") posts **Build** → `POST /send/review` (redirecting to `/settings?flash=nothing#updates` if nothing is new); `GET /send/review/{id}` displays `Check code {{ code }}`, **Send**, and **Not now**, while paired machines poll `GET /api/pending` (client Bearer token → `{ number, manifest, code }` or `204`).
- **Admin sync API & CLI (`GET /api/admin/sync`, `POST /api/admin/sync/pause`, `POST /api/admin/sync/lock`)**: `mxtp sync status [--json]` reads sync/delegation state and `mxtp sync pause` (legacy `lock` alias) pauses background sync; CLI tokens can never resume sync or sign updates.
- SSE instant wake (`GET /api/events`): paired machines authenticate with their client Bearer token to hold an SSE stream (`event: release`, `data: {"latest":N}` on connect and every stored update; 25s keepalive; `MAX_PER_CLIENT = 4`, `MAX_OPEN = 64`; closes immediately on unpair/re-pair/shutdown).
- Public skills with unpushed commits: "Public skills reach your machines after you push
  them." Once the owner pushes by hand, Home counts the change and Send carries it.
- Check before sending also lists every MCP server in `mcp.toml` that is new ("New server":
  runs, env with key-like values as `••••`, agents) or changed (a diff); a removed server
  needs no look. A linked `mcp.toml`, or any command/arg/env path inside the knowledge repo (directly or through a link), is flagged (hub servers: `"It runs files from the knowledge repo, which the hub doesn't run, so it stays off."`; local servers: `"Machines can't run MCP servers from the knowledge repo yet, so they'll refuse it."`). Rust:
  `crates/mixtape-web/src/distribute/tests/check.rs`
  (`first_send_lists_every_mcp_server_without_its_keys`, `a_changed_mcp_server_shows_its_diff`,
  `an_unchanged_mcp_toml_is_one_tap_and_a_removed_server_needs_no_look`,
  `links_in_mcp_are_flagged`).
- A key in `mcp.toml`, at HEAD or in any commit not yet pushed, stops the send before the
  push ("…so Mixtape won't push or send it"; an earlier commit asks for a rewrite), and so
  does a history git can't read. Rust: `crates/mixtape-web/src/distribute/tests/check.rs`
  (`an_mcp_toml_holding_a_key_is_never_pushed_or_sent`,
  `a_knowledge_history_that_cant_be_read_is_never_pushed_or_sent`).
- A server whose command is a shell or interpreter given inline code gets the problem mark and a tailored check note (`sh -c` → `"Runs shell code: check it yourself"`; `node -e`, `bun`, `python -c`, `perl -e`, `ruby`, `deno eval` → `"Runs inline code: check it yourself"`; `env -C`/`--chdir` → `"Changes folder before it runs: check it yourself"` — Mixtape doesn't read that code; on `kind = "hub"` servers, the row flag is `HUB_REACH` and the note renders below). Removing `MCP.toml` in another
  case needs a look. Rust: `crates/mixtape-web/src/distribute/tests/check.rs`
  (`inline_code_is_left_to_the_owner`, `removing_a_case_variant_mcp_toml_needs_a_look`).
- Settings → **I Sync & updates** lists "Update N · date · passkey name" with commit
  summaries, newest first (auto-synced background updates show "· Auto-synced").
- Background sync delegation (`POST /delegation/start` — Resume or Turn on — with no
  expiry unless a script asks for a `ttl`, `POST /delegation/finish`, Pause through
  `POST /settings/sync/pause` or `POST /delegation/revoke`, `GET /delegation/status` with
  `never_expires`, `paused`, and `post_quantum`): full-scope hybrid `Ed25519 + ML-DSA-87`
  delegation (`mixtape-verify`), so machines take every content and config change and refuse
  only a changed passkey list or mxtp build
  (`crates/mixtape-client/tests/suite/full_delegation.rs`, `crates/mixtape-client/tests/suite/delegation.rs`,
  `crates/mixtape-web/src/delegation.rs`). Legacy pre-0108 routine-only delegations are
  retired and refused cleanly.
- `/releases` redirects to Settings → Updates.
- The check page also opens when the update carries a new or changed file the content
  scanner flags, or that is too large to check ("Not scanned: too large"), in a
  **Flagged** section: each file with the red `!`, its path and a few words; its lines
  (where, what, why; never the secret) behind the row's expand. Send still works.

- **Background sync** (signed-in owner): the sync key in the rail footer (`a.live-pill[data-sync]`) and mobile top bar (`a.mobile-sync[data-sync]`, `synced` | `syncing` | `held` | `paused` | `off`, to `/settings#sync`) reads **Synced**, **Syncing…**, **Not synced** (`held`), or **Paused** (used for both `paused` and `off` states; `data-sync` distinguishes `"paused"` vs `"off"`); Settings' `#sync[data-sync]` block inside **I Sync & updates** (`#sync-and-updates`) has **Pause sync** while on and **Resume sync** / **Turn on background sync** otherwise (checking WebAuthn `signCount` against regression on `/delegation/finish`), its (i) listing what syncs on its own and what always asks for a passkey. Send/sync mutations bump `UiEvents` (`GET`/`HEAD /ui/events`) to refresh idle Home/Settings pages while explicitly excluding `/send/check` and `/send/review/{id}` so review ceremonies are never interrupted. Home's To review shows a sync row when paused (`data-sync-notice="paused"`, **Resume**), off (`off`), a boundary waits (`needs-tap`, **Send update**), a push failed (`failed`, calm, no passkey ask), or a new `mxtp` build waits in `<state>/dist/` (**Send update** → `/settings#updates`). Signed-out visitors see none of the `SyncView` notices (known product bug in `crates/mixtape-web/src/lib.rs:1910-1917`: the pending-build `Sync` notice currently omits the `page.signed_in` check in Tailscale mode). Home's Get started step 1 also offers **Turn on sync** when sync is unsettled, and To review's `off` row offers **Turn on**.

## How to get to it (owner's view)
Any edit page → Save (background sync sends it). Settings → **I Sync & updates** (`#sync`) → **Pause sync** / **Resume sync** / **Turn on background sync**. While paused, or when background sync holds a change for a tap (the rail key reads **Not synced**): Settings → **I Sync & updates** (`#updates`) → **Send update**, or Home → To review → **Send update**. Terminal: `mxtp sync status [--json] | pause`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`.agents/skills/verify/bin/control-mixtape launch --run-id send-check`) and `.agents/skills/verify/bin/control-mixtape doctor --run-id send-check` passed.

- **Pause sync, save without sending, and complete Send update / Check before sending.** Open `/settings#sync`, click `--role button --name "Pause sync" --exact --wait-nav` (confirm `#sync[data-sync="paused"]`), edit `/memory/user-tz/edit` and click **Save**, open `/` (confirm `[data-sync-notice="paused"]`), open `/settings#updates`, click `--role button --name "Send update" --exact` (note: because `control-mixtape launch` publishes a fresh `mxtp` build to `<state>/dist/`, the first owner-signed Send opens `/send/review/{id}` — click **Send** there and wait for `flash=sent`), click **Resume sync** (confirm `#sync[data-sync="synced"]`), verify `git --run-id send-check knowledge -- log -1 --stat` and `browser errors`, and finish with `.agents/skills/verify/bin/control-mixtape cleanup --run-id send-check`.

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
- Screenshots (`send.spec.mjs`): Check before sending (3 shots), home with a change waiting (sync paused), settings lists the update, editing a memory note / saved while paused, send with nothing new, passkey prompt closed, and public skills sent after push.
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
  one run (`e2e/journeys/distribute/catch-up.spec.mjs`). The "Needs an update signed with
  your passkey" note and Send signing the same content again (decision 0083) are covered
  by `crates/mixtape-web/src/views/machines.rs` (`paired`) and `distribute/tests/` unit
  tests, not a journey

## Gaps
- Concurrent multi-tab sends (`PENDING_PER_SESSION = 4` cap in `distribute`) are unit-tested
  rather than driven across multiple browser tabs in Playwright.

## Gotchas
- Every world publishes an mxtp build to the hub's `dist`, so after enrolment Update 1
  is background sync's (no builds) and the first `sendNow` taps Send update for Update 2.
  Read update numbers from Settings; never assume "Update 1".
- Background sync picks up a commit made outside the hub within a few seconds (the
  watcher polls the refs every 2 s); `sendNow` waits for it rather than pressing anything.
- Only the **first update overall** (`previous == None`, e.g., worlds with background sync off) lists every hook on the check page; when background sync already sent Update #1, the first owner-signed Update #2 (for the world's `mxtp` build) diffs against Update #1 and lists `mxtp builds` rather than every hook.
- Hook scripts must be committed executable (`git update-index --chmod=+x`), or mxtp skips them and the page flags them; `seed.mjs` commits `*.sh` as 0755.
- With nothing new, Send update answers "Your machines already have everything." in place, with no navigation.
- Full `Slices` snapshots reuse reads for 3 s (`WATCH_EVERY = 2s`), while `waiting()` recomputes `git_fingerprint(&repos)` per request (`MAX_AGE = 60s`); after a hand commit outside Mixtape, Home's `"N change(s) aren't on your machines yet"` shows only while sync is paused/off (wait ~2–3 s for full catalog snapshots to settle).
- `auth.refuse()` must be undone in a `finally`, or every later tap in the worker fails.
- Update numbers are shared by every test in a file (one world per worker): read the count
  from Settings first instead of assuming update 1.
