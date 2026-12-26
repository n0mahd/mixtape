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
# Headless Linux / CI (isolated Hyprland + isolated control-mixtape Hub + real Gio binaries):
.agents/skills/verify/bin/verify-desktop --run-id "desktop-$(date +%s)" --mode linux-headless

# Active Linux Wayland/Hyprland desktop (isolated Hub + HOME + control.sock):
.agents/skills/verify/bin/verify-desktop --run-id "desktop-$(date +%s)" --mode linux-live

# macOS Aqua session (CGO_ENABLED=1 binaries + screencapture -l + otool -L + vmmap):
.agents/skills/verify/bin/verify-desktop --run-id "desktop-$(date +%s)" --mode macos
```

What `verify-desktop` enforces end to end:
1. Launches an isolated `control-mixtape` Hub world (`--run-id <run-id>-hub`), pairs an isolated `HOME` via real `mxtp pair` + `mxtp run`, and authenticates through the real `/auth/app/start` → virtual passkey approve → `/auth/app/poll` flow.
2. Builds real `mixtape-desktop` and `mixtape-desktop-ui` binaries and verifies zero WebKit / GTK3 dynamic links (`ldd` / `otool -L`).
3. Drives routes over the isolated `control.sock`, verifies real HTTP `200` `/api/ui/screen` responses from Hub, captures real compositor/window PNGs (`grim -g` on Linux, `screencapture -l` on macOS) in Light & Dark plus signed-out onboarding, and rejects blank/solid-color PNGs via pixel-variance checks.
4. Verifies close-to-tray + reopen (window close → UI child exits cleanly while daemon stays alive → `control.sock` `open /` respawns UI → captures `reopen-<theme>.png`), records `smaps_rollup` PSS/RSS (Linux) or `vmmap --summary` `phys_footprint` (macOS), and cleans up every spawned PID while preserving `target/verify/<run-id>/evidence/desktop/*.png` and `summary.json`.
5. **Independent reviewer inspection:** Both the implementer and the reviewer **MUST** independently open and inspect the preserved `target/verify/<run-id>/evidence/desktop/*.png` files via `read_file` before marking a PR Ready or merging.

## Gotchas
- Build both `mixtape-desktop` (`CGO_ENABLED=0` on Linux, `CGO_ENABLED=1` on macOS) and `mixtape-desktop-ui` (`CGO_ENABLED=1`, adding `-tags novulkan` on Linux when Vulkan headers are absent).
- Never pass a long `XDG_RUNTIME_DIR` to isolated Hyprland: Unix socket paths are limited to 108 bytes, so `verify-desktop` places its isolated runtime directory under `/tmp/mvd-*/r`.
- Local HTTP Hub cookie mismatch: `internal/hubapi/state.go` uses cookie name `mixtape` (not `__Host-mixtape`) on `http://localhost:*`, while `desktop/internal/nativeui/hubclient.go` currently sends `__Host-mixtape`. `verify-desktop` detects and records `local_http_cookie_mismatch_detected` in `summary.json` while bridging the local loopback telemetry proxy so live `/api/ui/screen` responses can still be verified end to end.
- **macOS Screen Recording TCC & lock preflight:** Before building or launching Hub/Desktop in `--mode macos`, `verify-desktop` checks `CGPreflightScreenCaptureAccess()`, `CGSSessionScreenIsLocked`, and `launchctl managername`. If Screen Recording TCC is denied (common over SSH `Background` sessions unless `sshd-keygen-wrapper` is granted **Screen & System Audio Recording** in System Settings → Privacy & Security) or the screen is locked, it writes `summary.json` with `ok: false`, `unverified: true`, and `reason: "UNVERIFIED (...)"` and exits cleanly with code **`2`**. Run inside an authorized local Aqua terminal or grant Screen Recording to `sshd-keygen-wrapper` / your terminal app to capture real macOS PNGs.
- **Headless / missing-host fallback:** On Linux hosts with Hyprland + `grim` installed, `--mode linux-headless` runs real-binary visual verification directly without a physical monitor. If a host lacks both an active display and headless Hyprland/macOS Aqua, report `UNVERIFIED (no display)` and keep the PR in draft — never substitute unit-test renders.
