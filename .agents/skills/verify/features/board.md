# Live Work Board

Multi-machine Live Work Board on the Hub (`/board`) — a **calm v2 Work Board & Full-Page Thread Reader / Reply Deck** backed by an ephemeral `<state_dir>/board/` store (never in git or `~/Knowledge`), WAL-debounced `mxtp daemon` sync (including `.t3-project/coord.db` rollups, unexpired locks, and secret-redacted agent notes), content-addressed multi-turn thread contexts (`PUT /api/board/contexts/{sha256}`), opt-in per-machine remote reply consent (`board_remote_actions = false` by default), sandboxed `html_render`/image previews, nav badge, `/` Overview Needs-you banner, settled/archived/snoozed exclusion guard, and `mxtp board` CLI parity.

## Routes
- `GET /board` (`?tab=needs|running|done&project=...&machine=...&feature=...&need=...&reader=...` — `?need=<id>` lazy-hydrates non-active Needs-you cards; `?reader=<key>` hydrates Running/Done reader sheets on demand; 5s HTML micro-cache when unparameterized)
- `POST /board/action` (JSON `{ ok, id, target_machine_id, expires_at }` when `Accept: application/json` or `X-Requested-With`, `303 /board?queued=1` for plain HTML POST)
- `GET /board/preview/{machine_id}/{file}`
- `GET /api/board/preview/{machine_id}/{file}` (CLI / client token or passkey session)
- `POST /api/board/report`
- `GET /api/board/snapshot`
- `GET /api/board/actions`
- `PUT /api/board/previews/{file}`
- `PUT /api/board/contexts/{sha256}`
- `POST /api/board/actions/{id}/result`
- `GET /api/admin/board`
- `POST /api/admin/board/action`
- `GET /api/admin/board/contexts/{machine_id}/{sha256}`
- `GET /api/admin/board/actions` (`?machine=<id>`)

