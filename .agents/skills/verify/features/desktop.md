# Mixtape Desktop (`desktop/`)

Mixtape Desktop is a two-process Pure-Go Gio native desktop app (`mixtape-desktop` resident daemon + disposable `mixtape-desktop-ui` Gio UI child; zero WebKit, zero GTK3, zero `WKWebView`) rendering all 14 Mixtape surfaces natively via shared `internal/core/ui` + `internal/ui` + Hub `/api/ui/*`, with instant frame-0 local cache, live Hub `/api/ui/screen` & `/api/ui/action` + `/ui/events` SSE sync, a native `/_desktop/this-machine` view, a system tray with close-to-tray + reopen lifecycle, and a single-instance Unix `control.sock`.

## Sub-features
- **Pure-Go Gio Native UI & shared `internal/core/ui` + `internal/ui` (`desktop/cmd/mixtape-desktop-ui/`, `desktop/internal/nativeui/`)**:
  - Instant frame-0 local cache (`LocalCache` + `ui.BuildLocalScreen`) paired with live Hub JSON screen loading (`GET /api/ui/screen`), masked CSRF (`GET /api/ui/csrf`), mutations (`POST /api/ui/action`), and live SSE refresh (`GET /ui/events`).
  - Unified passkey sign-in (`/auth/app/start` → `/auth/app/approve/{id}` → `/auth/app/poll`) and sensitive-action confirmation (`/auth/app/confirm/start` → `/auth/app/confirm/poll`), persisting the session cookie in `0600` `session.json` inside a `0700` state directory via symlink-refusing `safefs` I/O.
  - Zero WebKit, zero GTK3, zero `WKWebView` linked in either binary (`ldd` on Linux, `otool -L` on macOS).
  - Native Tactile Studio Light (`#F5F2EB`) and Dark (`#0D0C10`) themes with embedded `Alfa Slab One`, `Inter`, and `IBM Plex Mono` fonts.
- **Native `/_desktop/this-machine` view (`desktop/internal/nativeui/this_machine.go`)**:
  - Machine sync status, one-click Sync now, App updates card (Check now, Update, Restart to update), App themes (`herdr-desktop`, `t3` Auto/Light/Dark), Work Board remote actions toggle, Herdr Desktop & T3 Code overlay toggles, Cookie Sync readiness, and Linux Polkit Fingerprint / Touch ID helper setup (`desktop/cmd/mixtape-passkey-helper/`).
  - Unpaired onboarding & 3-mode Hub Setup Wizard (`desktop/internal/app/setup.go`, `desktop/internal/app/install.go`): Tailscale, Cloudflare Tunnel, and Local (`http://localhost:7443`), plus local-Hub auto-pair and startup auto-heal.
- **Resident daemon, single-instance `control.sock` & close-to-tray lifecycle (`desktop/cmd/mixtape-desktop/`, `desktop/internal/app/`, `desktop/internal/control/`, `desktop/internal/tray/`)**:
  - Resident daemon binds `$XDG_RUNTIME_DIR/mixtape-desktop.sock` (fallback `${XDG_STATE_HOME:-$HOME/.local/state}/mixtape-desktop/control.sock`) with peer-UID checks, handling `open /<safe-path>`, `pair mixtape://pair?...`, and allowlisted Linux display-env handoff.
  - Closing the OS window exits the disposable `mixtape-desktop-ui` child cleanly so the OS kernel immediately reclaims UI/GPU RAM while the resident `mixtape-desktop` daemon stays alive in the tray and respawns `mixtape-desktop-ui` on `open /` or tray reopen.

## How to get to it (user POV)
- Launch `mixtape-desktop` from the app launcher or freshly built Go binary (`target/debug/mixtape-desktop` alongside `target/debug/mixtape-desktop-ui`).
- Navigate across all 14 surfaces in the native Tactile Studio left rail (including **"This machine"** at `/_desktop/this-machine`), or trigger navigation via `control.sock` (for example from the T3 Code / Herdr overlay **"Open Hub"** action).
- Close the window to tray and reopen from the tray menu or `control.sock`.

## Real-target verification (mandatory gate)
**Go unit tests and offscreen widget renders (`(cd desktop && go test -race -count=1 ./...)`, `render_test.go`, or toy demo structs) NEVER satisfy `$verify` or merge proof.**

Use `.agents/skills/verify/bin/verify-desktop` as the primary verification command on both headless Linux / CI and macOS:

```sh
# Headless Linux / CI (auto-selects real-instance disposable snapshot when present, else synthetic):
.agents/skills/verify/bin/verify-desktop --run-id "desktop-$(date +%s)" --mode linux-headless --source auto --viewport 1280x760

# Active Linux Wayland/Hyprland desktop (isolated Hub + HOME + control.sock):
.agents/skills/verify/bin/verify-desktop --run-id "desktop-$(date +%s)" --mode linux-live --source auto --viewport 1280x760

# macOS Aqua session (CGO_ENABLED=1 binaries + screencapture -l + otool -L + vmmap):
.agents/skills/verify/bin/verify-desktop --run-id "desktop-$(date +%s)" --mode macos --source auto --viewport 1280x760
```

