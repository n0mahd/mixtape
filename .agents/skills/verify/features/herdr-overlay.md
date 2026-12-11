# Herdr Desktop Overlay (`herdr_overlay.rs`)

Zero-fork native GPUI Mixtape overlay for **Herdr Desktop** (`crates/mixtape-client/src/herdr_overlay.rs`, `crates/mixtape-client/assets/herdr-overlay/`), reusing the shared `overlay-core.js` client and `0600` `overlay-session.json` local loopback service with T3 Code Overlay.

## Routes

None (client-side GPUI mod in `~/.config/herdr-app/mods/mixtape-overlay/` talking to the local loopback overlay API over `127.0.0.1:<port>`, which bridges to the Hub's `/gateway/mixtape`).

## Sub-features

- **CLI lifecycle (`mxtp herdr-overlay`)**:
  - `mxtp herdr-overlay enable [--port 47391]` — installs the 4 managed files (`mod.json`, `main.js`, `overlay-core.js`, `mark.svg`) into `~/.config/herdr-app/mods/mixtape-overlay/` with symlink-safe atomic writes, ensures the shared loopback overlay service (`mxtp-t3-overlay.service` / `dev.mxtp.t3-overlay.plist`) is running, and if Mixtape Look is installed adds the docked `Mixtape` panel tab (`Files | Changes | Mixtape`).
  - `mxtp herdr-overlay disable` — removes `mods/mixtape-overlay/`, updates Mixtape Look if present, and keeps the shared overlay service running when T3 Code overlay is still enabled (stopping and removing it only when neither overlay needs it).
  - `mxtp herdr-overlay status [--json]` — reports `herdr_detected`, `enabled`, `mod_installed`, `service`, `service_installed`, `listening`, `session_present`, `port`, `url`, and `look_integrated`.
- **Shared runtime & security (`overlay-session.json` + `overlay-core.js`)**:
  - Reads the shared `0600` session file `~/.local/state/mixtape-client/run/overlay-session.json` (port + bearer token) rather than storing any hub token in Herdr config.
  - Shares `crates/mixtape-client/assets/overlay-core.js` (single source of truth with T3 Code's `/__mixtape__/overlay-core.js`) for SWR caching, skills/memory/review/bring-in actions, and hub health status.
  - Never modifies `~/.config/herdr-app/keys.json` or `~/.t3/userdata/desktop-settings.json`.
- **Standalone vs Mixtape Look docked panel**:
  - Standalone (`mods/mixtape-overlay/`): opens on any Herdr layout from the Command Palette (`"Mixtape"`) or `herdr-app do mod.open --name mixtape-overlay`.
  - Mixtape Look (`mxtp themes apply herdr`): integrates as a docked tab (`Files | Changes | Mixtape`) alongside matte Tactile Studio Light & Dark themes.
- **Mixtape Desktop toggle**:
  - Mixtape Desktop's native `/_desktop/this-machine` tab exposes a one-click Herdr Desktop Overlay toggle wired to `mxtp herdr-overlay enable|disable|status`.

## How to get to it (user POV)

- **CLI:** `mxtp herdr-overlay enable`, `mxtp herdr-overlay status --json`, `mxtp herdr-overlay disable` (and optionally `mxtp themes apply herdr` for Mixtape Look integration).
- **Mixtape Desktop:** open **This machine** (`/_desktop/this-machine`) and toggle **Herdr Desktop overlay** (and **Herdr Desktop** under **App themes**).
- **Inside Herdr Desktop:** Command Palette → `"Mixtape"`, `herdr-app do mod.open --name mixtape-overlay`, or click the **Mixtape** tab in the docked `Files | Changes | Mixtape` panel when Mixtape Look is active.

## Real-target verification

### 1. Rust unit & CLI tests (always run, including headless hosts)

```sh
cargo test -p mixtape-client herdr_overlay
cargo test -p mixtape-client themes
```

Also exercise `mxtp herdr-overlay status --json` against an isolated `HOME` (or `control-mixtape mxtp ... -- herdr-overlay status --json`) to confirm clean JSON output and exit code `0`.

### 2. Real Herdr Desktop check & visual proof (mandatory before Ready / Merge)

```sh
RUN_ID="herdr-overlay-$(date +%s)"
OUT="target/verify/$RUN_ID/evidence/herdr-overlay"
mkdir -p "$OUT"

# 1. Confirm overlay status and mod health inside Herdr Desktop
mxtp herdr-overlay status --json | tee "$OUT/status.json"
herdr-app check | tee "$OUT/herdr-check.txt"

# 2. Capture Light & Dark screenshots of the standalone mod and docked Look panel
herdr-app do mod.open --name mixtape-overlay
herdr-app shot "$OUT/overlay-dark.png"
# Switch Herdr to Light theme, then:
herdr-app shot "$OUT/overlay-light.png"
# When Mixtape Look is active, also capture the docked Files | Changes | Mixtape panel:
herdr-app shot "$OUT/look-panel-dark.png"
herdr-app shot "$OUT/look-panel-light.png"
```

Open **every** captured PNG via `read_file` and verify:
- Zero JS/mod errors in `herdr-app check`.
- Matte Tactile Studio surface parity (no glass sheen, checkerboard grain, or veil) in both Light and Dark themes.
- Live skills, memory, review counts, and cassette mark (`mark.svg`) render crisply with no clipped text or broken tab highlights.
- Disabling Herdr overlay while T3 Code overlay is enabled keeps the shared loopback service alive (`kept_shared_service: true`).

## Honesty fallback (no Herdr Desktop / no display)

If Herdr Desktop (`herdr-app`) is not installed or no active graphical display is available:

- `$verify` **MUST** report **`UNVERIFIED (no Herdr Desktop / display)`** explicitly in the verification summary and PR description.
- Leave any visual/UI Herdr Overlay PR in **draft** — never substitute Rust unit tests for `herdr-app check` and inspected Light & Dark `herdr-app shot` PNGs.

## Journeys

- `crates/mixtape-client/src/herdr_overlay.rs` (`mod tests`) — enable/disable file set, symlink rejection, shared-service coexistence with T3 overlay, Look panel sync, and `status --json` serialization.
- `crates/mixtape-client/src/themes.rs` (`mod tests`) — Mixtape Look `Files | Changes | Mixtape` panel toggling and custom `mixtape.json` backup.

## Evidence

- `mxtp herdr-overlay status --json` and `herdr-app check` output under `target/verify/<run-id>/evidence/herdr-overlay/`.
- Light & Dark `herdr-app shot` PNGs visually inspected via `read_file`.

## Gaps

- No automated CI Playwright/GPUI visual regression suite for Herdr Desktop; real-display `herdr-app check` + `herdr-app shot` proof is required on a host with Herdr installed.

## Gotchas

- `mxtp herdr-overlay` shares the exact same background loopback service (`mxtp-t3-overlay.service` / `dev.mxtp.t3-overlay.plist`) and `overlay-session.json` file as `mxtp t3-overlay`. Always verify both coexistence (disabling one keeps the service running for the other) and full teardown (disabling both stops and removes the service).
- Symlinks anywhere along `~/.config/herdr-app/mods/mixtape-overlay/` are refused fail-closed by `reject_symlinks_along`.