## Sub-features
- **Top-level Board nav item & `/` Overview banner**: Cyan-striped **Board** key in the left rail / mobile drawer with a quiet amber badge count when `Needs you > 0` (hidden when `0`). Hub Home (`/`) renders a compact **Needs you** banner at the top ONLY when `Needs you > 0`, linking straight to `/board`.
- **Single quiet top strip & Full-Page Needs-you Reader Deck**: One compact top bar holds the `Needs you · N` | `Running · M` | `Done · K` segmented switcher, optional compact `All projects` / `All machines` `<select>` dropdowns (only shown when >1 option exists, wrapping cleanly at `640px–960px` / `728px` with zero overlap), a quiet **Activity** trigger button (only when a coordinated project has active locks or agent notes), and `‹` `1 of N` (queue jump popover) `›` + `Skip →` controls. The active waiting card fills ~90–95% of viewport height with a scrollable `.board-card-body` (collapsible `Earlier in thread (N messages)` fold, full sanitized Markdown via `RenderBoardMarkdown` with external `<img>`/active tags stripped and horizontally scrollable tables, and inline sandboxed `html_render`/image previews with `Expand ⤢` `<dialog>` Lightbox) and a pinned bottom `.board-reply-dock`.
- **Optimistic Send → Auto-advance & keyboard shortcuts**: Quick-choice buttons (`1`–`9` on desktop), workflow `Resume`/`Withdraw`, and auto-growing multi-line `<textarea>` (`⌘↵` / `Ctrl+↵` to send) post JSON via `fetch` (`board.js`, strictly zero `innerHTML`), show a calm toast, track answered IDs optimistically, and advance immediately to the next waiting card until `"All clear — nothing waiting on you."` (with a quiet summary of replies sent this session). `←`/`→` navigate cards; `Escape` closes lightboxes/popovers/drawers/reader sheets.
- **Sandboxed previews & live SSE patching**: `html_render` HTML documents and images served from `GET /board/preview/{machine_id}/{file}` with strict opaque-origin sandbox headers (HTML: `sandbox allow-scripts allow-forms; default-src 'none'; ...`; images: `sandbox; default-src 'none'; img-src 'self' data:; frame-ancestors 'self'`; `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `NoCompress`, ZERO `allow-same-origin`), framed on `/board` (`FramesSelf`) at generous inline height (`340px` desktop / `280px` phone) with fullscreen `<dialog>` Lightbox and flicker-free in-place `/ui/events` SSE refresh (zero `innerHTML`, preserves mounted `<iframe data-preview-src>` nodes with 0 reloads, preserves textarea drafts, active tab, active card, open reader sheet, Activity drawer state, and focus).
- **Opt-in remote unblocking**: Machines default to `board_remote_actions = false` (read-only). `/board` shows a direct **Enable on this machine** button (`/_desktop/this-machine#work-board`) when viewing that machine inside `MixtapeDesktop/2+` (`MixtapeClient/<id>` matched against `canonical_machine_id`), and plain-English Mixtape Desktop → This machine guidance + collapsible `mxtp board remote-actions enable` CLI hint for remote machines or regular browsers, plus local-only hints for `approval_request`, `secret_request`, `link_request`, or items with `can_reply_via_cli == false`.
- **Running tab (v2 calm UX & plain non-coordinator parity) & Full-Page Reader Sheet**: For coordinated projects (`.t3-project/coord.db` or `board.md`), renders Level 1 **feature progress cards** (`data-feature-grid`, click-to-filter via `?feature=<slug>`) above **Ready to deploy** (`WorkstreamMergedAwaitingDeploy`, kept distinct from Done), **Working now**, and a collapsed-by-default **Up next** fold, plus **Live threads** from `rep.Threads` — in plain English with zero internal jargon (`coord.db`, task IDs, wave names, inline styles). Plain non-coordinator projects emit zero feature cards, zero `Ready to deploy`/`Up next` chrome, and zero `Activity` trigger/drawer. Clicking any row/thread opens its full-page reader sheet (full rendered Markdown, earlier turns, inline HTML render/image preview, PR link, and follow-up composer when replyable).
- **Quiet Activity button + slide-over drawer**: Shown only when a coordinated project reports unexpired resource locks (`active_locks`) or bounded, secret-redacted `agent_notes` (from `announce` / `notes` tables). Displays **Busy right now** (humanized resource labels, task title, live countdown TTL) and **Agent notes** (redacted tokens rendered as quiet `Hidden token` pills paired with `"A sensitive token was automatically hidden."` below the note body).
- **Done tab (`Shipped & live` + verification reader sheet)**: Holds **Shipped & live** (clicking any completed item opens its verification reader sheet with `Verified before shipping` details and PR link), **Your recent replies**, and the quiet **Machines** reporting sheet (`Live`/`Quiet`/`Offline`, last seen, machine name, `Remote replies on`/`Read-only`, `Enable` link on Desktop v2).
- **Shared-thread multi-need deduplication**: When multiple `WaitingOnYou` items share a `ThreadID`, each card promotes its own `ContextSnippet` to the primary body and moves the shared thread message into `Earlier in thread`.
- **Settled / archived / snoozed exclusion guard**: `internal/board` excludes settled, archived, and actively snoozed threads from `statev2.sqlite` (while keeping explicitly unsettled threads), suppresses stale project `.t3-project/{coord.db,board.md}` boards whenever a project has zero active threads or only settled/archived/snoozed coordinator threads (until a new active coordinator is present), and filters out individual waiting/workstream rows whose `thread_ref` matches any inactive thread ID.
- **T3 Code Overlay Home Work Board & iOS default Board tab**: `mxtp t3-overlay` mounts a top-left `MIXTAPE` Home button (`⌘⇧H` / `Ctrl+⇧H`) opening a main-pane Home Work Board (see `t3-overlay.md`). The iOS app opens directly to the **Board** tab (`Board → Hub → Safari Sync`), allowlists `/board/preview/*` subframes on the paired origin, and blocks passkey IPC on `/board/preview*` (see `ios.md`).
- **Ephemeral security & isolation (`REV-135b`)**: Paired-machine identity uses collision-free `canonical_machine_id`; `store.FSBoardStore` caps previews at 64 files / 32 MiB per machine and stores content-addressed multi-turn thread contexts under `<state_dir>/board/contexts/<machine_id>/<sha256>.json` (128 KiB per blob, 64 files / 16 MiB per machine); `POST /api/board/actions/{id}/result` ALWAYS stamps `finished_at` from Hub server clock; unpairing purges reports, previews, contexts, and actions immediately.
- **CLI & Core MCP parity**:
  - CLI (`mxtp board`): `status [--local] [--machine M] [--project P] [--json]`, `reply <thread_id> <message> [--machine M] [--json]`, `signal <workflow_run_id> <wait_name> (--value <json> | --message <text>) [--idempotency-key K] [--machine M] [--json]`, `resume <workflow_run_id> [--machine M] [--json]`, `withdraw <workflow_run_id> [wait_name] [--wait <wait_name>] [--reason <text>] [--machine M] [--json]`, `context <sha256|thread_id> [--machine M] [--json]`, `previews list [--thread <id>] [--machine M] [--json]`, `previews fetch (<machine_id> <file> | --thread <id> [--machine M] [--index N]) [--out <path>] [--json]`, `actions [--machine M] [--json]`, `remote-actions [status|enable|disable] [--json]`, `sync [--json]`.
  - Core MCP (`/gateway/mixtape` and OAuth `/mcp`): read-only tools `board_status`, `board_read_context`, `board_actions` (`mixtape:read`), and write tools `board_reply`, `board_workflow_action` (`mixtape:write` / paired gateway). All enqueue paths centrally refuse secrets (including unicode-escaped JSON strings) and read endpoints redact free-text fields on returned action snapshots.

## How to get to it (user POV)
- Left side banner (or mobile nav drawer) → **Board** (`/board`).
- Hub Overview (`/`) → compact **Needs you** banner → **Open board** (when `Needs you > 0`).
- T3 Code Desktop (`mxtp t3-overlay`) → top-left `MIXTAPE` Home brand button (`⌘⇧H` / `Ctrl+⇧H`).
- iOS Companion App → default **Board** tab.
- Terminal: `mxtp board status|reply|signal|resume|withdraw|context|previews|actions|remote-actions|sync`.
- Agents (Core MCP): `board_status`, `board_read_context`, `board_actions`, `board_reply`, `board_workflow_action`.

## Driving it with control-mixtape

Preconditions:
- Isolated world launched (`control-mixtape launch --run-id board-check`) and `control-mixtape doctor --run-id board-check` passed.

- **Calm state & banner absence**: Navigate to `/` (confirm no `Needs you` banner) and `/board` (confirm `"All clear — nothing waiting on you."`).
- **Populated multi-machine journey**: Run `cd e2e && npx playwright test journeys/board.spec.mjs` to exercise paired-machine report, preview, and multi-turn `PUT /api/board/contexts/{sha256}` upload (including XSS/external `<img>` stripping), `/` Needs-you banner & nav badge, Full-Page Thread Reader card (lazy `?need=` hydration, collapsible `Earlier in thread`, rendered Markdown, inline sandboxed `html_render` iframe + Lightbox, vertical body scroll with pinned `.board-reply-dock`), Send → auto-advance to `All clear`, `Running` tab (`Ready to deploy` separation + opening a running thread's full-page reader sheet via `?reader=`), `Done` tab (`Shipped & live`, `Your recent replies`, `Machines`), read-only consent hint vs opted-in replies & local-only approval hint, zero `innerHTML` in `board.js`, live `/ui/events` SSE in-place patching (0 iframe reloads + draft/focus preservation), zero horizontal overflow & zero top-strip overlap across `1280px`, `728px`, and `390px`, and real Light & Dark PNGs under `target/verify/board-proof/`.

## Journeys
- `e2e/journeys/board.spec.mjs` — Full-Page Thread Reader & Reply Deck E2E across `1280px`, `728px`, and `390px` (Light & Dark visual proof PNGs).
- `internal/webviews/markdown_test.go` — `RenderBoardMarkdown` strict sanitizer, external-image stripping, `target`/`rel` enforcement, and linear-time tests.
- `internal/web/board_test.go` — `handleBoardPage` context hydration, fallback, `?tab`/`?project`/`?machine` filters, and `handleBoardAction` JSON vs 303 redirect parity.
- `internal/board/board_test.go` — T3 SQLite collector, allowlisted `t3` runner, and WAL sync.
- `internal/hubapi/board_mcp_test.go` — Admin context/actions APIs, Core MCP board tools, OAuth scopes, secret refusal, redaction, and Gateway audit logging.
- `internal/client/board_cli_test.go` — `mxtp board` CLI end-to-end coverage (status, reply, signal, resume, withdraw, context, previews, actions, collision-suffix resolution, secret refusal).
- `ios/MixtapeTests/BoardTabTests.swift` — iOS default `.board` tab & `/board/preview/*` security policy.

## Gotchas
- Ephemeral state lives under `<state_dir>/board/` (`0700` dir, `0600` files) and must NEVER be written into `~/Knowledge` or git.
- `GET /board/preview/{machine_id}/{file}` must NEVER emit `allow-same-origin` in its CSP.
- `RenderBoardMarkdown` must NEVER allow `<img>` tags so agent-quoted URLs cannot trigger external fetches or tracking pixels.
