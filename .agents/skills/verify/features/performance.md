# Performance

A big store (~300 skills, ~300 memory notes, 5 projects) stays quick to read, save, send
and apply.

## Routes
- `GET /`
- `GET /skills`
- `POST /skills/bulk`
- `GET /skills/tidy`
- `GET /skills/{home}/{name}`
- `GET /skills/{home}/{name}/drawer`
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
- `GET /machines/list`
- `GET /settings`
- `POST /settings`
- `POST /send/start`
- `POST /send/finish`
- `POST /api/pair`
- `GET /api/release`
- `GET /api/source/{key}/{commit}`
- `POST /api/report`
- `GET /static/{*path}`
- `GET /sw.js`

## Sub-features
- Time to first render (first contentful paint) and load (Navigation Timing; `ttfb` is also recorded in `perf.json`, while soft-asserts check `fcp` and `load`) across all **20** `SCREENS` (`e2e/lib/screens.mjs`, recorded to `perf.json`; **12** are asserted against `e2e/perf-baseline.json`, while the 8 newer screens are recorded without a baseline entry yet). Note: `big-store.spec.mjs` waits `3100 ms` (`CACHE_MS`) between screens, but because `Slices` (`crates/mixtape-web/src/snapshot.rs`) is stale-while-revalidate (3 s `TTL`, 2 s `WATCH_EVERY` watcher, 60 s `Memo` for `waiting`/`unsent`), only the first read of each slice is cold and subsequent screens read from cache while refreshing asynchronously.
- Light-page catalog-isolation invariant (`crates/mixtape-web/src/snapshot.rs` `snapshot::tests::the_light_pages_never_read_the_catalog`): `/settings` (including **Settings → Dreaming** at `edit/settings.rs` loading harness facts via `s.machine_facts()`, never `s.snapshot()`), `/machines`, and `/machines/list` never trigger a full catalog read.
- `/skills` wire payload and DOM node telemetry (`numbers.skills_page`: `sent`, `html`, `nodes`, recorded to `perf.json` without a baseline assertion; lazy drawers keep collapsed rows light) plus optimistic **All off** toggle latency (`all_off.ms < 16` soft-assert via `optimistic.js`).
- Enforced Rust hot-path budgets & caches:
  - Git subprocess fork budgets (`crates/mixtape-web/src/fork_budget.rs`): `<= 18` forks for a Live placement toggle + delegated release (`TOGGLE_BUDGET = 18`), `<= 20` for an owner-signed Send (`SEND_BUDGET = 20`), plus coalesced Live release worker (`crates/mixtape-web/src/distribute/worker.rs`).
  - Cached & delta tree packs (`crates/mixtape-web/src/trees.rs`, `distribute/tests/trees.rs`): `?have=<tree>` delta packs, `PackCache` (`<= 16` packs, `<= 16 MiB` total/per-pack), `MAX_CONCURRENT_PACKS = 4` (503 on saturation), `4 × 64 KiB` streaming chunks.
  - Build-time asset minification, HTTP caching & BREACH-gated compression (`crates/mixtape-web/build.rs`, `crates/mixtape-web/src/assets.rs` serving `/static/<8-hex>/<name>` as `public, max-age=31536000, immutable` + `ETag` and `/static/<name>`/`/sw.js` as `no-cache`, `crates/mixtape-web/src/lib.rs` `Cache-Control: no-store` on dynamic responses, `crates/mixtape-web/src/compress.rs` gzip-only `MIN_SIZE = 1024` gated on `Sec-Fetch-Site: same-origin | none`, `crates/mixtape-web/src/fragments.rs` POST fragment settles, `crates/mixtape-fs/src/read_cache.rs` bounded `ReadCache` `MAX_SCANS=16_384`/`MAX_FILES=16_384`/`MAX_TREES=4_096`/`MAX_WATCHED=50_000`) and hub runtime/memory tuning (`crates/mixtape-hub/src/lib.rs` `.worker_threads(4)`, `deploy/mixtape-hub.service`: `MemoryMax=2G`, `TasksMax=512`, glibc-only `MALLOC_ARENA_MAX=2` & `GLIBC_TUNABLES` ignored on static musl builds, `MemoryTHP=disable` requiring systemd >= 260, enforced by `crates/mixtape-hub/tests/suite/service_unit.rs`).
