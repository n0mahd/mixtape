# Local Mixtape (`mxtp ui`)

The page mxtp serves for its own login on `127.0.0.1` and opens in the system browser
(`documents/local-mixtape.md`). Its routes are mxtp's, not the hub's, so they are written
here without a method in front (the hub's route check reads only `METHOD /path` spans).

## Routes
- Hub routes it uses: `GET /api/release` (dry run of the next update), `GET /api/source/{key}/{commit}` (fetching pinned trees into the preview cache), `POST /api/proposals` and `GET /api/proposals` (sending and checking queued proposals). *(Hub-side `GET /api/pending` and `GET /send/check` exist in `send.md`, but client-side Local Mixtape wiring for them is still planned.)*
- Its own, each behind the per-start secret: `<secret>/` (This machine), `<secret>/next`
  (the dry run, loaded after the page), `<secret>/bring`, `<secret>/proposals`,
  `<secret>/proposals/hub`, `<secret>/proposals/send`, `<secret>/proposals/remove`,
  `<secret>/off`, `<secret>/projects`, `<secret>/projects/{project}/{skill}`,
  `<secret>/alive`, `<secret>/static/{path...}`.

## Sub-features
- `mxtp ui` opens the browser through a 0600 redirect file (`mixtape-open.html`) in `$XDG_RUNTIME_DIR` on non-darwin when set/absolute (falling back to `~/.local/state/mixtape-client/ui/mixtape-open.html` on macOS or when `XDG_RUNTIME_DIR` is unset); `mxtp ui --print` prints the address instead. Startup takes an exclusive flock on `ui/lock` and writes the URL to a separate `0600` `ui/address` file. A second `mxtp ui` detects the held flock, reads `ui/address`, rewrites `mixtape-open.html`, and reuses the running server. It stops after 1h idle (`IdleShutdownDuration`), or on `SIGINT`/`SIGTERM` (2s graceful shutdown), removing `ui/address` and `mixtape-open.html` while leaving `ui/lock` alone.
- What an update would change is previewed under `~/.cache/mixtape-client/preview`; Mixtape's own copies are only read from, pinned trees come from the hub (or the update's optional remote without becoming any copy's remote), and checkouts run no filter program (`.git/info/attributes`).
- **This machine (`<secret>/` + lazy `<secret>/next`)**: each present non-host agent (`T3 Code`, `Herdr`, and `Claude Desktop` are excluded via `Kind.IsHost()`; agents not set up are skipped) with its skills from Mixtape, what is outside Mixtape and broken, its instructions, and its existing skill directories (`Dirs` in the drawer); what was found here outside Mixtape (`Skill`, `Hook`, `Instruction`, `Memory` — all importable via `BuildProposalForKey` on `<secret>/bring` — plus `MCP server`, always blocked with hub MCP page guidance); the last update that changed something (`last-update.json`) with its summary and every change; and the next update's dry run (`data-load` from `<secret>/next`, checking signed tree hashes in `~/.cache/mixtape-client/preview` and rebasing onto real copies).
- **Proposals (`<secret>/proposals` + lazy `<secret>/proposals/hub`)**: lists queued proposals in `~/.local/state/mixtape-client/outbox/` with **Send now** (`<secret>/proposals/send` → `POST /api/proposals`; refused proposals are immediately removed from `outbox/` and shown once in the error response) and **Remove** (`<secret>/proposals/remove`), plus hub-side proposal statuses (`GET /api/proposals`).
- **Turned off here (`<secret>/off`)**: per-machine plain `<button type="submit">` controls (`Turn off here` / `Turn back on`) for desired Mixtape skills (plus orphaned entries) and hooks, persisted to `~/.config/mixtape/overrides.toml`.
- **Projects (`<secret>/projects`, `<secret>/projects/{project}/{skill}`)**: lists local checkouts under `project_roots` (scanning both `.agents/skills` and `.claude/skills`, deduplicating by name with `.agents/skills` first) and edits the discovered `SKILL.md` (`EnsureClean`, `secret.FirstLine`, `safefs.WriteAtomicPath`, `repo.CommitFile`; never pushes).
- Unpaired login: renders the normal `This machine` page while the lazy `<secret>/next` fragment reports `"This login isn't paired with a hub."`.
- The gate: no secret, a wrong secret, or another `Host` gets a bare `404`; non-`GET`/`HEAD` requests without matching `Origin` (or `Sec-Fetch-Site: same-origin`) or a valid per-start `csrf` form token get `403`; no cookies, no CORS headers, `Referrer-Policy: no-referrer`, `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, `COOP`/`CORP: same-origin`, `Permissions-Policy`, `Cache-Control: no-store` (`no-cache` for `/static/*`), and strict CSP (`ui.CSPHeader`; embedded assets live at `static/local.css`, `static/local.js`, `static/favicon.png`).

## How to get to it (owner's view)
On a paired machine: `mxtp ui` (or the launcher entry once installed).

## Journeys
- `e2e/journeys/local/machine.spec.mjs`: laptop: This machine shows the agents, what's
  outside Mixtape, the last update and the next (plus the gate, reuse and cleanup); laptop:
  an update the hub has and the laptop hasn't applied is shown from its own commits.
- `internal/client/ui/ui_test.go` (HTTP routing, gate, CSRF, headers with `fakeBackend`) & `internal/client/ui_backend_test.go` (`MachineView` and `BuildProposalForKey` outside-item coverage).

## Evidence
`NN-local-mixtape-this-machine.png` and `NN-local-mixtape-the-next-update-before-it-is-applied.png`
at both widths; no agent link changes while previewing; `last-update.json` written by the first
run and untouched by an idle one; `mixtape-open.html` deleted and `ui/lock` empty after Local Mixtape stops (`ui/address` is also removed on clean shutdown).

## Gaps
- Browser E2E (`machine.spec.mjs`) covers only `<secret>/` and `<secret>/next`; `<secret>/bring`, `<secret>/proposals`, `<secret>/off`, and `<secret>/projects/{project}/{skill}` are covered by Go unit tests (`internal/client/ui/ui_test.go` with `fakeBackend`, `internal/client/ui_backend_test.go`) rather than Playwright.
- The browser opening itself (`xdg-open`, `open`) isn't driven: runs use `--print`.

## Gotchas
- Local Mixtape's shell (`internal/client/ui/assets.go`) collapses `.shell` to a single column with `.rail` on top at `<= 720px` (unlike the Hub, `.rail` is neither sticky nor a collapsible mobile drawer).