What `verify-desktop` enforces end to end:
1. **Allowlist-only real-instance snapshot (`--source auto|real-instance|synthetic`):** When `real-instance` is active (default via `auto` whenever `~/.local/state/mixtape-hub` and `~/Knowledge` exist), creates a disposable read-only non-secret snapshot containing ONLY allowlisted metadata (`settings.json` forced to `push_after_save=false` while preserving `cookies` enabled state, `machines.json`, `proposals.json`, `dream-runs.json`, `auto-review.json`, `flag-acks.json`, `clients.json` with all `token_hash`/secret fields scrubbed to synthetic placeholders while preserving non-secret cookie consent and discovered-domain metadata, `brought-in/`, `agents/`, `routines/`, `mcp-servers/`, `board/{contexts,previews,state.json}`, scrubbed metadata-only `cookies/index.json` with zero cookie values, `artifacts/{generation,sites}`), plus a copy of `~/Knowledge` with all git remotes stripped and an empty `Projects/` dir. Strictly excludes `keystore/`, `passkeys.json`, `sessions.json`, `cli-tokens.json`, `gateway-tokens.json`, `cookies/vault/`, `artifacts/grant.key`, `artifacts/blobs/`, and `delegation*.json`. Every `.json` copy fails closed on malformed JSON (never falling back to raw copy) and a pre-launch safety assertion verifies zero `.age`, `keystore*`, `*.key`, `cookies/vault/`, or forbidden state files exist anywhere inside the disposable snapshot before starting Hub. When `cookies_enabled` is true (`cookies_metadata_only: true`), the runner also verifies that both Web Hub and Desktop `/api/ui/screen` render the enabled `/cookies` screen (no off-state banner) and expose `Cookies` in Home/rail navigation. Pairs an isolated `HOME` via real `mxtp pair` + `mxtp run`, and authenticates through `/auth/app/start` → virtual passkey approve → `/auth/app/poll`.
2. Builds real `mixtape-desktop` and `mixtape-desktop-ui` binaries and verifies zero WebKit / GTK3 dynamic links (`ldd` / `otool -L`).
3. **Paired side-by-side Web Hub vs Desktop captures:** Captures Playwright Web Hub reference PNGs (`web-<slug>-<theme>.png`) against the **exact same** disposable Hub at `--viewport` (default `1280x760`) plus narrow responsive (`720x760`, `web-home-dark-narrow.png` & `web-skills-dark-narrow.png`), then drives Desktop routes over isolated `control.sock`, verifies real HTTP `200` `/api/ui/screen` responses, captures matching Desktop compositor/window PNGs (`<slug>-<theme>.png`, `home-dark-narrow.png`, `skills-dark-narrow.png`, plus signed-out onboarding), and rejects blank/solid-color PNGs via pixel-variance checks.
4. Verifies close-to-tray + reopen (window close → UI child exits cleanly while daemon stays alive → `control.sock` `open /` respawns UI → captures `reopen-<theme>.png`), records `smaps_rollup` PSS/RSS (Linux) or `vmmap --summary` `phys_footprint` (macOS), and unconditionally deletes the disposable snapshot and every spawned PID while preserving `target/verify/<run-id>/evidence/desktop/*.png` and sanitized `summary.json`.
5. **Independent reviewer side-by-side inspection:** Both the implementer and the reviewer **MUST** independently open and compare the preserved paired `web-*.png` vs `*.png` screenshots in `target/verify/<run-id>/evidence/desktop/` via `read_file` at both laptop (`1280×760`) and narrow (`720×760`) viewports before marking a PR Ready or merging.

## Gotchas
- Build both `mixtape-desktop` (`CGO_ENABLED=0` on Linux, `CGO_ENABLED=1` on macOS) and `mixtape-desktop-ui` (`CGO_ENABLED=1`, adding `-tags novulkan` on Linux when Vulkan headers are absent).
- Never pass a long `XDG_RUNTIME_DIR` to isolated Hyprland: Unix socket paths are limited to 108 bytes, so `verify-desktop` places its isolated runtime directory under `/tmp/mvd-*/r`.
- Local HTTP Hub cookie mismatch: `internal/hubapi/state.go` uses cookie name `mixtape` (not `__Host-mixtape`) on `http://localhost:*`, while `desktop/internal/nativeui/hubclient.go` currently sends `__Host-mixtape`. `verify-desktop` detects and records `local_http_cookie_mismatch_detected` in `summary.json` while bridging the local loopback telemetry proxy so live `/api/ui/screen` responses can still be verified end to end.
- **macOS Screen Recording TCC & lock preflight:** Before building or launching Hub/Desktop in `--mode macos`, `verify-desktop` checks `CGPreflightScreenCaptureAccess()`, `CGSSessionScreenIsLocked`, and `launchctl managername`. If Screen Recording TCC is denied (common over SSH `Background` sessions unless `sshd-keygen-wrapper` is granted **Screen & System Audio Recording** in System Settings → Privacy & Security) or the screen is locked, it writes `summary.json` with `ok: false`, `unverified: true`, and `reason: "UNVERIFIED (...)"` and exits cleanly with code **`2`**. Run inside an authorized local Aqua terminal or grant Screen Recording to `sshd-keygen-wrapper` / your terminal app to capture real macOS PNGs.
- **Headless / missing-host fallback:** On Linux hosts with Hyprland + `grim` installed, `--mode linux-headless` runs real-binary visual verification directly without a physical monitor. If a host lacks both an active display and headless Hyprland/macOS Aqua, report `UNVERIFIED (no display)` and keep the PR in draft — never substitute unit-test renders.
