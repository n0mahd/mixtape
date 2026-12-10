# Mixtape Desktop (`desktop/`)

Mixtape Desktop is a Tauri v2 single-window app hosting two isolated child webviews (`"hub"` on the paired hub's origin and `"main"` for `"This machine"` / first-run onboarding), a system tray icon with close-to-tray lifecycle, and a single-instance Unix `control.sock`.

## Sub-features
- Cold launch into the paired Hub view (`"hub"`) or unpaired onboarding view (`"main"`).
- Docked `"This machine"` child webview (`"main"`) positioned beside the live Hub navigation rail (`204px` wide / `184px` medium / `52px` compact top bar) with flush 1px seam alignment and synced Light/Dark theme (`sync_hub_theme`).
- Single-instance Unix control socket (`$XDG_RUNTIME_DIR/mixtape-desktop.sock`, fallback `${XDG_STATE_HOME:-$HOME/.local/state}/mixtape-desktop/control.sock`) handling `open /`, `open /_desktop/this-machine`, `open /cookies`, `open /skills`, and `pair mixtape://pair?...`.
- Close-to-tray behavior: closing the OS window hides it while keeping the tray process alive; reopening via `control.sock` (`open /` or `open /_desktop/this-machine`) or tray click restores the exact requested pane without unhiding `"main"` over `"hub"`.
- Native passkey prompt & zero-terminal pairing/cookie/overlay actions.

## How to get to it (user POV)
- Launch `mixtape-desktop` from the app launcher or binary (`desktop/target/debug/mixtape-desktop`).
- Click `"This machine"` in the Hub rail (`/_desktop/this-machine`) or click `"Open Hub"` from the T3 Code overlay (which drives `control.sock`).
- Close the window to tray and reopen from the tray menu or `control.sock`.

## Real-target verification (mandatory gate)
Unit tests (`cargo test --manifest-path desktop/Cargo.toml`) NEVER satisfy `$verify` on their own. Follow `## Desktop & Overlay Visual Verification` in `../SKILL.md`:

1. Build the real binary (`cargo build --manifest-path desktop/Cargo.toml --bin mixtape-desktop`) and launch it on a real display (local Wayland/Hyprland preserving `WAYLAND_DISPLAY`, `HYPRLAND_INSTANCE_SIGNATURE`, `XDG_RUNTIME_DIR`; macOS Aqua session; or a linked desktop host).
2. Drive every affected path via `control.sock` (`open /`, `open /_desktop/this-machine`, `open /cookies`, etc.) and verify the close-to-tray + reopen path.
3. Capture exact window PNGs via `hyprctl clients -j` + `grim -g` (Linux) or `screencapture -l` (macOS) covering cold launch, every affected screen/tab, Light & Dark themes, post-tray reopen, and a zoomed rail/content seam crop.
4. Open and visually inspect **every** PNG with `read_file` confirming zero clipped borders, zero overlapping/bleeding panes, correct active tab/rail state, correct Light & Dark colors, legible webfonts, and zero console/runtime errors in `desktop.log`.
5. Stop only the spawned process via its saved `desktop.pid`.

## Gotchas
- On GTK3/Linux, calling `window.show_all()` on reopen can inadvertently unhide the `"main"` child webview on top of `"hub"` — always include close-to-tray + `open /` + `open /_desktop/this-machine` captures after any window/visibility change.
- Always inspect a 3× zoomed crop of the sidebar/content seam (`x=184` / `x=204`); subtle 1–2px offsets or clipped borders are easy to miss at 1× scale.
- **Headless fallback:** If no graphical display and no linked desktop host is reachable, report `UNVERIFIED (no display)` and keep the PR in draft — never mark visually verified.
