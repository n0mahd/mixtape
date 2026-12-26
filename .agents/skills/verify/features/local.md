# Local Mixtape (`mxtp ui`) & Desktop `localui`

Mixtape serves two separate loopback local UIs:

1. **Local Mixtape (`mxtp ui`)**: the per-login page `mxtp` serves on `127.0.0.1` and opens in the system browser (`documents/local-mixtape.md`, `internal/client/ui/`). Its routes are `mxtp`'s, not the hub's, so they are written below without a method prefix.
2. **Mixtape Desktop `localui` (`desktop/internal/localui/`)**: the read-only (`GET`/`HEAD` only) dual-origin loopback server inside `mixtape-desktop-ui` (`LocalOrigin + LocalBase` for synced Hub views + `/_desktop/this-machine` + `/ui/events` SSE live reload, and sandboxed `ArtifactOrigin + ArtifactBase` for mirrored artifact previews) using shared `internal/webviews/local_builders.go` templates with zero Hub network I/O.

## Routes
- Hub routes used by `mxtp ui`: `GET /api/release` (dry run of the next update), `GET /api/source/{key}/{commit}` (fetching pinned trees into the preview cache), `POST /api/proposals` and `GET /api/proposals` (sending and checking queued proposals). *(Hub-side `GET /api/pending` and `GET /send/check` exist in `send.md`, but client-side Local Mixtape wiring for them is still planned.)*
- `mxtp ui` routes (each behind the per-start 64-hex secret, 14 `HandleFunc` handlers in `internal/client/ui/server.go`): `<secret>/` (This machine), `<secret>/next`
  (the dry run, loaded after the page), `<secret>/bring`, `<secret>/proposals`,
  `<secret>/proposals/hub`, `<secret>/proposals/send`, `<secret>/proposals/remove`,
  `<secret>/off`, `<secret>/projects`, `<secret>/projects/{project}/{skill}`,
  `<secret>/alive`, `<secret>/static/{path...}`.
- Desktop `localui` routes (`GET`/`HEAD` only behind 256-bit `LocalBase` / `ArtifactBase`): Home (`/`), Skills, Instructions, Memory, Hooks, MCP, Agents (incl. OpenAI Dot, `/agents/{slug}/avatar`, per-agent skills tab), nested Routines (`/routines`, `/routines/{slug}` under Settings), Artifacts (list + sandboxed `ArtifactOrigin` previews), `/_desktop/this-machine`, `/static/*`, `/ui/events`. Retired `/subagents` returns `404` (even with legacy `subagents = true` in `settings.toml`).

