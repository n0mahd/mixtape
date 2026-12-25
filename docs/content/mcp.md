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

Every paired machine also receives the built-in **`mixtape`** MCP server at `<hub>/gateway/mixtape`, which lets agents inspect and update your hub setup directly (see [Built-in MCP Server Reference](/mcp-tools/)), and can connect to **`<hub>/gateway/all`** for unified lazy tool discovery across every server authorized for that machine.

## Adding and editing servers

You can add, edit, and remove **Local**, **Remote**, and **Hub** servers directly from the **MCP** page in the hub UI (**Add a server** or **Edit** on any server's row) — including authentication (none, keystore API key/Bearer token, or OAuth 2.0), tool allowlists and approval rules, agent filters, and machine scoping (**All machines** or **Only selected machines**).

If you prefer editing `<knowledge>/mcp.toml` directly:

```toml
version = 1

# Local stdio server (runs on each paired machine, no secrets)
[servers.cua-driver]
kind = "local"
command = "~/.local/bin/cua-driver"
args = ["mcp"]
env = { CUA_TELEMETRY_ENABLED = "0" }
requires = ["~/.local/bin/cua-driver"]          # optional: skip machines lacking this path
machines = ["laptop"]                           # optional: restrict to named machines (no missing-path warning elsewhere)
harnesses = { only = ["claude-code", "codex"] } # optional; or { except = [...] }
description = "Desktop automation"              # optional

# Remote HTTP MCP server (hub adds the secret header)
[servers.search]
kind = "remote"
url = "https://mcp.example.com/mcp"
key = "search"                                  # name stored in hub keystore
header = "bearer"                               # optional: "bearer" (default) or a custom header name
tools = ["search"]                              # optional: allowlist of callable tools
approve_tools = ["delete_index"]                # optional: pause for passkey approval on the hub
approve_destructive = true                      # optional: require approval for destructiveHint tools
machines = ["laptop"]                           # optional: restrict to named machines

# Remote MCP server with hub-managed OAuth2 (PKCE + automatic token refresh)
[servers.linear]
kind = "remote"
url = "https://mcp.linear.app/mcp"
auth = "oauth2"                                 # discovers OAuth metadata; stores tokens in keystore
approve_destructive = true

# Hub-run stdio server (runs sandboxed on the hub; bridged over Streamable HTTP)
[servers.github]
kind = "hub"
command = "github-mcp-server"
args = ["stdio"]
env = { GITHUB_TOKEN = "{secret:github}" }
```

### Rules and path expansion

- Server names use lowercase letters, digits, and single hyphens.
- `machines = ["..."]` works on **all three kinds** (`local`, `remote`, and `hub`). On machines not listed, Mixtape skips the server silently without emitting missing-`requires` warnings.
- `~/` or `$HOME/` at the start of `command`, `args`, `env` values, or `requires` expands to that machine's home directory.
- Any value that looks like a raw API key or token in `mcp.toml` is refused. Store it in the keystore and reference `{secret:<name>}` (for `hub`) or `key = "<name>"` (for `remote`).
- The hub only serves and starts MCP servers from the **latest verified signed update**, never from uncommitted files in your working tree.

## Managing secrets in the keystore

Secrets live encrypted on the hub (`~/.local/state/mixtape-hub/keystore/`, one `age` X25519 file per key) and are write-only once stored.

- **In the hub UI:** open **MCP → Secrets** (requires a fresh passkey tap to set, replace, or remove a key).
- **From a workstation with a CLI token:**

```sh
mxtp mcp secrets list
mxtp mcp secrets set search        # reads value from stdin or a hidden prompt
mxtp mcp secrets remove search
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
| **Claude Desktop** | Yes (`claude_desktop_config.json`) | Yes, via local `mxtp mcp-stdio [--server <name>]` stdio bridge (zero secrets in config, no public tunnel needed) |
| **OpenCode** | Yes (`~/.config/opencode/opencode.jsonc`) | Yes (`{file:...}` token reference) |
| **Pi** | Yes (`~/.pi/agent/mcp.json`) | Yes (`!cat` token file reference) |
| **Codex** | Yes (`~/.codex/config.toml`) | Via `mxtp mcp-proxy <server\|all>` stdio bridge |
| **Antigravity** | Yes (`~/.gemini/config/mcp_config.json`) | Via `mxtp mcp-proxy <server\|all>` stdio bridge |
| **T3 Code** | Yes (`~/.t3/userdata/settings.json`) | Via `mxtp mcp-proxy <mixtape\|all>` stdio bridge |

## Shared hub endpoint (`/gateway/all`) and `mxtp mcp-proxy`

Instead of loading dozens of MCP servers and hundreds of tool schemas into every agent session upfront, set **`gateway_mode = "unified"`** at the top of `mcp.toml` (default is `"per-server"`):

```toml
version = 1
gateway_mode = "unified"
```

When enabled, `mxtp` replaces per-server gateway entries with a single **`mixtape-gateway`** entry pointing at **`<hub>/gateway/all`** (alongside the built-in `mixtape` server):

- **Claude Code, OpenCode, Pi:** native HTTP endpoint with private token-file auth.
- **Claude Desktop:** automatic local stdio bridge via `~/.local/bin/mxtp mcp-stdio` (for `mixtape`) and `mxtp mcp-stdio --server <name>` (or `--server all` in unified mode) reading this machine's 0600 gateway token directly from disk — zero secrets in `claude_desktop_config.json` and no public tunnel required.
- **Codex, Antigravity, T3 Code:** automatic stdio bridge via `~/.local/bin/mxtp mcp-proxy all` (and `mxtp mcp-proxy mixtape`) reading the 0600 gateway token directly from disk, so zero secrets ever touch agent configs.

`/gateway/all` exposes four compact tools:

- **`search`**: keyword search across every server authorized for that machine (returns `<server>.<tool>` paths, effect badges, and parameter names).
- **`describe`**: load full JSON input schemas on demand for 1–20 `<server>.<tool>` paths.
- **`call`**: invoke one tool or up to 10 independent calls concurrently through Mixtape's full allowlist, approval, and secret-injection pipeline.
- **`resume`**: execute a paused tool call (`apr_...`) once the owner has approved it on the hub.

## Tools Explorer, health checks, and Try tool

Open any gateway server on **MCP** and click **Tools & Try** (`/mcp/<name>/tools`) or **Test**:

- **Test connection & refresh tools** runs `initialize` + `tools/list` (never executing any tool), records live health status, and caches tool schemas with effect badges (**Reads only**, **Makes changes**, **Can delete**).
- **Run tool** lets the signed-in owner test any discovered tool right in the hub UI with JSON arguments and see the masked result.

## Human approvals for sensitive tools

Set `approve_tools = ["..."]` or `approve_destructive = true` on any gateway server in `mcp.toml`:

1. When an agent calls a matching tool, the gateway pauses the invocation in memory (15-minute TTL) and returns an `apr_...` ID and `<hub>/mcp/approve/<id>` URL.
2. Open that URL (or **Pending tool approvals** at the top of `/mcp`), review the exact server, tool, machine, and arguments, and click **Approve once** or **Decline** with your passkey session.
3. The originating machine calls `resume` on `/gateway/all` to execute the approved call once. Approvals are single-use and bound to the machine that requested them.

## Hub-managed OAuth2 and browser connection links

- **OAuth2 (`auth = "oauth2"`):** Click **Connect OAuth** on `/mcp` to complete PKCE sign-in in your browser. Mixtape discovers OAuth metadata (`/.well-known/oauth-protected-resource` and `/.well-known/oauth-authorization-server`), encrypts the access and refresh tokens in the hub keystore, and refreshes expired tokens automatically.
- **Browser connection links:** Agents can call `request_secret_link` on `/gateway/mixtape` to generate a single-use 30-minute link (`/mcp/connect/<id>`) so you can enter an API key or finish OAuth in the hub browser without pasting secrets into chat.

> [!NOTE]
> In Claude Code, Mixtape delivers MCP servers through a plugin in `~/.claude/skills/mixtape-mcp`, so tools appear as `mcp__plugin_mixtape-mcp_<server>__<tool>`. Mixtape never writes `~/.claude.json`; if you have the same server configured there by hand, remove your manual copy to avoid duplicates.

## Gateway tokens, response masking, activity log, and revocation

Each paired machine gets its own gateway token stored in `~/.local/state/mixtape-client/gateway/` (mode `0600`).

- **Response secret-masking:** Whenever the gateway injects a keystore secret or OAuth token, it scrubs exact, base64, and URL-encoded occurrences (`[REDACTED]`) from upstream response headers, JSON-RPC errors, and response bodies up to 1 MiB before returning them to the agent.
- **Activity log & `call_...` references:** Open **MCP → Activity log** (`/mcp/activity`) or run `mxtp mcp activity` to search by `call_...` reference, server, machine, or verdict (`allowed`, `denied`, `approval_pending`, `approved`, `declined`, `error`) with round-trip latency. Never stores tool arguments, outputs, or secrets.
- **Revoke a machine:** press **Revoke gateway** on the **Machines** page (requires a passkey tap) to cut off a machine's gateway access immediately until it is paired again.

## Importing existing MCP servers

The **MCP** page lists unmanaged servers found in your agents' configs on the hub machine **and** secret-free metadata reported from your paired remote machines under **Outside Mixtape** (with a calm machine badge for remote items):

- **Keyless local & remote servers (`stdio` and `http`/`sse` URLs):** press **Import** to copy the server definition into `mcp.toml` with one click (home paths become `~/…`; remote `stdio` servers default to scoping to that machine), or press **Leave it outside** to dismiss it cleanly.
- **Hub-local keyed servers (Pi, Antigravity, Codex, Claude Code, OpenCode, Cursor, Copilot CLI, and more):** press **Import** for a passkey-confirmed one-step migration that stores the secret directly in the encrypted hub keystore (never git) and adds the server to `mcp.toml`. For Pi, Antigravity, and Codex, Mixtape removes the old entry and keeps a redacted backup; for read-only configs such as `~/.claude.json` and `opencode.jsonc`, Mixtape leaves the agent's file untouched and shows exact manual cleanup steps.
- **Remote keyed servers:** raw secrets never leave a paired machine (only key/header names and redacted commands or credential-stripped URLs are reported). Press **Import config & add key** to import the non-secret server definition into Mixtape and land directly on **Secrets** (or a pre-filled server form) to paste the key into the hub keystore.
- **CLI parity:** run `mxtp mcp import [name | --all] [--machine M] [--without-secrets] [--dry-run] [--json]` from any workstation with a CLI token, or `mxtp mcp propose [name | --all] [--dry-run] [--json]` on a paired machine to publish its secret-free outside MCP list to your hub immediately.

## Remote MCP for cloud chat apps (`/mcp` over OAuth 2.1)

Cloud and desktop chat apps and cloud agents that support Remote MCP over OAuth 2.1 — such as **OpenAI Dot**, **ChatGPT Desktop (Work)**, and **Claude Desktop (Enterprise)** — can connect privately to your Mixtape hub over HTTPS (for example via Cloudflare Tunnel or `mxtp relay`):

1. Open **Settings → Connected apps (Remote MCP)** (or **Agents → Connect agent → Dot (OpenAI)**) on your hub and click **Copy URL** to copy `<hub>/mcp`.
2. In Dot, ChatGPT, or Claude, add a new Custom MCP / Connector with that URL. The app automatically discovers OAuth metadata (`/.well-known/oauth-protected-resource`, `/.well-known/oauth-authorization-server`) and registers itself via RFC 7591 (`/oauth/register`).
3. Sign in with your **Hub passkey** when prompted, choose **Read & write** (`mixtape:read mixtape:write`) or **Read only** (`mixtape:read`), and click **Allow**.
4. Revoke access anytime with one click in **Settings → Connected apps**.

Connected apps see the built-in Mixtape MCP tools (including [`backup_agent_workspace`](/mcp-tools/#backupagentworkspace) for OpenAI Dot backups when **Read & write** is granted), `prompts/list` + `prompts/get` (enabled global skills), and `resources/list` + `resources/read` (`mixtape://instructions/global`, `mixtape://skills/<name>`, `mixtape://memory/<name>`). When **Read only** is selected, write tools are hidden from `tools/list` and refused by `tools/call`. Every call is logged in **MCP → Activity log** under `oauth:<app-name>` without arguments, content, or tokens.
