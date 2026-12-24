---
title: CLI Reference
nav_title: CLI reference
description: Complete command reference for mxtp (local sync, Local Mixtape, remote hub management, and hub server commands).
section: Reference
order: 1
---

Everything the hub web UI changes can also be managed from the terminal with `mxtp`, using the exact same hub operations. On macOS and Linux, the same `mxtp` binary also runs hub commands via `mxtp hub …`. Add `--json` to hub read commands for structured output suitable for scripts and agents.

## `mxtp` — local machine commands

These commands operate on the local machine using `~/.config/mixtape/client.toml`.

| Command | Description |
|---|---|
| `mxtp pair <hub-url> <code> [--machine NAME] [--adopt DIR]... [--memory-store DIR]` | Pair this login with a hub using a one-time pairing code. `--adopt` takes over symlinks an older script made into `DIR`; `--memory-store` points Claude Code memory links at a local knowledge checkout. |
| `mxtp run` | Fetch, verify, and apply the latest signed update. Self-updates first if the update names a newer owner-signed `mxtp` digest. |
| `mxtp run --dry-run` | Print what the next pass would change without modifying any files. |
| `mxtp run --summary` | Apply the latest update and print a short two- or three-line summary. |
| `mxtp daemon` | Run passes from one long-lived process (on start, every minute, and when poked by `mxtp wake`), keeping checked-copy stamps in memory. |
| `mxtp wake [--trigger=systemd\|launchd\|exec]` | Listen to `GET /api/events` on the hub and trigger a pass as soon as a newer update is stored. |
| `mxtp status` | Show pairing details, last applied update, and any pending changes. |
| `mxtp mcp-stdio [--server <name>]` | Local stdio-to-HTTP MCP bridge to `<hub>/gateway/<name>` (defaults to `mixtape`) using this machine's 0600 gateway token, with bounded 4 MiB framing and zero secrets in client configs. |
| `mxtp ui [--print]` | Start Local Mixtape on `127.0.0.1` and open it in the system browser (or print its URL with `--print`). |
| `mxtp t3-overlay enable [--configure-t3-desktop] [--port 47391] [--frontend-dir DIR]` | Enable `[t3] overlay = true` in `client.toml`, optionally layer the overlay onto a static custom T3 frontend directory (`[t3].overlay_frontend_dir`, pass `--frontend-dir=""` to clear back to stock UI), install and start/restart the user-level background service (`mxtp-t3-overlay.service` / `dev.mxtp.t3-overlay.plist`), and with `--configure-t3-desktop` atomically configure `customFrontend` in `~/.t3/userdata/desktop-settings.json` (with a one-time `.mixtape-backup`). |
| `mxtp t3-overlay disable` | Disable `[t3] overlay` in `client.toml`, remove Mixtape's `customFrontend` entry from `desktop-settings.json` without touching third-party custom frontends, and stop/remove the shared overlay background service when Herdr Desktop overlay is not using it. |
| `mxtp t3-overlay status [--json]` | Report T3 Code detection (`~/.t3/userdata`), `client.toml` state, optional `frontend_dir`, background service status, listening URL, ML-DSA-44 fingerprint, and whether T3 Code Desktop points to Mixtape's overlay. |
| `mxtp t3-overlay [serve] [--port 47391] [--frontend-dir DIR]` | Run the loopback zero-fork Mixtape overlay proxy in the foreground (`View → Use Custom Frontend…`), optionally serving a static custom frontend build directory while proxying API/WebSocket requests to T3 Code, printing its URL and ML-DSA-44 fingerprint. |
| `mxtp herdr-overlay enable [--port 47391]` | Install Mixtape's standalone GPUI mod (`~/.config/herdr-app/mods/mixtape-overlay/`), wire the docked `Mixtape` right-panel tab into Mixtape Look if installed, and ensure the shared local overlay service (`mxtp-t3-overlay.service` / `dev.mxtp.t3-overlay.plist`) is running without touching `keys.json` or T3 Code settings. |
| `mxtp herdr-overlay disable` | Remove `mods/mixtape-overlay/` (and its Mixtape Look panel tab if present) and stop/remove the shared local overlay service when T3 Code overlay is not enabled. |
| `mxtp herdr-overlay status [--json]` | Report Herdr Desktop detection, `mods/mixtape-overlay/` installation, shared overlay service and session file state, and whether Mixtape Look's docked panel is wired. |
| `mxtp themes status [--json]` | Show Mixtape theme detection, installation, and active mode (`auto`/`light`/`dark`) for Herdr Desktop (the native `Mixtape` Look — `layouts/mixtape.json`, `mods/mixtape/`, and `mixtape-light.json` / `mixtape-dark.json`) and T3 Code (dual-mode `mixtape.json`). |
| `mxtp themes apply <herdr-desktop\|t3> [--mode auto\|light\|dark] [--install-only]` | Install Mixtape's native Look & Tactile Studio Light/Dark themes for Herdr Desktop (`layouts/mixtape.json`, `mods/mixtape/`, `themes/mixtape-{light,dark}.json`, switching layout via `layout.switch` or `shared.json`) or dual-mode `mixtape.json` for T3 Code (backing up any customized `mixtape.json` to `~/.local/state/mixtape-client/replaced/` first) and activate live without restarting (default `--mode auto`; `--install-only` adds to the picker only). |
| `mxtp themes remove <herdr-desktop\|t3>` | Switch Herdr Desktop back to `main` first and remove Mixtape's Look, mod, layout state, and theme files (or remove T3 Code's `mixtape.json` while leaving user-customized legacy split files untouched), clearing Mixtape theme and layout settings. |
| `mxtp dream status [--json]` | Show Dreaming policy, 3-way scopes (`Memory`, `Instructions`, `Skills`), assigned machine and agent, local sessions since the last dream, due state, and latest run summary. |
| `mxtp dream configure [--enable\|--disable] [--memory off\|suggest\|on] [--instructions off\|suggest\|on] [--skills off\|suggest\|on] [--cadence C] [--sessions N] [--deep-days N] [--machine M\|none] [--agent A\|none] [--json]` | Read or update Dreaming policy and 3-way scopes on the hub via `/api/admin/dream` (uses your CLI token from `mxtp login`). |
| `mxtp dream run [--light \| --deep] [--agent <agent>] [--dry-run]` | Run one scope-aware Dreaming pass with an allowlisted headless agent (`claude-code`, `codex`, `opencode`, `antigravity`, `pi`), auto-selecting Light vs. Deep unless overridden, and post a secret-masked report to the hub (skips cleanly when all 3 scopes are `Off`). |
| `mxtp skills propose [name \| --all] [--allow-tool] [--dry-run] [--json]` | List local outside skills on this paired machine or stage one or all secret-clean outside skills as `Kind::Skill` proposals on the hub (`POST /api/proposals`) while refreshing the machine's full report. Pass `--allow-tool` to opt in to staging tool-managed skills. |
| `mxtp hooks propose [key \| --all] [--allow-tool] [--dry-run] [--json]` | List local outside hooks on this paired machine or stage one (`<key>` / `<name>`) or all importable, secret-clean local outside hooks as non-executable proposals on the hub (`POST /api/proposals`) and print the hub review URL (`/hooks#hook-proposals`). Pass `--allow-tool` to opt in to proposing tool-owned hooks. |
| `mxtp mcp propose [name \| --all] [--dry-run] [--json]` | List local outside MCP servers on this paired machine (secret-free: URLs strip credentials/queries, secrets report key names only) or publish fresh outside MCP metadata immediately to the paired hub and print `/mcp#outside-mixtape`. |
| `mxtp sandbox-paths` | Print `ReadWritePaths=` lines needed by `mxtp.service` for `project_roots` or `memory_store` paths outside `$HOME`. |
| `mxtp --version` | Print the installed `mxtp` version. |

