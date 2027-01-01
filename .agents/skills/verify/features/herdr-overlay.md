# Herdr Desktop Overlay (`internal/overlay/herdr.go`)

Zero-fork native GPUI Mixtape overlay for **Herdr Desktop** (`internal/overlay/herdr.go`, `internal/overlay/assets/herdr-overlay/`), reusing the shared `overlay-core.js` client and `0600` `overlay-session.json` local loopback service with T3 Code Overlay.

## Routes

None (client-side GPUI mod in `~/.config/herdr-app/mods/mixtape-overlay/` talking to the local loopback overlay API over `127.0.0.1:<port>`, which bridges to the Hub's `/gateway/mixtape`).

## Sub-features

- **CLI lifecycle (`mxtp herdr-overlay`)**:
  - `mxtp herdr-overlay enable [--port 47391 | --port=47391]` — requires a paired machine (`~/.config/mixtape/client.toml`), ensures the ML-DSA-44 identity keypair (`t3-overlay-key.bin`) exists, installs the 4 managed files (`mod.json`, `main.js`, `overlay-core.js`, `mark.svg`) into `<HERDR_APP_HOME>/mods/mixtape-overlay/` (default `~/.config/herdr-app/`) with symlink-safe atomic writes, ensures the shared loopback overlay service (`mxtp-t3-overlay.service` / `dev.mxtp.t3-overlay.plist`, also auto-spawned by `mxtp daemon` when enabled) is running, and if Mixtape Look is installed adds the docked `Mixtape` panel tab (`Files | Changes | Mixtape`).
  - `mxtp herdr-overlay disable` — strips the `mixtape` panel from `layouts/mixtape.json` first, removes the 4 managed files plus Herdr 0.1.21's auto-generated `gpui-kit.d.ts` and `jsconfig.json`, and keeps the shared overlay service running when T3 Code overlay is still enabled (`DisableHerdrOutcome.KeptSharedService == true`, stopping and removing it only when neither overlay needs it).
  - `mxtp herdr-overlay [status] [--json]` — default subcommand when invoked with no args; strictly read-only, printing `installed=%v listening=%v url=%s` in plain text or all 10 fields (`herdr_detected`, `enabled`, `mod_installed`, `service`, `service_installed`, `listening`, `session_present`, `port`, `url`, `look_integrated`) with `--json`.
- **Shared runtime, tabs & security (`overlay-session.json` + `overlay-core.js`)**:
  - Reads the shared `0600` session file `~/.local/state/mixtape-client/run/overlay-session.json` (port + bearer token, retrying once on 401/network rotation) rather than storing any hub token in Herdr config.
  - Shares `internal/overlay/assets/overlay-core.js` (single source of truth with T3 Code's `/__mixtape__/overlay-core.js`) and exposes up to **7 tabs** (`Skills` with per-agent and per-project `only_projects` toggles, `Instructions`, `Memory` with kind pills, `Hooks`, `MCP` with OAuth/secret connect links, feature-gated `Artifacts` with `Promote vN`, and `Review` single/batch import), Markdown detail views, header `Sync` / `Hub ↗`, and an offline **"Start Mixtape overlay"** recovery action.
  - Never modifies `~/.config/herdr-app/keys.json` or `~/.t3/userdata/desktop-settings.json`.
- **Standalone vs Mixtape Look docked panel**:
  - Standalone (`mods/mixtape-overlay/`): opens on any Herdr layout from the Command Palette (`"Mixtape"`) or `herdr-app do mod.open --name mixtape-overlay`.
  - Mixtape Look (`mxtp themes apply herdr-desktop [--mode auto|light|dark] [--install-only]`): integrates as a docked tab (`Files | Changes | Mixtape`) alongside matte Tactile Studio Light & Dark themes.
- **Mixtape Desktop toggle**:
  - Mixtape Desktop exposes a one-click Herdr Desktop Overlay toggle wired to `set_herdr_overlay` (`mxtp herdr-overlay enable|disable|status`) in both its native Gio **This machine** view (`desktop/internal/nativeui/this_machine.go`, rendered when `st.HerdrOverlay != nil`) and the web `/_desktop/this-machine` template (`internal/webviews/templates/desktop_this_machine.html`).

## How to get to it (user POV)

- **CLI:** `mxtp herdr-overlay enable`, `mxtp herdr-overlay status --json`, `mxtp herdr-overlay disable` (and optionally `mxtp themes apply herdr-desktop` for Mixtape Look integration).
- **Mixtape Desktop:** open **This machine** (`/_desktop/this-machine`) and toggle **Herdr Desktop overlay** (and **Herdr Desktop** under **App themes**).
- **Inside Herdr Desktop:** Command Palette → `"Mixtape"`, `herdr-app do mod.open --name mixtape-overlay`, or click the **Mixtape** tab in the docked `Files | Changes | Mixtape` panel when Mixtape Look is active.

## Real-target verification

### 1. Go unit & CLI tests (always run, including headless hosts)

```sh
go test -race -count=1 ./internal/overlay/... ./internal/client/... -run 'Herdr|ThemesAndHerdr|OverlayCLI|RefreshHerdr|TestOverlaySharedEmbeddedWorkBoardAndBuildID|TestSessionGuardLifecycleOwnershipAndSymlinkRefusal'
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
mxtp themes apply herdr-desktop --mode dark
herdr-app do mod.open --name mixtape-overlay
herdr-app shot "$OUT/overlay-dark.png"
herdr-app do app.theme --name mixtape-light
herdr-app shot "$OUT/overlay-light.png"
# When Mixtape Look is active, also open and capture the docked Files | Changes | Mixtape panel:
herdr-app do layout.switch --name mixtape
herdr-app do layout.select --stack panel-body --child mixtape
herdr-app do layout.show --id panel
herdr-app shot "$OUT/look-panel-light.png"
herdr-app do app.theme --name mixtape-dark
herdr-app shot "$OUT/look-panel-dark.png"
```

Open **every** captured PNG via `read_file` and verify:
- Zero JS/mod errors in `herdr-app check`.
- Matte Tactile Studio surface parity (no glass sheen, checkerboard grain, or veil) in both Light and Dark themes.
- Live tabs (Skills, Instructions, Memory, Hooks, MCP, optional Artifacts, Review), counts, and cassette mark (`mark.svg`) render crisply with no clipped text or broken tab highlights.
- Disabling Herdr overlay while T3 Code overlay is enabled keeps the shared loopback service running (`DisableHerdrOutcome.KeptSharedService == true`, though the CLI currently prints `"Disabled Herdr overlay."` without differentiating `KeptSharedService`; `disable` has no `--json` flag).

## Honesty fallback (no Herdr Desktop / no display)

If Herdr Desktop (`herdr-app`) is not installed or no active graphical display is available:

- `$verify` **MUST** report **`UNVERIFIED (no Herdr Desktop / display)`** explicitly in the verification summary and PR description.
- Leave any visual/UI Herdr Overlay PR in **draft** — never substitute Go unit tests for `herdr-app check` and inspected Light & Dark `herdr-app shot` PNGs.

## Journeys

- `internal/overlay/themes_herdr_test.go` (`TestThemesAndHerdrOverlayCoexistence`, session `run/` symlink refusal) — enable/disable file set, shared-service coexistence with T3 overlay, theme/Look apply/remove, and Look panel sync.
- `internal/overlay/overlay_test.go` (`TestOverlaySharedEmbeddedWorkBoardAndBuildID`, `RefreshHerdrOverlayIfInstalledWithEnv`) — shared overlay API, `overlay-session.json` discovery, Bearer auth without T3, and self-update mod refresh.
- `internal/client/overlay_cli_test.go` (`TestRunHerdrOverlayAndThemesCLINoArgsDoNotPanic`) — no-arg `herdr-overlay` CLI & valid JSON output on `status --json`.

## Evidence

- `mxtp herdr-overlay status --json` and `herdr-app check` output under `target/verify/<run-id>/evidence/herdr-overlay/`.
- Light & Dark `herdr-app shot` PNGs visually inspected via `read_file`.

## Gaps

- No automated CI Playwright/GPUI visual regression suite for Herdr Desktop; real-display `herdr-app check` + `herdr-app shot` proof is required on a host with Herdr installed.
- Dedicated Go unit tests for `mods/mixtape-overlay/` symlink rejection, live `herdr-app.sock` `layout.switch`/`app.theme` ordering, and full `status --json` field schema are not yet written in `internal/overlay/`.

## Gotchas

- `mxtp herdr-overlay` shares the exact same background loopback service (`mxtp-t3-overlay.service` / `dev.mxtp.t3-overlay.plist`) and `overlay-session.json` file as `mxtp t3-overlay`. Always verify both coexistence (disabling one keeps the service running for the other) and full teardown (disabling both stops and removes the service).
- Symlinks anywhere along `~/.config/herdr-app/mods/mixtape-overlay/` are refused fail-closed by `rejectSymlinksAlong`.
