# Local Mixtape (`mxtp ui`)

The page mxtp serves for its own login on `127.0.0.1` and opens in the system browser
(`documents/local-mixtape.md`). Its routes are mxtp's, not the hub's, so they are written
here without a method in front (the hub's route check reads only `METHOD /path` spans).

## Routes
- Hub routes it uses: `GET /api/release` (the dry run of the next update), `GET /api/pending`
  (the update the owner's session built and is about to sign, read with the machine's
  token), `GET /send/check` (the owner's page that builds an update to check on a machine;
  its check page shows the same check code).
- Its own, each behind the per-start secret: `<secret>/` (This machine), `<secret>/next`
  (the dry run, loaded after the page), `<secret>/bring`, `<secret>/proposals`,
  `<secret>/proposals/hub`, `<secret>/proposals/send`, `<secret>/proposals/remove`,
  `<secret>/off`, `<secret>/projects`, `<secret>/projects/{project}/{skill}`,
  `<secret>/alive`, `<secret>/static/{*path}`.

## Sub-features
- `mxtp ui` opens the browser through a 0600 redirect file in the runtime folder (or a
  snap browser's folder there); `mxtp ui --print` prints the address instead. A second
  `mxtp ui` reuses the running one (whose locked lock file holds the address) and
  rewrites its own opening page from it. It stops after an hour without a request, or at
  once on Ctrl-C, SIGTERM or SIGHUP even with a half-sent request open, and empties the
  lock file and removes the opening page.
- What an update would change is previewed under `~/.cache/mixtape-client/preview`; Mixtape's
  own copies are only read from, pinned trees come from the hub (or the update's optional
  remote without becoming any copy's remote), and checkouts run no filter program
  (`.git/info/attributes`).
- This machine: each agent set up here with its skills from Mixtape, what is outside Mixtape
  and broken, its instructions and Mixtape's hooks, subagents and MCP servers (folders in
  the drawer); agents not set up (`T3 Code`, `Herdr`, and `ClaudeDesktop` are excluded as
  hosts/MCP-only consumers rather than harness rows); what was found here outside Mixtape
  (skills, subagents, the owner's hooks, notes); `<secret>/off` controls for built-in skills
  (`mixtape`, `dream`, and conditional `mixtape-artifacts`); the last update that changed
  something (`last-update.json`, written only by a run that changed something) with its
  summary and every change; the next update's dry run. An update the hub has and this
  machine hasn't applied is checked as mxtp checks it, its pinned trees fetched into
  `~/.cache/mixtape-client/preview` and verified against their signed tree hashes, and
  planned there; the plan is moved onto the real copies and steps that change nothing are
  dropped, so only the real changes show.
- Unpaired login: the page says only how to pair.
- The gate: no secret, a wrong secret, another `Host`, or a change from another origin (or
  with neither `Origin` nor `Sec-Fetch-Site: same-origin`) gets a bare 404 or a 403; no
  cookies, no CORS headers, `Referrer-Policy: no-referrer`, the hub's CSP.

## How to get to it (owner's view)
On a paired machine: `mxtp ui` (or the launcher entry once installed).

## Journeys
- `e2e/journeys/local/machine.spec.mjs`: laptop: This machine shows the agents, what's
  outside Mixtape, the last update and the next (plus the gate, reuse and cleanup); laptop:
  an update the hub has and the laptop hasn't applied is shown from its own commits.
- `crates/mixtape-client/tests/suite/ui.rs`: the gate through the router.

## Evidence
`NN-local-mixtape-this-machine.png` and `NN-local-mixtape-the-next-update-before-it-is-applied.png`
at both widths; no agent link changes while previewing; `last-update.json` written by the first
run and untouched by an idle one; the address file gone after Local Mixtape stops.

## Gaps
- The browser opening itself (`xdg-open`, `open`) isn't driven: runs use `--print`.
- The snap-browser fallback is unit-tested by name only.

## Gotchas
- Full-page screenshots draw the sticky rail (phone: the top bar with collapsible left
  drawer) where the viewport was; that is the screenshot, not the page.
