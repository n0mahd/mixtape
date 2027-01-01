# Performance

A big store (~300 skills, ~300 memory notes, 5 projects) stays quick to read, save, send
and apply.

## Routes
- `GET /`
- `GET /skills`
- `GET /skills/{home}/{name}/drawer`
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
- `GET /machines`
- `GET /settings`
- `POST /settings`
- `POST /send/start`
- `POST /send/finish`
- `POST /api/pair`
- `GET /api/release`
- `GET /api/source/{key}/{commit}`
- `GET /api/pack`
- `GET /ui/events`
- `POST /api/report`
- `GET /static/{path...}`

## Sub-features
- Time to first render (first contentful paint), load (Navigation Timing), HTML payload KB, and DOM node count across all **17** `SCREENS` (`e2e/lib/screens.mjs`, recorded to `perf.json` and checked against `e2e/perf-baseline.json` plus explicit `DEFAULT_BUDGET` / `SCREEN_BUDGETS` ceilings). Note: `big-store.spec.mjs` waits `3100 ms` (`CACHE_MS`) between screens, and because `Slices` (`internal/hubapi/snapshot.go`) is stale-while-revalidate (`SnapshotTTL = 3s`, adaptive watcher `SnapshotWatchInterval = 2s` with active SSE clients / `SnapshotWatchIdleInterval = 30s` when idle, `MemoMaxAge = 60s`), only the first read of each slice is cold and subsequent screens read from cache while refreshing asynchronously.
- `/skills` wire payload and DOM node telemetry (`numbers.skills_page`: `sent`, `html`, `nodes`, asserted against `SCREEN_BUDGETS["/skills"]` and `1.35x` `e2e/perf-baseline.json` regression bounds), interactive feel budgets (`drawerOpenMs <= 400ms`, `/skills` `liveFilterMs <= 1500ms`, `/hooks` `clientFilterMs <= 100ms`), and optimistic **All off** toggle latency (`all_off.ms < 16` soft-assert via `optimistic.js`).
- **Frontend zero-leak & reload-storm elimination (`internal/webviews/static/mixtape.js`):** single shared `MutationObserver` for `<html data-saving>`, `mixtape:window-idle` & `visibilitychange` pause 10s `[data-poll]` intervals, close `/ui/events` SSE, stop update polls, and clear the PJAX prefetch cache (`PREFETCH_MAX = 4`, `PREFETCH_TTL_MS = 45000`); `/ui/events` defers initial connect by `1000 ms`, ignores initial/stale/restarted `gen < currentGen`, patches `topic === "board"` in place, and enforces `1500 ms` (`2500 ms` flash) post-load settle windows.
- **Read-only live dogfood sweep & SSE idle watch (`e2e/journeys/live/live.spec.mjs`):** aborts all non-GET/HEAD requests, sweeps all 14 `LIVE_SCREENS` + discovered detail pages across Desktop (`1440×900`) & Phone (`390×844`) × Light/Dark, checks PJAX nav + Back/Forward (zero double-fetches), and runs a 10s `/ui/events` SSE idle watch asserting `0` reconnects and `0` main-frame reloads.
- **Pure-Go Gio Desktop RAM & Wayland ANR budgets (`desktop/`):** daemon (`CGO_ENABLED=0`, `SetGCPercent(20)`, `SetMemoryLimit(12 MiB)`, `bench_linux_test.go` enforces `<= 22 MiB` idle RSS and zero WebKit/GTK3/Gio linkage), disposable UI child (`SetGCPercent(15)`, `SetMemoryLimit(20 MiB)`, exits `0` on window close; `d.cache.Release()`, debounced `FreeOSMemory`, `trimMetalDrawables()` capping `CAMetalLayer.maximumDrawableCount = 2` on macOS, `path_cache.go` capped at `128`, async `refreshSystemThemeAsync()` preventing Wayland/DBus ANR; `render_test.go` enforces 200-frame `HeapAlloc` delta `<= 4 MiB`, `HeapInuse < 48 MiB`, Linux app+Gio PSS `< 100 MiB`).
- **Hub hot-path budgets & caches:**
  - Git subprocess fork budget constants (`internal/hubapi/fork_budget.go`: `MaxBackgroundSyncGitForks = 18`, `MaxOwnerSendGitForks = 20`) plus coalesced `SyncWorker` (`internal/hubapi/distribute.go`).
  - Cached & delta tree packs (`internal/hubapi/trees.go`, `internal/hubapi/trees_test.go`): `?have=<tree>` delta packs, `PackCache` (`<= 16` packs, `<= 16 MiB` total/per-pack), `MaxConcurrentPacks = 4` (503 on saturation), `io.Copy` streaming for oversized packs.
  - Init-time `gzip.BestCompression` asset pre-compression (`internal/webviews/assets.go`, `internal/webviews/assets_icons_test.go`, `internal/web/perf_speedups_test.go`, `internal/hubapi/perf_speedups_test.go`) and hub systemd unit memory/malloc tuning (`deploy/mixtape-hub.service`: `MemoryMax=2G`, `TasksMax=512`, `MALLOC_ARENA_MAX=2`, `GLIBC_TUNABLES`, `MemoryTHP=disable`).