## `mxtp` — authenticating to the hub CLI API

Create a revocable CLI token in the hub under **Settings → CLI tokens** (requires a fresh passkey tap) or on the hub machine with `mxtp hub token <name>`, then save it on your workstation (stored in `~/.config/mixtape/cli.toml`, mode `0600`):

```sh
mxtp login https://hub.example.ts.net:7443          # reads token from stdin or hidden prompt
mxtp auth https://hub.example.ts.net:7443 <token>   # alternative form
```

A CLI token can perform every edit, import, secret write, and sync pause through `/api/admin/*`, but can **never** enrol/remove passkeys, resume background sync, or sign updates.

## `mxtp` — managing the hub from the terminal

### Machines & pairing

```sh
mxtp pair-code                      # get a one-time install command from the hub
mxtp machines [list]                # list paired and tracked machines
mxtp machines add <you@host>        # install and pair mxtp over SSH using your local ssh keys
mxtp machines track <name>          # add an unpaired machine name to the hub
mxtp machines remove <name-or-id>   # remove a machine or unpair a client ID
```

### Skills (`mxtp skills`)

```sh
mxtp skills list [--json]
mxtp skills show <name> [--project P | --public] [--file F] [--json]
mxtp skills add <folder | github-url | owner/repo> [--name N] [--project P]
mxtp skills edit <name> --file <path|-> [--project P]
mxtp skills toggle <name> --agent <agent|all> --on|--off [--project P]
mxtp skills machines <name> [--project P] [--off M | --on M | --auto M | --reset] [--json]
mxtp skills scope <name> --global | --projects a,b
mxtp skills outside [--machine M] [--json]
mxtp skills import [name | --all] [--machine M] [--allow-tool] [--dry-run] [--json]
mxtp skills propose [name | --all] [--allow-tool] [--dry-run] [--json]
mxtp skills updates [check | apply <name|--all> [--overwrite-conflicts]] [--json]
mxtp skills remove <name> [--project P]
```

