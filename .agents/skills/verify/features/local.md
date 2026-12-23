# Local Mixtape (`mxtp ui`) & Offline Desktop `localui`

Covers Mixtape's two loopback local UI surfaces:
1. **`mxtp ui`** (`internal/client/ui/`): the per-start secret-prefixed server `mxtp` serves for its own login on `127.0.0.1` (`documents/local-mixtape.md`). Its routes are client-local, so they are written without a method prefix.
2. **Offline Mixtape Desktop `localui`** (`desktop/internal/localui/` + `internal/webviews/local_builders.go`): the dual-origin (`LocalOrigin + LocalBase` + sandboxed `ArtifactOrigin + ArtifactBase`), `GET`/`HEAD`-only, zero-cookie, zero-Hub-network server embedded in `mixtape-desktop-ui` projecting local synced Knowledge/PublicSkills/harnesses/projects/overrides/mirrored-artifacts with SSE live refresh (`/ui/events`).

## Routes
- Hub routes used by `mxtp ui`: `GET /api/release` (dry run of the next update), `GET /api/source/{key}/{commit}` (fetching pinned trees into the preview cache), `POST /api/proposals` and `GET /api/proposals` (sending and checking queued proposals). *(Hub-side `GET /api/pending` and `GET /send/check` exist in `send.md`, but client-side Local Mixtape wiring for them is still planned.)*
- `mxtp ui` routes (behind per-start 64-hex secret): `<secret>/` (This machine), `<secret>/next`
  (the dry run, loaded after the page), `<secret>/bring`, `<secret>/proposals`,
  `<secret>/proposals/hub`, `<secret>/proposals/send`, `<secret>/proposals/remove`,
  `<secret>/off`, `<secret>/projects`, `<secret>/projects/{project}/{skill}`,
  `<secret>/alive`, `<secret>/static/{local.css,local.js,favicon.png}`.
- Offline Desktop `localui` routes (under random capability base `LocalBase`, `GET`/`HEAD`-only): `/`, `/skills*`, `/instructions*`, `/memory*`, `/hooks*`, `/mcp*`, `/subagents*`, `/agents`, `/agents/{slug}` (incl. `?tab=skills|routines`), `/agents/{slug}/avatar`, `/routines`, `/routines/{slug}`, `/artifacts*` (sandboxed previews on `ArtifactOrigin + ArtifactBase`), `/_desktop/this-machine`, `/ui/events`.

