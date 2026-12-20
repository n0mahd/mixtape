# Mixtape Desktop (`desktop/`)

Mixtape Desktop is a two-process Go desktop app hosting the paired hub inside a single `"hub"` webview — including the native `/_desktop/this-machine` Hub tab (`internal/webviews/templates/desktop_this_machine.html`, `static/this-machine.js`) wired to a strictly origin/path-scoped `window.__MIXTAPE_DESKTOP__` IPC bridge — plus unpaired onboarding & offline fallback (`desktop/ui/`), a system tray icon with close-to-tray lifecycle, and a single-instance Unix `control.sock`.

## Sub-features
- **Single `"hub"` webview & native `/_desktop/this-machine` tab** (`desktop/src/hub_window.rs`):
  - Cold launch into the paired Hub (`"hub"`) or unpaired onboarding / Hub Setup Wizard (`desktop/ui/`). The retired dual-webview docked `"main"` pane is gone: `"This machine"` now renders natively inside the Hub rail and content area at `/_desktop/this-machine`.
  - `ACTIVE_CLIENT_ID` tracks and refreshes the appended `MixtapeClient/<id>` product token on the constant `MixtapeDesktop/2` User-Agent (deferring webview recreation via `wait_for_post_pair_settlement` / `preserve_busy_hub_webview` so active passkey ceremonies and `SignInSync` settlement are never interrupted).
- **App themes, overlay toggles, in-app updates & Linux Polkit helper (on `/_desktop/this-machine`)**:
  - Calm **App updates** card (`#app-updates`, supporting `#app-updates` hash focus/highlight without clipping the masthead): shows current `Mixtape Desktop vX.Y.Z` status, quiet **Check now**, primary **Update**, and **Restart to update** (zero GitHub/Release notes links; collapsed **Advanced** CLI fallback only when externally managed).
  - Unified bottom-left sidebar update button & popover (`#rail-update`, `#rail-update-btn`, `#rail-update-pop` in `base.html`/`mixtape.js`): replaces the legacy **This machine** rail dot; queries `window.__MIXTAPE_DESKTOP__.getUpdateStatus()` + `GET /updates/status` once on load on non-artifact paired Hub pages; 100% hidden when up to date; clicking **Restart to update** invokes `restartToUpdate()` directly from any page.
  - Compact plain update strip (`#app-updates-bar`) in unpaired/offline `desktop/ui/` wired to `invoke("get_update_status" | "check_for_updates" | "install_app_update" | "restart_to_update")` and `"update-status-changed"` / `"focus-app-updates"` Desktop IPC events (zero GitHub/Release notes links).
  - One-click **App themes** switches for `herdr-desktop` (Herdr Look + Tactile Studio Light/Dark themes) and `t3` (T3 Code dual-mode `mixtape.json` theme), including `Auto / Light / Dark` mode toggles, `Add to picker`, and `Remove`.
  - One-click **Work Board remote replies** toggle (`set_board_remote_actions` → `mxtp board remote-actions enable|disable` + best-effort `mxtp board sync`), plus `#work-board` hash-focus mode (`#tm-back-board`, `#tm-focus-bar-board`) with graceful CLI fallback on older Desktop binaries.
  - One-click **Herdr Desktop overlay** (`mxtp herdr-overlay`) and **T3 Code overlay** (`mxtp t3-overlay`) enable/disable/status toggles, plus `#browser-signins` hash-focus mode (`#tm-back-cookies`, `#tm-focus-bar`) and the unpaired local-Hub banner (`#tm-unpaired-banner` / `connect_local_hub`, which disables local controls when `paired === false`).
  - Linux Polkit Fingerprint / Touch ID helper setup (`desktop/src/linux_helper.rs`, `mixtape_passkey_helper`), uniquely allowed on both `/_desktop/this-machine` and `/settings`.
- **Zero-terminal macOS & Linux Hub Setup Wizard (`desktop/src/setup.rs`, `desktop/src/install.rs`)**:
  - Guided local Hub setup with 3 reach modes: **Tailscale**, **Cloudflare Tunnel**, and **This computer only (local)** (`http://localhost:7443`), plus paired-machine onboarding and native `dev.mxtp.hub.plist` / systemd user-service management.
- **Local-Hub auto-pair, unpaired guard & startup auto-heal**:
  - Unpaired guard & `connect_local_hub` detect and connect an already-running local hub cleanly.
  - Post-passkey auto-pair pairs the local machine automatically after first-run passkey enrolment.
  - Startup auto-heal (`StartupPlan`) reconciles stale services, missing local pairings, or offline transitions on cold launch.
