---
name: verify
description: Verify Mixtape end to end across its Hub web UI, mxtp CLI/client, MCP gateway, Mixtape Desktop app (desktop/), T3 Code Overlay (internal/overlay/), Herdr Desktop Overlay (internal/overlay/herdr.go), iOS companion app (ios/), public site (site/), public docs (docs/), synced harness files, and visual/security boundaries. Enforces a mandatory real-target visual proof gate (real PNG screenshots inspected via read_file) before any UI/Desktop/Overlay/iOS/Site/Docs PR is marked Ready or merged. Provides the executable control-mixtape harness plus Playwright E2E, Desktop/Overlay/iOS capture recipes, VM, and Go model suites with a route-checked feature map. Use after any change to Mixtape before saying it works, when asked to verify, test end to end, QA, check visually, reproduce a bug, or keep the verification map current.
---

# Verify Mixtape

Proof that Mixtape works is what the owner sees on real screens and what lands on their machines — **never** green unit tests or static code review alone. This skill enforces real-target verification across every Mixtape surface: the Hub web UI, `mxtp` CLI/client, MCP gateway, Mixtape Desktop (`desktop/`), T3 Code Overlay (`internal/overlay/`), Herdr Desktop Overlay (`internal/overlay/herdr.go`), iOS companion & Hub (`ios/`), public site (`site/`), and public docs (`docs/`), and preserves proof artifacts across teardown.

- **Control CLI:** `.agents/skills/verify/bin/control-mixtape` (interactive launch/doctor/drive/cleanup for cold mid-task Hub + `mxtp` verification)
- **Automated suite:** `e2e/` (Playwright journeys at desktop `1366×900` and phone `Pixel 7` widths)
- **Feature map:** `.agents/skills/verify/features/README.md` (covers every Hub web/API route plus Desktop, T3 Overlay, Herdr Overlay, iOS, Site, and Docs; kept aligned with `internal/web/server.go` and `internal/hubapi/router.go` via `/maintain-verification-skill`)
- **Evidence:** `target/verify/<run-id>/evidence/` (interactive, Desktop, Overlay, and Site runs), `target/verify/<timestamp>/` (`target/verify/latest` for Playwright runs), and `target/docs-verify/` (docs visual checks)

## Surfaces & isolation

