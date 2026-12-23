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
- `GET /api/source/{key}/{commit}` (alias: `GET /api/pack`)
- `POST /api/report`
- `GET /board` (lazy `?need=` / `?reader=` hydration + 5s HTML micro-cache)
- `GET /ui/events`
- `GET /static/{path...}`

## Sub-features
- Time to first render (first contentful paint), load (Navigation Timing), HTML payload KB, and DOM node count across all **20** `SCREENS` (`e2e/lib/screens.mjs`, recorded to `perf.json` and checked against `e2e/perf-baseline.json` plus explicit `DEFAULT_BUDGET` / `SCREEN_BUDGETS` ceilings). Note: `big-store.spec.mjs` waits `3100 ms` (`CACHE_MS`) between screens, but because `Slices` (`internal/hubapi/snapshot.go`) is stale-while-revalidate (`SnapshotTTL = 3s`, adaptive `SnapshotWatchInterval = 2s` / `SnapshotWatchIdleInterval = 30s`, 60 s `Memo` for `waiting`/`unsent`), only the first read of each slice is cold and subsequent screens read from cache while refreshing asynchronously.
- `/skills` wire payload and DOM node telemetry (`numbers.skills_page`: `sent`, `html`, `nodes`, asserted against `SCREEN_BUDGETS["/skills"]` and `1.35x` `e2e/perf-baseline.json` regression bounds), interactive feel budgets (`drawerOpenMs <= 400ms`, `/skills` `liveFilterMs <= 1500ms`, `/hooks` `clientFilterMs <= 100ms`), and optimistic **All off** toggle latency (`all_off.ms < 16` soft-assert via `optimistic.js`).
- **PJAX zero-reload navigation & prefetch (`#246`/`#248`)**: hover prefetch, idle rail warm-up, `SKIP_PREFIXES`, and `PJAX_LOADABLE_SCRIPTS` (`internal/webviews/static/mixtape.js`, `internal/webviews/assets_icons_test.go`, `e2e/journeys/navigation/pjax.spec.mjs`).
- **Server-side HTML micro-cache & `/board` lazy DOM hydration (`#248`)**: `htmlMicroCache` (16 entries / 2 MiB / 5 s TTL across 14 `serveCachedPage` routes), `wrappedHooksCache`, and 64-entry `boardMarkdownCache` (`internal/web/html_cache.go`, `internal/web/html_cache_test.go`), plus `/board` lazy card/reader hydration (`data-need-lazy="1"`, `?need=<id>`, `?reader=<key>` in `internal/web/board_cookies_machines_settings.go`, `board.html`, `board.js`, `internal/web/board_test.go`).
- **Read-only live Hub dogfood suite (`e2e/journeys/live/live.spec.mjs`)**: sweeps all **15** `LIVE_SCREENS` (`e2e/lib/screens.mjs`) + discovered detail pages across Desktop (`1440×900`) & Phone (`390×844`) × Light & Dark, verifies PJAX single-GET + Back/Forward, runs a 10 s `/ui/events` SSE idle watch, and prints latency / HTML-KB / DOM-node / `h1` telemetry.
- Go hot-path caches & service tuning:
  - Cached & delta tree packs (`internal/hubapi/trees.go`, `internal/hubapi/trees_test.go`): `?have=<tree>` delta packs, `PackCache` (`<= 16` packs, `<= 16 MiB` total/per-pack), `MaxConcurrentPacks = 4` (503 on saturation), streaming directly via `io.Copy`.
  - Lazy runtime gzip asset compression (`internal/webviews/assets.go`, `internal/webviews/assets_icons_test.go`, `internal/web/perf_speedups_test.go`, `internal/hubapi/perf_speedups_test.go`) and hub service memory/malloc tuning (`deploy/mixtape-hub.service`: `MemoryMax=2G`, `TasksMax=512`, `MALLOC_ARENA_MAX=2`, `GLIBC_TUNABLES`, `MemoryTHP=disable`).
  - Git subprocess fork budget constants (`MaxBackgroundSyncGitForks = 18`, `MaxOwnerSendGitForks = 20` in `internal/hubapi/fork_budget.go`; see Gaps).
