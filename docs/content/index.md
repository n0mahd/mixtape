---
title: Mixtape Documentation
nav_title: Overview
description: One self-hosted git hub for your AI agents' skills, instructions, memory, hooks, and MCP servers — written into each agent's own files on every machine.
section: Start here
order: 1
---

Mixtape keeps your complete AI agent setup in one private, git-backed hub (`mixtape-hub`) and syncs it to every machine and user account you pair (`mxtp`). Every save is a git commit, every update is signed by your passkey (or your hub's passkey-authorised background sync), and every agent keeps working offline from local copies when the hub is unreachable.

<div class="card-grid card-grid-2">
  <a class="card" href="/quick-start/">
    <span class="card-bar"></span>
    <strong>Quick start</strong>
    <span>Install Mixtape on macOS or Linux, start your hub, enrol a passkey, and pair your first machine in minutes.</span>
  </a>
  <a class="card" href="/agents/">
    <span class="card-bar stripe-mcp"></span>
    <strong>For AI agents</strong>
    <span>Read and update the hub via the built-in MCP server, CLI, or raw Markdown endpoints.</span>
  </a>
  <a class="card" href="/cli/">
    <span class="card-bar stripe-hooks"></span>
    <strong>CLI reference</strong>
    <span>Full reference for mxtp and mixtape-hub terminal commands and JSON output.</span>
  </a>
  <a class="card" href="/harnesses/">
    <span class="card-bar stripe-skills"></span>
    <strong>Supported agents</strong>
    <span>Exact config paths and formats for Claude Code, Codex, OpenCode, Pi, Antigravity, Cursor, and more.</span>
  </a>
</div>

## The five things Mixtape carries

<div class="card-grid">
  <a class="card" href="/skills/">
    <span class="card-bar stripe-skills"></span>
    <strong>Skills</strong>
    <span>Global private, public, and project skills, plus per-agent switches, GitHub updates, subagents, and commands.</span>
  </a>
  <a class="card" href="/instructions/">
    <span class="card-bar stripe-instructions"></span>
    <strong>Instructions</strong>
    <span>Global AGENTS.md and per-project instruction files linked to each harness's native path.</span>
  </a>
  <a class="card" href="/memory/">
    <span class="card-bar stripe-memory"></span>
    <strong>Memory</strong>
    <span>Git-backed markdown notes and cross-machine memory proposals reviewed on Home.</span>
  </a>
  <a class="card" href="/hooks/">
    <span class="card-bar stripe-hooks"></span>
    <strong>Hooks</strong>
    <span>Event-driven scripts edited in the hub or repo and written to each agent's hook config.</span>
  </a>
  <a class="card" href="/mcp/">
    <span class="card-bar stripe-mcp"></span>
    <strong>MCP servers</strong>
    <span>Local stdio, sandboxed hub-run, and remote MCP servers with keys locked in the hub keystore.</span>
  </a>
</div>

## Optional extras

Optional features build on the hub and stay out of your way until you turn them on or connect them.

<div class="card-grid card-grid-2">
  <a class="card" href="/agent-workspaces/">
    <span class="card-bar stripe-instructions"></span>
    <strong>Agent Workspaces</strong>
    <span>Back up and browse persistent external agents (such as OpenBot) in your Hub and offline in Mixtape Desktop.</span>
  </a>
  <a class="card" href="/cookies/">
    <span class="card-bar"></span>
    <strong>Cookies</strong>
    <span>Carry browser sign-ins from the machine you browse on to your agent machines' Chromium, site by site.</span>
  </a>
  <a class="card" href="/artifacts/">
    <span class="card-bar"></span>
    <strong>Artifacts</strong>
    <span>Publish pages and small sites from your agents to the hub, keep every version, and share them.</span>
  </a>
  <a class="card" href="/board/">
    <span class="card-bar stripe-mcp"></span>
    <strong>Live Work Board</strong>
    <span>Monitor T3 Code threads, workstreams, sandboxed HTML renders, and opt-in remote replies across paired machines.</span>
  </a>
</div>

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