`mxtp skills outside` (and `mxtp skills import` without a target) lists zero-secret outside skill metadata across the hub and paired remote machines. Pass a name or `--all` (with optional `--machine M`, `--allow-tool`, or `--dry-run`) to import clean local skills and staged remote proposals in one atomic commit. `mxtp skills propose` runs locally on any paired machine using `client.toml` to list or stage local outside skills as `Kind::Skill` proposals on `/skills#skill-proposals` (pass `--allow-tool` to stage tool-managed skills) while refreshing the machine's full report.

### Instructions (`mxtp instructions`)

```sh
mxtp instructions list [--json]
mxtp instructions show [global | <project>] [--claude] [--json]
mxtp instructions set [global | <project>] --file <path|-> [--claude]
mxtp instructions agents <global | <project>> [file] [--on <agent>...] [--off <agent>...] [--clear <agent>...]
mxtp instructions claude-mode <when-no-claude-md|alongside|never>
mxtp instructions claude-reads-agents-md <when-no-claude-md|alongside|never>
mxtp instructions outside [--machine M] [--json]
mxtp instructions import [agent|key | --all] [--machine M] [--dry-run] [--json]
mxtp instructions propose [agent|key | --all] [--dry-run] [--json]
```

`mxtp instructions outside` (and `mxtp instructions import` without a target) lists zero-secret outside agent home instruction files across the hub and paired machines. Pass an agent/key or `--all` (with optional `--machine M` or `--dry-run`) to merge clean local files and staged remote proposals into Global `AGENTS.md` in one commit. `mxtp instructions propose` runs locally on any paired machine using `client.toml` to list or stage local outside instruction files as `Kind::Instruction` proposals while refreshing the machine's full report.

### Memory (`mxtp memory`)

