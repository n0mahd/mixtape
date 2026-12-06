# Mixtape user guide

> The published, searchable documentation site (including agent-ready `/llms.txt`, `/llms-full.txt`, and `.md` endpoints) lives at [docs.mixtapeai.dev](https://docs.mixtapeai.dev/) (source in `docs/content/`).

Mixtape keeps your whole agent setup in one place: skills, instruction files, memory, hooks
and MCP servers. You edit it once, on your hub (or from the CLI or built-in MCP server),
and Mixtape carries it to every machine and every agent you use there: Claude Code, Codex,
OpenCode, Pi, Antigravity, Amp, Muse, Grok Build, Cursor, Gemini CLI, Copilot CLI and Kiro.
It also recognises T3 Code and Herdr, which run those agents, and shows them on the Machines
page; they need nothing installed of their own.

Mixtape is early software by one developer: expect breaking changes.

## How it fits together

- **The hub** runs on one Linux machine you pick. You open its web page from any device
  on your Tailscale network (your "tailnet"). Nothing is on the public internet.
- **mixtaped** runs on each machine, as your own account. `mixtaped wake` applies new
  updates within a second or two, and a 1-minute systemd user timer (launchd agent on
  macOS) stays active as a fallback.
- **Everything is stored in git.** Every save is a commit, so nothing is lost and any
  change can be undone.
- **Your passkey authorises changes.** Reading needs only your Tailscale login. Sign in
  once with your passkey to turn on background sync; passkey changes, new `mixtaped`
  builds, and sensitive account actions always ask for a fresh passkey tap.

## Pages

1. [Install the hub](install-hub.md): once, on the machine that will hold everything.
   It also describes the knowledge repo, the git repo your setup lives in.
2. [Add a machine](add-a-machine.md): one command per machine and account.
3. [Editing and updates](editing-and-updates.md): what Save does and where changes go.
4. [Troubleshooting](troubleshooting.md): common problems and their fixes.
5. [Security](security.md): who can change what, in plain terms.

Optional features are documented on the docs site:

- [Cookies](https://docs.mixtapeai.dev/cookies/): carry browser sign-ins to your agent
  machines' Chromium, site by site.
- [Artifacts](https://docs.mixtapeai.dev/artifacts/): publish pages and small sites from
  your agents to the hub, keep every version, and share them.

## What works today

- Viewing and editing skills, instruction files, memory, hooks, subagents and MCP servers
  in the hub, via `mixtaped` CLI, or via the built-in `mixtape` MCP server.
- Encrypted MCP secrets keystore and sandboxed hub-run (`bubblewrap`) and remote MCP gateway.
- mixtaped on Linux (x86_64 and ARM) and macOS (Apple silicon and Intel), with signed
  self-updates and Local Mixtape (`mixtaped ui`).
- Optional cookie sync (Settings → Cookies) and Artifacts (Settings → Artifacts), both off
  by default.