## Sub-features
- `mxtp ui` opens the browser through a `0600` redirect file (`$XDG_RUNTIME_DIR/mixtape-open.html` on non-darwin when set, else `~/.local/state/mixtape-client/ui/mixtape-open.html`); `mxtp ui --print` prints the address instead. An empty flock file `ui/lock` guards single-instance reuse while `ui/address` holds the running URL; a second `mxtp ui` reuses it and rewrites `mixtape-open.html`. It stops after an hour without a request, or at once on `os.Interrupt` / `SIGTERM`, deleting `mixtape-open.html` and `ui/address`.
- What an update would change is previewed under `~/.cache/mixtape-client/preview`; Mixtape's own copies are only read from, pinned trees come from the hub (or the update's optional remote without becoming any copy's remote), and checkouts run no filter program (`.git/info/attributes`).
- **This machine (`<secret>/` + lazy `<secret>/next`)**: each agent set up here with its skills count, flag, instructions status, and skill folders (`T3 Code`, `Herdr`, and `Claude Desktop` are excluded via `IsHost()`); what was found here outside Mixtape (`Skill`, `Hook`, `Instruction`, `Memory`, and `MCP server` — with **Import** buttons posting to `<secret>/bring` for actionable unblocked items and inline block reasons for blocked items like MCP servers); the last update that changed something (`last-update.json`, written only by a run that changed something) with its summary and every change; and the next update's dry run (`data-load` from `<secret>/next`, checking signed tree hashes in `~/.cache/mixtape-client/preview` and rebasing onto real copies). When unpaired, the page still shows local agents/outside items while `/next` says `"This login isn't paired with a hub."`.
- **Proposals (`<secret>/proposals` + lazy `<secret>/proposals/hub`)**: lists queued/refused proposals in `~/.local/state/mixtape-client/outbox/` with **Send now** (`<secret>/proposals/send` → `POST /api/proposals`) and **Remove from this machine** (`<secret>/proposals/remove`), plus hub-side proposal statuses (`GET /api/proposals`).
- **Off here (`<secret>/off`, heading `Turned off here`)**: per-machine `<button type="submit">` toggles (`Turn off here` / `Turn back on`) for desired Mixtape skills (from `ReadDesired`, plus orphaned `skills_off`/`hooks_off` entries) and hooks, persisted to `~/.config/mixtape/overrides.toml`.
- **Projects (`<secret>/projects`, `<secret>/projects/{project}/{skill}`)**: lists local checkouts under `project_roots` and edits `.agents/skills/<skill>/SKILL.md`, refusing secrets via `secret.FirstLine`, ensuring the file is clean (`repo.EnsureClean(relPath)`), and committing locally via `internal/client/projects.go` (never pushes).
- **Desktop `localui` (`desktop/internal/localui/`)**: reads allowlisted non-secret `client.toml` fields and local synced Knowledge/skills/artifacts mirrors read-only with symlink refusal; serves Home, Skills, Instructions, Memory, Hooks, MCP, Agents (incl. OpenAI Dot, Bloub/raster avatars, per-agent skills tab read-only), nested Routines (under `/settings`, with `0644` `gate.sh`), sandboxed Artifacts, and `/_desktop/this-machine`, refreshing via `/ui/events` on `EventLocalSynced` and switching to `HubOrigin` for live-only views or writes.
- The gate (`mxtp ui`): no secret, a wrong secret, or another `Host` gets a bare `404`; non-`GET`/`HEAD` requests without matching `Origin` (or `Sec-Fetch-Site: same-origin`) or a valid per-start `csrf` form token get `403`; no cookies, no CORS headers, `Referrer-Policy: no-referrer`, `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, `COOP`/`CORP: same-origin`, `Permissions-Policy`, `Cache-Control: no-store` (`no-cache` for `/static/*`), and the hub's CSP.

## How to get to it (owner's view)
- On a paired machine: `mxtp ui` (or `mxtp ui --print`).
- In Mixtape Desktop: opens read-only synced views locally via `localui` automatically and hands off to the paired Hub for edits or live-only pages.

## Journeys
- `e2e/journeys/local/machine.spec.mjs`: laptop: This machine shows the agents, what's
  outside Mixtape, the last update and the next (plus the gate, reuse and cleanup); laptop:
  an update the hub has and the laptop hasn't applied is shown from its own commits.
- `internal/client/ui/ui_test.go`, `internal/client/propose_and_cli_parity_test.go`, `internal/client/e2e_sync_test.go`: the gate, CSRF checks, `/off` POSTs, outbox/proposals, and project skill editing.
- `desktop/internal/localui/localui_test.go` and `internal/webviews/local_mode_test.go`: Desktop `localui` dual-origin isolation, SSE `/ui/events`, Agents/Dot/avatars/per-agent skills, nested Routines, retired `/subagents` 404 compat, and symlink refusal.

## Evidence
`NN-local-mixtape-this-machine.png` and `NN-local-mixtape-the-next-update-before-it-is-applied.png`
at both widths; no agent link changes while previewing; `last-update.json` written by the first
run and untouched by an idle one; `ui/address` and `mixtape-open.html` deleted after Local Mixtape stops.

## Gaps
- Browser E2E (`machine.spec.mjs`) covers only `<secret>/` and `<secret>/next`; `<secret>/bring`, `<secret>/proposals`, `<secret>/off`, and `<secret>/projects/{project}/{skill}` are covered by Go suites (`internal/client/ui/ui_test.go`, `internal/client/e2e_sync_test.go`) rather than Playwright.
- The browser opening itself (`xdg-open`, `open`) isn't driven: runs use `--print`.

## Gotchas
- Full-page screenshots draw the sticky rail (phone: the top bar with collapsible left
  drawer) where the viewport was; that is the screenshot, not the page.
