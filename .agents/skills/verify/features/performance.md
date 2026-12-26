# Performance

A big store (~300 skills, ~300 memory notes, 5 projects) stays quick to read, save, send
and apply.

## Routes
- `GET /{$}` (`GET /`)
- `GET /board`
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
- `GET /agents`
- `GET /routines`
- `GET /machines`
- `GET /settings`
- `POST /settings`
- `POST /send/start`
- `POST /send/finish`
- `POST /api/pair`
- `GET /api/release`
- `GET /api/pack`
- `GET /api/source/{key}/{commit}`
- `POST /api/report`
- `GET /static/{path...}`

## Sub-features
- Time to first render (first contentful paint), load (Navigation Timing), HTML payload KB, and DOM node count across all **17** `SCREENS` (`e2e/lib/screens.mjs`, recorded to `perf.json` and checked against `e2e/perf-baseline.json` plus explicit `DEFAULT_BUDGET` / `SCREEN_BUDGETS` ceilings; 6 newer unbaselined routes live in `EXTRA_SCREENS`). `Slices` (`internal/hubapi/snapshot.go`) uses stale-while-revalidate caching (`SnapshotTTL = 3s`, adaptive `SnapshotWatchInterval = 2s` active / `SnapshotWatchIdleInterval = 30s` idle when 0 SSE subscribers, `MemoMaxAge = 60s`).
- Rendered-HTML micro-cache (`internal/web/html_cache.go`, `html_cache_test.go`): bounded LRU (`16` entries, `2 MiB`, `5s` TTL) with per-response masked CSRF sentinel replacement and live-state fingerprinting (including Agents/Dot `AgentStates`, Routines, Board, etc.), plus `wrappedHooksCache` and `boardMarkdownCache`.
- `/skills` wire payload and DOM node telemetry (`numbers.skills_page`: `sent`, `html`, `nodes`, asserted against `SCREEN_BUDGETS["/skills"]` and `1.35x` `e2e/perf-baseline.json` regression bounds), interactive feel budgets (`drawerOpenMs <= 400ms`, `/skills` `liveFilterMs <= 1500ms`, `/hooks` `clientFilterMs <= 100ms`), and optimistic **All off** toggle latency (`all_off.ms < 16` soft-assert via `optimistic.js`).
- Go hot-path caches & packaging:
  - Git subprocess fork budget constants (`internal/hubapi/fork_budget.go`): `MaxBackgroundSyncGitForks = 18` and `MaxOwnerSendGitForks = 20` (note: `ForkBudget` type is currently definition-only with no production callers yet).
  - Cached & delta tree packs (`internal/hubapi/trees.go`, `internal/hubapi/trees_test.go`): `GET /api/source/{key}/{commit}` and `GET /api/pack` with `?have=<tree>` delta packs, `PackCache` (`<= 16` packs, `<= 16 MiB` total/per-pack), `MaxConcurrentPacks = 4` (`503` on saturation), streamed via `io.Copy`.
  - Embedded static assets pre-compressed at `gzip.BestCompression` (`internal/webviews/assets.go`, `internal/webviews/assets_icons_test.go`, `internal/web/perf_speedups_test.go`, `internal/hubapi/perf_speedups_test.go`) and hub service memory/malloc tuning (`deploy/mixtape-hub.service`: `MemoryMax=2G`, `TasksMax=512`, `MALLOC_ARENA_MAX=2`, `GLIBC_TUNABLES`, `MemoryTHP=disable`).
- **Read-only live dogfood suite (`e2e/journeys/live/live.spec.mjs`)**: exercises all **14** `LIVE_SCREENS` (`e2e/lib/screens.mjs`: `/`, `/board`, `/skills`, `/skills/updates`, `/instructions`, `/memory`, `/hooks`, `/mcp`, `/mcp/activity`, `/agents`, `/artifacts`, `/cookies`, `/machines`, `/settings`) plus discovered detail pages across desktop/phone × Light/Dark, PJAX Back/Forward, and a 10s `/ui/events` SSE idle watch (waiting for initial `200` + `>= 1500ms` quiet before measuring 0 reconnects).
- `mxtp pair` with a code from `mxtp hub pair-code`, then one timed `mxtp run` that places all 300 bulk skills in `~/.claude/skills`.

## How to get to it (user POV)
Skills → a skill → Edit → Save; **Settings → I Sync & updates** (`/settings#updates`) → **Send update**. On the machine: the install command's code, then `mxtp`.

## Journeys
- `e2e/journeys/perf/big-store.spec.mjs`: `a big store stays quick to read, save, send and apply` (records and asserts all 17 baselined screens against `e2e/perf-baseline.json` plus `DEFAULT_BUDGET` / `SCREEN_BUDGETS`, asserts `/skills` wire/DOM size against `1.35x` baseline and `SCREEN_BUDGETS["/skills"]`, asserts interactive feel budgets `drawerOpenMs`/`liveFilterMs`/`clientFilterMs`, soft-asserts optimistic `All off` `<16ms`, and asserts Save, Send, and 300-skill `mxtp run`).
- `e2e/journeys/live/live.spec.mjs`: read-only live 14-route latency/HTML-KB/DOM-node/SSE-idle dogfood suite (`MIXTAPE_LIVE_URL=<hub-url>`).
- `e2e/journeys/navigation/frontend-zero-leak-idle.spec.mjs`: universal frontend zero-leak, reload-storm elimination & idle contract across Hub views (`mixtape.js`, `board.js`, `agents.js`, `this-machine.js`, `desktop/ui/app.js`).
- Go tests: `internal/hubapi/perf_speedups_test.go`, `internal/hubapi/trees_test.go`, `internal/web/perf_speedups_test.go`, `internal/web/html_cache_test.go`, `internal/webviews/assets_icons_test.go`.

## Evidence
`target/verify/<run>/perf.json` (per project), compared with `e2e/perf-baseline.json`:
a number fails when it is over 2× its baseline and over its tightened floor (500 ms FCP,
600 ms load, 1.5 s Save, 2.5 s Send and mxtp run), or when any screen exceeds its HTML KB /
DOM node budget or interactive filter/drawer latency ceiling. Screenshots of the bulk skills
list, the save and the send; `mxtp-run.txt` holds the run's output.
Current recorded desktop baseline (`e2e/perf-baseline.json`): pages 19–72 ms to load, Save 114 ms, Send 323 ms, `mxtp run` 448 ms.

## Gaps
- Current performance debt in `documents/strategy.md` (item 5: `mxtp`'s local git copies do not run periodic `git gc --prune` yet, and `?have=` delta packs are served by the hub while clients still request full trees on updates) is not directly measured by `big-store.spec.mjs`.
- `e2e/journeys/live/live.spec.mjs:4,219` comments still say "16 routes" even though `LIVE_SCREENS` is now 14 routes (Subagents retired; agent routines nested under `/agents/{slug}?tab=routines`).
- One machine and one login. Timings come from a dev build on a busy shared machine, hence the wide tolerance.

## Gotchas
- `big-store.spec.mjs` uses `mxtpAsync` from `e2e/lib/screens.mjs` to capture exact execution `ms` (`machine().mxtp()` in `e2e/lib/world.mjs` is already async `spawn`).
- Run it alone with `npm run perf` (one worker, desktop): beside other workers a 300-skill page took 1.2 s against 0.2 s alone.
- Re-record with `MIXTAPE_PERF_RECORD=1` and say why in the commit.
- The journey creates `~/.claude` on the machine so Claude Code counts as installed and the skills have somewhere to go.
