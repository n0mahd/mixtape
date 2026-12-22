# Performance

A big store (~300 skills, ~300 memory notes, 5 projects) stays quick to read, save, send
and apply.

## Routes
- `GET /`
- `GET /skills`
- `POST /skills/bulk`
- `GET /skills/tidy`
- `GET /skills/{home}/{name}`
- `GET /skills/{home}/{name}/edit`
- `POST /skills/{home}/{name}/edit`
- `GET /instructions`
- `GET /instructions/{scope}/{file}`
- `GET /memory`
- `GET /memory/confirm`
- `GET /memory/{name}`
- `GET /hooks`
- `GET /hooks/new`
- `GET /hooks/{scope}/{name}/edit`
- `GET /mcp`
- `GET /subagents`
- `GET /subagents/{name}`
- `GET /subagents/new`
- `GET /machines`
- `GET /settings`
- `POST /settings`
- `POST /send/start`
- `POST /send/finish`
- `POST /api/pair`
- `GET /api/release`
- `GET /api/source/{key}/{commit}`
- `POST /api/report`
- `GET /static/{*path}`

## Sub-features
- Time to first render (first contentful paint), load (Navigation Timing), HTML payload KB, and DOM node count across all **20** `SCREENS` (`e2e/lib/screens.mjs`, recorded to `perf.json` and checked against `e2e/perf-baseline.json` plus explicit `DEFAULT_BUDGET` / `SCREEN_BUDGETS` ceilings). Note: `big-store.spec.mjs` waits `3100 ms` (`CACHE_MS`) between screens, but because `Slices` (`internal/hubapi/snapshot.go`) is stale-while-revalidate (3 s `TTL`, 2 s `WATCH_EVERY` watcher, 60 s `Memo` for `waiting`/`unsent`), only the first read of each slice is cold and subsequent screens read from cache while refreshing asynchronously.
- `/skills` wire payload and DOM node telemetry (`numbers.skills_page`: `sent`, `html`, `nodes`, asserted against `SCREEN_BUDGETS["/skills"]` and `1.35x` `e2e/perf-baseline.json` regression bounds), interactive feel budgets (`drawerOpenMs <= 400ms`, `/skills` `liveFilterMs <= 1500ms`, `/hooks` `clientFilterMs <= 100ms`), and optimistic **All off** toggle latency (`all_off.ms < 16` soft-assert via `optimistic.js`).
- Enforced Rust hot-path budgets & caches:
  - Git subprocess fork budgets (`internal/hubapi/fork_budget.go`): `<= 18` forks for a Live placement toggle + delegated release (`TOGGLE_BUDGET = 18`), `<= 20` for an owner-signed Send (`SEND_BUDGET = 20`), plus coalesced Live release worker (`internal/hubapi/distribute.go`).
  - Cached & delta tree packs (`internal/hubapi/trees.go`, `distribute/tests/trees.rs`): `?have=<tree>` delta packs, `PackCache` (`<= 16` packs, `<= 16 MiB` total/per-pack), `MAX_CONCURRENT_PACKS = 4` (503 on saturation), `4 × 64 KiB` streaming chunks.
  - Build-time asset minification & pre-compression (`internal/webviews/`, `internal/webviews/assets_icons_test.go`, `tests/suite/wire.rs`) and hub service memory/malloc tuning (`deploy/mixtape-hub.service`: `MemoryMax=2G`, `TasksMax=512`, `MALLOC_ARENA_MAX=2`, `GLIBC_TUNABLES`, `MemoryTHP=disable`, enforced by `internal/hub/`).
- `mxtp pair` with a code from `mixtape-hub pair-code` (or `mxtp hub pair-code`), then one timed `mxtp run` that places all 300 bulk skills in `~/.claude/skills`.

## How to get to it (user POV)
Skills → a skill → Edit → Save; **Settings → I Sync & updates** (`/settings#updates`) → **Send update**. On the machine: the install command's code, then `mxtp`.

## Journeys
- `e2e/journeys/perf/big-store.spec.mjs`: `a big store stays quick to read, save, send and apply` (records all 20 screens, asserts the 12 baselined screens, records `/skills` wire/DOM size, soft-asserts optimistic `All off` `<16ms`, and asserts Save, Send, and 300-skill `mxtp run`).
- Go tests: `internal/hubapi/snapshot.go`, `internal/hubapi/fork_budget.go`, `internal/hubapi/`, `internal/webviews/assets_icons_test.go`, `internal/web/`, `internal/hub/`.

## Evidence
`target/verify/<run>/perf.json` (per project), compared with `e2e/perf-baseline.json`:
a number fails when it is over 2× its baseline and over its tightened floor (500 ms FCP,
600 ms load, 1.5 s Save, 2.5 s Send and mxtp run), or when any screen exceeds its HTML KB /
DOM node budget or interactive filter/drawer latency ceiling. Screenshots of the bulk skills
list, the save and the send; `mxtp-run.txt` holds the run's output.
First recorded numbers (desktop): pages 88–363 ms to load, Save 175 ms, Send 311 ms,
`mxtp run` 284 ms.

## Gaps
- 8 of the 20 `SCREENS` (`/memory?select=1`, `/memory/confirm`, `/hooks/new`, `/hooks/global/no-rm/edit`, `/subagents`, `/subagents/reviewer`, `/subagents/new`, `/skills/tidy`), plus `skills_page` wire/DOM size, are recorded to `perf.json` without entries in `e2e/perf-baseline.json`.
- Current performance debt in `documents/strategy.md` (periodic `git gc`/`maintenance` with `maintenance.auto=false`, per-project `remote_url` git forks on each update, uncached Subagents reads) is not directly measured by `big-store.spec.mjs`.
- One machine and one login. Timings come from a dev build on a busy shared machine, hence the wide tolerance.

## Gotchas
- `big-store.spec.mjs` uses `mxtpAsync` from `e2e/lib/screens.mjs` to capture exact execution `ms` (`machine().mxtp()` in `e2e/lib/world.mjs` is already async `spawn`).
- Run it alone with `npm run perf` (one worker, desktop): beside other workers a 300-skill page took 1.2 s against 0.2 s alone.
- Re-record with `MIXTAPE_PERF_RECORD=1` and say why in the commit.
- The journey creates `~/.claude` on the machine so Claude Code counts as installed and the skills have somewhere to go.
