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
- **Stacked Needs you deck & Calm state**: Shows 1 card at a time with subtle stack depth, `<` `>` navigation, and `Show all N` / `Stack cards` toggle; collapses to `"All clear — nothing waiting on you."` when empty.
- **Sandboxed previews & Lightbox**: `html_render` HTML documents and images served from `GET /board/preview/{machine_id}/{file}` with strict opaque-origin sandbox headers (`Content-Security-Policy: sandbox allow-scripts allow-forms; default-src 'none'; ...`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, ZERO `allow-same-origin`), framed on `/board` (`FramesSelf`) with an interactive `<dialog>` Lightbox and flicker-free in-place `ui_events` live refresh.
- **Opt-in remote unblocking**: Machines default to `board_remote_actions = false` (read-only). `/board` shows plain-English guidance + collapsible `mxtp board remote-actions enable` CLI hint for read-only machines, and local-only hints for `approval_request` / `secret_request`. Opted-in machines support 1-click choices, inline reply forms, and workflow actions via `POST /board/action` (passkey + CSRF + same-origin) and `POST /api/admin/board/action` (CLI token).
- **Zero-pill expandable workstreams (`Merged ≠ Done`)**: Grouped cleanly into **Blocked**, **Working**, **Ready for review**, **Merged — awaiting deploy**, and collapsible **Done (recent)** using zero-JS `<details>` rows.
- **Ephemeral security & isolation (`REV-135b`)**: Paired-machine identity bound to authenticated `client.machine` slug; `POST /api/board/actions/{id}/result` ALWAYS stamps `finished_at` from Hub server clock and scopes lease pruning strictly to the calling machine; unpairing a machine purges its reports, previews, and actions immediately.
- **CLI parity**: `mxtp board status [--local] [--json]`, `mxtp board reply <thread_id> <message> [--machine <name>] [--json]`, `mxtp board remote-actions enable|disable|status [--json]`, `mxtp board sync`.

## How to get to it (user POV)
- Left side banner (or mobile nav drawer) → **Board** (`/board`).
- Hub Overview (`/`) → compact **Needs you** banner → **Open board** (when `Needs you > 0`).
- Terminal: `mxtp board status|reply|remote-actions|sync`.

## Driving it with control-mixtape

Preconditions:
- Isolated world launched (`control-mixtape launch --run-id board-check`) and `control-mixtape doctor --run-id board-check` passed.

- **Calm state & banner absence**: Navigate to `/` (confirm no `Needs you` banner) and `/board` (confirm `"All clear — nothing waiting on you."`).
- **Populated multi-machine journey**: Run `cd e2e && npx playwright test journeys/board.spec.mjs` to exercise paired-machine report & preview upload, `/` Needs-you banner, nav badge, stacked deck navigation, sandboxed `html_render` iframe + Lightbox, read-only vs opted-in inline reply queueing, `Merged — awaiting deploy` vs `Done (recent)`, and Light & Dark desktop (`1280×800`) + phone (`390×844`) screenshots.

## Journeys
`e2e/journeys/board.spec.mjs`:
- Populated `/board`, stacked deck, sandboxed `html_render` iframe + Lightbox, inline reply action queueing, `Merged — awaiting deploy` vs `Done (recent)`, Calm state, `/` Needs-you banner, and 4 real Light/Dark Desktop/Phone PNGs.

## Gotchas
- Ephemeral state lives under `<state_dir>/board/` (`0700` dir, `0600` files) and must NEVER be written into `~/Knowledge` or git.
- `GET /board/preview/{machine_id}/{file}` must NEVER emit `allow-same-origin` in its CSP.