```sh
mxtp memory list [--json]
mxtp memory show <name> [--json]
mxtp memory set <name> --file <path|->
mxtp memory outside [--machine M] [--json]
mxtp memory import [name|key | --all] [--machine M] [--dry-run] [--json]
mxtp memory propose [name|key | --all] [--dry-run] [--json]
mxtp memory remove <name>
```

`mxtp memory outside` (and `mxtp memory import` without a target) lists zero-secret outside Claude Code memory notes across the hub (registered projects and unregistered Global stray folders) and paired machines. Pass a name/key or `--all` (with optional `--machine M` or `--dry-run`) to import clean local notes and staged non-replacing remote proposals in one commit. `mxtp memory propose` runs locally on any paired machine using `client.toml` to list or stage local project and stray memory notes as `Kind::Note` proposals while refreshing the machine's full report.

### Hooks (`mxtp hooks`)

```sh
mxtp hooks list [--json]
mxtp hooks show <name> [--project P] [--json]
mxtp hooks enable <name> [--project P]
mxtp hooks disable <name> [--project P]
mxtp hooks import [key | --all] [--allow-tool] [--json]
mxtp hooks propose [key | --all] [--allow-tool] [--dry-run] [--json]
mxtp hooks remove <name> [--project P]
```

`mxtp hooks list` and `mxtp hooks show` include `mode` (`"standard"` or `"custom"`) and `event` or `events` for each hook. `mxtp hooks import` imports hub-local outside hooks (add `--allow-tool` to include tool-owned hooks; importing remote machine hooks directly requires passkey confirmation on `/hooks#outside`). `mxtp hooks propose` runs locally on any paired machine using its machine token (`client.toml`, no CLI token required): without arguments it lists local outside hooks (secret-masked); with a hook key/name or `--all` (and optional `--allow-tool` for tool-owned hooks) it stages secret-clean hooks as proposals on the hub and prints `/hooks#hook-proposals` for passkey-guarded approval.

### MCP servers & secrets (`mxtp mcp`)

```sh
mxtp mcp list [--json]
mxtp mcp import [name | --all] [--machine M] [--without-secrets] [--dry-run] [--json]
mxtp mcp propose [name | --all] [--dry-run] [--json]
mxtp mcp remove <name>
mxtp mcp activity [--q Q] [--server S] [--machine M] [--verdict V] [--json]
mxtp mcp secrets list [--json]
mxtp mcp secrets set <name>      # reads value from stdin or hidden prompt, never an argument
mxtp mcp secrets remove <name>
mxtp mcp-stdio [--server <name>] # stdio-to-HTTP bridge to <hub>/gateway/<name> (default: mixtape)
mxtp mcp-proxy [server|all]      # stdio-to-HTTP bridge to <hub>/gateway/<server> (default: all)
```

`mxtp mcp import` without arguments lists outside MCP servers discovered on the hub and paired machines (secret-free). Pass a server name or `--all` (plus optional `--machine M`, `--dry-run`, or `--without-secrets`) to import keyless `stdio` and `http`/`sse` servers via `/api/admin/mcp/import`; raw secrets are never sent over JSON — for keyed servers, import on `/mcp#outside-mixtape` or pass `--without-secrets` and run `mxtp mcp secrets set <name>`. `mxtp mcp propose` runs locally on any paired machine using `client.toml` to list or publish secret-free outside MCP metadata to `/mcp#outside-mixtape`.

### Subagents (`mxtp subagents`)

```sh
mxtp subagents list [--json]
mxtp subagents outside [--machine M] [--json]
mxtp subagents import [name | --all] [--machine M] [--dry-run] [--json]
mxtp subagents propose [key|name | --all] [--dry-run] [--json]
```