- **First-class verified surfaces:**
  1. **Hub web UI (`internal/web/`)** — `mxtp hub` on a Unix socket behind a localhost Tailscale-identity proxy, driven with real Chromium + CDP virtual WebAuthn passkey.
  2. **`mxtp` CLI, client sync & security (`internal/client/`, `internal/core/...`, `internal/safefs`, `internal/harness`)** — `mxtp pair`, `mxtp run`, `mxtp status`, `mxtp mcp-proxy`, `mxtp hub …` against real git repos, bare remotes, and harness config files.
  3. **MCP gateway (`internal/gateway/`)** — `/gateway/{server}`, `/gateway/mixtape`, `/gateway/all`, keystore secret isolation, and bubblewrap sandboxing.
  4. **Mixtape Desktop (`desktop/`)** — two-process Pure-Go Gio native desktop app (`mixtape-desktop` resident daemon + disposable `mixtape-desktop-ui` Gio UI child; zero WebKit, zero GTK3, zero `WKWebView`; plus optional Linux Polkit `mixtape-passkey-helper`) rendering all 14 Mixtape surfaces natively via shared `internal/core/ui` + `internal/ui` + Hub `/api/ui/*` (13 rail routes + standalone `/routines`; instant local cache + live `/api/ui/screen` with query-param forwarding & `/api/ui/action` + `/ui/events` SSE), native in-app WebAuthn passkey client (`1-click` enrol, direct sign-in/confirm, PIN prompt, browser fallback), native in-app Send Update review sheet & `Sign & Send` modal (`GET /api/ui/send/review/{id}`), native `/_desktop/this-machine` view (App themes, Herdr/T3 overlay toggles, Work Board remote actions, 3-mode Hub Setup Wizard, in-app SSHSIG-verified self-updater, Linux `.desktop` dedup), system tray with close-to-tray + reopen lifecycle, and single-instance Unix `control.sock`.
  5. **T3 Code Overlay (`internal/overlay/`, `internal/overlay/assets/t3-overlay/`)** — `mxtp t3-overlay` ML-DSA-44 signed custom-frontend proxy (with optional `--frontend-dir`) + three closed Shadow-DOM roots inside the real T3 Code desktop app (`t3code://app` origin): top-left tape-only `16×16` cassette Home icon (`⌘⇧H`/`Ctrl+⇧H`), main-pane **Home Work Board** chromeless iframe (`/__mixtape__/board?embed=1`) proxying live Hub `/board?embed=1` under `/__mixtape__/hub-board/*` with automatic local fallback, remote `"Open in Mixtape Hub ↗"` links, header-clearance insets (`mixtape-board:insets`), sandboxed previews + `#board-lightbox`, and collision-free responsive status pill (`full`→`compact`→`micro`) + slide-over drawer (`Alt+M`, 6 tabs; Subagents retired).
  6. **Herdr Desktop Overlay (`internal/overlay/herdr.go`, `internal/overlay/assets/herdr-overlay/`)** — `mxtp herdr-overlay` standalone GPUI `mods/mixtape-overlay/` mod (up to 7 tabs; Subagents retired) + Mixtape Look docked `Files | Changes | Mixtape` panel sharing `overlay-session.json` and `overlay-core.js` with T3 Code Overlay.
  7. **iOS Companion & Native Hub (`ios/`)** — SwiftUI companion app with 3-tab layout in **Board → Hub → Safari Sync** order (default Board tab), chromeless native iOS Hub `WKWebView` (`MixtapeIOS/1` UA, Secure Enclave Face ID/Touch ID passkeys, `SFSafariViewController` 1Password bootstrap), `mixtape://pair`/QR/manual pairing, and MV3 Safari Web Extension cookie sync.
  8. **Public site (`site/` — `mxtp.dev`)** — Tactile Studio v2 landing page (Act 1b Hero Video v7, 5-tab Showcase), `/download/` (`#universal-install`, `#dev-checksums`, `#dev-source`), Ed25519 SSHSIG-verified `/install.sh` (requiring `mixtape-desktop-ui` in Desktop archives), and Cloudflare Worker redirects/headers/HTTP `206` pass-through.
  9. **Public docs (`docs/` — `docs.mxtp.dev`)** — source Markdown build integrity (`node docs/build.mjs --check`: 21 pages, 59 generated files, MCP/CLI code parity) and Playwright layout/visual checks (`node docs/verify.mjs`: 21 routes × 4 viewports, 9 PNGs).
- **Additional surfaces:** Local Mixtape (`mxtp ui`).
- **Isolation:** Every `control-mixtape` run gets its own directory under `target/verify/<run-id>/`, its own `HOME`, `XDG_*`, `GIT_CONFIG_GLOBAL`, Unix socket under `$XDG_RUNTIME_DIR/mxtp-v-*` (falling back to `/tmp/mxtp-v-*`), and free localhost port. Multiple runs can run side by side with distinct `--run-id` values, and `control-mixtape launch` refuses to collide with an already-running `--run-id`. Nothing ever reads or writes the owner's real `~`, `~/Knowledge`, or live hub (except the strictly read-only `journeys/live` check when `MIXTAPE_LIVE_URL` or `MIXTAPE_VERIFY_LIVE` is explicitly set, or live-display Desktop/Overlay visual capture against the local GUI session).

## Mandatory Surface Proof Matrix (PR Ready / Merge Gate)

> **Hard gate:** **Unit tests + static code review NEVER satisfy `$verify` for any user-visible surface. A PR touching UI, layout, CSS, Desktop, Overlay, Site, or Docs MUST NOT be marked Ready, merged, or declared fixed until real-target proof (with actual PNG screenshots visually opened and inspected via `read_file`) passes.**