- `mxtp pair` with a code from `mxtp hub pair-code`, then one timed `mxtp run` that places all 300 bulk skills in `~/.claude/skills`.

## How to get to it (user POV)
Skills → a skill → Edit → Save; **Settings → Sync & updates** (`/settings#updates`) → **Send update**. On the machine: the install command's code, then `mxtp`.

## Journeys
- `e2e/journeys/perf/big-store.spec.mjs`: `a big store stays quick to read, save, send and apply` (records and asserts all 20 baselined screens against `e2e/perf-baseline.json` plus `DEFAULT_BUDGET` / `SCREEN_BUDGETS`, asserts `/skills` wire/DOM size against `1.35x` baseline and `SCREEN_BUDGETS["/skills"]`, asserts interactive feel budgets `drawerOpenMs`/`liveFilterMs`/`clientFilterMs`, soft-asserts optimistic `All off` `<16ms`, and asserts Save, Send, and 300-skill `mxtp run`).
- `e2e/journeys/navigation/pjax.spec.mjs` & `e2e/journeys/board.spec.mjs`: PJAX single-GET swaps, prefetch, Back/Forward, and `/board` lazy card/reader hydration.
- `e2e/journeys/live/live.spec.mjs`: read-only live Hub latency, HTML-KB, DOM-node, PJAX, and 10 s SSE idle watch (`MIXTAPE_LIVE_URL=<hub-url>`).
- Go tests: `internal/web/html_cache_test.go`, `internal/web/perf_speedups_test.go`, `internal/web/board_test.go`, `internal/hubapi/perf_speedups_test.go`, `internal/hubapi/trees_test.go`, `internal/webviews/assets_icons_test.go`.

## Evidence
`target/verify/<run>/perf.json` (per project), compared with `e2e/perf-baseline.json`:
a number fails when it is over 2× its baseline and over its tightened floor (500 ms FCP,
600 ms load, 1.5 s Save, 2.5 s Send and mxtp run), or when any screen exceeds its HTML KB /
DOM node budget or interactive filter/drawer latency ceiling. Screenshots of the bulk skills
list, the save and the send; `mxtp-run.txt` holds the run's output.
Current Go baseline (`e2e/perf-baseline.json`, desktop): pages 18–72 ms to load, Save 114 ms, Send 323 ms,
`mxtp run` 448 ms, `skills_page` 599 KB / 7190 nodes / 26.5 KB wire, `all_off` 4.1 ms.

## Gaps
- `ForkBudget` (`internal/hubapi/fork_budget.go`) is defined (`MaxBackgroundSyncGitForks = 18`, `MaxOwnerSendGitForks = 20`) but not yet wired into any Go test or handler.
- `scripts/check.sh` and `scripts/check-go.sh` do not run Playwright perf/PJAX gates (`npm run perf` runs manually or via manual `.github/workflows/nightly.yml`).
- Current performance debt in `documents/strategy.md` (periodic `git gc --prune` on client copies; clients not yet requesting `?have=` delta packs) is not directly measured by `big-store.spec.mjs`.
- One machine and one login. Timings come from a dev build on a busy shared machine, hence the wide tolerance.

## Gotchas
- `big-store.spec.mjs` uses `mxtpAsync` from `e2e/lib/screens.mjs` to capture exact execution `ms` (`machine().mxtp()` in `e2e/lib/world.mjs` is already async `spawn`).
- Run it alone with `npm run perf` (one worker, desktop): beside other workers a 300-skill page took 1.2 s against 0.2 s alone.
- Re-record with `MIXTAPE_PERF_RECORD=1` and say why in the commit.
- The journey creates `~/.claude` on the machine so Claude Code counts as installed and the skills have somewhere to go.
