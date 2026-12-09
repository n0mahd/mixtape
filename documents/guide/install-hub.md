# Install the hub

The hub is the one machine that holds your setup and serves the Mixtape web page. Pick a
machine that is usually on. You do this once.

## You need

- Linux with systemd user services. The hub doesn't run on macOS or Windows, and
  containers and WSL often lack the user session it needs.
- [Tailscale](https://tailscale.com), signed in, with HTTPS certificates turned on for
  your Tailscale network, your "tailnet" (admin console, DNS page). Passkeys only work
  over HTTPS.
- `git`, with a name and email set (`git config --global user.name …` and `user.email`):
  every save is a commit.
- Optional: a git remote for your knowledge repo, such as a private GitHub repo. Machines
  fetch updates from the hub, so they don't need one, but it is a backup off the hub's
  machine and the way memory from other machines comes back.
- `curl` (and `tar`, `sha256sum`) to download prebuilt releases. The Rust toolchain
  ([rustup](https://rustup.rs)) is only needed if you want to build from source; the repo
  pins the version in `rust-toolchain.toml`.
- A browser that can use passkeys.
- `bwrap` ([bubblewrap](https://github.com/containers/bubblewrap), the `bubblewrap` package)
  if the hub will run MCP servers itself (`kind = "hub"`): each runs walled off in it, and
  without it the hub starts none. The hub uses `/usr/bin/bwrap` or `/bin/bwrap`, never one
  on its PATH; set `MIXTAPE_HUB_BWRAP` for one installed elsewhere, owned by root.

## The knowledge repo

Your setup lives in one git repo, usually `~/Knowledge`. The hub reads and commits to
it; machines fetch what each update pins from the hub. Everything in it is plain files:

| Path | What it holds |
|---|---|
| `AGENTS.md` | Instructions every agent gets |
| `skills/<name>/SKILL.md` | Skills, one folder each, with any files they use |
| `memory/**.md` | Memory pages your agents read and write |
| `hooks/<name>/` | Hooks: a `hook.toml` (event, matcher, which agents) and its script |
| `agents/<name>.md` | Subagents, for Claude Code |
| `mixtape/placements.toml` | Written by Mixtape: which agents get which skills, where that differs from the default |

Any of these can be missing. If you have no knowledge repo yet, the install script makes
a starter one in `~/Knowledge`, on branch `main`, with one commit. That is enough: with
no remote, an update names your latest commit and machines fetch it from the hub.

A remote is still recommended, as a backup that doesn't live on the hub's machine. Add one
and push once:

```sh
git -C ~/Knowledge remote add origin git@github.com:you/knowledge.git
git -C ~/Knowledge push -u origin main
```

With a remote, each Send pushes to it after your passkey tap and the update names the
pinned commit (the `-u` sets the upstream branch). Machines still fetch from the hub, and
fall back to the remote only when the hub can't serve an update's files. Memory notes your
agents write on other machines still travel through the knowledge repo's git remote, so
those machines need the remote (and credentials for it) to share memory. Keep the repo
private; it holds your memory and instructions.

## The quick way

Without cloning the repo, pick a port and run:

```sh
curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/n0mahd/mixtape/main/deploy/get.sh \
  | sh -s -- https://hub.example.ts.net:7443
```

Or from a clone of the Mixtape repo:

```sh
deploy/install.sh https://hub.example.ts.net:7443
```

Use your hub's own Tailscale name; run `deploy/install.sh` without an address and it
suggests one. `deploy/get.sh` always downloads the latest GitHub release (no Rust
toolchain needed). From a clone, `deploy/install.sh` builds from source by default so a
newer checkout never downgrades the hub or writes config keys an older binary rejects; it
downloads automatically only when the checkout sits on the exact tag of the latest
release, or when you pass `--download` (and `--build` always compiles from source).

Before downloading or building anything, it checks for git, a signed-in Tailscale and
systemd user services, and says in one sentence what's missing. Then it lists what it
will create and asks `Continue? [Y/n]` when run from a terminal (including when `get.sh`
is piped to `sh`, by reading from `/dev/tty`); when there is no terminal, it goes on
without asking.

It then:

1. downloads `mixtape-hub` for this CPU from the latest release, checks its SHA-256 against
   `SHA256SUMS`, and installs it as `~/.local/bin/mixtape-hub` (or builds it with `cargo`
   when building from source),
2. downloads all four `mxtp` client builds (`linux-x86_64`, `linux-aarch64`,
   `macos-x86_64`, `macos-aarch64`), checks their SHA-256 sums, and puts them where the
   hub hands them out (see [mxtp builds](#give-the-hub-mxtp-builds-to-hand-out); when
   building from source it builds only this machine's CPU),
3. makes the starter knowledge repo, if `~/Knowledge` doesn't exist,
4. writes `~/.config/mixtape/hub.toml`, if there isn't one, letting in your Tailscale
   login,
5. installs and starts the user service, and sets it to keep running after you log out,
6. puts the hub on your tailnet with `tailscale serve`,
7. checks the service is running, and prints a one-time link to create your passkey.

If Tailscale prints a link to turn on HTTPS or Serve, open it and approve; the script
goes on once you have. Running the script again is safe: it keeps your config and your
knowledge repo as they are, updates the binaries, and restarts the hub.

The steps below do the same by hand from source.

## By hand (from source)

### 1. Build

```sh
cargo build --release -p mixtape-hub
install -Dm755 target/release/mixtape-hub ~/.local/bin/mixtape-hub
```

### 2. Write the config

Copy `deploy/hub.example.toml` to `~/.config/mixtape/hub.toml` and edit it:

```toml
allowed_logins = ["you@github"]       # your Tailscale login
knowledge = "~/Knowledge"
public_url = "https://hub.example.ts.net:7443"
# public_skills = "~/Skills"          # optional: a second, shareable skills repo
# projects_dir = "~/Projects"         # optional: repos here with agent files are projects
```

`tailscale whois $(tailscale ip -4)` shows your login, under User. `public_url` is the
address you will open. Passkeys are tied to it, so pick it once. Without it the hub is
read-only.

### 3. Start the service

```sh
install -Dm644 deploy/mixtape-hub.service ~/.config/systemd/user/mixtape-hub.service
systemctl --user daemon-reload
systemctl --user enable --now mixtape-hub
loginctl enable-linger "$USER"        # keep it running after you log out
```

Copy the unit rather than linking it, so moving or deleting the clone doesn't stop the
hub. The hub listens on a private socket, not a network port.

### 4. Put it on your tailnet

```sh
tailscale serve --bg --https=7443 "unix:$XDG_RUNTIME_DIR/mixtape/hub.sock"
```

If Tailscale says you lack permission, run it with `sudo`.

## Who can open it

Only logins in `allowed_logins` get in. Everyone else on your tailnet, including other
people's logins and devices with a Tailscale tag (tagged devices have no login), gets a
403 "Mixtape is open only to its owner's Tailscale login". That's enough to read; every
change also needs your passkey.

## Create your passkey

While the hub has no passkey, it gives you a 30-minute window after it starts. Open your
`public_url` in a browser, signed in to Tailscale as the login in `allowed_logins`. Name
the passkey and tap **Create passkey**.

Missed the window, or lost your passkeys? On the hub run:

```sh
mixtape-hub setup
```

It prints a link and a QR code that work once, for 15 minutes. Scan the QR code to add
your phone.

Add a second passkey in **Settings → Passkeys** (a phone or a security key), so losing
one device doesn't lock you out. Adding it asks for a tap from your first passkey.

## Give the hub mxtp builds to hand out

Machines install mxtp from the hub, so the hub needs a build for each kind of machine.
It keeps them in `~/.local/state/mixtape-hub/dist/` (the hub's state folder; `state_dir`
in the config changes it), named `mxtp-<os>-<cpu>`: `mxtp-linux-x86_64`,
`mxtp-linux-aarch64`, `mxtp-macos-x86_64`, `mxtp-macos-aarch64`. You only need the
ones for the machines you use.

When you install from a GitHub release (`deploy/get.sh` or `deploy/install.sh --download`,
or from a clone checked out on the latest release tag), all four builds are downloaded,
checked against `SHA256SUMS`, and placed in `dist/` automatically.

When building from source (`deploy/install.sh` from a clone, or `--build`), the install
script makes the one
for the hub's own CPU. When the musl target is installed
(`rustup target add x86_64-unknown-linux-musl`, and `cargo-zigbuild` with `zig` if a
plain build doesn't link), that build is static and runs on any Linux machine with that
CPU. Otherwise it's built for the hub's own system and suits only machines with the same
CPU and a similar or newer Linux.

For other CPUs, build static binaries with
[cargo-zigbuild](https://github.com/rust-cross/cargo-zigbuild) (it needs `zig`):

```sh
cargo install cargo-zigbuild
rustup target add x86_64-unknown-linux-musl aarch64-unknown-linux-musl
for arch in x86_64 aarch64; do
  cargo zigbuild --release -p mixtape-client --target $arch-unknown-linux-musl
  install -Dm755 target/$arch-unknown-linux-musl/release/mxtp \
    ~/.local/state/mixtape-hub/dist/mxtp-linux-$arch
done
```

For Macs, build on a Mac (Apple silicon shown; use `x86_64` for Intel) and copy the
result to the hub. mxtp links Apple's Security framework, so it can't be cross-built
from Linux:

```sh
cargo build --release -p mixtape-client
scp target/release/mxtp <hub>:.local/state/mixtape-hub/dist/mxtp-macos-aarch64
```

Repeat this when mxtp changes; machines get the new build the next time you install it
on them.

## Check it

```sh
systemctl --user status mixtape-hub
journalctl --user -u mixtape-hub -n 20
```

Open the page. **Machines** should list the hub with the agents it found. Next:
[add a machine](add-a-machine.md), starting with the hub's own machine if you run agents
there.

To remove the hub later, see [removing the hub](add-a-machine.md#removing-the-hub).

## Keys for MCP servers

Keys that MCP servers need (API keys, tokens) stay on the hub, in its keystore
(`~/.local/state/mixtape-hub/keystore/`). Each key is its own encrypted file; the hub uses a
key only to reach the server it belongs to, and never shows it again.

```sh
mixtape-hub keystore set search        # type the key; it isn't echoed
mixtape-hub keystore list              # names only
mixtape-hub keystore remove search
```

### Back up the keystore

Keep a backup off the hub, so a lost or replaced machine doesn't lose your keys:

```sh
mixtape-hub keystore export ~/mixtape-keys.age              # asks for a passphrase, twice
mixtape-hub keystore export ~/mixtape-keys.age --to age1…   # or encrypt to your own age key
```

The file is encrypted to that passphrase or age recipient, holds every key, and is
written only if it doesn't exist yet. Move it somewhere safe, such as a password manager
or an offline drive. On the new hub:

```sh
mixtape-hub keystore restore mixtape-keys.age                       # asks for the passphrase
mixtape-hub keystore restore mixtape-keys.age --identity key.txt    # or opens it with your age identity
```

Restoring replaces keys of the same name and leaves the others.

## Add Mixtape to your app launcher

Open the hub page in Chrome, Chromium, Brave or Edge and choose **Install Mixtape** (the
install icon at the end of the address bar, or the browser menu's *Cast, save and share →
Install page as app*). The browser adds a Mixtape launcher with the Mixtape icon, opens it in
its own window, and keeps that window grouped under the same icon in your dock or task bar.

A launcher made by hand, such as Omarchy's *Install Web App*, gets the icon too, but it has
to guess the window's name from the browser. If its window shows a generic icon in the
dock, remove that launcher and use the browser's **Install Mixtape** instead.