| Surface | Required Real-Target Proof (all mandatory before Ready / Merge) |
|---|---|
| **Hub Web UI** (`internal/web/`) | `control-mixtape` or Playwright desktop (`1366×900`) + phone (`390×844`) PNGs in **Light & Dark**, visually opened & inspected via `read_file`, zero console/CSP errors, `horizontalOverflow: false`, plus second-view persistence & underlying git/`mxtp` side effect. |
| **Mixtape Desktop** (`desktop/`) | Run `.agents/skills/verify/bin/verify-desktop` (`--mode linux-headless` on headless Linux / CI, `--mode linux-live` on an active Wayland/Hyprland desktop, or `--mode macos` on macOS) with `--source auto` (default: allowlist-only read-only disposable non-secret snapshot of `~/.local/state/mixtape-hub` + `~/Knowledge` whenever present, falling back to `--source synthetic` on clean CI hosts) at realistic laptop (`--viewport 1280x760`) plus narrow responsive (`720x760`) viewports. Builds and launches real `mixtape-desktop` + `mixtape-desktop-ui` Pure-Go Gio binaries, verifies zero WebKit/GTK3 dynamic links, verifies real `/api/ui/screen` HTTP `200` loads, captures paired **side-by-side Web Hub (`web-*.png`) vs Desktop (`*.png`)** Light & Dark PNGs across core routes (plus `/_desktop/this-machine`, signed-out onboarding, narrow responsive pass, and close-to-tray + reopen), and rejects blank/solid PNGs. **Go unit-test offscreen renders (`render_test.go` / demo structs) NEVER satisfy merge proof.** Both author and reviewer must independently open and compare the preserved `target/verify/<run-id>/evidence/desktop/*.png` pairs via `read_file`. |
| **T3 Code Overlay** (`internal/overlay/`) | Verify inside the real T3 Code desktop app (`t3code://app` origin), confirming zero console/CORS/CSP errors, real self-hosted webfont loading (`document.fonts.check('16px "Alfa Slab One"') === true`; `Inter` and `IBM Plex Mono` are CSS fallback stacks only), shared embedded Work Board iframe (`/__mixtape__/board?embed=1` proxying Hub `/board?embed=1` via `/__mixtape__/hub-board/*` with local fallback and `mixtape-board:insets` header clearance), sandboxed `/__mixtape__/board-preview/~{grant}/{file}` and `/__mixtape__/hub-board/board/preview/*` embeds (no `allow-same-origin`), and visually inspected PNG screenshots via `read_file` of the top-left tape-only `16×16` cassette Home icon, open **Home Work Board** stage (`⌘⇧H`/`Ctrl+⇧H`), collision-free responsive status pill (`full`/`compact`/`micro`), and open drawer in **Light & Dark** modes. |
| **Herdr Desktop Overlay** (`internal/overlay/herdr.go`) | Verify inside the real Herdr Desktop app with `herdr-app check` and Light & Dark `herdr-app shot` PNGs covering the standalone `mods/mixtape-overlay/` mod and (when Mixtape Look is active) the docked `Files \| Changes \| Mixtape` panel, visually inspected via `read_file`. On hosts without Herdr Desktop or a graphical display, report **`UNVERIFIED (no Herdr Desktop / display)`** and keep the PR in draft. |
| **iOS Companion & Hub** (`ios/`) | Run `xcodebuild test -project ios/Mixtape.xcodeproj -scheme Mixtape`, launch on iOS Simulator or physical device, capture PNGs of Pairing, **Board** (default tab), **Hub**, and **Safari Sync** screens in Light & Dark, and visually inspect via `read_file`. On Linux / hosts without macOS + Xcode, report **`UNVERIFIED (no macOS/Xcode host)`** and keep the PR in draft. |
| **Public Site** (`site/` — `mxtp.dev`) | Headless Playwright screenshots across desktop (`1440×900`) and phone (`390×844`) in **both** Dark and Light themes, zero console errors, `horizontalOverflow: false`, visually inspected via `read_file` before merge + live HTTP header/body verification after deploy. |
| **Public Docs** (`docs/`) | `node docs/build.mjs --check`, plus `node docs/verify.mjs` and visually inspecting PNGs in `target/docs-verify/` via `read_file` when layout/CSS/JS changes. |
| **CLI / Sync / Harness / Security** (`internal/client`, `internal/core/...`, `internal/safefs`, `internal/harness`) | Execute the real `mxtp` commands on an isolated fixture/world, verify real files/symlinks/permissions on disk, plus `go test -race -count=1 ./...`, `bash scripts/check-go.sh`, and security regression / SSHSIG / parity tests as applicable. |

