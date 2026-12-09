---
name: verify
description: Verify Mixtape end to end across its web hub, mxtp CLI/client, MCP gateway, synced harness files, and visual/security boundaries. Provides an executable control-mixtape harness (launch, doctor, browser, hub-cli, pair, mxtp, git, cleanup) plus the Playwright E2E, VM, and Rust model suites, with a route-checked feature map. Use after any change to Mixtape before saying it works, when asked to verify, test end to end, QA, check visually, reproduce a bug, or keep the verification map current.
---

# Verify Mixtape

Proof that Mixtape works is what the owner sees in the browser and what lands on their machines — not green unit tests alone. This skill drives the real single `mxtp` binary (`mxtp hub` + `mxtp` client), real Chromium with a CDP virtual WebAuthn passkey, real git repos and bare remotes, and real installed harness binaries inside a disposable sandbox, and preserves proof artifacts across teardown.

- **Control CLI:** `.agents/skills/verify/bin/control-mixtape` (interactive launch/doctor/drive/cleanup for cold mid-task verification)
- **Automated suite:** `e2e/` (Playwright journeys at desktop `1366×900` and phone `Pixel 7` widths)
- **Feature map:** `.agents/skills/verify/features/README.md` (every hub route is enforced by `cargo test -p mixtape-web --test main feature_map`)
- **Evidence:** `target/verify/<run-id>/evidence/` (interactive runs) and `target/verify/<timestamp>/` (`target/verify/latest` for Playwright runs)

## Surfaces & isolation

- **Primary surfaces:**
  1. **Hub web UI** (`mxtp hub` on a Unix socket behind a localhost Tailscale-identity proxy)
  2. **`mxtp` CLI & client sync** (`mxtp pair`, `mxtp run`, `mxtp status`, `mxtp mcp-proxy`, `mxtp hub …`)
  3. **MCP gateway** (`/gateway/{server}`, `/gateway/mixtape`, `/gateway/all`)
- **Secondary surfaces:** Local Mixtape (`mxtp ui`), Desktop app (`desktop/`), iOS Safari extension (`ios/`), public docs (`docs/` — verified with `node docs/build.mjs --check` and `node docs/verify.mjs`).
- **Isolation:** Every run gets its own directory under `target/verify/<run-id>/`, its own `HOME`, `XDG_*`, `GIT_CONFIG_GLOBAL`, Unix socket under `/tmp/mxtp-v-*`, and free localhost port. Multiple runs can run side by side with distinct `--run-id` values, and `control-mixtape launch` refuses to collide with an already-running `--run-id`. Nothing ever reads or writes the owner's real `~`, `~/Knowledge`, or live hub (except the strictly read-only `journeys/live` check when `MIXTAPE_VERIFY_LIVE` is explicitly set).

## Launch

One-time setup (if `e2e/node_modules` is missing):

```sh
cd e2e && npm ci && npx playwright install chromium
```

Start an isolated Mixtape world from an empty data directory (builds `target/debug/mxtp`, seeds `Knowledge`, `Skills`, and `Projects/shop` with local bare remotes, publishes `mxtp-linux-<arch>` to `<state>/dist/`, starts `mxtp hub` + proxy + Chromium with a CDP virtual passkey, waits for Unix socket + HTTP `200` on `/`, and completes first-run passkey enrolment so background sync is active):

```sh
.agents/skills/verify/bin/control-mixtape launch --run-id <run-id>
```

Flags:
- `--browser ardia` (with optional `--ardia-port 9222`, default `ARDIA_PORT` or `9222`) — connects to the local Ardia browser over CDP in an isolated incognito context (closing only that context on cleanup so existing Ardia tabs stay untouched). Default is `--browser playwright` for headless/CI portability.
- `--no-build` — skip `cargo build -p mixtape-cli --bin mxtp` when `target/debug/mxtp` is already current.
- `--signed-out` — skip first-run passkey enrolment (to verify first-run or signed-out behavior).
- `--read-only` — omit `public_url` from `hub.toml` (read-only hub mode).

Output is JSON containing `runId`, `url`, `buildRev`, `hubPid`, `daemonPid`, `signedIn`, and `evidenceDir`. Readiness means HTTP `200` is served and (unless `--signed-out`/`--read-only`) the virtual passkey session is active — never assume readiness from PID or socket existence alone.

## Doctor

Run this read-only check before driving anything, and first whenever anything looks off:

```sh
.agents/skills/verify/bin/control-mixtape doctor --run-id <run-id>
```