## Sub-features
- **`mxtp ui` lifecycle**: opens the browser through a `0600` redirect file (`mixtape-open.html`) in `$XDG_RUNTIME_DIR` (falling back to `~/.local/state/mixtape-client/ui/mixtape-open.html` on macOS or when `XDG_RUNTIME_DIR` is unset); `mxtp ui --print` prints the address instead. Exclusive locking uses `ui/lock`, while the active URL is stored in a separate `ui/address` file (reused by a second `mxtp ui` and removed on clean stop). Stops after an hour idle, or at once on `SIGINT` (`Ctrl-C`) or `SIGTERM` (`cmd/mxtp/main.go`), removing `ui/address` and `mixtape-open.html`.
- What an update would change is previewed under `~/.cache/mixtape-client/preview`; Mixtape's own copies are only read from, pinned trees come from the hub (or the update's optional remote without becoming any copy's remote), and checkouts run no filter program (`.git/info/attributes`).
- **This machine (`<secret>/` + lazy `<secret>/next`)**: each present non-host agent set up here with its skills from Mixtape, outside/broken flags, instruction status, and skill folders (`T3 Code`, `Herdr`, and `Claude Desktop` are excluded as host/MCP-only consumers); what was found here outside Mixtape (`Skill`, `Subagent`, `Hook`, `Instruction`, `Memory`, `MCP server` — with **Import** buttons posting to `<secret>/bring` for actionable unblocked items and inline block reasons for blocked items); the last update that changed something (`last-update.json`, written only by a run that changed something) with its summary and every change; and the next update's dry run (`data-load` from `<secret>/next`, checking signed tree hashes in `~/.cache/mixtape-client/preview` and rebasing onto real copies).
- **Proposals (`<secret>/proposals` + lazy `<secret>/proposals/hub`)**: lists queued/refused proposals in `~/.local/state/mixtape-client/outbox/` with **Send now** (`<secret>/proposals/send` → `POST /api/proposals`) and **Remove** (`<secret>/proposals/remove`), plus hub-side proposal statuses (`GET /api/proposals`).
- **Turned off here (`<secret>/off`)**: per-machine `<button type="submit">` toggles for desired Mixtape skills and hooks (plus any existing `overrides.toml` entries), persisted to `~/.config/mixtape/overrides.toml`.
- **Projects (`<secret>/projects`, `<secret>/projects/{project}/{skill}`)**: lists local checkouts under `project_roots` and edits `.agents/skills/<skill>/SKILL.md` via `SaveProjectSkill` (`internal/client/projects.go`: checks `secret.FirstLine` and `EnsureClean`, writes atomically, and commits locally without pushing).
- **Unpaired login**: `<secret>/next` reports `"This login isn't paired with a hub."` while `<secret>/` still renders the local machine template.
- **The gate (`internal/client/ui/gate.go`)**: no secret, a wrong secret, or another `Host` gets a bare `404`; non-`GET`/`HEAD` requests without matching `Origin` (or `Sec-Fetch-Site: same-origin`) or a valid per-start `csrf` form token get `403`; no cookies, no CORS headers, `Referrer-Policy: no-referrer`, `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, `COOP`/`CORP: same-origin`, `Permissions-Policy`, `Cache-Control: no-store` (`no-cache` for `/static/*`), and strict CSP.
- **Offline Desktop `localui` (`desktop/internal/localui/`)**: read-only local-first mirror with Agents (`/agents`, `/agents/{slug}`, `?scope=agent:<slug>` on `/instructions` & `/memory`, `"Manage on Hub"` hand-off), nested Routines (`/agents/{slug}?tab=routines`, zero standalone Routines rail entry, T3/machine backups at `/routines` and `/routines/{slug}` with secret withholding and `0644` `gate.sh`), safe raster/SVG avatars (`GET/HEAD /agents/{slug}/avatar` with `nosniff`, `Cache-Control: private, max-age=300`, `CSP: default-src 'none'; sandbox`), read-only per-agent Mixtape skills picker (`?tab=skills`; mutating `POST /agents/{slug}/skills` returns `405`), dual-origin sandboxed mirrored artifacts, and SSE `/ui/events`.

## How to get to it (owner's view)
- Terminal on a paired machine: `mxtp ui` (or `mxtp ui --print`).
- Mixtape Desktop: automatic local-first navigation for read-only synced views (`desktop/internal/localui/`).

## Journeys
- `e2e/journeys/local/machine.spec.mjs`: laptop: This machine shows the agents, what's
  outside Mixtape, the last update and the next (plus the gate, reuse and cleanup); laptop:
  an update the hub has and the laptop hasn't applied is shown from its own commits.
- Go suites: `internal/client/ui/ui_test.go` (gate, CSRF checks, `/off` POSTs, reuse/cleanup), `internal/client/ui_backend_test.go`, `internal/client/e2e_sync_test.go`, `internal/webviews/local_mode_test.go`, `desktop/internal/localui/localui_test.go`, and `desktop/internal/policy/policy_test.go`.

## Evidence
`NN-local-mixtape-this-machine.png` and `NN-local-mixtape-the-next-update-before-it-is-applied.png`
at both widths; no agent link changes while previewing; `last-update.json` written by the first
run and untouched by an idle one; `ui/address` and `mixtape-open.html` deleted after Local Mixtape stops.

## Gaps
- Browser E2E (`machine.spec.mjs`) covers `<secret>/` and `<secret>/next`; `<secret>/bring`, `<secret>/proposals`, `<secret>/off`, and `<secret>/projects/{project}/{skill}` are covered by Go suites (`internal/client/ui/ui_test.go`, `internal/client/ui_backend_test.go`) rather than Playwright (`SaveProjectSkill` in `internal/client/projects.go` also lacks a direct unit test).
- The browser opening itself (`xdg-open`, `open`) isn't driven: runs use `--print`.

## Gotchas
- `mxtp ui` uses its own compact `/static/local.css` grid (stacking below `720px`) rather than the Hub's sticky left rail; offline Desktop `localui` uses the shared Hub Tactile Studio shell (`internal/webviews/`).