**Headless / missing-host honesty rule:** If a Desktop, Overlay, or iOS change is verified on a host lacking the required runtime (no active graphical display and no reachable linked desktop host, no Herdr Desktop installed, or Linux without macOS/Xcode), `$verify` **MUST** report **`UNVERIFIED (no display)`**, **`UNVERIFIED (no Herdr Desktop / display)`**, or **`UNVERIFIED (no macOS/Xcode host)`** and leave the PR in **draft** — never claim visually verified.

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
- `--no-build` — skip `CGO_ENABLED=0 go build -trimpath -o target/debug/mxtp ./cmd/mxtp` when `target/debug/mxtp` is already current.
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
6. `core_screens` (HTTP `200` on `/`, `/board`, `/skills`, `/skills/updates`, `/skills/add-github`, `/instructions`, `/memory`, `/hooks`, `/mcp`, `/mcp/activity`, `/agents`, `/routines`, `/cookies`, `/artifacts`, `/machines`, `/settings`)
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

# Capture desktop and phone visual proof in Light & Dark (reports horizontalOverflow + console errors)
.agents/skills/verify/bin/control-mixtape browser --run-id <id> screenshot --path skills/after-desktop-light.png --viewport desktop --theme light
.agents/skills/verify/bin/control-mixtape browser --run-id <id> screenshot --path skills/after-desktop-dark.png --viewport desktop --theme dark
.agents/skills/verify/bin/control-mixtape browser --run-id <id> screenshot --path skills/after-phone-light.png --viewport phone --theme light

# Note: negative 4xx/404 browser checks append a Chromium console error to the session error log;
# call `browser errors --clear` right after inspecting an intentional 400/404 response.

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
| Hub web & parity | Every commit touching hub routes, shared `internal/ui/`, or `features/` | `go test -race -count=1 ./internal/core/ui/... ./internal/ui/... ./internal/web/... ./internal/hubapi/...` |
| Security & release sig | Changes to `internal/client`, update acceptance, or SSHSIG release signing | `go test -race -count=1 ./internal/client/... ./internal/crypto/...` |
| Full | Before merging to `main` or deploying | `cd e2e && npm run verify && npm run perf`, plus `bash scripts/check.sh --full` |
| Live (read-only) | After deploy (GET/HEAD-only, never signs in) | `cd e2e && MIXTAPE_LIVE_URL=<hub-url> npx playwright test journeys/live/live.spec.mjs` |
| VM | Changes to install script, systemd units, lingering, SSH pairing | `cd e2e && npm run vm:bake` (once), then `npm run verify:vm` |

Worker cap: use at most 4 Playwright workers (`MIXTAPE_VERIFY_WORKERS`, default 4; use `2` when sharing the machine). Never weaken a journey to make it pass — if Mixtape is wrong, keep the right assertion, mark `test.fail()` with a `bug` annotation, and record it in the feature's `Gaps`/`Gotchas`.

## Desktop & Overlay Visual Verification

Whenever a change touches `desktop/`, `internal/overlay/`, `internal/overlay/assets/t3-overlay/`, `internal/overlay/herdr.go`, `ios/`, `site/`, or `docs/`, capture real-target PNG proof under `target/verify/<run-id>/evidence/<surface>/` and visually inspect **every** PNG with `read_file`.