- `mxtp pair` with a code from `mxtp hub pair-code`, then one timed `mxtp run` that places all 300 bulk skills in `~/.claude/skills`.

## How to get to it (user POV)
Skills → a skill → Edit → Save; **Settings → Sync & updates** (`/settings#updates`) → **Send update**. On the machine: the install command's code, then `mxtp`.

## Journeys
- `e2e/journeys/perf/big-store.spec.mjs`: `a big store stays quick to read, save, send and apply` (records and asserts all 17 baselined screens against `e2e/perf-baseline.json` plus `DEFAULT_BUDGET` / `SCREEN_BUDGETS`, asserts `/skills` wire/DOM size against `1.35x` baseline and `SCREEN_BUDGETS["/skills"]`, asserts interactive feel budgets `drawerOpenMs`/`liveFilterMs`/`clientFilterMs`, soft-asserts optimistic `All off` `<16ms`, and asserts Save, Send, and 300-skill `mxtp run`).
- `e2e/journeys/live/live.spec.mjs`: read-only live hub sweep across `LIVE_SCREENS` (14 routes) + discovered detail pages, PJAX zero-double-fetch check, and 10s `/ui/events` SSE idle watch.
- `e2e/journeys/navigation/frontend-zero-leak-idle.spec.mjs`: `mixtape:window-idle` / visibility pause, SSE idle hygiene, and zero-leak checks.
- Go tests: `internal/hubapi/{trees,perf_speedups}_test.go`, `internal/web/perf_speedups_test.go`, `internal/webviews/assets_icons_test.go`, `desktop/cmd/mixtape-desktop/bench_linux_test.go`, and `desktop/internal/nativeui/render_test.go`.

## Evidence
`target/verify/<run>/perf.json` (per project), compared with `e2e/perf-baseline.json`:
a number fails when it is over 2× its baseline and over its tightened floor (500 ms FCP,
600 ms load, 1.5 s Save, 2.5 s Send and mxtp run), or when any screen exceeds its HTML KB /
DOM node budget or interactive filter/drawer latency ceiling. Screenshots of the bulk skills
list, the save and the send; `mxtp-run.txt` holds the run's output.
Current baseline (`e2e/perf-baseline.json`, desktop): pages 19–72 ms to load, Save 114 ms, Send 323 ms,
`mxtp run` 448 ms, optimistic `All off` 4.1 ms.

## Gaps
- Current performance debt in `documents/strategy.md` (periodic `git gc --prune` on client copies; clients requesting full trees instead of `?have=` deltas) is not directly measured by `big-store.spec.mjs`.
- `ForkBudget` (`internal/hubapi/fork_budget.go`) constants are currently unused in tests (no active Go test enforces git fork counts).
- One machine and one login. Timings come from a dev build on a busy shared machine, hence the wide tolerance.

## Gotchas
- `big-store.spec.mjs` uses `mxtpAsync` from `e2e/lib/screens.mjs` to capture exact execution `ms` (`machine().mxtp()` in `e2e/lib/world.mjs` is already async `spawn`).
- Run it alone with `cd e2e && npm run perf` (one worker, desktop): beside other workers a 300-skill page took 1.2 s against 0.2 s alone.
- Re-record with `MIXTAPE_PERF_RECORD=1` and say why in the commit.
- The journey creates `~/.claude` on the machine so Claude Code counts as installed and the skills have somewhere to go.
