---
title: Quick Start
description: Set up a Mixtape hub on macOS or Linux, enrol your passkey, pair your first machine, and verify your first synced update.
section: Start here
order: 2
---

Mixtape takes about five minutes to set up. You install the hub once on a Mac or Linux machine that stays on, then pair each laptop, desktop, or server you use.

## Prerequisites

- **Hub machine:** macOS (Apple Silicon or Intel) or Linux (`x86_64` or `aarch64`), with `git` (`user.name` and `user.email` configured), `curl`, `tar`, and `sha256sum` (or `shasum` on macOS).
- **HTTPS transport:** either **Tailscale** signed in with **HTTPS Certificates** enabled in the Tailscale admin console (DNS page), or a stable HTTPS domain / tunnel in standalone passkey mode. Passkeys require HTTPS (or `localhost` for local testing).
- **Browser or Mixtape Desktop:** Mixtape Desktop (`Mixtape.app` on macOS, `mixtape-desktop` on Linux) or any current browser that supports WebAuthn passkeys (Touch ID, Face ID, security key, or password manager).
- **Optional:** `bubblewrap` (`bwrap`) on a Linux hub if you want to run sandboxed `hub` MCP servers, and a private git remote (such as GitHub) as an off-machine backup for your knowledge repo.

## 1. Install Mixtape and start your hub

One installer works on both macOS and Linux — installing both `mxtp` (which runs both your private hub via `mxtp hub init` and local agent sync via `mxtp pair`) and **Mixtape Desktop** (`Mixtape.app` on macOS; `mixtape-desktop` on graphical Linux sessions).

### Option A: Universal one-line installer (macOS & Linux)

Install Mixtape Desktop and `mxtp` on any Mac or Linux machine (auto-detects OS and CPU, verifies `SHA256SUMS`, installs `~/.local/bin/mxtp` plus `Mixtape.app` on macOS or `mixtape-desktop` on graphical Linux; pass `MIXTAPE_CLI_ONLY=1` for CLI only):

```sh
curl -fsSL https://mxtp.dev/install.sh | sh
```

You can also download `Mixtape.app` or `mixtape-desktop` directly from [mxtp.dev/download](https://mxtp.dev/download/).

- **Guided setup in Mixtape Desktop (zero terminal):** open **Mixtape** (`open -a Mixtape` on macOS, or from Applications / your Linux launcher) to set up this computer as its own hub or pair with an existing hub.
- **CLI setup (macOS or Linux):** initialize and start a standalone passkey hub (behind a reverse proxy, Cloudflare Tunnel, `mxtp relay`, or `--local` for local testing):

```sh
mxtp hub init --public-url https://hub.example.com
mxtp hub
```

See [Standalone passkey mode](/install-hub/#standalone-passkey-mode-without-tailscale) for tunnel, launchd, and systemd options.

### Option B: Guided Tailscale hub service (Linux)

If you want the installer to also create the systemd user service, configure `tailscale serve`, and download all four client builds into `dist/` in one step, pick your hub's Tailscale hostname and port (for example `https://hub.example.ts.net:7443`) and run:

```sh
curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/n0mahd/mixtape/main/deploy/get.sh \
  | sh -s -- https://hub.example.ts.net:7443
```

The guided Tailscale installer:

1. Downloads the latest GitHub release of `mxtp` for all four targets (`mxtp-linux-x86_64`, `mxtp-linux-aarch64`, `mxtp-macos-x86_64`, `mxtp-macos-aarch64`), verifies each against `SHA256SUMS`, and installs `~/.local/bin/mxtp`.
2. Creates a starter knowledge repo at `~/Knowledge` if one does not exist.
3. Writes `~/.config/mixtape/hub.toml` allowing your current Tailscale login.
4. Installs and starts the `mixtape-hub` systemd user service (with linger enabled so it stays up after you log out).
5. Exposes the hub's Unix socket on your tailnet via `tailscale serve`.
6. Prints a one-time setup link (and QR code) to create your passkey.

> [!TIP]
> Building from a local git clone instead? Run `deploy/install.sh https://hub.example.ts.net:7443` (or pass `--download` to skip compiling). See [Installing the Hub](/install-hub/) for manual and source builds.

## 2. Create your passkey and turn on background sync

Open the setup link printed by the installer (or open your hub URL directly within the first 30 minutes) in a browser on your tailnet:

1. Name your passkey (for example, *Laptop* or *YubiKey*) and tap **Create passkey**.
2. Tap once more when prompted to sign in and authorise **Background sync**.
3. Open **Settings → Passkeys** and add a second passkey (such as your phone) so losing one device does not lock you out.

Once background sync is active, the side banner shows a green **Synced** indicator. Every save you make in the hub, from the CLI, or through the built-in MCP server commits to git and syncs to your machines on its own.

## 3. Add your first machine

Pair every machine whose agents Mixtape should manage — including the hub machine itself if you run agents there:

1. Open **Machines** in the hub and press **Add a machine**.
2. Copy the one-time install command shown on screen:

```sh
curl -fsSL https://hub.example.ts.net:7443/install | sh -s -- K7QF-9XMR2D
```

3. Run it as your regular user account (never root) on the target machine.

The installer downloads the matching `mxtp` binary from your hub, verifies its SHA-256 digest, pairs the machine, prints a dry-run plan of what it will link, runs the first pass, and starts both the background timer and `mxtp wake` for instant updates. If **Claude Desktop** is installed on that Mac or Linux machine, `mxtp` also reconciles `claude_desktop_config.json` automatically with the local `mxtp mcp-stdio` bridge so Claude Desktop shares your Skills, Memory, and Global Instructions over MCP with zero public tunnel required.

> [!TIP]
> **Let an agent import and clean up for you:** once a machine is paired, ask any connected coding agent: *"Use `$mixtape` to import my outside skills, notes, hooks, and MCPs and clean up anything flagged on my hub."* If a skill or note holds a hardcoded secret, `$mixtape` guides your agent to strip it out, send you a one-time `request_secret_link` (or `mxtp mcp secrets set <name>`) to store the real secret under **MCP → Secrets**, and re-import the cleaned item.

## 4. Test an edit

1. In the hub, open **Skills** (or **Instructions**) and edit an item, then press **Save**.
2. Background sync commits the change and publishes a new update.
3. On your paired machine, `mxtp wake` receives the update number within a second or two and applies it (falling back to the one-minute timer if needed).
4. Verify locally with:

```sh
mxtp status
```

## Optional: add a git remote backup

Machines fetch pinned trees directly from the hub, so a git remote is not required for syncing skills, instructions, hooks, or MCP servers. Adding a private remote is recommended as an off-machine backup:

```sh
git -C ~/Knowledge remote add origin git@github.com:you/knowledge.git
git -C ~/Knowledge push -u origin main
```

## Next steps

- Learn how each of the five capabilities works: [Skills](/skills/), [Instructions](/instructions/), [Memory](/memory/), [Hooks](/hooks/), and [MCP Servers](/mcp/).
- Let your agents manage the hub directly with [Using Mixtape as an AI Agent](/agents/).
- Inspect every local command in the [CLI Reference](/cli/).