`mxtp subagents list` lists subagent definitions stored in Mixtape (`<knowledge>/agents/*.md`). `mxtp subagents outside` (and `mxtp subagents import` without a target) lists zero-secret outside subagent metadata across the hub and paired machines (Claude Code `.md`, Codex `.toml`, OpenCode `.md`, and Grok Build `.md`). Pass a name or `--all` (plus optional `--machine M` or `--dry-run`) to import clean local subagents and staged remote proposals in one atomic commit. `mxtp subagents propose` runs locally on any paired machine using `client.toml` to list or stage local outside subagents as `Kind::Subagent` proposals on `/subagents#subagent-proposals` while refreshing the machine's full report.

### Proposals, Review & Projects (`mxtp proposals`, `mxtp review`, `mxtp projects`)

```sh
mxtp proposals list [--json]
mxtp proposals approve <id>
mxtp proposals decline <id>
mxtp review list [--json]
mxtp review bring-in <id>
mxtp projects [list] [--json]
```

### Settings & background sync (`mxtp settings`, `mxtp sync`)

```sh
mxtp settings show [--json]
mxtp settings set [--push-after-save true|false] [--auto-update true|false]
mxtp sync status [--json]
mxtp sync pause                  # pause background sync immediately (resuming needs your passkey on the hub)
mxtp settings artifacts on|off   # turn Artifacts on or off on the hub
```

### Cookie sync (`mxtp cookies`)

See [Cookie Sync](/cookies/). These commands run on the machine itself and need no CLI token. Source capture requires local consent in `[cookies]` in `client.toml` alongside the hub's Source role; sinks are controlled directly from the hub and inject into the Chromium browser opened by `mxtp cookies launch`:

```sh
mxtp cookies enable --source [--browser firefox[:profile]]...   # allow this machine to read and send kept cookies
mxtp cookies enable --sink [--cdp-port N]                       # optional: save a custom sink DevTools port (default 9223)
mxtp cookies disable [--source | --sink]    # turn off local source consent; --sink removes injected cookies locally
mxtp cookies status [--json]                # source consent, hub role, CDP port, injected count
mxtp cookies discover [--json]              # list local browser domains read-only (zero decryption)
mxtp cookies doctor                         # browsers, decryption, DevTools port (counts only)
mxtp cookies sync [--force]                 # run one sync now (--force pulls a full sink snapshot)
mxtp cookies launch [--browser B] [--port N] [--url U] [--headless] [--no-sandbox] [--json]  # open a dedicated Chromium/Ardia sink browser (--no-sandbox is opt-in for Linux containers)
mxtp cookies browser-mcp [--cdp-port N] [--state-file PATH] [--listen ADDR] [--auth-token-file PATH] [--hub-host HOST]  # run the cookie-blind, zero-JS browser MCP server (stdio or HTTP)
```

These manage the hub's side and use your CLI token. They show metadata only, never values, and can only take away:

```sh
mxtp cookies list [--domain D] [--json]     # what the hub keeps
mxtp cookies revoke <domain> [--name N --path P]
mxtp cookies off                            # turn cookie sync off and empty the vault
mxtp cookies revoke-all                     # needs your passkey: prints the hub page to do it
```

### Artifacts (`mxtp artifacts`)

See [Artifacts](/artifacts/). Artifacts must be on (`mxtp settings artifacts on`).

```sh
mxtp artifacts publish|import <folder|file.html|file.md|file.zip> --slug S [--title T] [--message M] [--preview]
mxtp artifacts list [--json]
mxtp artifacts show <slug> [--json]
mxtp artifacts versions <slug> [--json]
mxtp artifacts promote <slug> <version>
mxtp artifacts rollback <slug> [version]
mxtp artifacts export <slug> [--version N] [--out file.zip]
mxtp artifacts pull <slug> [--version N] [--out folder]
mxtp artifacts comments <slug> [--version N] [--unresolved] [--json]
mxtp artifacts reply <slug> <comment-id> <text> [--resolve]
mxtp artifacts share <slug> [--label L] [--version N] [--expires 7d] [--password]
mxtp artifacts shares <slug> [--json]
mxtp artifacts unshare <slug> <share-id>
mxtp artifacts visibility <slug> private|public
mxtp artifacts domains [list]
mxtp artifacts domains add <name> [--target T]
mxtp artifacts domains check <name>
mxtp artifacts domains attach <name> --target T
mxtp artifacts domains remove <name>
mxtp artifacts delete <slug>
mxtp artifacts restore <slug>
```

