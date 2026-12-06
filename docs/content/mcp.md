---
title: MCP Servers & Keystore
nav_title: MCP servers
description: Configure local stdio, sandboxed hub-run, and remote MCP servers in mcp.toml while keeping every API key encrypted in the hub keystore.
section: Using Mixtape
order: 5
stripe: mcp
---

Mixtape manages your MCP servers in one file (`<knowledge>/mcp.toml`) and keeps API keys out of git and off your client machines.

## Three server kinds

| Kind | Where it runs | How agents reach it | Can use keystore secrets? |
|---|---|---|---|
| `local` | Directly on each client machine (stdio) | Written into each agent's native MCP config | No (no keys in `mcp.toml`) |
| `hub` | On the hub machine, walled off in a `bubblewrap` sandbox | Through the hub's Streamable HTTP gateway (`<hub>/gateway/<name>`) | Yes (`{secret:<name>}` in `env`) |
| `remote` | External Streamable HTTP MCP server | Proxied through `<hub>/gateway/<name>` with the hub injecting the auth header | Yes (`key = "<name>"`) |

Every paired machine also receives the built-in **`mixtape`** MCP server at `<hub>/gateway/mixtape`, which lets agents inspect and update your hub setup directly. See [Built-in MCP Server Reference](/mcp-tools/).

## Defining servers in `mcp.toml`

Manage servers from the **MCP** page in the hub UI, or edit `<knowledge>/mcp.toml` directly:

```toml
version = 1

# Local stdio server (runs on each paired machine, no secrets)
[servers.cua-driver]
kind = "local"
command = "~/.local/bin/cua-driver"
args = ["mcp"]
env = { CUA_TELEMETRY_ENABLED = "0" }
requires = ["~/.local/bin/cua-driver"]          # optional: skip machines lacking this path
harnesses = { only = ["claude-code", "codex"] } # optional; or { except = [...] }
description = "Desktop automation"              # optional

# Remote HTTP MCP server (hub adds the secret header)
[servers.search]
kind = "remote"
url = "https://mcp.example.com/mcp"
key = "search"                                  # name stored in hub keystore
header = "bearer"                               # optional: "bearer" (default) or a custom header name
tools = ["search"]                              # optional: allowlist of callable tools
machines = ["laptop"]                           # optional: restrict to named machines

# Hub-run stdio server (runs sandboxed on the hub; bridged over Streamable HTTP)
[servers.github]
kind = "hub"
command = "github-mcp-server"
args = ["stdio"]
env = { GITHUB_TOKEN = "{secret:github}" }
```

### Rules and path expansion

- Server names use lowercase letters, digits, and single hyphens.
- `~/` or `$HOME/` at the start of `command`, `args`, `env` values, or `requires` expands to that machine's home directory.
- Any value that looks like a raw API key or token in `mcp.toml` is refused. Store it in the keystore and reference `{secret:<name>}` (for `hub`) or `key = "<name>"` (for `remote`).
- The hub only serves and starts MCP servers from the **latest verified signed update**, never from uncommitted files in your working tree.

## Managing secrets in the keystore

Secrets live encrypted on the hub (`~/.local/state/mixtape-hub/keystore/`, one `age` X25519 file per key) and are write-only once stored.

- **In the hub UI:** open **MCP → Secrets** (requires a fresh passkey tap to set, replace, or remove a key).
- **From a workstation with a CLI token:**

```sh
mixtaped mcp secrets list
mixtaped mcp secrets set search        # reads value from stdin or a hidden prompt
mixtaped mcp secrets remove search
```

- **Directly on the hub machine:**

```sh
mixtape-hub keystore set search
mixtape-hub keystore list
mixtape-hub keystore remove search
```

Keys set via the hub UI restart affected hub-run servers immediately. Keys set via `mixtape-hub keystore set` take effect the next time the server starts. See [Installing the Hub](/install-hub/#keystore-backup-and-restore) for encrypted off-hub backups.

## Hub-run sandbox (`bubblewrap`)

Every `kind = "hub"` server runs inside a `bubblewrap` (`bwrap`) sandbox:

- **Filesystem:** system binaries/libraries and the command's own install directory are read-only; the server gets its own private writable folder under `<state_dir>/mcp-servers/<name>/` and its own `/tmp`.
- **Hidden from the server:** your `$HOME`, SSH keys, browser profiles, hub keystore, passkeys, sessions, tokens, `hub.toml`, knowledge repo, and project repos are completely out of sight.
- **Environment & lifecycle:** only its own configured env vars and secret are passed; capabilities and new privileges are dropped; child processes die with the server.
- **Network:** hub servers share the hub machine's network namespace so they can reach external APIs. Note that they can also reach services listening on the hub machine's loopback, LAN, or tailnet — see [Security & Trust Model](/security/#mcp-gateway-and-hub-run-sandbox).

> [!TIP]
> Avoid naming a `mise` or `asdf` shim as a `hub` server command: inside the sandbox the shim cannot see its parent installs and may re-download runtimes into the server's private folder. Point `command` at the actual binary path instead.

## Harness support and gateway tokens

| Harness | Local stdio servers | Hub & remote gateway servers |
|---|---|---|
| **Claude Code** | Yes (managed plugin `~/.claude/skills/mixtape-mcp`) | Yes (`headersHelper` reading private `headers.json`) |
| **OpenCode** | Yes (`~/.config/opencode/opencode.jsonc`) | Yes (`{file:...}` token reference) |
| **Pi** | Yes (`~/.pi/agent/mcp.json`) | Yes (`!cat` token file reference) |
| **Codex** | Yes (`~/.codex/config.toml`) | Not yet (Codex does not read bearer tokens from a file) |
| **Antigravity** | Yes (`~/.gemini/config/mcp_config.json`) | Not yet (Antigravity does not read bearer tokens from a file) |

> [!NOTE]
> In Claude Code, Mixtape delivers MCP servers through a plugin in `~/.claude/skills/mixtape-mcp`, so tools appear as `mcp__plugin_mixtape-mcp_<server>__<tool>`. Mixtape never writes `~/.claude.json`; if you have the same server configured there by hand, remove your manual copy to avoid duplicates.

## Gateway tokens, audit log, and revocation

Each paired machine gets its own gateway token stored in `~/.local/state/mixtape-client/gateway/` (mode `0600`).

- **Use log:** **Settings → MCP gateway use** records timestamp, machine, server, tool name, and allow/deny verdict (last 500 entries) — never tool arguments or return payloads.
- **Revoke a machine:** press **Revoke gateway** on the **Machines** page (requires a passkey tap) to cut off a machine's gateway access immediately until it is paired again.

## Importing existing MCP servers

The **MCP** page lists unmanaged servers found in your agents' configs on the hub machine under **Outside Mixtape**:

- For local servers without keys, press **Import** to copy the definition into `mcp.toml`.
- For Pi, Antigravity, or Codex servers that hold a single API key, **Import** offers a confirmed one-step migration that stores the key in the keystore, adds the server to `mcp.toml`, removes the entry from the agent's file, and keeps a redacted backup. For Claude Code (`~/.claude.json`), move keyed servers by hand.