### 1. Run `verify-desktop` for Mixtape Desktop (`desktop/`)

Use `.agents/skills/verify/bin/verify-desktop` as the primary real-binary verification harness on both headless Linux / CI and macOS (never substitute Go unit-test offscreen renders or demo structs):

```sh
# Headless Linux / CI (launches isolated Hyprland + isolated control-mixtape Hub + real Gio binaries):
.agents/skills/verify/bin/verify-desktop --run-id "desktop-$(date +%s)" --mode linux-headless

# Active Linux Wayland/Hyprland desktop (uses live display with isolated Hub, HOME, and control.sock):
.agents/skills/verify/bin/verify-desktop --run-id "desktop-$(date +%s)" --mode linux-live

# macOS Aqua session (builds CGO_ENABLED=1 binaries, captures via screencapture -l, checks otool -L & vmmap):
.agents/skills/verify/bin/verify-desktop --run-id "desktop-$(date +%s)" --mode macos
```

Useful flags:
- `--source auto|real-instance|synthetic` (default `auto`: uses an allowlist-only, read-only disposable non-secret snapshot of `~/.local/state/mixtape-hub` + `~/Knowledge` whenever present, falling back to a synthetic `control-mixtape` world on clean CI hosts)
- `--viewport WxH` (default `1280x760` realistic laptop viewport; also captures narrow responsive `720x760` pairs unless `--skip-narrow` is passed)
- `--theme light|dark|both` (default `both`)
- `--routes /,/board,/skills,/_desktop/this-machine` (default: 12 core Hub routes + `/_desktop/this-machine`)
- `--skip-build` (reuse `target/debug/mxtp`, `mixtape-desktop`, `mixtape-desktop-ui`)
- `--skip-narrow` (skip the `720x760` narrow responsive Dark pass)
- `--keep-open` (leave processes running after capture for manual debugging)
- `--json` (print full `summary.json` manifest to stdout)

`verify-desktop` automatically:
1. Launches a disposable isolated Hub — in `real-instance` mode, copies ONLY allowlisted non-secret state metadata (`settings.json` with `push_after_save=false`, `machines.json`, `proposals.json`, `dream-runs.json`, `auto-review.json`, `flag-acks.json`, scrubbed `clients.json`, `brought-in/`, `agents/`, `routines/`, `mcp-servers/`, `board/{contexts,previews,state.json}`, `cookies/index.json`, `artifacts/{generation,sites}`) plus `~/Knowledge` with all git remotes stripped and an empty `Projects/` dir, strictly excluding `keystore/`, `passkeys.json`, `sessions.json`, `cli-tokens.json`, `gateway-tokens.json`, `cookies/vault/`, `artifacts/grant.key`, `artifacts/blobs/`, and `delegation*.json`. Pairs an isolated `HOME` via real `mxtp pair` + `mxtp run` and authenticates through `/auth/app/start` → virtual passkey approve → `/auth/app/poll`.
2. Builds real `mixtape-desktop` and `mixtape-desktop-ui` binaries and asserts zero WebKit / GTK3 dynamic links (`ldd` / `otool -L`).
3. Captures paired **Web Hub reference PNGs (`web-<slug>-<theme>.png`)** via Playwright against the **exact same** disposable Hub at `--viewport` (`1280x760`) and narrow (`720x760`), then drives Desktop routes over isolated `control.sock`, verifies live `/api/ui/screen` HTTP `200` responses, captures matching compositor/window PNGs (`<slug>-<theme>.png`, `<slug>-dark-narrow.png`, plus signed-out onboarding), and rejects blank/solid-color PNGs.
4. Verifies close-to-tray + reopen (window close → UI child exits cleanly while daemon stays alive → `control.sock` `open /` respawns UI → captures `reopen-<theme>.png`), records `smaps_rollup` PSS/RSS (Linux) or `vmmap --summary` `phys_footprint` (macOS), and unconditionally deletes the disposable snapshot and every spawned PID while preserving `target/verify/<run-id>/evidence/desktop/*.png` and sanitized `summary.json`.

