---
title: Adding a Machine
nav_title: Add a machine
description: Pair Linux and macOS machines with your hub, configure client.toml and local overrides, run Local Mixtape, and uninstall cleanly.
section: Start here
order: 4
---

Every machine and user account whose agents Mixtape should manage runs `mxtp` — including the hub's own machine if you use agents there. `mxtp` always runs as your normal user account, never as root.

## Prerequisites

- **OS & CPU:** Linux (`x86_64` or `aarch64`) with systemd user services, or macOS (Apple silicon or Intel).
- **Tailscale:** on your tailnet and signed in as a login in the hub's `allowed_logins` (tagged Tailscale devices have no user login and receive `403`).
- **`git`** installed. Machines fetch pinned file trees directly from the hub, so they do not need git credentials for your knowledge repo unless you share memory via git directly.
- **Matching build on the hub (optional, only for `curl <hub>/install | sh`):** `<state_dir>/dist/mxtp-<os>-<cpu>` is only needed for the hub's one-line shell installer (populated automatically by `deploy/get.sh`). Pairing via **Mixtape Desktop**, **iPhone QR**, `mxtp pair`, or `mxtp hub pair-local` works out of the box even with an empty `dist/` folder.

## Ways to pair a machine

### 1. Mixtape Desktop or iPhone (recommended)

Sign in to the hub, open **Machines**, and press **Add a machine**:

1. **Mac or Linux desktop:** install **Mixtape Desktop** and `mxtp` from [mxtp.dev/download](https://mxtp.dev/download/) (or `curl -fsSL https://mxtp.dev/install.sh | sh`, which installs `Mixtape.app` on macOS and `mixtape-desktop` on graphical Linux), then paste the **Hub address** and **Pairing code** shown on the page (or click **Open in Mixtape Desktop** to launch the `mixtape://pair?...` deep link directly).
2. **iPhone or iPad:** scan the **Pair an iPhone** QR code shown alongside the desktop steps with your iPhone's Camera or the Mixtape iOS app.

Codes work once and expire after 15 minutes (letter case and dashes do not matter).

### 2. Pairing the hub's own machine locally (`mxtp hub pair-local`)

If you run agents on the same Mac or Linux machine that hosts your local hub, enroll your first passkey and then pair that machine over HTTP against the running hub with one idempotent command:

```sh
mxtp hub pair-local
```

This issues a single-use pairing code and completes normal HTTP pairing (`/api/pair` and `/api/gateway/token`) without touching `dist/` builds. Pass `--config <path>` for a custom `hub.toml` or `--force` to replace an existing pairing.

### 3. Terminal or headless server

Open **Terminal or headless server** inside the **Add a machine** card and run the one-step pairing command on the target machine (when `dist/` holds builds):

```sh
curl -fsSL https://hub.example.ts.net:7443/install | sh -s -- K7QF-9XMR2D
```

Or install the `mxtp` binary first from anywhere with the universal installer, then pair it with your one-time code (works even when the hub has no builds in `dist/`):

```sh
curl -fsSL https://mxtp.dev/install.sh | sh
mxtp pair https://hub.example.ts.net:7443 K7QF-9XMR2D
```

### 4. Over SSH from another computer

Open **Other ways** beneath the **Add a machine** card to copy the SSH command:

```sh
ssh you@laptop 'curl -fsSL https://hub.example.ts.net:7443/install | sh -s -- K7QF-9XMR2D'
```

Keep the single quotes so the pipeline executes on the remote machine.

### 5. One-command remote install with `mxtp machines add`

On a workstation where you have saved a CLI token (`mxtp login <hub-url>`), run:

```sh
mxtp machines add you@laptop
```

This requests a fresh pairing code from the hub, installs and pairs over your workstation's own `ssh` keys (the hub itself holds no SSH access), and confirms the machine appears on the hub.

## What the installer does

1. Detects OS/CPU and checks that systemd user services (Linux) or `launchd` (macOS) are available.
2. Downloads `mxtp` from your hub, verifies its SHA-256 checksum, and installs it to `~/.local/bin/mxtp`.
3. Pairs the login with the one-time code, receiving a per-machine token and the hub's trusted passkey public keys.
4. Prints a dry-run plan (`mxtp run --dry-run`) and asks once before applying when run interactively.
5. Runs the first pass (`mxtp run --summary`) and prints what was linked for each detected agent.
6. Enables the minute fallback timer (`mxtp.timer` on Linux, `~/Library/LaunchAgents/mxtp.plist` on macOS) and `mxtp wake` (`mxtp-wake.service` / `mxtp-wake.plist`) for instant updates over server-sent events.

## Background services: timer, wake, and daemon

| Mode | Services | Behaviour |
|---|---|---|
| **Default (timer + wake)** | `mxtp.timer` + `mxtp-wake.service` (or launchd plists on macOS) | `mxtp wake` listens on `GET /api/events` and triggers a pass immediately on a new update; the 1-minute timer acts as a fallback. |
| **Warm daemon (opt-in)** | `deploy/mxtp-daemon.service` (Linux) or `deploy/mxtp-daemon.plist` (macOS) | Runs `mxtp daemon` as one long-lived process, keeping checked-copy stamps in memory so idle passes stay cheap. `mxtp wake` pokes its `0600` local socket directly. |

## Client configuration (`client.toml`)

`mxtp` stores pairing and local paths in `~/.config/mixtape/client.toml`:

```toml
hub = "https://hub.example.ts.net:7443"
client_id = "..."
token = "..."
machine = "laptop"
project_roots = ["~/Projects"]            # folders whose direct children are project checkouts
# adopt = ["~/Knowledge"]                 # take over symlinks an older dotfiles script made
# memory_store = "~/Knowledge"            # optional local checkout for Claude Code memory links
```

> [!NOTE]
> On Linux, `mxtp.service` runs with `ProtectSystem=strict` so only `$HOME` is writable. If you add a `project_roots` or `memory_store` folder outside `$HOME`, run `mxtp sandbox-paths` to see the required `ReadWritePaths=` lines or re-run the installer.

### Machine-only overrides (`overrides.toml`)

To turn a specific skill or hook off on one machine without changing other machines, use **Local Mixtape** (`mxtp ui`) or edit `~/.config/mixtape/overrides.toml`. Overrides can only turn items off on that machine, never introduce unsigned content, and are reported to the hub's Machines page.

## Local Mixtape (`mxtp ui`)

Every paired machine includes a local web interface served on `127.0.0.1` behind a per-start random secret path:

```sh
mxtp ui
```

Local Mixtape lets you:

- Inspect every agent detected on this machine and what Mixtape linked into it.
- View the last update applied and preview a pending update's dry run without changing files.
- Toggle machine-only overrides (`overrides.toml`).
- Send local skills, hooks, memory notes, or local edits back to the hub as **Proposals** (queued in `~/.local/state/mixtape-client/outbox/` when offline).

It shuts down automatically after an hour of inactivity. Pass `--print` to print its address instead of opening a browser.

## Desktop app

Mixtape Desktop (`Mixtape.app` on macOS, `mixtape-desktop` on Linux — shipped in every GitHub release and installed alongside `mxtp` by `https://mxtp.dev/install.sh`) gives you instant local-first browsing and seamless access to your Hub in a single native window with a persistent navigation rail and tray icon (**Synced**, **Syncing**, **Waiting**, **Attention**, **Not paired**). When paired, **This machine** (`/_desktop/this-machine`) renders natively inside the same window over a strictly origin- and path-scoped IPC bridge, and drives the real `mxtp` binary for every action on this machine.

- **Instant local-first offline browsing**: once paired, Mixtape Desktop opens read-only synced pages (**Home**, **Skills**, **Instructions**, **Memory**, **Hooks**, **MCP**, **Subagents**, **Artifacts**, and **This machine**) directly from your machine's synced local copies — loading instantaneously and working 100% offline. Whenever `mxtp` finishes a sync in the background, open local pages refresh automatically.
- **Seamless switching to your Hub**: clicking a live-only page (**Board**, **Machines**, **Cookies**, or **Settings**), any **Edit** / **New** / **Manage** action, or **View live on Hub** switches smoothly inside the same window to your live Hub. If the Hub is unreachable or you are offline, Desktop shows a calm **Back to Local Mixtape** recovery card so you can return to browsing your local copies right away.
- **Zero-terminal onboarding**: paste a `mixtape://pair?...` link or enter your Hub URL and pairing code, then press **Connect & Set Up**. If `mxtp` is not installed yet, Desktop downloads the verified binary from your Hub (SHA-256 checked), pairs this machine, runs the first sync, and enables background sync automatically.
- **Guided Hub setup (macOS & Linux)**: on an unpaired Mac or Linux computer, choose **Set up this computer as my Hub** to pick Tailscale, Cloudflare Tunnel, or local-only mode, download `mxtp` if needed, start the Hub service, and open passkey setup directly inside Desktop.
- **1-click Browser sign-ins**: on **This machine**, flip **Share this browser's sign-ins** or click **Open synced browser** (and **Manage sites** to jump straight to `/cookies` in your Hub).
- **1-click App themes**: on **This machine**, when **Herdr Desktop** or **T3 Code** is detected locally, click **Apply Mixtape theme** to install Mixtape's Tactile Studio Light & Dark themes (plus the full native **Mixtape** Tactile Studio Look — 3px 5-stripe cassette trim, cassette emblem, micro-grain faceplate, beveled hardware keycaps, recessed wells, spectral tabs & spaces, and elevated rounded pane cards — for Herdr Desktop) and follow your system theme live without restarting (or switch **Auto | Light | Dark**, **Add to picker**, or **Remove**; CLI equivalent: `mxtp themes apply herdr-desktop` / `mxtp themes apply t3`).
- **1-click Host overlays (Herdr Desktop & T3 Code)**: on **This machine**, when **Herdr Desktop** or **T3 Code** is installed, click **Add Mixtape to Herdr Desktop** (`mxtp herdr-overlay enable`) or **Add Mixtape to T3 Code** (`mxtp t3-overlay enable --configure-t3-desktop`) to browse, toggle, and sync Skills, Instructions, Memory, Hooks, MCP servers, and Review items directly inside your host app over the shared local loopback overlay service.
- **1-click updates from any page**: Mixtape checks quietly in the background and shows a calm **Update** button in the bottom-left corner of the sidebar rail only when a newer Mixtape Desktop, Mixtape Hub, or machine build is ready (hidden when up to date). Click it to download, verify, and install in one click, then click **Restart to update** right from the sidebar (or check anytime under **This machine → App updates** / **Settings → Updates**).

Mixtape Desktop supports native platform passkeys inside the app window (macOS Touch ID, Linux Fingerprint/Polkit helper, or encrypted vault PIN) and falls back to browser hand-off when you want to use another device's passkey. Links to other sites open in your system browser.

## Checking machine status

```sh
mxtp status
mxtp run --dry-run
```

On macOS, if `~/.local/bin` is not in your `PATH`, invoke `~/.local/bin/mxtp`.

## Removing a machine

1. In the hub, open **Machines** and press **Remove** or **Unpair** next to the account. Its machine token and open wake stream stop working immediately.
2. On Linux:

```sh
systemctl --user disable --now mxtp.timer mxtp-wake.service
rm -f ~/.config/systemd/user/mxtp.{service,timer} \
      ~/.config/systemd/user/mxtp-wake.service \
      ~/.local/bin/mxtp \
      ~/.config/mixtape/client.toml \
      ~/.config/mixtape/cli.toml
rm -rf ~/.local/state/mixtape-client
```

On macOS, unload the launchd agents first:

```sh
launchctl bootout "gui/$(id -u)/dev.mxtp.mxtp"
launchctl bootout "gui/$(id -u)/dev.mxtp.mxtp-wake"
rm -f ~/Library/LaunchAgents/mxtp.plist \
      ~/Library/LaunchAgents/mxtp-wake.plist \
      ~/.local/bin/mxtp \
      ~/.config/mixtape/client.toml \
      ~/.config/mixtape/cli.toml
rm -rf ~/.local/state/mixtape-client
```

> [!TIP]
> Backups of files Mixtape previously replaced live under `~/.local/state/mixtape-client/replaced/` (by date). Copy anything you want to keep before deleting that folder.

What stays behind until you clean it up:

- **Symlinks** pointing into `~/.local/share/mixtape/sources` (run `find ~ -maxdepth 4 -lname '*/.local/share/mixtape/*'` to list them; before deleting `~/.local/share/mixtape`, run `chmod -R u+w ~/.local/share/mixtape` because copies are kept read-only).
- **Claude Code's `@` import** line in `~/.claude/CLAUDE.md` (delete that line manually).
- **Hook entries** marked `# mixtape:<name>` (or `mixtape:<name>` in Antigravity) inside your agents' config files.
