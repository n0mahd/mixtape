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
mixtaped mcp activity [--q Q] [--server S] [--machine M] [--verdict V] [--json]
mixtaped mcp secrets list [--json]
mixtaped mcp secrets set <name>      # reads value from stdin or hidden prompt, never an argument
mixtaped mcp secrets remove <name>
mixtaped mcp-proxy [server|all]      # stdio-to-HTTP bridge to <hub>/gateway/<server> (default: all)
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
mixtaped settings artifacts on|off   # turn Artifacts on or off on the hub
```

### Cookie sync (`mixtaped cookies`)

See [Cookie Sync](/cookies/). These commands run on the machine itself and need no CLI token; they set this machine's own consent in `[cookies]` in `client.toml` (the owner's role on the hub is the other key):

```sh
mixtaped cookies enable --source [--browser firefox[:profile]]...   # this machine may send its browser's cookies
mixtaped cookies enable --sink [--cdp-port N]                       # this machine may receive them (default port 9223)
mixtaped cookies disable [--source | --sink]    # withdraw consent; --sink first removes what was injected
mixtaped cookies status [--json]                # consent, hub role, injected count
mixtaped cookies doctor                         # browsers, decryption, DevTools port (counts only)
mixtaped cookies sync                           # run one sync now
mixtaped cookies launch [--browser B] [--port N] [--url U]  # open a dedicated Chromium browser for sink injection
```

These manage the hub's side and use your CLI token. They show metadata only, never values, and can only take away:

```sh
mixtaped cookies list [--domain D] [--json]     # what the hub keeps
mixtaped cookies revoke <domain> [--name N --path P]
mixtaped cookies off                            # turn cookie sync off and empty the vault
mixtaped cookies revoke-all                     # needs your passkey: prints the hub page to do it
```

### Artifacts (`mixtaped artifacts`)

See [Artifacts](/artifacts/). Artifacts must be on (`mixtaped settings artifacts on`).

```sh
mixtaped artifacts publish <folder|file.html|file.md|file.zip> --slug S [--title T] [--message M] [--preview]
mixtaped artifacts list [--json]
mixtaped artifacts show <slug> [--json]
mixtaped artifacts versions <slug> [--json]
mixtaped artifacts promote <slug> <version>
mixtaped artifacts rollback <slug> [version]
mixtaped artifacts export <slug> [--version N] [--out file.zip]
mixtaped artifacts pull <slug> [--version N] [--out folder]
mixtaped artifacts comments <slug> [--version N] [--unresolved] [--json]
mixtaped artifacts reply <slug> <comment-id> <text> [--resolve]
mixtaped artifacts share <slug> [--label L] [--version N] [--expires 7d] [--password]
mixtaped artifacts shares <slug> [--json]
mixtaped artifacts unshare <slug> <share-id>
mixtaped artifacts visibility <slug> private|public
mixtaped artifacts domains [list]
mixtaped artifacts domains add <name> [--target T]
mixtaped artifacts domains check <name>
mixtaped artifacts domains attach <name> --target T
mixtaped artifacts domains remove <name>
mixtaped artifacts delete <slug>
mixtaped artifacts restore <slug>
```

`publish` uploads only changed files and prints the hub links. `share --password` reads the password from standard input or a hidden prompt, never from an argument.

> [!NOTE]
> **`--as-owner`.** On a paired machine, `mixtaped artifacts …` acts as the machine, with an agent's narrower powers: its publishes to public or shared artifacts land in preview, and it can't change visibility, share links or domains, delete, restore, or resolve comments. Add `--as-owner` from an interactive terminal to use your saved CLI token instead. On a workstation that only has a CLI token and isn't paired, the CLI token is used.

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
