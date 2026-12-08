---
title: Adding a Machine
nav_title: Add a machine
description: Pair Linux and macOS machines with your hub, configure client.toml and local overrides, run Local Mixtape, and uninstall cleanly.
section: Start here
order: 4
---

Every machine and user account whose agents Mixtape should manage runs `mixtaped` — including the hub's own machine if you use agents there. `mixtaped` always runs as your normal user account, never as root.

## Prerequisites

- **OS & CPU:** Linux (`x86_64` or `aarch64`) with systemd user services, or macOS (Apple silicon or Intel).
- **Tailscale:** on your tailnet and signed in as a login in the hub's `allowed_logins` (tagged Tailscale devices have no user login and receive `403`).
- **`git`** installed. Machines fetch pinned file trees directly from the hub, so they do not need git credentials for your knowledge repo unless you share memory via git directly.
- **Matching build on the hub:** `<state_dir>/dist/mixtaped-<os>-<cpu>` present on the hub (done automatically by `deploy/get.sh`).

## Three ways to pair a machine

### 1. Directly on the machine (hub UI)

Sign in to the hub, open **Machines**, press **Add a machine**, and run the command it prints on the target machine:

```sh
curl -fsSL https://hub.example.ts.net:7443/install | sh -s -- K7QF-9XMR2D
```

Codes work once and expire after 15 minutes (letter case and dashes do not matter).

### 2. Over SSH from another computer

```sh
ssh you@laptop 'curl -fsSL https://hub.example.ts.net:7443/install | sh -s -- K7QF-9XMR2D'
```

Keep the single quotes so the pipeline executes on the remote machine.

### 3. One-command remote install with `mixtaped machines add`

On a workstation where you have saved a CLI token (`mixtaped login <hub-url>`), run:

```sh
mixtaped machines add you@laptop
```

This requests a fresh pairing code from the hub, installs and pairs over your workstation's own `ssh` keys (the hub itself holds no SSH access), and confirms the machine appears on the hub.

## What the installer does

1. Detects OS/CPU and checks that systemd user services (Linux) or `launchd` (macOS) are available.
2. Downloads `mixtaped` from your hub, verifies its SHA-256 checksum, and installs it to `~/.local/bin/mixtaped`.
3. Pairs the login with the one-time code, receiving a per-machine token and the hub's trusted passkey public keys.
4. Prints a dry-run plan (`mixtaped run --dry-run`) and asks once before applying when run interactively.
5. Runs the first pass (`mixtaped run --summary`) and prints what was linked for each detected agent.
6. Enables the minute fallback timer (`mixtaped.timer` on Linux, `~/Library/LaunchAgents/mixtaped.plist` on macOS) and `mixtaped wake` (`mixtaped-wake.service` / `mixtaped-wake.plist`) for instant updates over server-sent events.

## Background services: timer, wake, and daemon

| Mode | Services | Behaviour |
|---|---|---|
| **Default (timer + wake)** | `mixtaped.timer` + `mixtaped-wake.service` (or launchd plists on macOS) | `mixtaped wake` listens on `GET /api/events` and triggers a pass immediately on a new update; the 1-minute timer acts as a fallback. |
| **Warm daemon (opt-in)** | `deploy/mixtaped-daemon.service` (Linux) or `deploy/mixtaped-daemon.plist` (macOS) | Runs `mixtaped daemon` as one long-lived process, keeping checked-copy stamps in memory so idle passes stay cheap. `mixtaped wake` pokes its `0600` local socket directly. |

## Client configuration (`client.toml`)

`mixtaped` stores pairing and local paths in `~/.config/mixtape/client.toml`:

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
> On Linux, `mixtaped.service` runs with `ProtectSystem=strict` so only `$HOME` is writable. If you add a `project_roots` or `memory_store` folder outside `$HOME`, run `mixtaped sandbox-paths` to see the required `ReadWritePaths=` lines or re-run the installer.

### Machine-only overrides (`overrides.toml`)

To turn a specific skill or hook off on one machine without changing other machines, use **Local Mixtape** (`mixtaped ui`) or edit `~/.config/mixtape/overrides.toml`. Overrides can only turn items off on that machine, never introduce unsigned content, and are reported to the hub's Machines page.

## Local Mixtape (`mixtaped ui`)

Every paired machine includes a local web interface served on `127.0.0.1` behind a per-start random secret path:

```sh
mixtaped ui
```

Local Mixtape lets you:

- Inspect every agent detected on this machine and what Mixtape linked into it.
- View the last update applied and preview a pending update's dry run without changing files.
- Toggle machine-only overrides (`overrides.toml`).
- Send local skills, hooks, memory notes, or local edits back to the hub as **Proposals** (queued in `~/.local/state/mixtape-client/outbox/` when offline).

It shuts down automatically after an hour of inactivity. Pass `--print` to print its address instead of opening a browser.

## Desktop tray app

The optional Tauri v2 desktop app (`desktop/`) shows your hub in its main window once the machine is paired: the same pages as in a browser. Its tray icon shows this machine's state (**Synced**, **Syncing**, **Waiting**, **Attention**, **Not paired**). **This machine** in the tray opens a small window for pairing, sync status and local **Browser sign-ins** (source consent and opening a synced browser). It runs the real `mxtp` binary for every action on this machine.

Passkeys work in your system browser, not inside the app. To sign the app in:

1. Choose **Sign in through your browser** in the app. It shows a six-digit code and opens your browser.
2. In the browser, sign in to the hub if asked. Check that the code matches the app.
3. Choose **Approve with a passkey** and tap your passkey. The app signs in a few seconds later.

Only approve a code your own app is showing. Any other step that needs a passkey tap (**Send update**, adding a passkey, resuming sync) opens that page in your browser. With background sync on, ordinary saves need no tap, so most work stays in the app. Links to other sites open in your browser.

## Checking machine status

```sh
mixtaped status
mixtaped run --dry-run
```

On macOS, if `~/.local/bin` is not in your `PATH`, invoke `~/.local/bin/mixtaped`.

## Removing a machine

1. In the hub, open **Machines** and press **Remove** or **Unpair** next to the account. Its machine token and open wake stream stop working immediately.
2. On Linux:

```sh
systemctl --user disable --now mixtaped.timer mixtaped-wake.service
rm -f ~/.config/systemd/user/mixtaped.{service,timer} \
      ~/.config/systemd/user/mixtaped-wake.service \
      ~/.local/bin/mixtaped \
      ~/.config/mixtape/client.toml \
      ~/.config/mixtape/cli.toml
rm -rf ~/.local/state/mixtape-client
```

On macOS, unload the launchd agents first:

```sh
launchctl bootout "gui/$(id -u)/dev.mixtapeai.mixtaped"
launchctl bootout "gui/$(id -u)/dev.mixtapeai.mixtaped-wake"
rm -f ~/Library/LaunchAgents/mixtaped.plist \
      ~/Library/LaunchAgents/mixtaped-wake.plist \
      ~/.local/bin/mixtaped \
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
