# T3 Code Overlay (`crates/mixtape-client/src/t3_overlay/`)

The zero-fork T3 Code Overlay (`mxtp t3-overlay`) runs a loopback ML-DSA-44 signed custom-frontend proxy over T3 Code's live UI (`t3code://app`), injecting a closed Shadow-DOM Mixtape pill and slide-over drawer (`/__mixtape__/overlay.js`) backed by a strict Host/Origin/Bearer loopback API (`/__mixtape__/api/*`).

## Sub-features
- `mxtp t3-overlay enable` / `disable` / `status --json` onboarding and user service lifecycle.
- Docked Mixtape pill visible inside the real T3 Code desktop window (`t3code://app`) in both Dark and Light themes.
- Slide-over drawer with Skills, Instructions, Memory, Hooks, MCP (and optional Subagents/Artifacts) tabs, optimistic updates, `"Open Hub"` desktop socket hand-off, and local sync trigger.
- Self-hosted webfonts (`Alfa Slab One`, `Inter`, `IBM Plex Mono`) loaded cleanly under `t3code://app` with zero CORS or CSP failures.

## How to get to it (user POV)
- Enable via Mixtape Desktop `"This machine"` or `mxtp t3-overlay enable`, then open/reload the T3 Code desktop app (`t3code://app`).
- Click the docked Mixtape pill to open the slide-over drawer and switch tabs or toggle Dark/Light theme.

## Real-target verification (mandatory gate)
Unit tests (`cargo test -p mixtape-client`) and standalone HTML mocks NEVER satisfy `$verify` for `t3_overlay/`. Follow `## Desktop & Overlay Visual Verification` in `../SKILL.md`:

1. Confirm `mxtp t3-overlay status --json` reports enabled/running and open the real T3 Code desktop app (`t3code://app` origin).
2. Confirm via T3 Code DevTools / CDP on `t3code://app`:
   - Zero console errors, zero CORS failures, zero CSP violations.
   - Real webfont loading: `['Alfa Slab One', 'Inter', 'IBM Plex Mono'].map(f => [f, document.fonts.check('16px "' + f + '"')])` returns `true` for all three fonts.
3. Capture real window PNGs (`hyprctl clients -j` + `grim -g` on Hyprland/Wayland, `screencapture -l` on macOS) of both the **docked pill** and the **open drawer** (plus affected tabs) in **Light and Dark** modes.
4. Open and visually inspect **every** PNG with `read_file` for crisp webfonts, clean contrast, zero clipped borders, zero wrong active tab highlights, and zero overlapping elements.

## Gotchas
- `t3code://app` enforces strict Electron custom-scheme CORS and CSP rules that a `http://127.0.0.1` mock browser tab will NOT reproduce — always verify inside the real T3 Code desktop app.
- **Headless fallback:** If no graphical display and no linked desktop host with T3 Code is reachable, report `UNVERIFIED (no display)` and keep the PR in draft — never mark visually verified.