Both the implementer and the independent reviewer **MUST** open and compare the preserved paired `web-*.png` vs `*.png` screenshots in `target/verify/<run-id>/evidence/desktop/` via `read_file` before marking a PR Ready or merging.

### 2. Verify T3 Code Overlay (`internal/overlay/`) inside real T3 Code

Verify inside the real T3 Code desktop app (`t3code://app` origin) — never substitute a standalone mock HTML page for the real Electron/T3 origin:

```sh
RUN_ID="t3-overlay-$(date +%s)"
OUT="target/verify/$RUN_ID/evidence/t3-overlay"
mkdir -p "$OUT"

# 1. Confirm overlay proxy is enabled and healthy
mxtp t3-overlay status --json | tee "$OUT/status.json"
```

1. **Console, CORS, CSP & real webfont checks** (via T3 Code DevTools / CDP on the `t3code://app` renderer):
   - Assert **zero** console errors, **zero** CORS failures, and **zero** CSP violations.
   - Run the self-hosted webfont readiness check directly in the `t3code://app` page context and record the JSON output (only **`Alfa Slab One`** is self-hosted by the overlay; `Inter` and `IBM Plex Mono` are CSS fallback font stacks only):
     ```js
     await document.fonts.ready;
     document.fonts.check('16px "Alfa Slab One"'); // MUST be true
     ```
2. **Capture real T3 Code window PNGs** (using `hyprctl clients -j` matching T3 Code + `grim -g` on Linux, or `screencapture -l` on macOS) for all required states:
   - `$OUT/pill-dark.png` & `$OUT/pill-light.png` (top-left cassette Home brand button + responsive docked Mixtape pill in Dark & Light modes, expanded & collapsed sidebar across wide/medium/narrow widths, zero overlap with `←`/`→`, `<nav>`/`Skills`/`Pin`, or titlebar controls)
   - `$OUT/home-board-dark.png` & `$OUT/home-board-light.png` (open **Home Work Board** stage via `⌘⇧H`/`Ctrl+⇧H`, plus inline preview embed / lightbox if present)
   - `$OUT/drawer-dark.png` & `$OUT/drawer-light.png` (open slide-over drawer via `Alt+M` + every affected tab in Dark & Light modes)

### 3. Verify Public Site (`site/` — `mxtp.dev`) & Public Docs (`docs/`)

- **Public site (`site/`):** Serve `site/public/` on a free `127.0.0.1` port, capture headless Playwright PNGs at **desktop (`1440×900`)** and **phone (`390×844`)** in **both Dark and Light themes** across `/` and `/download/`, asserting `consoleErrors === 0`, `pageErrors === 0`, and `horizontalOverflow === false`, then visually inspect every PNG via `read_file`. After deploy, verify live HTTP headers and body (`curl -sSI https://mxtp.dev/`, `/download/`, `/install.sh`).
- **Public docs (`docs/`):** Run `node docs/build.mjs --check`, and whenever layout, CSS, or JS changes run `node docs/verify.mjs` and visually inspect every PNG in `target/docs-verify/` via `read_file`.

### 4. Mandatory visual inspection (`read_file`) & defect checklist

Open **every** captured PNG (and zoomed seam crop) with `read_file`. A PNG on disk proves nothing until visually inspected against this checklist:

- [ ] **No clipped borders or cut-off labels** on navigation rails, buttons, tabs, or drawers.
- [ ] **No wrong active tab / rail highlight state** (especially after `control.sock` jumps or back-to-Hub switches).
- [ ] **No overlapping panes or stale child webviews** bleeding through (especially after close-to-tray + reopen).
- [ ] **Correct Light & Dark theme tokens** (Tactile Studio warm paper `#F5F2EB` / dark `#0D0C10`, crisp contrast, flush rail/content seam).
- [ ] **Legible webfonts** (`Alfa Slab One` wordmark self-hosted; `Inter` and `IBM Plex Mono` on the Hub, or clean CSS fallback stacks in T3 Overlay).
- [ ] **Zero console, CORS, CSP, or runtime log errors** (inspect `desktop.log`, T3 DevTools console, or Playwright error list).