- **Single-instance Unix control socket & CLI args** (`$XDG_RUNTIME_DIR/mixtape-desktop.sock`, fallback `${XDG_STATE_HOME:-$HOME/.local/state}/mixtape-desktop/control.sock`): handles `open /`, `open /_desktop/this-machine`, `open /cookies`, `open /skills`, `pair mixtape://pair?...`, and startup CLI args (`--open-path <path>`, `mixtape://pair?...`).
- **Tray Home/Reload recovery, updates, close-to-tray & automatic stuck-document escape**:
  - Tray menu exposes **Open Mixtape**, **Home** (paired-only; forces `"hub"` to `/`), **Reload** (paired-only; native `wv.reload()` on hub origin or `/` if drifted off-origin), **This machine**, **Check for updates…** (or **Update available** / **Restart to finish update**; opens `/_desktop/this-machine#app-updates` when paired or emits `focus-app-updates` to `"main"` when unpaired), **Open Mixtape in browser**, **Sync now / Syncing…**, and **Quit Mixtape**.
  - Closing the OS window hides it while keeping the tray process alive. Unhiding an existing `"hub"` with no explicit target (`Open Mixtape`, macOS Dock reopen, or `control.sock` `open` / `open /`) runs `plan_existing_hub_recovery`: it preserves healthy routes, `/setup/<token>`, `/a...`, `/s...`, and active passkey ceremonies (`__MIXTAPE_PASSKEY_BUSY__`), while automatically recovering off-origin/`about:blank` or non-HTML/broken-DOM documents back to `/`. Only tray **Home** forces `/` unconditionally.
- **Chromeless keyboard navigation (`desktop/ui/passkey-bridge.js`)**: on the paired Hub origin, `Cmd/Ctrl+R` and `F5` reload globally; `Alt+ArrowLeft` / `Cmd+[` navigate back and `Alt+Home` navigates to `/` (both skipped when focus is inside `<input>`, `<textarea>`, `<select>`, or `contenteditable`).
- **Native passkey prompt & Apple HIG icon**: native Touch ID / platform passkey integration (`desktop/src/passkey.rs`, `passkey_prompt.rs`), Linux Polkit helper (`desktop/src/linux_helper.rs`), and crisp `1024px` Apple HIG macOS icon for Dock / Cmd+Tab.

## How to get to it (user POV)
- Launch `mixtape-desktop` from the app launcher or binary (`desktop/target/debug/mixtape-desktop`).
- Click **"This machine"** in the Hub rail (`/_desktop/this-machine`) to manage sync, App themes (`herdr-desktop`, `t3`), Herdr/T3 overlay toggles, and Cookie Sync readiness, or click **"Open Hub"** from the T3 Code / Herdr overlay (which drives `control.sock`).
- Close the window to tray and reopen from the tray menu or `control.sock`.

## Real-target verification (mandatory gate)
Unit tests (`(cd desktop && go test -race -count=1 ./...)`) NEVER satisfy `$verify` on their own. Follow `## Desktop & Overlay Visual Verification` in `../SKILL.md`:

1. Build the real binary (`(cd desktop && go build ./cmd/mixtape-desktop && go build ./cmd/mixtape-desktop-ui)`, which embeds `desktop/ui/` directly) and launch it on a real display (local Wayland/Hyprland preserving `WAYLAND_DISPLAY`, `HYPRLAND_INSTANCE_SIGNATURE`, `XDG_RUNTIME_DIR`; macOS Aqua session; or a linked desktop host).
2. Drive every affected path via `control.sock` (`open /`, `open /_desktop/this-machine`, `open /cookies`, etc.), verify close-to-tray + reopen (stuck-document escape preserves healthy routes on `open /` while recovering broken/off-origin documents to `/`), test tray **Reload** and **Home** recovery items, and verify chromeless keyboard shortcuts (`Cmd/Ctrl+R`, `F5`, `Alt+ArrowLeft`/`Cmd+[`, `Alt+Home`, plus editable-field guard).
3. Capture exact window PNGs via `hyprctl clients -j` + `grim -g` (Linux) or `screencapture -l` (macOS) covering cold launch, native `/_desktop/this-machine` (App themes Auto/Light/Dark/Add-to-picker/Remove + Herdr/T3 overlay toggles), Hub Setup Wizard / unpaired onboarding when touched, Light & Dark themes, and post-tray reopen.
4. Open and visually inspect **every** PNG with `read_file` confirming zero clipped borders, flush Hub rail alignment, correct active rail highlight, crisp `1024px` icon rendering (when icon assets change), correct Light & Dark colors, legible webfonts, and zero console/runtime errors in `desktop.log`.
5. Stop only the spawned process via its saved `desktop.pid`.

## Gotchas
- Build both `mixtape-desktop` and `mixtape-desktop-ui` from `desktop/` (embedded `desktop/ui/` assets are compiled in directly).
- The `window.__MIXTAPE_DESKTOP__` IPC bridge is strictly origin- and path-scoped: write actions (including `checkForUpdates`, `installAppUpdate`, and `restartToUpdate`) are restricted to the paired Hub's `/_desktop/this-machine` (and `install_linux_passkey_helper` on `/_desktop/this-machine` and `/settings`); other non-artifact paired Hub pages receive ONLY read-only `getUpdateStatus()`; and untrusted artifact/preview paths (`/a/...`, `/s/...`, `/board/preview/...`) and other origins receive zero Desktop IPC capabilities. Test that no untrusted path or origin receives Desktop IPC capabilities.
- Verify close-to-tray + `open /` (recovery/preserve) + tray **Home**/**Reload** + `open /_desktop/this-machine` after any window/visibility change so GTK3/Wayland or macOS window restoration never shows a blank view or stuck document.
- **Headless fallback:** If no graphical display and no linked desktop host is reachable, report `UNVERIFIED (no display)` and keep the PR in draft — never mark visually verified.
