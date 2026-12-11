# Performance

A big store (~300 skills, ~300 memory notes, 5 projects) stays quick to read, save, send
and apply.

## Routes
- `GET /`
- `GET /skills`
- `GET /skills/{home}/{name}`
- `GET /skills/{home}/{name}/edit`
- `POST /skills/{home}/{name}/edit`
- `GET /instructions`
- `GET /instructions/{scope}/{file}`
- `GET /memory`
- `GET /memory/{name}`
- `GET /hooks`
- `GET /mcp`
- `GET /machines`
- `GET /settings`
- `POST /settings`
- `POST /send/start`
- `POST /send/finish`
- `POST /api/pair`
- `GET /api/release`
- `POST /api/report`
- `GET /static/{*path}`

## Sub-features
- Time to first render (first contentful paint) and load (Navigation Timing) across the 12
  perf-baselined core screens (subset of the 20 visual/axe screens), read cold (after the
  3 s store cache expires; note stale-while-revalidate nuance where the sliced snapshot
  cache serves stale briefly while refreshing in the background after 3 s or when the 2 s
  watcher detects an outside change).
- `/skills` wire payload and DOM node budget (lazy drawers keep collapsed rows light) plus
  optimistic **All off** toggle latency (`<16ms` immediate visual flip via `optimistic.js`).
- Save → commit, then Send (start → finish), plus Rust snapshot cache (`crates/mixtape-web/src/snapshot.rs`),
  build-time asset minify/compression (`crates/mixtape-web/build/minify.rs`), and fork
  budget (`crates/mixtape-web/src/fork_budget.rs`) tests.
- `mxtp pair` with a code from `mxtp hub pair-code`, then one timed `mxtp run` that
  places all 300 bulk skills in `~/.claude/skills`.

## How to get to it (user POV)
Skills → a skill → Edit → Save; front page → Send. On the machine: the install command's code, then `mxtp`.

## Journeys
- `e2e/journeys/perf/big-store.spec.mjs`: `a big store stays quick to read, save, send and apply` (measures the 12 core screens, `/skills` wire/DOM size, optimistic `All off` `<16ms`, Save, Send, and 300-skill `mxtp run`).
- Rust tests: `crates/mixtape-web/src/snapshot.rs`, `crates/mixtape-web/src/fork_budget.rs`, `crates/mixtape-web/build/minify.rs`, `crates/mixtape-web/tests/suite/wire.rs`.

## Evidence
`target/verify/<run>/perf.json` (per project), compared with `e2e/perf-baseline.json`:
a number fails only when it is over 2× its baseline and over a floor (1 s for page
timings, 2 s Save, 3 s Send and mxtp run). Screenshots of the bulk skills list, the
save and the send; `mxtp-run.txt` holds the run's output.
First recorded numbers (desktop): pages 88–363 ms to load, Save 175 ms, Send 311 ms,
`mxtp run` 284 ms.

## Gaps
- The Debt register's "batched git status" item isn't visible: Save checks `git status`
  only for the paths it touches, and the UI has no bulk change that touches hundreds of
  paths. It would show only in a bulk edit, which doesn't exist yet.
- One machine and one login. Timings come from a dev build on a busy shared machine,
  hence the wide tolerance.

## Gotchas
- `machine().mxtp()` used execFileSync, which blocked this process's event loop and with
  it the world's proxy, so `pair` and `run` fail with "error sending request". Use
  `mxtpAsync` from `e2e/lib/screens.mjs`.
- Run it alone with `npm run perf` (one worker, desktop): beside other workers a 300-skill page took 1.2 s against 0.2 s alone.
- Re-record with `MIXTAPE_PERF_RECORD=1` and say why in the commit.
- The journey creates `~/.claude` on the machine so Claude Code counts as installed and the skills have somewhere to go.
