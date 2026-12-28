---
title: Installing the Hub
nav_title: Install the hub
description: Full guide to installing, configuring, backing up, and removing a Mixtape hub on macOS and Linux.
section: Start here
order: 3
---

The hub (`mxtp hub` / `mixtape-hub`) is the single machine that holds your git-backed setup, serves the private web interface (over Tailscale or in standalone passkey-only mode behind any HTTPS proxy/tunnel), signs and distributes updates, and runs the MCP gateway and encrypted keystore. Pick a Mac or Linux machine that stays on.

## Requirements

- **macOS or Linux:** runs on **macOS** (Apple Silicon or Intel, via Mixtape Desktop or `mxtp hub init`) and **Linux** (`x86_64` or `aarch64`, with systemd user services or standalone `mxtp hub`). Windows requires WSL 2.
- **HTTPS transport (choose one):**
  - **Tailscale mode (`auth = "tailscale"`, default):** Tailscale signed in on your tailnet with **HTTPS Certificates** enabled in the Tailscale admin console (DNS page).
  - **Standalone passkey mode (`auth = "passkey"`):** no Tailscale required — run `mxtp hub init` to generate `hub.toml` and a starter `~/Knowledge` repo in one command, then front the hub's loopback TCP listener (`bind = "127.0.0.1:7443"`) with a reverse proxy (Caddy, nginx), a named Cloudflare Tunnel (`provider = "cloudflare"`), a self-hosted `mxtp relay` (`provider = "relay"`), or `http://localhost:<port>` for local testing. Passkeys require a **stable** HTTPS domain (or `localhost`).
