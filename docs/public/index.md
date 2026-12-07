# Mixtape Documentation

> One self-hosted git hub for your AI agents' skills, instructions, memory, hooks, and MCP servers — written into each agent's own files on every machine.

Source: https://docs.mixtapeai.dev/

Mixtape keeps your complete AI agent setup in one private, git-backed hub (`mixtape-hub`) and syncs it to every machine and user account you pair (`mixtaped`). Every save is a git commit, every update is signed by your passkey (or your hub's passkey-authorised background sync), and every agent keeps working offline from local copies when the hub is unreachable.

## The five things Mixtape carries

## Optional extras

Two optional features build on the hub. Both are off until you turn them on in **Settings**.

## How the pieces fit together

| Component | Where it runs | What it does |
|---|---|---|
| **mixtape-hub** | One Linux machine with systemd | Serves the private web UI over Tailscale HTTPS, commits edits to your git repos, signs and serves updates, runs the MCP gateway and encrypted keystore. |
| **mixtaped** | Every Linux or macOS machine (one per login) | Pulls and verifies updates, checks out read-only local copies, writes only the entries Mixtape manages in each agent's own config files, and reports machine status. |
| **Local Mixtape** (`mixtaped ui`) | On any paired machine (`127.0.0.1`) | Shows what Mixtape manages locally, previews pending updates, toggles machine-only overrides, and sends local items back to the hub as proposals. |
| **Mixtape desktop** | Optional tray app (`desktop/`) | Tray indicator, first-run pairing window, and local browser sign-in opt-in toggles built with Tauri v2 that delegate all work to `mixtaped` and open the hub in your system browser. |

## For AI agents reading these docs

Every page on `docs.mixtapeai.dev` is also served as clean Markdown:

- **Index for agents:** [`/llms.txt`](/llms.txt)
- **Complete docs in one file:** [`/llms-full.txt`](/llms-full.txt)
- **Single page Markdown:** append `.md` to any page slug (for example, [`/quick-start.md`](/quick-start.md), [`/mcp-tools.md`](/mcp-tools.md), or [`/cli.md`](/cli.md)).

If you are an agent running on a paired machine and the user asks you to add or edit a skill, instruction, memory note, hook, or MCP server, or to publish a page as an artifact, start with [Using Mixtape as an AI Agent](/agents/).