`publish` uploads only changed files and prints the hub links. `share --password` reads the password from standard input or a hidden prompt, never from an argument.

> [!NOTE]
> **`--as-owner`.** On a paired machine, `mxtp artifacts …` acts as the machine, with an agent's narrower powers: its publishes to public or shared artifacts land in preview, and it can't change visibility, share links or domains, delete, restore, or resolve comments. Add `--as-owner` from an interactive terminal to use your saved CLI token instead. On a workstation that only has a CLI token and isn't paired, the CLI token is used.

### Live Work Board (`mxtp board`)

See [Live Work Board](/board/). View active work across paired machines, inspect redacted thread contexts and visual previews, monitor remote action queues, opt a machine into remote actions, or queue a reply or workflow action for a T3 Code thread (every subcommand supports `--json`):

```sh
mxtp board status [--local] [--machine M] [--project P] [--json]
mxtp board reply <thread_id> <message> [--machine M] [--json]
mxtp board signal <workflow_run_id> <wait_name> (--value <json> | --message <text>) [--idempotency-key K] [--machine M] [--json]
mxtp board resume <workflow_run_id> [--machine M] [--json]
mxtp board withdraw <workflow_run_id> [wait_name] [--wait <wait_name>] [--reason <text>] [--machine M] [--json]
mxtp board context <sha256|thread_id> [--machine M] [--json]
mxtp board previews list [--thread <id>] [--machine M] [--json]
mxtp board previews fetch <machine_id> <file> [--out <path>] [--json]
mxtp board previews fetch --thread <id> [--index N] [--machine M] [--out <path>] [--json]
mxtp board actions [--machine M] [--json]
mxtp board remote-actions [status|enable|disable] [--json]
mxtp board sync [--json]
```

`remote-actions` updates `board_remote_actions` in `~/.config/mixtape/client.toml` (`false` by default) and requires no CLI token; `sync` pushes this machine's snapshot immediately using `client.toml`; `status --local` collects this machine's local T3 snapshot directly. All other `mxtp board` commands use your saved CLI token (`GET /api/admin/board`, `GET /api/admin/board/contexts/{machine_id}/{sha256}`, `GET /api/admin/board/actions`, `GET /api/board/preview/{machine_id}/{file}`, `POST /api/admin/board/action`). When `--machine` is omitted on `reply`, `signal`, `resume`, `withdraw`, or `context`, Mixtape resolves the owning machine from the hub snapshot and fails cleanly if missing or ambiguous. `previews fetch --out` writes atomically and refuses symlinks along the destination path.

### External agent workspaces (`mxtp agents`)

Discover, probe, connect, back up, migrate, export, and opt-in two-way push external agent workspaces (OpenBot, GrokBot, Muse) under `<knowledge>/workspaces/<slug>/` (secrets are never read into git or echoed):

```sh
mxtp agents list [--provider P] [--json]
mxtp agents show <slug> [--file <rel-path>] [--json]
mxtp agents connect <slug> --provider <openbot|grokbot|muse> [--display-name NAME] [--machine M] [--endpoint URL] [--secret-key KEY] [--external-id ID] [--model M] [--provider-name P] [--poll-interval N] [--allow-tailnet] [--json]
mxtp agents discovered [--provider P] [--machine M] [--json]
mxtp agents import-discovered [--all | <slug>...] [--provider P] [--machine M] [--sync-now] [--json]
mxtp agents probe <endpoint-url> [--provider P] [--secret-key KEY] [--secret-stdin] [--allow-tailnet] [--json]
mxtp agents sync [--slug <slug> --data-dir <dir>] [--provider <openbot|grokbot|muse>] [--workspace-dir <dir>] [--external-id <id>] [--json]
mxtp agents migrate <slug> --target <openbot|grokbot|muse|mixtape-global> [--target-slug SLUG] [--mode copy|move] [--categories <csv>] [--apply] [--plan-hash SHA] [--json]
mxtp agents migrate-undo <slug> [--json]
mxtp agents export <slug> [--out <file.zip>] [--categories <csv>] [--json]
mxtp agents push <slug> [--apply] [--plan-hash SHA] [--json]
mxtp agents remove <slug> [--json]
```

