# Mixtape

One place for your complete agent setup: skills, instruction files, memory, hooks and MCP
servers, carried to every machine, harness and login.

**Documentation:** [docs.mixtapeai.dev](https://docs.mixtapeai.dev/) (and [`llms.txt`](https://docs.mixtapeai.dev/llms.txt) / [`llms-full.txt`](https://docs.mixtapeai.dev/llms-full.txt) for AI agents).

The hub runs on Linux. mixtaped, the client, runs on Linux (x86_64 and ARM) and macOS
(Apple silicon and Intel).

- **Hub:** a web app, reached over your Tailscale network, that keeps everything in a git
  repo of your own. Sign in once with your passkey to turn on background sync; every save
  commits to git and reaches your machines automatically, while MCP secrets stay encrypted
  in the hub keystore.
- **mixtaped:** a small service on each machine that applies signed updates to each
  agent's own config (Claude Code, Codex, OpenCode, Pi, Antigravity and others) and
  reports what it applied.

Two optional features, off until you turn them on in the hub's Settings:

- **[Cookies](https://docs.mixtapeai.dev/cookies/):** carry browser sign-ins from the machine
  you browse on to your agent machines' Chromium, site by site. Values are encrypted on the
  hub and never go in git.
- **[Artifacts](https://docs.mixtapeai.dev/artifacts/):** you or your agents publish HTML,
  Markdown and SVG pages or small static sites to the hub. Every version is kept; share
  them with a link or on your own domain.

Mixtape is early software by one developer. It works day to day, but expect breaking
changes between versions. The desktop tray app (`desktop/`) is a first slice: it builds
from source on Linux and isn't packaged yet.

## You need

- A Linux machine with systemd for the hub, usually on.
- `git` and `curl` (and the Rust toolchain from [rustup](https://rustup.rs) only if you want
  to build from source).
- A [Tailscale](https://tailscale.com) account, with HTTPS certificates turned on (admin
  console, DNS page). Passkeys only work over HTTPS.
- A browser that can use passkeys.
- Optional: a git remote for your knowledge repo, such as a private GitHub repo, as a
  backup. Machines fetch updates from the hub, so they need no git credentials.

## Quick start

On the Linux machine that will be the hub, pick its Tailscale address and a port (such as
`https://hub.example.ts.net:7443`):

```sh
curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/n0mahd/mixtape/main/deploy/get.sh \
  | sh -s -- https://hub.example.ts.net:7443
```

1. That downloads the latest GitHub release (`mixtape-hub` and all four `mixtaped` client
   builds, checked against `SHA256SUMS`), sets up a starter knowledge repo if you have
   none, starts the user service, puts it on your tailnet, and prints a link to create
   your passkey. Adding a remote to the knowledge repo, as the script shows, is
   recommended as a backup.
   From a clone, `deploy/install.sh https://hub.example.ts.net:7443` builds from source by
   default (or downloads when the checkout sits on the latest release tag); pass
   `--download` to install the latest release without compiling, or `--build` to always
   compile.
2. On every machine whose agents Mixtape should manage, the hub's own machine included:
   **Machines → Add a machine** in the hub, then run the command it shows.
3. Edit a skill in the hub and press Save. Your machines have it within a minute.

The full documentation lives at [docs.mixtapeai.dev](https://docs.mixtapeai.dev/) (source in
`docs/content/`, built with `node docs/build.mjs`), alongside the in-repo
[user guide](documents/guide/README.md). The design is in `documents/` (strategy,
architecture, decisions) and setup files are in `deploy/`. The public site (mixtapeai.dev)
is in `site/`.

```sh
cargo fmt && cargo clippy --all-targets -- -D warnings && cargo test
node docs/build.mjs --check
deploy/test-install.sh   # the installer, in throwaway homes with stand-in system tools
```

## Licence, security and issues

MIT, see [LICENSE](LICENSE). Report security problems privately as
[SECURITY.md](SECURITY.md) describes. Bugs and ideas go to the
[issue tracker](https://github.com/n0mahd/mixtape/issues).