Doctor verifies and prints JSON for all 8 checks (exiting non-zero + tailing `hub.log` on failure):
1. `daemon_alive` and `hub_alive` (PIDs owned by this run)
2. `build_revision` (`state.buildRev` matches `git rev-parse --short HEAD`)
3. `control_health` (supervisor healthy, expected URL and sign-in state)
4. `browser_errors` (0 console errors / page errors / CSP violations)
5. `auth_gate_403` (raw Unix socket GET `/` without `Tailscale-User-Login` returns `403`)
6. `core_screens` (HTTP `200` on `/`, `/skills`, `/skills/updates`, `/skills/add-github`, `/instructions`, `/memory`, `/hooks`, `/mcp`, `/mcp/activity`, `/cookies`, `/machines`, `/settings`)
7. `isolated_repos` (`Knowledge` and `Projects/shop` are valid git checkouts inside `target/verify/<run-id>/world/`)

For the Playwright suite's doctor check (both desktop and phone widths, plus horizontal overflow checks):

```sh
cd e2e && npx playwright test journeys/doctor.spec.mjs
```

## Drive

Read the feature map first (`.agents/skills/verify/features/README.md`) and open the matching feature file. Drive through the real user path — click and type in the browser, run `mxtp` and `mxtp hub` subcommands, never call internal setters or hand-edit hub state to fake progress (except security tests explicitly playing an attacker).

### Interactive driving (`control-mixtape`)

Prefer ARIA roles, accessible names, labels, and `data-*` attributes over CSS selectors or coordinates:

```sh
# Navigate and inspect accessible structure
.agents/skills/verify/bin/control-mixtape browser --run-id <id> goto /skills
.agents/skills/verify/bin/control-mixtape browser --run-id <id> snapshot --aria --path skills/list.aria.txt

# Act via accessible locators
.agents/skills/verify/bin/control-mixtape browser --run-id <id> click --role link --name "New skill"
.agents/skills/verify/bin/control-mixtape browser --run-id <id> fill --label "Name" --value "smoke-skill"
.agents/skills/verify/bin/control-mixtape browser --run-id <id> fill --label "One-line description" --value "Verify Mixtape end to end."
.agents/skills/verify/bin/control-mixtape browser --run-id <id> click --role button --name "Create" --exact --wait-nav

# Capture desktop and phone visual proof (reports horizontalOverflow + console errors)
.agents/skills/verify/bin/control-mixtape browser --run-id <id> screenshot --path skills/after-desktop.png --viewport desktop
.agents/skills/verify/bin/control-mixtape browser --run-id <id> screenshot --path skills/after-phone.png --viewport phone

# Verify git, hub CLI, and real client machine sync side effects
.agents/skills/verify/bin/control-mixtape git --run-id <id> knowledge -- log -1 --stat
.agents/skills/verify/bin/control-mixtape hub-cli --run-id <id> -- keystore list
.agents/skills/verify/bin/control-mixtape pair --run-id <id> laptop
.agents/skills/verify/bin/control-mixtape mxtp --run-id <id> laptop -- status
```

### Automated suite levels

| Level | When | Command |
|---|---|---|
| Doctor | Before anything else; after editing `e2e/lib` | `cd e2e && npx playwright test journeys/doctor.spec.mjs` |
| Touched | After any change (check `features/README.md` for its spec) | `cd e2e && npx playwright test journeys/<area>` |
| Route map | Every commit touching hub routes or `features/` | `cargo test -p mixtape-web --test main feature_map` |
| Security model | Changes to `mixtape-client` update acceptance or signing | `cargo test -p mixtape-client --test main model` |
| Full | Before merging to `main` or deploying | `cd e2e && npm run verify && npm run perf`, plus `feature_map` and `model` |
| Live (read-only) | After deploy (GET-only, never signs in) | `MIXTAPE_VERIFY_LIVE=<hub-url> cd e2e && npx playwright test journeys/live` |
| VM | Changes to install script, systemd units, lingering, SSH pairing | `cd e2e && npm run vm:bake` (once), then `npm run verify:vm` |

Worker cap: use at most 4 Playwright workers (`MIXTAPE_VERIFY_WORKERS`, default 4; use `2` when sharing the machine). Never weaken a journey to make it pass — if Mixtape is wrong, keep the right assertion, mark `test.fail()` with a `bug` annotation, and record it in the feature's `Gaps`/`Gotchas`.

## Evidence

Every verification proof must live under `target/verify/<run-id>/evidence/<feature>/` (interactive) or `target/verify/latest/results/` (Playwright) and meet these standards:

