# T3 Code Overlay (`crates/mixtape-client/src/t3_overlay/`)

The zero-fork T3 Code Overlay (`mxtp t3-overlay`) runs a loopback ML-DSA-44 signed custom-frontend proxy over T3 Code's live UI (`t3code://app` / `t3code-dev://app`, discovering upstream from `server-runtime.json` including local-interface IPs), injecting three closed Shadow-DOM roots (`/__mixtape__/overlay.js` + shared non-DOM `/__mixtape__/overlay-core.js`) backed by a strict Host/Origin/Bearer loopback API (`/__mixtape__/api/*`), sandboxed HMAC-grant board preview serving (`/__mixtape__/board-preview/{grant}/{file}`), and a shared `0600` `~/.local/state/mixtape-client/run/overlay-session.json` file.

## Sub-features
- **CLI & service lifecycle**: `mxtp t3-overlay [serve] [--port 47391]` / `enable [--port 47391] [--configure-t3-desktop]` / `disable` / `status [--json]` managing the shared user service (`mxtp-t3-overlay.service` / `dev.mxtp.t3-overlay.plist`) and T3 `desktop-settings.json` custom frontend URL.
- **Herdr Overlay coexistence**: `mxtp t3-overlay disable` keeps the shared loopback service running when `mxtp herdr-overlay` is still enabled (stopping and removing it only when neither overlay needs it).
- **Shared client core, session & Board API**: serves `/__mixtape__/overlay-core.js` (identical source of truth to Herdr's `mods/mixtape-overlay/overlay-core.js`) and writes `0600` `~/.local/state/mixtape-client/run/overlay-session.json`; handles SWR caching, Review & Bring-in actions, benign `requires` skip filtering (`is_benign_requires_skip`), stripped-origin CORS rules for `t3code://app`, and local Live Work Board loopback routes (`GET` `/__mixtape__/api/board` with 2s TTL + monotonic generation invalidation, `POST` `/__mixtape__/api/board/action` with 32 KiB body cap invoking the allowlisted `t3` CLI runner, `GET` `/__mixtape__/api/board/preview/{file}`, `GET` `/__mixtape__/api/board/preview-grant/{file}`, and top-level `GET` `/__mixtape__/board-preview/{grant}/{file}` with 5-minute file-bound HMAC grants and strict `BOARD_PREVIEW_CSP` `sandbox allow-scripts allow-forms`, never `allow-same-origin`).
- **Top-left `MIXTAPE` Home brand button & main-pane Live Work Board stage (`#mixtape-t3-brand-host`, `#mixtape-t3-home-host`)**: replaces T3 Code's `a[aria-label="T3 Code home"]` logo slot when expanded (or docks next to `[data-sidebar-control]` when collapsed) with the cassette mark, `Alfa Slab One` wordmark, and amber waiting-on-you badge (`⌘⇧H` / `Ctrl+⇧H`). Opens a full main-pane Home Work Board stage over `main[data-slot="sidebar-inset"]` with project filter pills, `Refresh`, `+ New chat` (bypassing the Home click intercept), **Needs you** stacked/spread deck (`1`–`9` choice hotkeys, inline replies/workflow signals, native hand-off for approvals/secrets, calm banner when empty), **Working** / **Ready for review** / **Merged — awaiting deploy** / **Done (recent)** sections with router-aware thread jumps, inline sandboxed HTML/image preview embeds, and auto-dismiss on sidebar/SPA navigation.
- **Docked pill, slide-over drawer & lightbox (`#mixtape-t3-overlay-host`)**: top-right docked Mixtape pill (`Alt+M`, Reel/Stripes icon settings popover) visible inside the real T3 Code desktop window (`t3code://app`) in both Dark and Light themes; slide-over drawer with Skills, Instructions, Memory, Hooks, MCP (and optional Subagents/Artifacts) tabs, optimistic updates, `"Open Hub"` desktop socket hand-off, local sync trigger, and full-size sandboxed preview lightbox (`mx-lightbox`, layered `Escape` close: lightbox → settings → drawer → Home).
- **Self-hosted webfont**: **`Alfa Slab One`** is self-hosted by the overlay and loaded cleanly under `t3code://app` with zero CORS or CSP failures (`Inter` and `IBM Plex Mono` are CSS fallback font stacks only, not self-hosted overlay font files).

## How to get to it (user POV)
- Enable via Mixtape Desktop `"This machine"` or `mxtp t3-overlay enable`, then open/reload the T3 Code desktop app (`t3code://app`).
- Click the top-left `MIXTAPE` Home button (or press `⌘⇧H` / `Ctrl+⇧H`) to open the main-pane Live Work Board stage; click the top-right docked Mixtape pill (or press `Alt+M`) to open the slide-over drawer, switch tabs, or open the Reel/Stripes settings popover.

## Real-target verification (mandatory gate)
Unit/integration tests (`cargo test -p mixtape-client --test main t3_overlay board`) and standalone HTML mocks NEVER satisfy `$verify` for `t3_overlay/`. Follow `## Desktop & Overlay Visual Verification` in `../SKILL.md`:

1. Run `cargo test -p mixtape-client --test main t3_overlay board` (covers `t3_overlay.rs`, `board.rs` routes/grants/cache, and `board_ui.rs` zero-`innerHTML`/iframe-sandbox/Node VM UI suite), confirm `mxtp t3-overlay status --json` reports enabled/running, and open the real T3 Code desktop app (`t3code://app` origin).
2. Confirm via T3 Code DevTools / CDP on `t3code://app`:
   - Zero console errors, zero CORS failures (including stripped-origin checks), zero CSP violations.
   - Real self-hosted webfont loading: `document.fonts.check('16px "Alfa Slab One"')` returns `true` (`Inter` and `IBM Plex Mono` are CSS fallback stacks only).
   - `GET` `/__mixtape__/api/board` succeeds and any rendered HTML preview iframe loads `/__mixtape__/board-preview/~…` with `sandbox="allow-scripts allow-forms"` (zero `allow-same-origin`).
3. Capture real window PNGs (`hyprctl clients -j` + `grim -g` on Hyprland/Wayland, `screencapture -l` on macOS) in **Light and Dark** modes covering:
   - Top-left `MIXTAPE` Home brand button + top-right docked pill (in both **expanded** and **collapsed** sidebar states, confirming zero overlap with `[data-sidebar-control]` or titlebar controls).
   - Open **Home Work Board** stage (`⌘⇧H` / `Ctrl+⇧H`: header clearance, Needs You deck or calm banner, phase workstreams, `+ New chat` & thread jump, and preview embed/lightbox when present).
   - Open **slide-over drawer** (`Alt+M`, affected tabs, and Reel/Stripes settings popover).
4. Open and visually inspect **every** PNG with `read_file` for crisp `Alfa Slab One` wordmark, clean contrast, zero clipped borders, zero wrong active tab highlights, and zero overlapping elements.

## Gotchas
- `t3code://app` enforces strict Electron custom-scheme CORS and CSP rules (including stripped `Origin` edge cases) that a `http://127.0.0.1` mock browser tab will NOT reproduce — always verify inside the real T3 Code desktop app.
- Only `Alfa Slab One` is self-hosted in `t3_overlay`; do not assert `document.fonts.check` true for `Inter` or `IBM Plex Mono`.
- **Headless fallback:** If no graphical display and no linked desktop host with T3 Code is reachable, report `UNVERIFIED (no display)` and keep the PR in draft — never mark visually verified.
