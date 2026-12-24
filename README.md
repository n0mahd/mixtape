<div align="center">

<picture>
  <img src="assets/logo/mixtape-emblem.svg" alt="Mixtape cassette emblem" width="132" />
</picture>

# MIXTAPE

**One self-hosted place for your complete AI agent setup.**  
Skills, instructions, memory, hooks, MCP servers, persistent agent workspaces, and a multi-machine Live Work Board — versioned in git, cryptographically signed, and carried to every machine, harness, and login.

[![MIT License](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Pure Go](https://img.shields.io/badge/Go-pure%20Go%20%28CGO%3D0%29-00ADD8.svg)](go.mod)
[![Platforms](https://img.shields.io/badge/platforms-Linux%20%C2%B7%20macOS%20%C2%B7%20iOS-2f363d.svg)](#supported-harnesses--platforms)
[![Docs](https://img.shields.io/badge/docs-docs.mxtp.dev-3DBE7A.svg)](https://docs.mxtp.dev/)

[Website](https://mxtp.dev) · [Docs](https://docs.mxtp.dev/) · [LLMs.txt](https://docs.mxtp.dev/llms.txt) · [Quick Start](#quick-start) · [Security](documents/security.md)

<br />

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/readme/hero-home-dark.png" />
  <source media="(prefers-color-scheme: light)" srcset="assets/readme/hero-home-light.png" />
  <img src="assets/readme/hero-home-light.png" alt="Mixtape Hub Home dashboard showing synced skills, instructions, memory, hooks, MCP servers, subagents, external agent workspaces, encrypted cookies, artifacts, and Live Work Board notifications" width="100%" />
</picture>

</div>

---

Mixtape ships as a single static pure-Go binary (`mxtp`, `CGO_ENABLED=0`) alongside an optional two-process Go desktop companion (`Mixtape Desktop` in `desktop/`) and iOS companion app (`ios/`). It never patches your agent binaries — it writes only each harness's own documented config entries, keeps local copies read-only between checkouts so agents keep working when the hub is offline, and preserves hand-edited files before replacing anything.

> [!NOTE]
> Mixtape is early software by one developer. It works day to day, but expect breaking changes between versions.

## What Mixtape Syncs

| Capability | Source of Truth | What It Does |
|---|---|---|
| **Skills** | `skills/<name>/SKILL.md` & repo `.agents/skills/` | Global, public, and project skills with per-agent off switches, project scoping, and 1-click GitHub imports. |
| **Instructions** | `AGENTS.md` & project `AGENTS.md` / `CLAUDE.md` | Links or imports global rules into every installed harness without overwriting hand edits. |
| **Memory** | `memory/**/*.md` | Git-backed Markdown notes with `[[wikilinks]]`, host/project scopes, and reviewed cross-machine **Proposals**. |
| **Hooks** | `hooks/<name>/hook.toml` + carried scripts | Lifecycle automation (`pre-tool-use`, `post-tool-use`, `session-start`, `user-prompt`, `stop`) rendered into each harness's native hook format. |
| **Slash Commands** | `commands/<name>.md` | Reusable prompt templates linked or rendered natively across Claude Code, OpenCode, Pi, and Grok Build. |
| **Subagents** | `agents/<name>.md` *(opt-in)* | Specialist agent definitions rendered cleanly for Claude Code, Codex, OpenCode, and Grok Build. |
| **MCP Servers** | `mcp.toml` + Hub encrypted keystore | Local stdio, bubblewrap-sandboxed Hub stdio, and Remote HTTP/OAuth2 servers via one `/gateway/all` endpoint plus a built-in 42-tool `mixtape` MCP server. |
| **External Agent Workspaces** | `workspaces/<slug>/` | Backs up persistent OpenBot, GrokBot, and Muse workspaces (instructions, notes, routines, skills, MCP inventory, Bloub avatars) read-only to git by default, with migration, `.zip` export, and opt-in dual-consent two-way sync. |
| **Routines** | `routines/<slug>/` & `workspaces/*/routines/` | Backup-only scheduled tasks (T3 Code `scheduled_tasks` and external agent routines) with secret refusal and content scanning. |
| **Live Work Board** | Ephemeral hub state (`/board`) | Multi-machine full-page thread reader and reply deck with sanitized Markdown, **Quote & Cite** (`t3-citation://v1/`), sandboxed `html_render` previews, and opt-in remote replies. |
| **Artifacts** | Hub state *(optional, off by default)* | Publish versioned HTML, Markdown, and SVG pages or static sites from the browser, CLI, or agents — preview vs. live promotion, expiring/password share links, and custom domains. |
| **Encrypted Cookies** | Hub encrypted vault *(optional, off by default)* | Carry browser sign-ins site-by-site from a source browser (desktop or iOS Safari extension) to Chromium sinks over UID-checked loopback DevTools, plus a cookie-blind browser MCP. |
| **Dreaming** | `mixtape/dream.toml` *(optional, off by default)* | Scheduled or on-demand consolidation and instruction pruning with independent 3-way `Off` / `Suggest` / `On` scopes across Memory, Instructions, and Skills. |

## Architecture

Everything Mixtape manages starts in your own git repository (`~/Knowledge` plus optional public skills and project repos) while secrets stay strictly outside git in the hub's encrypted keystore. Signed updates flow from the hub to every paired machine, where `mxtp` verifies signatures and tree hashes before atomically reconciling each harness's config.

```mermaid
flowchart LR
    subgraph Hub["Mixtape Hub (mxtp hub · Linux or macOS)"]
        Git["Git Knowledge Repo\n(skills, AGENTS.md, memory,\nhooks, mcp.toml, workspaces)"]
        Keystore["Encrypted Keystore & Vault\n(ML-KEM-768 + X25519 age)"]
        Gateway["MCP Gateway & Sandbox\n(/gateway/all · bubblewrap)"]
        WebUI["Private Web UI & SSE\n(Tailscale SO_PEERCRED or Passkey)"]
        Git --- WebUI
        Keystore --- Gateway
        Git --- Gateway
    end

    Hub -- "Signed updates (Ed25519 + ML-DSA-87)\nTree packs & wake SSE (/api/events)" --> Client
    Client -- "Proposals, Work Board reports,\nagent backups & gateway calls" --> Hub

    subgraph Machine["Paired Machine (Linux or macOS)"]
        Client["mxtp Service\n(mxtp daemon / mxtp wake\n0555 local copies + replaced/ backups)"]
        Harnesses["Coding Harnesses\n(Claude Code, Codex, OpenCode, Pi,\nAntigravity, Cursor, Copilot CLI, Kiro, ...)"]
        Overlays["Host Overlays & Themes\n(T3 Code · Herdr Desktop · Claude Desktop)"]
        Client --> Harnesses
        Client --> Overlays
    end

    Desktop["Mixtape Desktop\n(2-process Go daemon + local-first WebView)"] -. "Offline read-only sync\n& live Hub hand-off" .-> Hub
    Desktop -. "Reads local synced state" .-> Client
    iOS["Mixtape iOS App\n(Safari Web Extension)"] -. "QR pairing & single-site\ncookie sync over Tailscale" .-> Hub
```

## Feature Tour

All screenshots below are captured from a 100% synthetic Mixtape Hub in both Light and Dark themes.

### Live Work Board with Quote & Cite

Triage waiting agent decisions across every paired machine from one full-page reader and reply deck (`/board`). Select any excerpt in an agent response or summary to attach **Quote & Cite** chips that serialize natively in T3 Code's `t3-citation://v1/` format and render back as structured citation cards in thread history — with quick-choice shortcuts (`1`–`9`), sandboxed `html_render` previews, and opt-in remote replies.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/readme/work-board-dark.png" />
  <source media="(prefers-color-scheme: light)" srcset="assets/readme/work-board-light.png" />
  <img src="assets/readme/work-board-light.png" alt="Live Work Board showing a waiting thread with rendered earlier citation, staging benchmark table, quick-choice actions, and an attached Quote and Cite chip in the pinned reply dock" width="100%" />
</picture>

<details>
<summary>View mobile Work Board (390px viewport with pinned Quote &amp; Cite reply dock)</summary>
<p align="center">
  <img src="assets/readme/work-board-mobile-dark.png" alt="Mobile Live Work Board in dark theme showing full Markdown table and pinned Quote and Cite reply dock" width="360" />
</p>
</details>

### Skills Catalog & Per-Agent Controls

Keep global, public, and per-project skills in one catalog (`/skills`) with per-agent off switches, project limits, upstream GitHub import/update tracking, and content-scanner checks before changes sync.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/readme/skills-catalog-dark.png" />
  <source media="(prefers-color-scheme: light)" srcset="assets/readme/skills-catalog-light.png" />
  <img src="assets/readme/skills-catalog-light.png" alt="Skills catalog displaying global, public, and project skills with per-agent toggle icons and Add from GitHub action" width="100%" />
</picture>

### MCP Gateway & Encrypted Secrets

Define `local`, bubblewrap-sandboxed `hub`, and `remote` (API key or OAuth2 PKCE) MCP servers once (`/mcp`). Agents connect through one shared gateway endpoint (`https://hub.example.ts.net:7443/gateway/all`) using revocable machine tokens while upstream API keys stay encrypted in the hub's keystore and never touch git or client configs.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/readme/proposals-mcp-dark.png" />
  <source media="(prefers-color-scheme: light)" srcset="assets/readme/proposals-mcp-light.png" />
  <img src="assets/readme/proposals-mcp-light.png" alt="MCP Servers and Secrets page showing shared hub gateway endpoint, encrypted keystore secrets, and local, hub, and remote MCP servers" width="100%" />
</picture>

### Persistent External Agent Workspaces

Connect persistent external agents (`/agents`) — such as **OpenBot**, **GrokBot**, and **Muse** — to back up their instructions, long-term memory, routines, skills, and sanitized MCP inventories to git, browse them offline in Mixtape Desktop, export secret-free `.zip` bundles, or opt into passkey-confirmed dual-consent two-way sync.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/readme/agents-workspaces-dark.png" />
  <source media="(prefers-color-scheme: light)" srcset="assets/readme/agents-workspaces-light.png" />
  <img src="assets/readme/agents-workspaces-light.png" alt="Connected external agent workspaces showing Atlas, Kestrel, and Nova with Bloub plush avatars, sync status badges, and workspace counts" width="100%" />
</picture>

### Encrypted Browser Sign-Ins (Cookies) & Artifacts

Optional capabilities that stay off until you turn them on in **Settings**: share allowlisted browser sign-ins from a source workstation (or iPhone Safari) to Chromium sinks with the hub's own host permanently hard-blocked (`/cookies`), and publish versioned, sandbox-isolated HTML/Markdown/SVG pages or static sites (`/artifacts`).

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/readme/artifacts-cookies-dark.png" />
  <source media="(prefers-color-scheme: light)" srcset="assets/readme/artifacts-cookies-light.png" />
  <img src="assets/readme/artifacts-cookies-light.png" alt="Encrypted Cookie Sync page showing source and sink machine roles, allowlist policy, locked hub host, and synced domains" width="100%" />
</picture>

## Supported Harnesses & Platforms

Mixtape writes only the specific managed entries inside each harness's documented config paths and leaves your own files and hand edits untouched (verified by 44/44 golden fixture tests in `internal/harness/testdata/fixtures/`).

| Harness / Host | Skills | Global Instructions | Hooks | MCP Servers | Slash Commands & Subagents | Per-Skill Off Switch |
|---|---|---|---|---|---|---|
| **Claude Code** | `.claude/skills` | `.claude/CLAUDE.md` (`@` import) | `.claude/settings.json` | Local + Gateway (managed plugin) | Commands + Subagents | Yes |
| **Claude Desktop** | Via MCP (`mixtape://skills/*`) | Via MCP `initialize` & resource | — | Local + Gateway (`mxtp mcp-stdio`) | — | — |
| **Codex** | `.agents/skills`, `.codex/skills` | `.codex/AGENTS.md` | `.codex/hooks.json` | Local + Unified proxy | Subagents (`.toml`) | Yes |
| **OpenCode** | `.config/opencode/skills`, `.claude/skills`, `.agents/skills` | `.config/opencode/AGENTS.md` | *(JS/TS plugins)* | Local + Gateway (`.jsonc`) | Commands + Subagents | Yes |
| **Pi** | `.pi/agent/skills`, `.agents/skills` | `.pi/agent/AGENTS.md` | *(TS extensions)* | Local + Gateway | Commands | Yes |
| **Antigravity** | `.gemini/config/skills`, `.gemini/antigravity-cli/skills` | `.gemini/config/AGENTS.md` *(+ T3 profiles)* | `.gemini/config/hooks.json` *(+ T3 profiles)* | Local + Unified proxy | — | — |
| **Amp** | `.config/agents/skills`, `.agents/skills`, `.config/amp/skills`, `.claude/skills` | `.config/amp/AGENTS.md`, `.config/AGENTS.md` | *(TS plugins)* | *(planned)* | — | — |
| **Muse** | `.config/muse/skills`, `.agents/skills`, `.claude/skills`, `.codex/skills` | `.config/muse/AGENTS.md` | `.config/muse/settings.json` | *(planned)* | — | — |
| **Grok Build** | `.grok/skills`, `.agents/skills`, `.claude/skills`, `.cursor/skills` | `.grok/AGENTS.md` | `.grok/hooks/mixtape.json` | *(planned)* | Commands + Subagents | — |
| **Cursor** | `.cursor/skills`, `.claude/skills`, `.codex/skills`, `.grok/skills`, `.agents/skills` | *(editor User Rules)* | *(reads Claude Code's)* | *(planned)* | — | — |
| **Copilot CLI** | `.copilot/skills`, `.agents/skills` | `.copilot/copilot-instructions.md` | `.copilot/hooks/mixtape.json` | *(planned)* | — | Yes |
| **Kiro** | `.kiro/skills` | `.kiro/steering/AGENTS.md` | *(planned)* | *(planned)* | — | — |
| **T3 Code** *(host)* | Runs harnesses above | Runs harnesses above | Reconciles isolated Antigravity profiles | Local + Unified proxy + Themes/Keybindings + `mxtp t3-overlay` | — | — |
| **Herdr** *(host)* | Runs harnesses above | Runs harnesses above | — | `mxtp herdr-overlay` native GPUI mod | — | — |

**Platform support:**
- **`mxtp` (Hub + Client CLI/Daemon):** Static pure-Go binary (`CGO_ENABLED=0`) for **Linux** (`x86_64`, `aarch64`) and **macOS** (Apple Silicon & Intel). Windows via WSL 2.
- **Mixtape Desktop (`desktop/`):** Two-process Go desktop app (`Mixtape.app` on macOS, `mixtape-desktop` on Linux) with system tray, local-first offline browsing, native **This machine** tab, and self-updater.
- **Mixtape iOS (`ios/`):** iOS companion app and Safari Web Extension for QR pairing and single-site cookie sync over Tailscale.

## Quick Start

### Prerequisites

- A **Linux** or **macOS** machine for the hub (`git`, `curl`, `tar`, and `sha256sum` / `shasum`).
- **HTTPS transport:** either [Tailscale](https://tailscale.com) with **HTTPS Certificates** enabled (default), or any stable HTTPS reverse proxy / Cloudflare Tunnel / `mxtp relay` in standalone passkey mode (`mxtp hub init`). Passkeys require HTTPS (or `localhost` for local testing).
- A passkey-capable browser or **Mixtape Desktop**.
- Optional: Linux `bubblewrap` (`bwrap`) for sandboxed `kind = "hub"` MCP servers, and a private git remote as an off-machine backup for `~/Knowledge`.

### Option A: Guided Tailscale Hub (Linux)

Pick your hub's Tailscale address and port (for example `https://hub.example.ts.net:7443`) and run:

```sh
curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/n0mahd/mixtape/main/deploy/get.sh \
  | sh -s -- https://hub.example.ts.net:7443
```

What this does under the hood:
1. Resolves the latest GitHub release and verifies `mixtape-deploy.tar.gz` and all four platform `mxtp` client builds against `SHA256SUMS`.
2. Creates a starter `~/Knowledge` git repository on `main` if none exists and writes `~/.config/mixtape/hub.toml`.
3. Installs and starts the `mixtape-hub` systemd user service, exposes its Unix socket over `tailscale serve`, and prints a one-time setup link (plus QR code) to enrol your passkey.

*(From a git clone, run `deploy/install.sh https://hub.example.ts.net:7443` — pass `--download` to skip compiling or `--build` to always build from source.)*

### Option B: Universal Installer & Standalone Passkey Mode (macOS & Linux)

Install both `mxtp` and **Mixtape Desktop** (auto-detects OS/CPU and verifies `SHA256SUMS`; pass `MIXTAPE_CLI_ONLY=1` for CLI only):

```sh
curl -fsSL https://mxtp.dev/install.sh | sh
```

Open **Mixtape Desktop** for zero-terminal guided hub setup, or initialize a standalone passkey hub from the terminal (behind Caddy/nginx, Cloudflare Tunnel, `mxtp relay`, or `--local` for local testing):

```sh
mxtp hub init --public-url https://hub.example.com
mxtp hub
```

### First-Run Steps

1. **Enrol your passkey & turn on background sync:** Open the printed setup link (or your hub URL within 30 minutes), create a passkey (and add a backup passkey under **Settings → Passkeys**), and tap once to authorize background sync.
2. **Pair your first machine:** Open **Machines → Add a machine** in the hub (including the hub machine itself if you run agents there) and run the one-time command shown:
   ```sh
   curl -fsSL https://hub.example.ts.net:7443/install | sh -s -- K7QF-9XMR2D
   ```
   `mxtp` verifies its SHA-256 digest, pairs the machine, prints a dry-run plan, runs the first pass, and enables background sync plus `mxtp wake`.
3. **Edit once, sync everywhere:** Edit a skill or instruction in the hub and press **Save**. Background sync commits to git, signs the update, and pushes a wake event over `/api/events`; verify on any paired machine with `mxtp status`.

## Day-to-Day Walkthroughs

<details>
<summary><strong>1. Edit a skill or MCP server once → signed update syncs everywhere</strong></summary>

1. Open **Skills** (or **MCP**) in the hub, edit a skill's `SKILL.md` or add a server (using `{secret:<name>}` for hub-run credentials stored under **MCP → Secrets**), and press **Save**.
2. The hub runs `internal/core/secret/` (refusing any raw API key) and `internal/core/scan/` (flagging risky patterns), commits cleanly to `~/Knowledge`, and signs update `N` under your active hybrid `Ed25519 + ML-DSA-87` delegation.
3. Paired machines receive the update number via `mxtp wake` (`GET /api/events`), verify the signature, monotonic release counter, and signed git tree hash, preserve any divergent local edits under `~/.local/state/mixtape-client/replaced/`, and atomically update each installed harness's config.

</details>

<details>
<summary><strong>2. Review a machine or agent proposal</strong></summary>

1. When Claude Code writes a new project memory note on `work-laptop` (or an agent stages an edit via `propose_edit`), `mxtp` checks for secrets locally and sends it to `POST /api/proposals` (holding it outside git in `<state>/proposals.json`).
2. **Home → To review** and **Memory → From your machines** surface the proposal with machine attribution, escaped Markdown preview, content-scanner highlights, and hub-computed diffs.
3. Click **Import** (or run `mxtp proposals approve <id>`) to commit the note to `~/Knowledge` and distribute it to every other machine, or **Decline** to drop it cleanly. Sensitive boundaries (adding passkeys, shipping new `mxtp` builds, or sending updates while background sync is paused) always prompt for a fresh owner passkey tap.

</details>

<details>
<summary><strong>3. Triage &amp; reply with Quote &amp; Cite on the Live Work Board</strong></summary>

1. Paired machines running T3 Code watch `~/.t3/userdata/statev2.sqlite-wal` read-only and sync waiting decisions, active workstreams, and `html_render` previews to `/board`.
2. Opt in to remote replies on a machine via **Mixtape Desktop → This machine → Work Board remote replies** (or `mxtp board remote-actions enable`). Tool approvals and secret prompts always stay local.
3. On `/board`, read the full sanitized Markdown and collapsible **Earlier in thread** turns, highlight any excerpt in an agent message to click **Quote & comment** (or press `q`) to attach a native `t3-citation://v1/` chip, and hit `⌘↵` / `Ctrl+↵` (or a quick-choice button `1`–`9`) to reply and auto-advance to the next waiting thread.

</details>

<details>
<summary><strong>4. Publish versioned Artifacts &amp; share encrypted Cookies safely</strong></summary>

- **Artifacts:** Turn on **Settings → Artifacts**, then drag-and-drop an HTML/Markdown/SVG folder or `.zip` on `/artifacts`, run `mxtp artifacts publish ./report --slug release-notes --preview`, or let an agent call `publish_artifact` (agent publishes to shared/public artifacts always land in **Preview** until you promote them). Previews run inside opaque-origin sandboxed iframes (`Content-Security-Policy: sandbox` without `allow-same-origin`).
- **Encrypted Cookies:** Turn on **Settings → Cookies** (passkey-confirmed), assign a **Shares sign-ins** source and **Receives sign-ins** sink on `/cookies`, confirm local source consent in **Mixtape Desktop → This machine** (or `mxtp cookies enable --source`), and allow specific domains. Values stay encrypted per domain in `<state>/cookies/vault/`, never enter git or logs, and inject only into a dedicated Chromium sink over UID-checked `127.0.0.1` DevTools (`mxtp cookies launch`).

</details>

## Security & Trust Model

Mixtape is designed around fail-closed cryptographic boundaries (full threat model in [`documents/security.md`](documents/security.md)):

- **Git source of truth, zero secrets in git:** Plain Markdown and TOML live in git; MCP API keys and cookie vault blobs live outside git encrypted with hybrid post-quantum **`ML-KEM-768 + X25519`** (`age`, `0600` files in a `0700` state directory, wiped `[]byte` buffers in memory). One shared secret detector (`internal/core/secret/`) refuses key-shaped lines across the UI, CLI, MCP server, and proposals before any commit.
- **Signed updates & revocable delegations:** Every update is signed with hybrid **`Ed25519 + ML-DSA-87`** (`internal/crypto/release.go`). Background sync uses an owner-signed delegation that can never alter `owner_keys` or `client_builds` (those always require an owner passkey tap); **Pause sync** revokes the delegation immediately and advances `delegations_not_before`.
- **Sandboxed hub MCP servers & SSRF guards:** Hub-run `kind = "hub"` servers run exclusively inside `bubblewrap` (`internal/gateway/sandbox.go`) with isolated namespaces, cleared environment, zero capabilities, optional `network = false`, and no visibility into the hub's keystore, state, or repos. Remote MCP servers and probes go through an `Outward` SSRF resolver that refuses loopback, RFC1918/ULA, link-local, metadata, and Tailscale CGNAT addresses.
- **Hardened hub surface:** Default Tailscale mode verifies `Tailscale-User-Login` strictly via Unix socket `SO_PEERCRED` (`serve_uid`); standalone `auth = "passkey"` mode fails closed behind HTTPS. Every state-changing route requires WebAuthn UP+UV passkey auth and masked CSRF tokens with strict CSP (no inline script/style) and BREACH-gated compression.
- **Least-privilege agents:** The built-in `/gateway/mixtape` MCP server refuses hooks, executable files, secrets, and content-scanner flags, and tags every agent commit with `Mixtape-Change: mcp`.

## Documentation, Development & Community

- **Documentation:** [docs.mxtp.dev](https://docs.mxtp.dev/) (source in [`docs/content/`](docs/content/), built with `node docs/build.mjs`), plus [`llms.txt`](https://docs.mxtp.dev/llms.txt) and [`llms-full.txt`](https://docs.mxtp.dev/llms-full.txt) for AI agents.
- **Design & architecture docs:** [`documents/architecture.md`](documents/architecture.md), [`documents/strategy.md`](documents/strategy.md), [`documents/security.md`](documents/security.md), [`documents/design.md`](documents/design.md), and [`documents/decisions.md`](documents/decisions.md).
- **Local verification suite:**
  ```sh
  bash scripts/check.sh --fast    # gofmt, go vet, golangci-lint, nilaway, go test -race, desktop, docs --check
  bash scripts/check.sh --full    # adds deploy/test-install.sh on Linux
  ```
- **License:** MIT — see [`LICENSE`](LICENSE).
- **Security reports:** Report vulnerabilities privately following [`SECURITY.md`](SECURITY.md).
- **Issues & ideas:** Open a thread on the [GitHub issue tracker](https://github.com/n0mahd/mixtape/issues).