### 5. Honesty fallback (headless / no display)

If you are running on a headless machine with no active graphical display (`WAYLAND_DISPLAY`/`DISPLAY` unavailable and no macOS GUI session) and no reachable linked desktop host:

- `$verify` **MUST** report **`UNVERIFIED (no display)`** explicitly in the verification summary and PR description.
- Leave the PR in **draft** — **NEVER** mark it Ready, **NEVER** declare it visually verified, and **NEVER** substitute unit tests or static code review for visual proof.

## Evidence

Every verification proof must live under `target/verify/<run-id>/evidence/<feature>/` (interactive, Desktop, Overlay, Site), `target/verify/latest/results/` (Playwright), or `target/docs-verify/` (Docs) and meet these standards:

1. **Action + resulting state:** capture both the action and its observable result, not just a landing page.
2. **UI & visual proof (mandatory `read_file` inspection):**
   - **Hub web UI:** ARIA snapshot (`.aria.txt`) + full-page PNG screenshots at **both** desktop (`1366×900`) and phone (`390×844`) widths in Light & Dark with `horizontalOverflow: false` and `errors: []`.
   - **Desktop, T3 Overlay, Herdr Overlay, iOS, Site, Docs:** real-target PNG screenshots matching the Mandatory Surface Proof Matrix above (see `features/desktop.md`, `features/t3-overlay.md`, `features/herdr-overlay.md`, `features/ios.md`, `features/site.md`, `features/docs.md`).
   - **Open and visually inspect every PNG via `read_file`** against `documents/design.md` (Tactile Studio left side banner, five-stripe palette, flush seams, no clipped/overlapping panes, clean Dark & Light modes, legible webfonts, clean phone wrap).