- `mxtp pair` with a code from `mixtape-hub pair-code` (or `mxtp hub pair-code`), then one timed `mxtp run` that places all 300 bulk skills in `~/.claude/skills`.

## How to get to it (user POV)
Skills → a skill → Edit → Save; **Settings → I Sync & updates** (`/settings#updates`) → **Send update**. On the machine: the install command's code, then `mxtp run`. After deploy on the hub host: inspect live RSS (`ps -o rss= -p "$(systemctl --user show -p MainPID --value mixtape-hub)"`), `systemctl --user show mixtape-hub -p MemoryCurrent -p MemoryPeak`, and `systemctl --user cat mixtape-hub`.

## Journeys
- `e2e/journeys/perf/big-store.spec.mjs`: `a big store stays quick to read, save, send and apply` (records all 20 screens, asserts the 12 baselined screens, records `/skills` wire/DOM size, soft-asserts optimistic `All off` `<16ms`, and asserts Save, Send, and 300-skill `mxtp run`).
- Rust tests: `crates/mixtape-web/src/{snapshot,fork_budget,assets,compress,fragments}.rs`, `crates/mixtape-web/src/distribute/{worker.rs,tests/trees.rs}`, `crates/mixtape-web/tests/suite/{minify,wire}.rs`, `crates/mixtape-fs/{src/read_cache.rs,tests/suite/store.rs}`, and `crates/mixtape-hub/tests/suite/service_unit.rs`.

## Evidence
`target/verify/<run>/perf.json` (per project), compared with `e2e/perf-baseline.json`:
a number fails only when it is over 2× its baseline and over a floor (1 s for page
timings, 2 s Save, 3 s Send and mxtp run). Screenshots of the bulk skills list, the
save and the send; `mxtp-run.txt` holds the run's output.
First recorded numbers (desktop): pages 88–363 ms to load, Save 175 ms, Send 311 ms,
`mxtp run` 284 ms.

## Gaps
- 8 of the 20 `SCREENS` (`/memory?select=1`, `/memory/confirm?f=…`, `/hooks/new`, `/hooks/global/no-rm/edit`, `/subagents` — measured in default Off state, `/subagents/reviewer`, `/subagents/new`, `/skills/tidy`), plus `skills_page` wire/DOM size and `all_off` (hardcoded `< 16 ms` soft-assert), are recorded to `perf.json` without entries in `e2e/perf-baseline.json`, and newer top-level screens (`/board`, `/proposals`, `/cookies`, `/artifacts`, `/skills/updates`, `/mcp/activity`) are not yet in `SCREENS`.
- Current performance debt in `documents/strategy.md` (periodic `git gc`/`maintenance` with `maintenance.auto=false`, per-project `remote_url` git forks on each update, uncached Subagents reads, untested hub RSS, and `mxtp daemon` 3-git idle passes / `?have=` second fetch) is not directly measured by `big-store.spec.mjs`.
- One machine and one login. Timings come from a dev build on a busy shared machine, hence the wide tolerance.

## Gotchas
- `big-store.spec.mjs` uses `mxtpAsync` from `e2e/lib/screens.mjs` to capture exact execution `ms` (`machine().mxtp()` in `e2e/lib/world.mjs` is already async `spawn`) and sets `test.use({ sync: false })` so `offers_send` is true and **Send update** renders on `/settings`.
- Run it alone (`cd e2e && npm run perf`, or `npm --prefix e2e run perf` from the repo root — one worker, desktop): beside other workers a 300-skill page took 1.2 s against 0.2 s alone. `e2e/perf-baseline.json` also carries a `"phone"` baseline, which requires running `--project phone` explicitly from `e2e/` (`cd e2e && MIXTAPE_VERIFY_PERF=1 MIXTAPE_VERIFY_WORKERS=1 npx playwright test --project phone`).
- Re-record with `MIXTAPE_PERF_RECORD=1` and say why in the commit (note `MIXTAPE_PERF_RECORD=1 npm run perf` only re-records `"desktop"`; run with `--project phone` separately to update `"phone"`).
- The journey creates `~/.claude` on the machine so Claude Code counts as installed and the skills have somewhere to go.