- **`git`** with `user.name` and `user.email` configured (`git config --global user.name …` and `user.email`), because every save creates a commit.
- **`curl`, `tar`, `ssh-keygen` (OpenSSH 8.2+), and `sha256sum`** (or `shasum` on macOS) for prebuilt releases (or [Go](https://go.dev/dl/) matching `go.mod` / `mise.toml` if building from source).
- **`bubblewrap` (`bwrap`)** on Linux if you plan to run `kind = "hub"` MCP servers on the hub. Mixtape looks for root-owned `/usr/bin/bwrap` or `/bin/bwrap` (override with `MIXTAPE_HUB_BWRAP`). Without bubblewrap (including on macOS), the hub starts no hub-run MCP servers; `remote` and `local` MCP servers work everywhere.

## The knowledge repo layout

Your setup lives in one plain git repository (default `~/Knowledge`). You can edit files through the hub UI, the `mxtp` CLI, the built-in MCP server, or directly in your editor:

| Path | Purpose |
|---|---|
| `AGENTS.md` | Global instructions linked to every supported agent |
| `skills/<name>/SKILL.md` | Global skills, one folder each, with any supporting files |
| `memory/**/*.md` | Memory notes your agents read and write |
| `hooks/<name>/` | Global hooks: `hook.toml`, `run.sh`, and carried scripts |
| `commands/<name>.md` | Slash command definitions |
| `mcp.toml` | Managed MCP server definitions (`local`, `hub`, `remote`) |
| `mixtape/placements.toml` | Managed by Mixtape: per-agent switches, project limits, and skill auto-update settings |

Any of these paths can be absent. If `~/Knowledge` does not exist, the install script initializes a starter repository on branch `main` with one commit.

## Installing from a prebuilt release

### Universal installer (macOS & Linux — Desktop + `mxtp`)

To install `mxtp` and **Mixtape Desktop** (`Mixtape.app` on macOS, `mixtape-desktop` on graphical Linux sessions — auto-detects `x86_64` / `aarch64`, verifies the Ed25519 release signature `SHA256SUMS.sig` and `SHA256SUMS`, and atomically installs `~/.local/bin/mxtp`; set `MIXTAPE_CLI_ONLY=1` for CLI only, or `MIXTAPE_APP_DIR` to choose where `Mixtape.app` lands):

```sh
curl -fsSL https://mxtp.dev/install.sh | sh
```

From there, open **Mixtape Desktop** (`open -a Mixtape` on macOS) for guided hub setup, run `mxtp hub init` in your terminal to configure standalone passkey mode (see [Standalone passkey mode](#standalone-passkey-mode-without-tailscale) below), or pair the machine as a client with `mxtp pair <hub-url> <code>`.

### Guided Tailscale + systemd hub bootstrap

To install `mxtp`, stage all four platform builds in `dist/`, enable the systemd user service, and expose it over `tailscale serve` in one step, run on the hub machine with its Tailscale address and chosen port:

```sh
curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/n0mahd/mixtape/main/deploy/get.sh \
  | sh -s -- https://hub.example.ts.net:7443
```

Before downloading anything, the script checks for `git`, a signed-in Tailscale daemon, and systemd user services, lists what it will create, and asks `Continue? [Y/n]` when attached to a terminal.

Running the script again later is safe: it preserves `~/.config/mixtape/hub.toml` and `~/Knowledge`, updates `mixtape-hub` and all four `mxtp` builds in `dist/`, and restarts the service.

## Installing from a git clone

From a clone of `https://github.com/n0mahd/mixtape`:

```sh
deploy/install.sh https://hub.example.ts.net:7443
```

- By default, `deploy/install.sh` builds from source so a newer checkout never downgrades the hub or writes config keys an older binary rejects.
- Pass `--download` to install the latest GitHub release binaries without compiling.
- Pass `--build` to always compile from source.
- Run without a URL and the script suggests your machine's Tailscale address.

## Manual installation from source

### 1. Build and install the binary

```sh
CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o mxtp ./cmd/mxtp
install -Dm755 mxtp ~/.local/bin/mxtp
```

### 2. Write `~/.config/mixtape/hub.toml`

Copy `deploy/hub.example.toml` to `~/.config/mixtape/hub.toml`:

```toml
allowed_logins = ["you@github"]                  # tailscale whois $(tailscale ip -4)
knowledge = "~/Knowledge"
public_url = "https://hub.example.ts.net:7443"   # passkeys are bound to this origin

# Optional settings:
# public_skills = "~/Skills"                     # second, shareable skills repo
# projects_dir = "~/Projects"                    # git repos here with agent files count as projects
# machines = ["laptop", "build-box"]             # tracked machine names shown before pairing
# socket = "/run/user/1000/mixtape/hub.sock"     # default: $XDG_RUNTIME_DIR/mixtape/hub.sock
# hub_name = "my-hub"                            # default: system hostname
# state_dir = "~/.local/state/mixtape-hub"       # passkeys, updates, keystore, dist/ builds
# first_run_minutes = 30                         # browser passkey bootstrap window (0 disables)
# serve_uid = 0                                  # tailscaled UID (0 = root, or your own UID)
```

> [!IMPORTANT]
> Passkeys are cryptographically bound to `public_url`. Pick the hostname and port once; omitting `public_url` puts a Tailscale hub in read-only mode (and is refused in `auth = "passkey"` mode).

### Standalone passkey mode (without Tailscale)

Mixtape is **100% self-hosted** and works without Tailscale.

- **Zero-terminal Desktop setup:** Open **Mixtape Desktop**, choose **Set up a Hub on this machine**, and enroll your first passkey in the browser. To reach your hub from other devices or iOS, open **Settings → Remote access**, choose **Cloudflare Named Tunnel** or your own **Self-hosted Mixtape Relay**, paste your write-only tunnel token, and confirm with a fresh passkey tap. Once your HTTPS address is live, use **Pair iOS / Desktop** right from the Remote access card to generate a pairing QR code and `mixtape://pair` deep link.
- **Passkey recovery codes:** Open **Settings → Recovery codes** and click **Generate recovery codes** (confirmed with a fresh passkey tap) to print or save 6 one-time recovery codes offline. If you lose all of your passkeys, redeem one code at `/auth/recovery` to mint a one-time setup link for a replacement passkey.
- **CLI setup (`mxtp hub init`):** Set up a non-Tailscale hub in one command with `mxtp hub init` (zero hand-edited TOML — it creates `~/.config/mixtape/hub.toml` mode `0600` and initializes a starter `~/Knowledge` git repo on `main` if missing):

```sh
# Local-only testing (http://localhost:7443):
mxtp hub init --local

# Behind Caddy, nginx, or another HTTPS reverse proxy:
mxtp hub init --public-url https://hub.example.com

# Behind a named Cloudflare Tunnel (token stored in a 0600 file):
mxtp hub init \
  --public-url https://hub.example.com \
  --tunnel-cloudflare-token-file ~/.config/mixtape/cloudflare-tunnel.token

# Behind a self-hosted Mixtape relay (`mxtp relay`):
mxtp hub init \
  --public-url https://alice.hub.example.com \
  --relay-url https://relay.example.com \
  --relay-subdomain alice \
  --relay-token-file ~/.config/mixtape/relay.token
```

Then start the hub:

```sh
mxtp hub
```

The generated `~/.config/mixtape/hub.toml` looks like:

```toml
auth = "passkey"
bind = "127.0.0.1:7443"                 # default when neither bind nor socket is set
knowledge = "~/Knowledge"
public_url = "https://hub.example.com"  # or "http://localhost:7443" for local testing
```

- **Fail-closed by default:** unauthenticated browser requests redirect to `/signin` and never see catalog data. `Tailscale-User-Login` and `X-Forwarded-User` headers are ignored; only passkey sessions (for the web UI) and bearer tokens (for `/api/*` and `/gateway/*`) grant access.
- **One-time bootstrap link:** anonymous browser registration is disabled in passkey mode. When `mxtp hub` starts with zero passkeys, it automatically mints and prints a single-use 15-minute setup URL (`<public_url>/setup/<token>`). Run `mxtp hub setup` anytime to mint a fresh link.
- **Reverse proxy:** keep `bind` on `127.0.0.1:7443` (or use `socket = "/run/user/1000/mixtape/hub.sock"`) and terminate HTTPS in front of it (for example, `reverse_proxy 127.0.0.1:7443` in Caddy). If you bind a non-loopback address explicitly, the hub warns on startup.

### Outbound tunnels and `mxtp relay` (no port forwarding)

Passkeys are cryptographically bound to the hostname (`rp_id`) of `public_url`. Ephemeral random-subdomain quick tunnels (such as `*.trycloudflare.com`) change hostname on restart and break passkeys — `mxtp hub` rejects them. Instead, configure a **stable-hostname** `[tunnel]` in `hub.toml` (only with `auth = "passkey"` and a TCP `bind`):

**Named Cloudflare Tunnel (`provider = "cloudflare"`):**

```toml
[tunnel]
provider = "cloudflare"
token_file = "~/.config/mixtape/cloudflare-tunnel.token"  # must be chmod 600
# Or: token_env = "CLOUDFLARE_TUNNEL_TOKEN"
```

The hub supervises `cloudflared tunnel --no-autoupdate run`, passing the token strictly via the `TUNNEL_TOKEN` environment variable (never on the command line) and refusing group- or world-readable token files. Plaintext tokens in `hub.toml` are rejected.

**Self-hosted Mixtape relay (`provider = "relay"` + `mxtp relay`):**

On a public VPS behind Caddy, nginx, or Cloudflare wildcard TLS (`*.hub.example.com` + `relay.example.com`), create a `tokens.toml` mapping each allowed subdomain to the SHA-256 hash of its hub token (`mxtp relay hash-token`):

```toml
[subdomains]
alice = "sha256:<64-hex-chars>"
```

Start the relay on loopback behind your TLS proxy:

```sh
mxtp relay --bind 127.0.0.1:8443 --domain hub.example.com --tokens-file /etc/mixtape/tokens.toml
```

On the hub machine, point `[tunnel]` at the relay (`token_file` mode `0600`):

```toml
[tunnel]
provider = "relay"
relay_url = "https://relay.example.com"
subdomain = "alice"
token_file = "~/.config/mixtape/relay.token"
```

The hub opens an authenticated outbound WebSocket tunnel to the relay and streams HTTP and SSE (`/api/events`) responses back cleanly without port forwarding. The relay authenticates tokens in constant time bound 1:1 to each subdomain (one hub can never hijack another's subdomain) and returns `503` cleanly while a hub is offline.

### Optional Artifacts settings

These keys matter only if you use [Artifacts](/artifacts/) and want public artifacts, share links or custom domains. Without them, Artifacts still works privately inside the hub.

```toml
# artifact_bind = "127.0.0.1:8787"                  # the public listener for public artifacts and share links
# artifact_public_url = "https://share.example.org" # the address share links use
# artifact_quota_mb = 5120                          # room for all artifacts, in MB (default 5120)
# artifact_dns_resolver = "9.9.9.9:53"              # DNS server for domain checks (default: first nameserver in /etc/resolv.conf)
```

| Key | Default | What it does |
|---|---|---|
| `artifact_bind` | unset (no public listener) | Address for a second listener that serves only public artifacts and share links, never the hub's pages or APIs, and never reads or sets a cookie. Keep it on `127.0.0.1` and put a proxy (Caddy, Cloudflare Tunnel, Nginx or Tailscale Funnel) in front of it. |
| `artifact_public_url` | unset | The public HTTPS address share links are made with. |
| `artifact_quota_mb` | `5120` | How much all artifacts together may hold on the hub. |
| `artifact_dns_resolver` | first `nameserver` in `/etc/resolv.conf` | The DNS server custom-domain checks ask, as `ip` or `ip:port`. |

Restart the hub after changing them: `systemctl --user restart mixtape-hub`.

### 3. Enable the systemd user service

```sh
install -Dm644 deploy/mixtape-hub.service ~/.config/systemd/user/mixtape-hub.service
systemctl --user daemon-reload
systemctl --user enable --now mixtape-hub
loginctl enable-linger "$USER"
```

Copy the unit file rather than symlinking it so moving or removing your source checkout does not stop the service.

### 4. Expose the socket via Tailscale Serve

```sh
tailscale serve --bg --https=7443 "unix:$XDG_RUNTIME_DIR/mixtape/hub.sock"
```

If Tailscale reports insufficient permissions, run with `sudo`.

## Providing `mxtp` builds to hand out

Machines download `mxtp` directly from your hub during pairing and self-updates. The hub serves builds placed in `~/.local/state/mixtape-hub/dist/` (or `<state_dir>/dist/`):

- `mxtp-linux-x86_64`
- `mxtp-linux-aarch64`
- `mxtp-macos-x86_64`
- `mxtp-macos-aarch64`

When installing via `deploy/get.sh` or `deploy/install.sh --download`, all four builds are downloaded and checksum-verified automatically.

To cross-build static Linux and macOS builds from source in pure Go (no cross-compiler needed):

```sh
for pair in linux/amd64:linux-x86_64 linux/arm64:linux-aarch64 darwin/amd64:macos-x86_64 darwin/arm64:macos-aarch64; do
  go_target="${pair%%:*}"
  asset="mxtp-${pair##*:}"
  GOOS="${go_target%/*}" GOARCH="${go_target#*/}" CGO_ENABLED=0 \
    go build -trimpath -ldflags='-s -w' -o "$HOME/.local/state/mixtape-hub/dist/$asset" ./cmd/mxtp
done
```

When you drop newer builds into `dist/`, an owner-signed update carries their SHA-256 digests so paired machines self-update safely with automatic rollback. See [Background Sync & Updates](/sync-and-updates/#signed-self-updating-mxtp).

## Passkeys and recovery

- In **Tailscale mode**, during the first `first_run_minutes` (default 30) while no passkey exists, an allowed Tailscale login can enrol the first passkey in the browser.
- In **standalone passkey mode (`auth = "passkey"`)**, anonymous browser registration is always disabled: `mxtp hub` prints a one-time 15-minute setup link automatically on first start when no passkey exists.
- After that window — or if you ever lose your passkeys — run on the hub machine:

```sh
mxtp hub setup
```

This prints a single-use link and QR code valid for 15 minutes. Add a second passkey under **Settings → Passkeys** as a backup.

## Keystore backup and restore

MCP server API keys live encrypted in `~/.local/state/mixtape-hub/keystore/` and never enter git. Back them up off the hub:

```sh
# Encrypt with a passphrase (prompted twice)
mixtape-hub keystore export ~/mixtape-keys.age

# Or encrypt to your own age public key
mixtape-hub keystore export ~/mixtape-keys.age --to age1...
```

Restore on a new or rebuilt hub:

```sh
mixtape-hub keystore restore ~/mixtape-keys.age
# Or with an age identity file:
mixtape-hub keystore restore ~/mixtape-keys.age --identity key.txt
```

## Installing the hub as a desktop web app (PWA)

Open your hub URL in Chrome, Chromium, Brave, or Edge and click **Install Mixtape** (the install icon in the address bar or browser menu). This creates a dedicated window with the Mixtape cassette icon and native window chrome.

## Checking hub status

```sh
systemctl --user status mixtape-hub
journalctl --user -u mixtape-hub -n 30
```

## Removing the hub

```sh
systemctl --user disable --now mixtape-hub
tailscale serve --https=7443 off
rm -f ~/.config/systemd/user/mixtape-hub.service ~/.local/bin/mixtape-hub ~/.config/mixtape/hub.toml
rm -rf ~/.local/state/mixtape-hub
```

Your knowledge repo (`~/Knowledge`) and its full git history remain untouched. Paired machines continue working offline from their last applied local copies until you remove `mxtp` from them.