`list`, `show`, `connect`, `discovered`, `import-discovered`, `probe`, `migrate`, `migrate-undo`, `export`, `push`, and `remove` use your saved CLI token (`/api/admin/agents*`; `--help` works offline without a configured token). `probe --secret-stdin` reads a write-only credential from stdin into a wiped buffer so it never enters shell history or argv. `migrate` and `push` default to read-only dry-run previews returning a `plan_hash` unless `--apply` is passed. `sync` runs locally on a paired machine using `client.toml` (`POST /api/agents/sync`) to read local OpenBot, Grok Build, or Muse installs read-only and push a secret-scrubbed backup snapshot to the hub. When an agent workspace is connected on `/agents` with this machine selected, both `mxtp daemon` and `mxtp agents sync` automatically discover standard local directories (`$XDG_CONFIG_HOME/OpenBot`, `~/.config/OpenBot`, `~/Library/Application Support/OpenBot`, `~/.openbot`, `~/.grok`, `~/.config/muse`, symlink-safe) with zero `client.toml` edits and zero overhead when unused. Add optional `[[agents]]` entries (`slug`, `provider`, `data_dir`, optional `workspace_dir`, `external_id`, `interval_secs`, `allow_push`) to `~/.config/mixtape/client.toml` when overriding custom paths/poll intervals or opting a local GrokBot/Muse workspace into dual-consent two-way push (`allow_push = true`, default `false`; local OpenBot workspaces are always backup-only).

### Routines & scheduled tasks (`mxtp routines`)

See [Routines & Scheduled Tasks](/routines/). Inspect backed-up global routines (`<knowledge>/routines/<slug>/`) and external agent workspace routines (`<knowledge>/workspaces/<agent>/routines/*.md`), trigger an immediate read-only T3 Code backup from a paired machine, or remove a backed-up routine cleanly under git history:

```sh
mxtp routines list [--scope all|global|agent:<slug>] [--source t3|openbot|manual] [--json]
mxtp routines show <slug> [--agent <agent-slug>] [--json]
mxtp routines sync [--t3-dir <dir>] [--dry-run] [--json]
mxtp routines remove <slug> [--json]
```

`list`, `show`, and `remove` use your saved CLI token (`/api/admin/routines*`). `sync` runs locally on a paired machine using `client.toml` (`POST /api/routines/sync`) to collect T3 Code `scheduled_tasks` read-only (refusing symlinks and excluding webhook/secret/error columns) and push a secret-free backup snapshot to the hub; `--dry-run` previews collected routines without contacting the hub. Background backup is opt-in via Hub-managed `<knowledge>/mixtape/routines.toml` (`GET`/`PATCH /api/admin/routines/settings`) or per-machine `[routines]` overrides (`t3_backup`, `t3_userdata_dir`, `interval_secs`) in `~/.config/mixtape/client.toml`, and is WAL-mtime-gated in `mxtp daemon` for zero idle SQLite forks.

## `mxtp hub` — hub server commands (macOS & Linux)

Run directly on the hub machine (uses `~/.config/mixtape/hub.toml` or `MIXTAPE_HUB_CONFIG`):

