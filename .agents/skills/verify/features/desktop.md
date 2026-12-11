# Mixtape Desktop (`desktop/`)

Mixtape Desktop is a Tauri v2 single-window app hosting the paired hub inside a single `"hub"` webview — including the native `/_desktop/this-machine` Hub tab (`crates/mixtape-web/templates/desktop_this_machine.html`, `static/this-machine.js`) wired to a strictly origin/path-scoped `window.__MIXTAPE_DESKTOP__` IPC bridge — plus unpaired onboarding & offline fallback (`desktop/ui/`), a system tray icon with close-to-tray lifecycle, and a single-instance Unix `control.sock`.

## Sub-features
- **Single `"hub"` webview & native `/_desktop/this-machine` tab** (`desktop/src/hub_window.rs`):
  - Cold launch into the paired Hub (`"hub"`) or unpaired onboarding / Hub Setup Wizard (`desktop/ui/`). The retired dual-webview docked `"main"` pane is gone: `"This machine"` now renders natively inside the Hub rail and content area at `/_desktop/this-machine`.
  - `ACTIVE_CLIENT_ID` refreshes the `MixtapeDesktop/2+` User-Agent token when client identity changes so the Hub always recognises the local desktop client.
- **App themes & overlay toggles (on `/_desktop/this-machine`)**:
  - One-click **App themes** switches for `herdr-desktop` (Herdr Look + Tactile Studio Light/Dark themes) and `t3` (T3 Code dual-mode `mixtape.json` theme).
  - One-click **Herdr Desktop overlay** (`mxtp herdr-overlay`) and **T3 Code overlay** (`mxtp t3-overlay`) enable/disable/status toggles.
- **Zero-terminal macOS & Linux Hub Setup Wizard (`desktop/src/setup.rs`, `desktop/src/install.rs`)**:
  - Guided local Hub setup (Tailscale or standalone passkey-only + tunnel), paired-machine onboarding, and native `dev.mxtp.hub.plist` / systemd user-service management.
- **Local-Hub auto-pair, unpaired guard & startup auto-heal**:
  - Unpaired guard & `connect_local_hub` detect and connect an already-running local hub cleanly.
  - Post-passkey auto-pair pairs the local machine automatically after first-run passkey enrolment.
  - Startup auto-heal (`StartupPlan`) reconciles stale services, missing local pairings, or offline transitions on cold launch.
- **Single-instance Unix control socket** (`$XDG_RUNTIME_DIR/mixtape-desktop.sock`, fallback `${XDG_STATE_HOME:-$HOME/.local/state}/mixtape-desktop/control.sock`) handling `open /`, `open /_desktop/this-machine`, `open /cookies`, `open /skills`, and `pair mixtape://pair?...`.
- **Close-to-tray behavior**: closing the OS window hides it while keeping the tray process alive; reopening via `control.sock` (`open /` or `open /_desktop/this-machine`) or tray click restores the exact requested route cleanly inside `"hub"`.
- **Native passkey prompt & Apple HIG icon**: native Touch ID / platform passkey integration (`desktop/src/passkey.rs`, `passkey_prompt.rs`) and crisp `1024px` Apple HIG macOS icon for Dock / Cmd+Tab.

## How to get to it (user POV)
- Launch `mixtape-desktop` from the app launcher or binary (`desktop/target/debug/mixtape-desktop`).
- Click **"This machine"** in the Hub rail (`/_desktop/this-machine`) to manage sync, App themes (`herdr-desktop`, `t3`), Herdr/T3 overlay toggles, and Cookie Sync readiness, or click **"Open Hub"** from the T3 Code / Herdr overlay (which drives `control.sock`).
- Close the window to tray and reopen from the tray menu or `control.sock`.

## Real-target verification (mandatory gate)
Unit tests (`cargo test --manifest-path desktop/Cargo.toml`) NEVER satisfy `$verify` on their own. Follow `## Desktop & Overlay Visual Verification` in `../SKILL.md`:

1. Build the real binary (`cargo build --manifest-path desktop/Cargo.toml --bin mixtape-desktop`, adding `--features tauri/custom-protocol` when verifying bundled `desktop/ui/` onboarding or the Hub Setup Wizard without a dev server) and launch it on a real display (local Wayland/Hyprland preserving `WAYLAND_DISPLAY`, `HYPRLAND_INSTANCE_SIGNATURE`, `XDG_RUNTIME_DIR`; macOS Aqua session; or a linked desktop host).
2. Drive every affected path via `control.sock` (`open /`, `open /_desktop/this-machine`, `open /cookies`, etc.) and verify the close-to-tray + reopen path.
3. Capture exact window PNGs via `hyprctl clients -j` + `grim -g` (Linux) or `screencapture -l` (macOS) covering cold launch, native `/_desktop/this-machine` (App themes + Herdr/T3 overlay toggles), Hub Setup Wizard / unpaired onboarding when touched, Light & Dark themes, and post-tray reopen.
4. Open and visually inspect **every** PNG with `read_file` confirming zero clipped borders, flush Hub rail alignment, correct active rail highlight, crisp `1024px` icon rendering (when icon assets change), correct Light & Dark colors, legible webfonts, and zero console/runtime errors in `desktop.log`.
5. Stop only the spawned process via its saved `desktop.pid`.

## Gotchas
- Always pass `--features tauri/custom-protocol` when testing release-like bundled `desktop/ui/` assets (unpaired onboarding, offline fallback, or Hub Setup Wizard) so Tauri loads embedded assets instead of expecting a dev URL.
- The `window.__MIXTAPE_DESKTOP__` IPC bridge is strictly origin- and path-scoped to the paired Hub's `/_desktop/this-machine` (explicitly rejecting `/cookies`, `/a/...`, `/s/...`, regular pages, and other origins); test that no other page or origin receives Desktop IPC capabilities.
- Verify close-to-tray + `open /` + `open /_desktop/this-machine` after any window/visibility change so GTK3/Wayland or macOS window restoration never shows a blank view or stale route.
- **Headless fallback:** If no graphical display and no linked desktop host is reachable, report `UNVERIFIED (no display)` and keep the PR in draft — never mark visually verified.
