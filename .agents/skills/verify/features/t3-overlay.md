# T3 Code Overlay (`crates/mixtape-client/src/t3_overlay/`)

The zero-fork T3 Code Overlay (`mxtp t3-overlay`) runs a loopback ML-DSA-44 signed custom-frontend proxy over T3 Code's live UI (`t3code://app`), injecting a closed Shadow-DOM Mixtape pill and slide-over drawer (`/__mixtape__/overlay.js` + shared non-DOM `/__mixtape__/overlay-core.js`) backed by a strict Host/Origin/Bearer loopback API (`/__mixtape__/api/*`) and a shared `0600` `~/.local/state/mixtape-client/run/overlay-session.json` file.

## Sub-features
- **CLI & service lifecycle**: `mxtp t3-overlay enable [--port 47391] [--configure-t3-desktop]` / `disable` / `status [--json]` / `serve` managing the shared user service (`mxtp-t3-overlay.service` / `dev.mxtp.t3-overlay.plist`) and T3 `desktop-settings.json` custom frontend URL.
- **Herdr Overlay coexistence**: `mxtp t3-overlay disable` keeps the shared loopback service running when `mxtp herdr-overlay` is still enabled (stopping and removing it only when neither overlay needs it).
- **Shared client core & session**: serves `/__mixtape__/overlay-core.js` (identical source of truth to Herdr's `mods/mixtape-overlay/overlay-core.js`) and writes `0600` `~/.local/state/mixtape-client/run/overlay-session.json`; handles SWR caching, Review & Bring-in actions, benign `requires` skip filtering (`is_benign_requires_skip`), and stripped-origin CORS rules for `t3code://app`.
- **Docked pill & slide-over drawer**: docked Mixtape pill visible inside the real T3 Code desktop window (`t3code://app`) in both Dark and Light themes; slide-over drawer with Skills, Instructions, Memory, Hooks, MCP (and optional Subagents/Artifacts) tabs, optimistic updates, `"Open Hub"` desktop socket hand-off, and local sync trigger.
- **Self-hosted webfont**: **`Alfa Slab One`** is self-hosted by the overlay and loaded cleanly under `t3code://app` with zero CORS or CSP failures (`Inter` and `IBM Plex Mono` are CSS fallback font stacks only, not self-hosted overlay font files).

## How to get to it (user POV)
- Enable via Mixtape Desktop `"This machine"` or `mxtp t3-overlay enable`, then open/reload the T3 Code desktop app (`t3code://app`).
- Click the docked Mixtape pill to open the slide-over drawer and switch tabs or toggle Dark/Light theme.

## Real-target verification (mandatory gate)
Unit tests (`cargo test -p mixtape-client`) and standalone HTML mocks NEVER satisfy `$verify` for `t3_overlay/`. Follow `## Desktop & Overlay Visual Verification` in `../SKILL.md`:

1. Confirm `mxtp t3-overlay status --json` reports enabled/running and open the real T3 Code desktop app (`t3code://app` origin).
2. Confirm via T3 Code DevTools / CDP on `t3code://app`:
   - Zero console errors, zero CORS failures (including stripped-origin checks), zero CSP violations.
   - Real self-hosted webfont loading: `document.fonts.check('16px "Alfa Slab One"')` returns `true` (`Inter` and `IBM Plex Mono` are CSS fallback stacks only).
3. Capture real window PNGs (`hyprctl clients -j` + `grim -g` on Hyprland/Wayland, `screencapture -l` on macOS) of both the **docked pill** and the **open drawer** (plus affected tabs) in **Light and Dark** modes.
4. Open and visually inspect **every** PNG with `read_file` for crisp `Alfa Slab One` wordmark, clean contrast, zero clipped borders, zero wrong active tab highlights, and zero overlapping elements.

## Gotchas
- `t3code://app` enforces strict Electron custom-scheme CORS and CSP rules (including stripped `Origin` edge cases) that a `http://127.0.0.1` mock browser tab will NOT reproduce — always verify inside the real T3 Code desktop app.
- Only `Alfa Slab One` is self-hosted in `t3_overlay`; do not assert `document.fonts.check` true for `Inter` or `IBM Plex Mono`.
- **Headless fallback:** If no graphical display and no linked desktop host with T3 Code is reachable, report `UNVERIFIED (no display)` and keep the PR in draft — never mark visually verified.