1. **Action + resulting state:** capture both the action and its observable result, not just a landing page.
2. **UI proof:** ARIA snapshot (`.aria.txt`) + full-page PNG screenshots at **both** desktop (`1366×900`) and phone (`390×844`) widths with `horizontalOverflow: false` and `errors: []`. Open and visually inspect every screenshot against `documents/design.md` (Tactile Studio left side banner, five-stripe palette, no clipped/overlapping text, clean dark mode and phone wrap).
3. **Mutation proof:** confirm persistence from a **second read-only view** (reload/reopen from the list) AND verify the underlying side effect (`git log -1 --stat` in the world's repo, bare remote ref, `mxtp` symlinks/files under `world/machines/<name>/`, or HTTP status code).
4. **CLI proof:** record the exact command, stdout, stderr, and exit code.
5. **Dry-run / safe-mode honesty:** when verifying a dry-run (`mxtp run --dry-run`), observe files, git refs, and network logs to prove what was actually skipped rather than trusting the flag name.
6. **Visual baselines (`e2e/baselines/`):** pixel-for-pixel PNG + text baselines. When a visual change is intentional, update with `--update-snapshots`, inspect every updated desktop and phone image and text diff, and note who looked in the commit message.
7. **Live hub memory check (after deploy):** report both unit memory (`systemctl --user show mixtape-hub -p MemoryCurrent -p MemoryPeak`) and hub RSS (`ps -o rss= -p "$(systemctl --user show -p MainPID --value mixtape-hub)"`), and confirm `MALLOC_ARENA_MAX`, `GLIBC_TUNABLES`, and `MemoryTHP=disable` are present in `systemctl --user cat mixtape-hub`.

## Stand-in vs real target delta

`control-mixtape` and the local Playwright suite prove the real `mxtp` binary, real Chromium WebAuthn, real git repos, and real harness configs, with these explicit stand-ins that stay unverified until a VM or live run covers them:

- **Tailscale identity & TLS:** a localhost HTTP proxy injects `Tailscale-User-Login` with `serve_uid = <current uid>` instead of `tailscale serve` over HTTPS/ts.net as `root`.
- **Passkey hardware:** Chromium's CDP virtual CTAP2 authenticator stands in for a physical platform passkey.
- **Git remotes & GitHub:** local bare git repos stand in for GitHub remotes; `e2e/lib/github.mjs` with a throwaway CA stands in for `api.github.com` in Playwright tests.
- **Service manager & OS timers:** fake machine homes shim `systemctl`/`launchctl`; real `systemd --user` timers, lingering across reboot, `mxtp machines add` over SSH, and APFS macOS behavior are verified by `npm run verify:vm` and `e2e/vm/macos-apfs.sh`.

## Cleanup

Always clean up after every run — including failed runs — so processes, sockets, and ports are never stranded:

```sh
.agents/skills/verify/bin/control-mixtape cleanup --run-id <run-id>
```

Cleanup:
- Sends `/shutdown` to the run's supervisor and kills **only** `hubPid` and `daemonPid` from `state.json` (never kills by process name).
- Deletes `/tmp/mxtp-v-*` runtime sockets and `target/verify/<run-id>/world/`.
- **Preserves** `target/verify/<run-id>/evidence/`, `hub.log`, and `state.json` — verify `evidencePreserved: true` in its JSON output and confirm the proof files still exist on disk after cleanup.

After an aborted Playwright or VM run, stop leftovers strictly by saved PID files:
- `kill $(cat target/verify/<run>/worlds/*/hub.pid)`
- `kill $(cat target/verify/<run>/worlds/*/vms/*/qemu.pid)`

Prune old runs keeping the newest two:
- `ls -1dt target/verify/2*/ | tail -n +3 | xargs -r rm -rf`

## Helpers

All helper scripts ship executable inside `.agents/skills/verify/bin/`:

- `.agents/skills/verify/bin/control-mixtape` — main CLI (`launch`, `doctor`, `browser`, `hub-cli`, `pair`, `mxtp`, `git`, `cleanup`). Run without arguments for usage.
- `.agents/skills/verify/bin/daemon.mjs` — detached world supervisor started automatically by `control-mixtape launch` (do not invoke directly).

## Maintain

Keep the feature map honest in the same commit as every behavior change:

- **New or changed route, screen, CLI command, or behavior:** update its feature file in `.agents/skills/verify/features/` (`Routes`, `Sub-features`, `How to get to it (user POV)`, `Driving it with control-mixtape`, `Journeys`, `Evidence`, `Gaps`, `Gotchas`) and add/update its journey. `cargo test -p mixtape-web --test main feature_map` enforces route parity on every push.
- **Removed feature:** remove its journeys and feature-map entries (`feature_map` fails on dead routes too).
- **Traps & flaky waits:** record anything that tripped you up in that feature's `Gotchas`.
- **Closed gaps:** remove closed items from `Gaps`; promote persistent gaps to `documents/strategy.md`'s debt register.
- **Update/signing logic changed:** extend the bounded model test in `crates/mixtape-client/tests/suite/model.rs`.
- **Regular maintenance:** run `/maintain-verification-skill` periodically to audit routes, driving recipes, baselines, and open gaps across all feature files.