| Command | Description |
|---|---|
| `mxtp hub [serve]` | Start the hub server (`auth = "tailscale"` Unix socket or `auth = "passkey"` TCP/socket, plus any configured outbound `[tunnel]`). |
| `mxtp hub init (--public-url <url> \| --local) [options]` | Zero-TOML standalone setup: creates a starter `~/Knowledge` git repo if missing, validates and writes `hub.toml` (`0600`), and optionally configures a Cloudflare or Relay tunnel (`--bind`, `--knowledge`, `--config`, `--state-dir`, `--force`, `--tunnel-cloudflare-token-file`, `--tunnel-cloudflare-token-env`, `--relay-url`, `--relay-subdomain`, `--relay-token-file`). |
| `mxtp hub setup` | Print a one-time setup link and QR code (valid 15 minutes) to add a passkey or recover from lockout. |
| `mxtp hub pair-local [--config <path>] [--force]` | Pair this machine with its own running local hub over HTTP (requires at least one enrolled passkey; idempotent unless `--force` is passed). |
| `mxtp hub pair-code` | Print a one-time pairing code and command for another machine (works even when `dist/` has no builds; shows `curl …/install \| sh` when builds are present, or `mxtp pair` otherwise). |
| `mxtp hub token <name>` | Create a revocable CLI token for remote terminal management. |
| `mxtp hub keystore list` | List stored MCP secret names (never values). |
| `mxtp hub keystore set <name>` | Store or replace a secret from stdin or a hidden prompt. |
| `mxtp hub keystore remove <name>` | Delete a secret from the keystore. |
| `mxtp hub keystore export <file> [--to <age1...>]` | Export an encrypted backup of all secrets (passphrase or age recipient). |
| `mxtp hub keystore restore <file> [--identity <key.txt>]` | Restore secrets from an encrypted backup. |

## `mxtp relay` — reverse-tunnel relay server (Linux)

Run on a public Linux host behind TLS termination (Caddy, nginx, or Cloudflare) to route `<subdomain>.<domain>` traffic to hubs connected over outbound tunnels:

| Command | Description |
|---|---|
| `mxtp relay --domain <domain> --tokens-file <path> [--bind <addr>] [--max-body-mb <N>] [--max-streams <N>]` | Start the reverse-tunnel relay (default `--bind 127.0.0.1:8443`, `--max-body-mb 64`, `--max-streams 128`). |
| `mxtp relay hash-token` | Read a raw tunnel token from stdin or a hidden prompt and print `sha256:<hex>` for `tokens.toml`. |

## Environment variables

| Variable | Command | Purpose |
|---|---|---|
| `MIXTAPE_HUB_CONFIG` | `mxtp hub` | Override path to `hub.toml` (default `~/.config/mixtape/hub.toml`). |
| `MIXTAPE_HUB_BWRAP` | `mxtp hub` | Override path to root-owned `bwrap` binary (default `/usr/bin/bwrap` or `/bin/bwrap`). |
| `MIXTAPE_CLOUDFLARED` | `mxtp hub` | Override path to the `cloudflared` binary when `[tunnel] provider = "cloudflare"` is enabled. |
| `MIXTAPE_SKIP_CLOCK_SYNC_CHECK` | `mxtp` | Skip Linux `timedatectl` clock-sync verification before accepting delegated updates (for machines whose clock sync is not reported to systemd). |
| `MIXTAPE_RELEASE_URL` | `mxtp.dev/install.sh`, `deploy/get.sh` | Override the HTTPS base URL used to download release artifacts. |
| `MIXTAPE_INSTALL_DIR` | `mxtp.dev/install.sh` | Override the installation directory for `mxtp` (and Linux `mixtape-desktop`; default `~/.local/bin`). |
| `MIXTAPE_APP_DIR` | `mxtp.dev/install.sh` | Override the macOS installation directory for `Mixtape.app` (default `/Applications` if writable, otherwise `~/Applications`). |
| `MIXTAPE_CLI_ONLY` | `mxtp.dev/install.sh` | Set to `1` to install only the `mxtp` CLI binary and skip Mixtape Desktop (`Mixtape.app` / `mixtape-desktop`). |
