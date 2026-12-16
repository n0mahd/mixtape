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
  `<secret>/alive`, `<secret>/static/{*path}`.

## Sub-features
- `mxtp ui` opens the browser through a 0600 redirect file (`mixtape-open.html`) in `$XDG_RUNTIME_DIR` (or `$XDG_RUNTIME_DIR/snap.<browser>` for snap browsers on Linux; falls back to `~/.local/state/mixtape-client/ui/mixtape-open.html` on macOS or when `XDG_RUNTIME_DIR` is unset or non-absolute, and prints the URL if `xdg-open`/`open` fails); `mxtp ui --print` prints `"Local Mixtape is at http://127.0.0.1:<port>/<secret>/"` instead of launching the browser (still writing `mixtape-open.html` and removing it on stop). A second `mxtp ui` reuses the running one (whose locked lock file holds the address) and rewrites its own opening page from it. It stops after an hour without a request, or at once on Ctrl-C, SIGTERM or SIGHUP even with a half-sent request open, truncating `ui/lock` to empty and deleting `mixtape-open.html`.
- What an update would change is previewed under `~/.cache/mixtape-client/preview`; Mixtape's own copies are only read from, pinned trees come from the hub (or the update's optional remote without becoming any copy's remote), and checkouts run no filter program (`.git/info/attributes`).
- **This machine (`<secret>/` + lazy `<secret>/next`)**: each agent set up here with its skills from Mixtape, what is outside Mixtape and broken, its instructions and Mixtape's hooks, subagents and MCP servers (folders in the drawer); agents not set up (`T3 Code`, `Herdr`, and `Claude Desktop` are excluded as hosts/MCP-only consumers rather than harness rows); what was found here outside Mixtape (`Skill` filtered to `actionable()` only — blocked skills are omitted rather than shown with a reason — plus `Subagent`, `Command`, owner `Hook`, `Notes` with **Import** buttons posting to `<secret>/bring` for actionable unblocked items and inline block reasons for blocked Subagents/Commands/Hooks/Notes); the last update that changed something (`last-update.json`, written only by a run that changed something) with its summary and every change; and the next update's dry run (`data-load` from `<secret>/next`, checking signed tree hashes in `~/.cache/mixtape-client/preview` and rebasing onto real copies).
- **Proposals (`<secret>/proposals` + lazy `<secret>/proposals/hub`)**: lists queued/refused proposals in `~/.local/state/mixtape-client/outbox/` with **Send now** (`<secret>/proposals/send` → `POST /api/proposals`) and **Remove from this machine** (`<secret>/proposals/remove`), plus hub-side proposal statuses (`GET /api/proposals`).
- **Off here (`<secret>/off`, heading `On this machine`)**: per-machine `role="switch"` toggles for every desired Mixtape skill (including built-ins `mixtape`, `dream`, conditional `mixtape-artifacts`, plus orphaned `skills_off` entries) and every Mixtape hook (including conditional `mixtape-artifacts`), persisted to `~/.config/mixtape/overrides.toml`.
- **Projects (`<secret>/projects`, `<secret>/projects/{project}/{skill}`)**: lists local checkouts under `project_roots` and edits `.agents/skills/<skill>/SKILL.md`, committing directly to `main` via `mixtape_fs::change` as long as that skill file has no uncommitted changes (unrelated dirty files in the checkout stay untouched; checks base content hash; never pushes).
- Unpaired login: `<secret>/` says only how to pair (while still rendering the nav rail; `<secret>/off` still lists built-ins `mixtape`/`dream`, `<secret>/proposals/hub` reports `"This login isn't paired with a hub."`, and `<secret>/projects` renders `"No project checkouts with agent files under ."`).
- The gate: no secret, a wrong secret, or another `Host` gets a bare `404`; non-`GET`/`HEAD` requests without matching `Origin` (or `Sec-Fetch-Site: same-origin` when `Origin` is absent; a mismatched `Origin` is always `403`) or a valid per-start `csrf` form token get `403`; no cookies, no CORS headers, `Referrer-Policy: no-referrer`, `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, `COOP`/`CORP: same-origin`, `Permissions-Policy`, `Cache-Control: no-store` (`no-cache` for `/static/*`), and the hub's CSP (minus `manifest-src 'self'`, since Local Mixtape has no web manifest).

## How to get to it (owner's view)
On a paired machine: `mxtp ui` (or `mxtp ui --print`). *(Desktop launchers installed by `site/public/install.sh` launch `mixtape-desktop`, not `mxtp ui`.)*

## Journeys
- `e2e/journeys/local/machine.spec.mjs`: laptop: This machine shows the agents, what's
  outside Mixtape, the last update and the next (plus the gate, reuse and cleanup); laptop:
  an update the hub has and the laptop hasn't applied is shown from its own commits.
- `crates/mixtape-client/tests/suite/ui.rs`: the gate, CSRF checks (on `bring`, `off`, `proposals/send`, `proposals/remove`), and `/off` switch POSTs through the router; `tests/suite/bring.rs`, `tests/suite/overrides.rs`, and `tests/suite/project_edit.rs` cover outbox/proposals, overrides, and project skill editing.

## Evidence
`NN-local-mixtape-this-machine.png`, `NN-local-mixtape-the-next-update-before-it-is-applied.png`, and the `1280-px` / `390-px` `reviewShot` captures at both widths; no agent link changes while previewing; `last-update.json` written by the first
run and untouched by an idle one; `ui/lock` truncated to empty and `mixtape-open.html` deleted after Local Mixtape stops.

## Gaps
- Browser E2E (`machine.spec.mjs`) covers only `<secret>/` and `<secret>/next`; `crates/mixtape-client/tests/suite/ui.rs` covers router gate/CSRF checks and `POST <secret>/off` (omitting CSRF on `POST <secret>/projects/{project}/{skill}` and happy-path `POST <secret>/bring`), while `bring.rs`, `overrides.rs`, and `project_edit.rs` test the underlying outbox/overrides/project-edit modules directly rather than HTTP GET/POST handlers for `/proposals`, `GET <secret>/off`, and `/projects*`.
- The browser opening itself (`xdg-open`, `open`) isn't driven: runs use `--print`.
- The snap-browser fallback is unit-tested by name only.

## Gotchas
- Full-page screenshots draw the sticky rail (phone: the top bar with collapsible left
  drawer) where the viewport was; that is the screenshot, not the page.