3. **Mutation proof:** confirm persistence from a **second read-only view** (reload/reopen from the list) AND verify the underlying side effect (`git log -1 --stat` in the world's repo, bare remote ref, `mxtp` symlinks/files under `world/machines/<name>/`, or HTTP status code).
4. **CLI proof:** record the exact command, stdout, stderr, and exit code.
5. **Dry-run / safe-mode honesty:** when verifying a dry-run (`mxtp run --dry-run`), observe files, git refs, and network logs to prove what was actually skipped rather than trusting the flag name.
6. **Visual baselines (`e2e/baselines/`):** pixel-for-pixel PNG + text baselines. When a visual change is intentional, update with `--update-snapshots`, inspect every updated desktop and phone image and text diff, and note who looked in the commit message.
7. **Post-deploy live proof (mandatory after every hub/client deploy):**
   - **Hub memory & malloc hygiene:** report both unit memory (`systemctl --user show mixtape-hub -p MemoryCurrent -p MemoryPeak`) and hub RSS (`ps -o rss= -p "$(systemctl --user show -p MainPID --value mixtape-hub)"`), and confirm `MALLOC_ARENA_MAX`, `GLIBC_TUNABLES`, and `MemoryTHP=disable` are present in `systemctl --user cat mixtape-hub`.
   - **(a) Canonical dist parity & release manifest check:** run `bash scripts/build-dist.sh --check ~/.local/state/mixtape-hub/dist` and confirm all 4 canonical targets (`linux-x86_64`, `linux-aarch64`, `macos-aarch64`, `macos-x86_64`) pass ELF/Mach-O arch and `<= 600s` mtime drift checks, zero stale `mxtp-darwin-*` files exist, and the SHA-256 digests match the live signed release manifest.
   - **(b) Per-machine fleet rollout check:** inspect `/machines` (or `mxtp machines list`) across every paired machine, verifying each machine applied the latest release and flagging any machine refusing updates, stuck behind, or missing expected heartbeat fields (such as `agents_discovered`).
   - **(c) Signed-out CLI `--help` smoke gate:** with an empty temporary `HOME` and `XDG_CONFIG_HOME` (no `cli.toml`), run `mxtp --help` and `mxtp <noun> --help` across every top-level `mxtp` noun and verify exit code `0`, clean usage output, and zero config/token errors.
   - **(d) Live read-only click-around & latency/feel check:** run `cd e2e && MIXTAPE_LIVE_URL=<hub-url> npx playwright test journeys/live/live.spec.mjs` covering all 14 `LIVE_SCREENS` routes (`/`, `/board`, `/skills`, `/skills/updates`, `/instructions`, `/memory`, `/hooks`, `/mcp`, `/mcp/activity`, `/agents`, `/artifacts`, `/cookies`, `/machines`, `/settings`) plus discovered detail pages, Desktop (`1440×900`) & Phone (`390×844`) × Light & Dark, tabs/drawers/filters, PJAX nav + Back/Forward, 10s `/ui/events` SSE idle watch, and the printed latency / HTML-KB / DOM-node / `h1` report. (`/routines` is reached via `/settings#t3-routines` and checked separately when enabled.)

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
- Deletes `$XDG_RUNTIME_DIR/mxtp-v-*` (or `/tmp/mxtp-v-*`) runtime sockets and `target/verify/<run-id>/world/`.
- **Preserves** `target/verify/<run-id>/evidence/`, `hub.log`, and `state.json` — verify `evidencePreserved: true` in its JSON output and confirm the proof files still exist on disk after cleanup.

After a Desktop or local Site verification run, stop only the process you started using its saved PID file (never kill by process name):
- `kill "$(cat target/verify/<run-id>/evidence/desktop/desktop.pid)"`

After an aborted Playwright or VM run, stop leftovers strictly by saved PID files:
- `kill $(cat target/verify/<run>/worlds/*/hub.pid)`
- `kill $(cat target/verify/<run>/worlds/*/vms/*/qemu.pid)`

Prune old runs keeping the newest two:
- `ls -1dt target/verify/2*/ | tail -n +3 | xargs -r rm -rf`

## Helpers

All helper scripts ship executable inside `.agents/skills/verify/bin/`:

- `.agents/skills/verify/bin/control-mixtape` — main CLI (`launch`, `doctor`, `browser`, `ardia`, `hub-cli`, `pair`, `mxtp`, `git`, `cleanup`). Run without arguments for usage.
- `.agents/skills/verify/bin/daemon.mjs` — detached world supervisor started automatically by `control-mixtape launch` (do not invoke directly).
- `.agents/skills/verify/bin/verify-desktop` (backed by `verify_desktop_runner.py`, unit-tested by `python3 -B -m unittest discover -s .agents/skills/verify/bin -p 'test_*.py'`) — real-binary Mixtape Desktop visual verification harness for headless Linux / CI (`--mode linux-headless`), active Linux Wayland/Hyprland (`--mode linux-live`), and macOS (`--mode macos`).

## Maintain

Keep the feature map honest in the same commit as every behavior change:

- **New or changed route, screen, Desktop/Overlay/Site/Docs surface, CLI command, or behavior:** update its feature file in `.agents/skills/verify/features/` (`Routes` for hub routes, `Sub-features`, `How to get to it (user POV)`, `Driving it with control-mixtape` or real-target capture steps, `Journeys`, `Evidence`, `Gaps`, `Gotchas`) and add/update its journey. Keep `features/` routes aligned with `internal/web/server.go` and `internal/hubapi/router.go`.
- **Removed feature:** remove its journeys and feature-map entries so no dead routes remain in `features/`.
- **Traps & flaky waits:** record anything that tripped you up in that feature's `Gotchas`.
- **Closed gaps:** remove closed items from `Gaps`; promote persistent gaps to `documents/strategy.md`'s debt register.
- **Update/signing logic changed:** extend the bounded model test in `internal/client/security_regression_test.go`.
- **Regular maintenance:** run `/maintain-verification-skill` periodically to audit routes, driving recipes, baselines, and open gaps across all feature files.
