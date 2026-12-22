# Mixtape Documentation

> One self-hosted git hub for your AI agents' skills, instructions, memory, hooks, and MCP servers — written into each agent's own files on every machine.

Source: https://docs.mxtp.dev/

Mixtape keeps your complete AI agent setup in one private, git-backed hub (`mixtape-hub`) and syncs it to every machine and user account you pair (`mxtp`). Every save is a git commit, every update is signed by your passkey (or your hub's passkey-authorised background sync), and every agent keeps working offline from local copies when the hub is unreachable.

## The five things Mixtape carries

## Optional extras

Optional features build on the hub and stay out of your way until you turn them on or connect them.

## How the pieces fit together

| Component | Where it runs | What it does |
|---|---|---|
| **mixtape-hub** (`mxtp hub`) | One macOS or Linux machine | Serves the private web UI (over Tailscale HTTPS or standalone passkey mode), commits edits to your git repos, signs and serves updates, runs the MCP gateway and encrypted keystore. |
| **mxtp** | Every Linux or macOS machine (one per login) | Pulls and verifies updates, checks out read-only local copies, writes only the entries Mixtape manages in each agent's own config files, and reports machine status. |
| **Local Mixtape** (`mxtp ui`) | On any paired machine (`127.0.0.1`) | Shows what Mixtape manages locally, previews pending updates, toggles machine-only overrides, and sends local items back to the hub as proposals. |
| **Mixtape desktop** (`Mixtape.app` / `mixtape-desktop`) | Native macOS & Linux desktop app | Opens synced pages instantaneously offline from local copies, switches smoothly to your live Hub for edits and live views, and provides a tray indicator, first-run Hub setup or machine pairing, Touch ID / Polkit passkeys, and **This machine** controls backed by `mxtp`. Installed automatically by `mxtp.dev/install.sh` or downloadable from [mxtp.dev/download](https://mxtp.dev/download/). |

## For AI agents reading these docs

Every page on `docs.mxtp.dev` is also served as clean Markdown:

- **Index for agents:** [`/llms.txt`](/llms.txt)
- **Complete docs in one file:** [`/llms-full.txt`](/llms-full.txt)
- **Single page Markdown:** append `.md` to any page slug (for example, [`/quick-start.md`](/quick-start.md), [`/mcp-tools.md`](/mcp-tools.md), or [`/cli.md`](/cli.md)).

If you are an agent running on a paired machine and the user asks you to add or edit a skill, instruction, memory note, hook, or MCP server, or to publish a page as an artifact, start with [Using Mixtape as an AI Agent](/agents/).
