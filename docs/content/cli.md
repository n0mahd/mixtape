---
title: CLI Reference
nav_title: CLI reference
description: Complete command reference for mixtaped (local sync, Local Mixtape, and remote hub management) and mixtape-hub.
section: Reference
order: 1
---

Everything the hub web UI changes can also be managed from the terminal with `mixtaped`, using the exact same hub operations. Add `--json` to hub read commands for structured output suitable for scripts and agents.

## `mixtaped` — local machine commands

These commands operate on the local machine using `~/.config/mixtape/client.toml`.

| Command | Description |
|---|---|
| `mixtaped pair <hub-url> <code> [--machine NAME] [--adopt DIR]... [--memory-store DIR]` | Pair this login with a hub using a one-time pairing code. `--adopt` takes over symlinks an older script made into `DIR`; `--memory-store` points Claude Code memory links at a local knowledge checkout. |
| `mixtaped run` | Fetch, verify, and apply the latest signed update. Self-updates first if the update names a newer owner-signed `mixtaped` digest. |
| `mixtaped run --dry-run` | Print what the next pass would change without modifying any files. |
| `mixtaped run --summary` | Apply the latest update and print a short two- or three-line summary. |
| `mixtaped daemon` | Run passes from one long-lived process (on start, every minute, and when poked by `mixtaped wake`), keeping checked-copy stamps in memory. |
| `mixtaped wake [--trigger=systemd\|launchd\|exec]` | Listen to `GET /api/events` on the hub and trigger a pass as soon as a newer update is stored. |
| `mixtaped status` | Show pairing details, last applied update, and any pending changes. |
| `mixtaped ui [--print]` | Start Local Mixtape on `127.0.0.1` and open it in the system browser (or print its URL with `--print`). |
| `mixtaped sandbox-paths` | Print `ReadWritePaths=` lines needed by `mixtaped.service` for `project_roots` or `memory_store` paths outside `$HOME`. |
| `mixtaped --version` | Print the installed `mixtaped` version. |

## `mixtaped` — authenticating to the hub CLI API

Create a revocable CLI token in the hub under **Settings → CLI tokens** (requires a fresh passkey tap) or on the hub machine with `mixtape-hub token <name>`, then save it on your workstation (stored in `~/.config/mixtape/cli.toml`, mode `0600`):

```sh
mixtaped login https://hub.example.ts.net:7443          # reads token from stdin or hidden prompt
mixtaped auth https://hub.example.ts.net:7443 <token>   # alternative form
```

A CLI token can perform every edit, import, secret write, and sync pause through `/api/admin/*`, but can **never** enrol/remove passkeys, resume background sync, or sign updates.

## `mixtaped` — managing the hub from the terminal

### Machines & pairing

```sh
mixtaped pair-code                      # get a one-time install command from the hub
mixtaped machines [list]                # list paired and tracked machines
mixtaped machines add <you@host>        # install and pair mixtaped over SSH using your local ssh keys
mixtaped machines track <name>          # add an unpaired machine name to the hub
mixtaped machines remove <name-or-id>   # remove a machine or unpair a client ID
```

### Skills (`mixtaped skills`)

```sh
mixtaped skills list [--json]
mixtaped skills show <name> [--project P | --public] [--file F] [--json]
mixtaped skills add <folder | github-url | owner/repo> [--name N] [--project P]
mixtaped skills edit <name> --file <path|-> [--project P]
mixtaped skills toggle <name> --agent <agent|all> --on|--off [--project P]
mixtaped skills scope <name> --global | --projects a,b
mixtaped skills import [name | --all]
mixtaped skills updates [check | apply <name|--all>] [--json]
mixtaped skills remove <name> [--project P]
```

### Instructions (`mixtaped instructions`)

```sh
mixtaped instructions list [--json]
mixtaped instructions show [global | <project>] [--claude] [--json]
mixtaped instructions set [global | <project>] --file <path|-> [--claude]
mixtaped instructions claude-mode <choice>
```

### Memory (`mixtaped memory`)

```sh
mixtaped memory list [--json]
mixtaped memory show <name> [--json]
mixtaped memory set <name> --file <path|->
mixtaped memory import [name | --all]
mixtaped memory remove <name>
```

### Hooks (`mixtaped hooks`)

```sh
mixtaped hooks list [--json]
mixtaped hooks show <name> [--project P] [--json]
mixtaped hooks import [name | --all]
mixtaped hooks remove <name> [--project P]
```

### MCP servers & secrets (`mixtaped mcp`)

```sh
mixtaped mcp list [--json]
mixtaped mcp remove <name>
mixtaped mcp secrets list [--json]
mixtaped mcp secrets set <name>      # reads value from stdin or hidden prompt, never an argument
mixtaped mcp secrets remove <name>
```

### Proposals (`mixtaped proposals`)

```sh
mixtaped proposals list [--json]
mixtaped proposals approve <id>
mixtaped proposals decline <id>
```

### Settings & background sync (`mixtaped settings`, `mixtaped sync`)

```sh
mixtaped settings show [--json]
mixtaped settings set [--push-after-save true|false] [--auto-update true|false]
mixtaped sync status [--json]
mixtaped sync pause                  # pause background sync immediately (resuming needs your passkey on the hub)
```

## `mixtape-hub` — hub server commands

Run directly on the hub machine (uses `~/.config/mixtape/hub.toml` or `MIXTAPE_HUB_CONFIG`):

| Command | Description |
|---|---|
| `mixtape-hub` | Start the hub server on its configured Unix socket. |
| `mixtape-hub setup` | Print a one-time setup link and QR code (valid 15 minutes) to add a passkey or recover from lockout. |
| `mixtape-hub pair-code` | Print a one-time install command to pair a machine. |
| `mixtape-hub token <name>` | Create a revocable CLI token for remote terminal management. |
| `mixtape-hub keystore list` | List stored MCP secret names (never values). |
| `mixtape-hub keystore set <name>` | Store or replace a secret from stdin or a hidden prompt. |
| `mixtape-hub keystore remove <name>` | Delete a secret from the keystore. |
| `mixtape-hub keystore export <file> [--to <age1...>]` | Export an encrypted backup of all secrets (passphrase or age recipient). |
| `mixtape-hub keystore restore <file> [--identity <key.txt>]` | Restore secrets from an encrypted backup. |

## Environment variables

| Variable | Binary | Purpose |
|---|---|---|
| `MIXTAPE_HUB_CONFIG` | `mixtape-hub` | Override path to `hub.toml` (default `~/.config/mixtape/hub.toml`). |
| `MIXTAPE_HUB_BWRAP` | `mixtape-hub` | Override path to root-owned `bwrap` binary (default `/usr/bin/bwrap` or `/bin/bwrap`). |
| `MIXTAPE_SKIP_CLOCK_SYNC_CHECK` | `mixtaped` | Skip Linux `timedatectl` clock-sync verification before accepting delegated updates (for machines whose clock sync is not reported to systemd). |
| `MIXTAPE_RELEASE_URL` | `deploy/get.sh` | Override the HTTPS base URL used to download release artifacts. |
