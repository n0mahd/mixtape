# Live Work Board

Multi-machine Live Work Board on the Hub (`/board`), backed by an ephemeral `<state_dir>/board/` store (never in git or `~/Knowledge`), WAL-debounced `mxtp daemon` sync, opt-in per-machine remote reply consent (`board_remote_actions = false` by default), sandboxed `html_render`/image previews, nav badge, `/` Overview Needs-you banner, and `mxtp board` CLI parity.

## Routes
- `GET /board`
- `POST /board/action`
- `GET /board/preview/{machine_id}/{file}`
- `POST /api/board/report`
- `PUT /api/board/previews/{file}`
- `POST /api/board/actions/{id}/result`
- `GET /api/admin/board`
- `POST /api/admin/board/action`

## Sub-features
- **Top-level Board nav item & `/` Overview banner**: Cyan-striped **Board** key in the left rail / mobile drawer with a quiet amber badge count when `Needs you > 0` (hidden when `0`). Hub Home (`/`) renders a compact **Needs you** banner at the top ONLY when `Needs you > 0`, linking straight to `/board`.
- **Project/machine filters & Stacked Needs you deck**: Project and machine filter bars (`?project=...&machine=...`, `.board-filters`) filter cards and workstreams. The **Needs you** deck shows 1 card at a time with subtle stack depth, `‹` (`Previous item`) / `›` (`Next item`) navigation, `Show all N` / `Stack cards` toggle (and `Expand ⤢` on cards that have preview attachments); collapses to `"All clear — nothing waiting on you."` when empty.
- **Sandboxed previews & Lightbox**: `html_render` HTML documents and images served from `GET /board/preview/{machine_id}/{file}` with strict opaque-origin sandbox headers (HTML: `sandbox allow-scripts allow-forms; default-src 'none'; ...`; images: `sandbox; default-src 'none'; img-src 'self' data:; frame-ancestors 'self'`; `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `NoCompress`, ZERO `allow-same-origin`), framed on `/board` (`FramesSelf`) with workstream `Preview` / need-card `Expand ⤢` `<dialog>` Lightbox and flicker-free in-place `ui_events` live refresh (zero `innerHTML`, preserves mounted iframes, drafts, and focus).
- **Settled & actively-snoozed thread filtering (T-115)**: Core/client collection (`crates/mixtape-core/src/board/classify.rs`, `crates/mixtape-client/src/board/t3_sqlite.rs`, `collector.rs`) excludes settled threads (`settledOverride == "settled"`, or `settledAt` without strictly newer `unsettledAt` unless `settledOverride == "unsettled"`) and actively snoozed threads (`snoozed_until > now_iso`), running `AssistantQuestion` classification only on completed, explicitly unsettled, non-snoozed threads. Hub `/board` (`crates/mixtape-web/src/board/pages.rs`) defensively re-filters actively snoozed threads (and their `waiting_on_you` cards, counts, `waiting_on_you`-derived project filter slugs, and synthesized workstreams; explicit `sr.report.projects` filter pills stay visible) against the Hub server clock, letting expired snoozes resurface.
- **Opt-in remote unblocking (T-118)**: Machines default to `board_remote_actions = false` (read-only). Inside `MixtapeDesktop/2+` (`MixtapeClient/<id>` matched against `canonical_machine_id`), `/board` shows a direct **Enable on this machine** link (`<a class="button-ink ...">`) on read-only cards and an inline **Enable** link in the **Machines** sheet, both opening `/_desktop/this-machine#work-board` (with `#tm-focus-bar-board` **Back to Board**, switch `#tm-board-toggle` "Allow remote replies on this machine" backed by Tauri IPC `set_board_remote_actions` running `mxtp board remote-actions enable|disable` + `mxtp board sync`, older-Desktop `#tm-board-cli-disclosure`, and browser `#tm-fallback`). Remote machines or regular browsers see plain-English Mixtape Desktop → This machine guidance + collapsible `mxtp board remote-actions enable` CLI hint, plus local-only hints for `approval_request`, `secret_request`, `link_request`, or items with `can_reply_via_cli == false`. Opted-in machines render **Sign in to reply** (`/signin?next=/board`) when signed out, and when signed in support 1-click choices, inline reply forms (when `thread_id` is non-empty), and workflow actions (`signal_workflow` on `workflow_wait` 1-click choices/replies, `Resume` / `Withdraw`, and `cancel_workflow`) via `POST /board/action` (passkey + CSRF + same-origin) and `POST /api/admin/board/action` (CLI token).
- **Zero-pill expandable workstreams (`Merged ≠ Done`) & status sheets**: Grouped cleanly into **Blocked**, **Working**, **Ready for review**, **Merged — awaiting deploy** (auto-synthesizing active/waiting/failed threads whenever a project has zero entries in `sr.report.workstreams`), and collapsible **Done (recent)** (auto-opened when no active workstreams exist) using zero-JS `<details>` rows, plus **Machines** (`Live`/`Quiet`/`Offline`, counts, `Remote replies on`/`Read-only`, queued count) and **Recent replies** sheets.
- **T3 Code Overlay Home Work Board & iOS default Board tab**: `mxtp t3-overlay` mounts a top-left `MIXTAPE` Home button (`⌘⇧H` / `Ctrl+⇧H`) opening a main-pane Home Work Board backed by loopback `GET` `/__mixtape__/api/board`, `POST` `/__mixtape__/api/board/action`, `GET` `/__mixtape__/api/board/preview/{file}`, `GET` `/__mixtape__/api/board/preview-grant/{file}`, and 5-minute file-bound HMAC preview grants at `GET` `/__mixtape__/board-preview/~{grant}/{file}` (see `t3-overlay.md`). The iOS app opens directly to the **Board** tab (`Board → Hub → Safari Sync`), allowlists `/board/preview/*` subframes on the paired origin, and blocks passkey IPC on `/board/preview*` (see `ios.md`).
- **Ephemeral security & isolation (`REV-135b`)**: Paired-machine identity uses collision-free `canonical_machine_id` (slug, appending `client.id` suffix on collision); `HubBoardStore` caps previews at 64 files / 32 MiB per machine and prunes stale previews after 24h; `POST /api/board/actions/{id}/result` ALWAYS stamps `finished_at` from Hub server clock and scopes lease pruning strictly to the calling machine; unpairing a machine purges its reports, previews, and actions immediately.
- **CLI parity**: `mxtp board status [--local] [--json]`, `mxtp board reply <thread_id> <message> [--machine <name>] [--json]`, `mxtp board remote-actions enable|disable|status [--json]`, `mxtp board sync`.

## How to get to it (user POV)
- Left side banner (or mobile nav drawer) → **Board** (`/board`).
- Hub Overview (`/`) → compact **Needs you** banner → **Open board** (when `Needs you > 0`).
- T3 Code Desktop (`mxtp t3-overlay`) → top-left `MIXTAPE` Home brand button (`⌘⇧H` / `Ctrl+⇧H`).
- iOS Companion App → default **Board** tab.
- Terminal: `mxtp board status|reply|remote-actions|sync`.

## Driving it with control-mixtape

Preconditions:
- Isolated world launched (`.agents/skills/verify/bin/control-mixtape launch --run-id board-check`) and `.agents/skills/verify/bin/control-mixtape doctor --run-id board-check` passed.

- **Calm state & banner absence**: Navigate to `/` (confirm no `Needs you` banner) and `/board` (confirm `"All clear — nothing waiting on you."`, capture desktop & phone PNGs in Light & Dark).
- **Populated multi-machine journey**: Run `cd e2e && npx playwright test journeys/board.spec.mjs` to exercise paired-machine report & preview upload, `/` Needs-you banner, nav badge, stacked deck navigation, sandboxed `html_render` iframe + Lightbox, read-only vs opted-in inline reply queueing, `Merged — awaiting deploy` vs `Done (recent)`, zero `innerHTML` in `board.js`, live `/ui/events` SSE in-place patching (0 iframe reloads + draft/focus preservation), and 5 Light & Dark PNGs under `target/verify/board-proof/`.

## Journeys
- `e2e/journeys/board.spec.mjs` — populated `/board`, stacked deck, sandboxed `html_render` iframe + Lightbox, inline reply action queueing, `Merged — awaiting deploy` vs `Done (recent)`, Calm state, `/` Needs-you banner, zero-`innerHTML` check, live `/ui/events` SSE in-place patching, and 5 real Light/Dark Desktop/Phone PNGs (`overview-banner-desktop-light.png` + 4 `board-*.png`).
- `crates/mixtape-web/tests/suite/board.rs` & `crates/mixtape-web/src/passkey_only_tests.rs` — Hub store caps, `REV-135b` server-clock `finished_at`, unpair purge, `PasskeyOnly` fail-closed guards.
- `crates/mixtape-client/tests/suite/board.rs` & `board_ui.rs` — T3 SQLite collector, allowlisted `t3` runner, T3 Overlay board/preview-grant routes, and Home Tab UI suite.
- `ios/MixtapeTests/BoardTabTests.swift` — iOS default `.board` tab & `/board/preview/*` security policy.

## Gotchas
- Ephemeral state lives under `<state_dir>/board/` (`0700` dir, `0600` files) and must NEVER be written into `~/Knowledge` or git.
- `GET /board/preview/{machine_id}/{file}` must NEVER emit `allow-same-origin` in its CSP.
- Desktop same-machine CTA detection requires `MixtapeDesktop/2+` and a valid `MixtapeClient/<id>` (`^[A-Za-z0-9_-]{1,32}$`) in `User-Agent`.
- Known count nuance: `board_page` defensively filters out `waiting_on_you` items for actively snoozed threads, whereas `HubBoardStore::needs_overview()` (driving `/` banner and the left-rail **Board** badge) and `HubBoardStore::admin_snapshot()` (`GET /api/admin/board` / `mxtp board status`) read raw `waiting_on_you` without Hub-clock snooze re-filtering (normally already stripped by the client collector).
- Known product priority-sort bug: `crates/mixtape-core/src/board/classify.rs:283-293` defines higher `needs_you_priority` as higher urgency (`ApprovalRequest = 100` > `AssistantQuestion = 30`, sorted descending in `collector.rs` and `overlay-core.js`), whereas Hub `crates/mixtape-web/src/board/pages.rs:818-822` and `store.rs:314-319` currently sort `source_priority` ascending (`a.0.cmp(&b.0)`).
- Known re-pair purge gap: explicit unpair calls `board::forget_unpaired(&s)`, whereas `api_pair` (`crates/mixtape-web/src/distribute/api.rs:184-190`) calls `gateway::forget_unpaired(&s)` after `replaces` without calling `board::forget_unpaired(&s)`.
