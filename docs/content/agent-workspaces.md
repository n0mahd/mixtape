---
title: Agent Workspaces
nav_title: Agent Workspaces
description: Back up and browse persistent external agent workspaces (OpenBot, GrokBot, Muse, and OpenAI Dot) in your git-backed Hub and offline in Mixtape Desktop — read-only, secret-free, and zero-terminal.
section: Using Mixtape
order: 9
stripe: instructions
---

**Agent Workspaces** (`/agents`) connects persistent external agents — **OpenBot**, **GrokBot**, **Muse**, and **OpenAI Dot** — to your Mixtape Hub so their instructions, identity documents, memory notes, channels, routines, skills, and sanitized MCP inventories are backed up to git and browsable alongside the rest of your setup.

In **Phase 1 (Read-Only Backup & Visibility)** and **Phase 2 (Discovery, Remote Probing, Migration, Portable Bundles & Opt-In Two-Way Sync)**, external agents stay safe by default (`mode = "backup"`) while Mixtape discovers local agents automatically across paired machines, probes remote endpoints with strict SSRF/Tailnet/redirect guards, migrates workspaces cleanly with compensating git undo, exports deterministic secret-free `.zip` bundles, and supports explicit, owner-confirmed two-way push when opted in.

## Persistent agents vs. coding harnesses

Mixtape distinguishes two kinds of agent concepts so nothing overlaps:

- **Coding harnesses** (Claude Code, Codex, OpenCode, Pi, Antigravity, Cursor, and others) run on your machines and read the global and project skills, instructions, memory, hooks, and MCP servers that `mxtp` links into their config folders.
- **Persistent external agents** (`/agents`, `<knowledge>/workspaces/<slug>/`) are always-on bots or personal assistants that maintain their own identity, long-term memory, and channel context on a server or paired machine. Mixtape backs up their workspace files into your knowledge repository without patching their runtime.

## Guided zero-terminal setup on the Hub

You can connect a persistent agent workspace directly from the Hub UI without opening a terminal or editing TOML files by hand:

1. Open **Agents** (`/agents`) in Mixtape Hub and click **Connect agent**.
2. Choose a **Provider** (for example **OpenBot**), enter a required **Workspace slug** (lowercase letters, digits, and hyphens) and an optional **Display name**, and pick the **Machine** running that agent or enter an optional **Endpoint URL**.
3. For an **OpenBot** workspace with its **Machine** selected, that is all you need: once the hub syncs `<knowledge>/workspaces/<slug>/workspace.toml` to that paired machine, `mxtp daemon` automatically discovers the local OpenBot data directory (checking `$XDG_CONFIG_HOME/OpenBot`, `~/.config/OpenBot`, `~/Library/Application Support/OpenBot`, and `~/.openbot`, symlink-safe) and starts scheduled read-only backups without restarting the daemon or editing `client.toml`.
4. If the agent requires an API token, select an existing key name from **Hub keystore** (or add one under **MCP → Secrets** first). Mixtape stores only the keystore key name (`secret_key`) in git — never a raw credential.
5. For private Tailscale endpoints served over plain HTTP on a Tailscale IP literal (`100.64.0.0/10` or `fd7a:115c:a1e0::/48`), enable **Allow Tailscale HTTP** (`allow_tailnet`). Hostnames (including `*.ts.net`) always require `https://`, and public cleartext `http://` endpoints and link-local or cloud metadata addresses are always refused.
6. Expand the collapsible **Advanced / CLI** disclosure inside the form to view and copy the read-only `mxtp agents connect` CLI snippet (with a **Copy** button); optional `external_id`, model, and provider labels can be set via `mxtp agents connect` CLI flags.

### Connecting OpenAI Dot via MCP

Because **OpenAI Dot** is cloud-coordinated without a local workspace folder or external pull API, Dot connects to Mixtape over MCP (using Mixtape's Remote MCP OAuth 2.1 endpoint `<hub>/mcp`, or local `mxtp mcp-stdio` when Dot has local computer access):

1. Open **Agents** (`/agents`), click **Connect agent**, and select **Dot (OpenAI)**.
2. Click **Copy URL** to copy `<hub>/mcp` and add Mixtape as an MCP server in Dot (sign in with your Hub passkey and grant **Read & write** access so Dot can push backups).
3. Click **Copy backup prompt** and paste it into Dot (or a Dot routine) to back up your workspace via [`backup_agent_workspace`](/mcp-tools/#backupagentworkspace). You can optionally register the Dot workspace's display name and slug up front in the form, or skip registration and let Dot create `workspaces/<slug>/` automatically on its first backup.

Dot workspaces display **Dot** and **MCP push** provenance on `/agents` and `/agents/<slug>`, stay strictly in `backup` mode (no daemon polling or hub-initiated pushes), support full Markdown browsing, secret-free `.zip` downloads, and cross-platform migration to `openbot`, `grokbot`, `muse`, or `mixtape-global`. `backup_agent_workspace` enforces strict provider isolation (it never overwrites an existing `openbot`, `grokbot`, or `muse` workspace) and refuses any file containing secret-shaped tokens or private keys before anything touches disk or git.

Disconnecting a workspace from `/agents/<slug>` removes `<knowledge>/workspaces/<slug>/` from git and cleans up its out-of-git sync state (`<state_dir>/agents/<slug>.json`) without touching the external agent's own files or database.

## Browsing backed-up workspaces & offline Desktop support

Once connected and synced, every workspace appears in three places:

- **Agents page (`/agents` and `/agents/<slug>`):** Shows each workspace's per-agent avatar (synced custom raster `avatar.(png|jpg|webp)` or faithful OpenBot Bloub / deterministic color SVG avatar served via authenticated `GET/HEAD /agents/<slug>/avatar`, falling back cleanly to a distinct OpenBot, GrokBot, or Muse provider mark), backup mode, live sync badge (`Synced`, `Pending`, `Error`, or `Conflict`), last sync timestamp, accurate file/memory/skill/routine/MCP server counts, and sanitized Markdown previews for every backed-up file.
- **Grouped scope picker on [Instructions](/instructions/) and [Memory](/memory/):** The scope switcher groups scopes cleanly into **Global**, **Projects**, and **Agents** (`?scope=agent:<slug>`), so you can inspect an agent's instruction files or memory notes right where you already work.
- **Offline Mixtape Desktop:** Because backed-up workspace files live in your signed knowledge repo, **Mixtape Desktop** renders `/agents`, `/agents/<slug>`, and `Agents` scopes on `/instructions` and `/memory` instantaneously offline from local synced copies in its native Pure-Go UI. Once signed in with your Hub passkey and online, edits and management actions happen directly in the same view.

## What gets backed up — and what never leaves your agent

Depending on the provider and what the external agent maintains on disk or in its database, Mixtape backs up plain Markdown workspace documents into `<knowledge>/workspaces/<slug>/`:

- **Instructions & identity:** `INSTRUCTIONS.md`, `SOUL.md`, `IDENTITY.md`, `USER.md`, `AGENTS.md`, `TOOLS.md`
- **Memory & channels:** `MEMORY.md`, `memory/*.md`, `channels/*.md`
- **Routines:** `routines/*.md` (`workspaces/<slug>/routines/*.md`) — agent and channel routines with their schedules, triggers, status, and sanitized prompts/instructions (also browsable in the unified [Routines](/routines/) view alongside T3 Code scheduled tasks)
- **Skills & MCP inventory:** `skills.md` / `skills/*.md` and a sanitized `mcp-servers.md` (or `mcp.md`) rendering `Name`, `Transport`, sanitized `Endpoint / Command` (with userinfo/query/fragment stripped and zero credentials), `Enabled`, and `Status`
- **Optional per-agent avatar:** Validated `avatar_color` (`#rrggbb`), derived non-reversible `avatar_variant` (OpenBot `bloub-<shape>-<expression>-<style>` or legacy `v-<8hex>`, never raw `avatarSeed`), and optional verified raster `avatar.png` / `avatar.jpg` / `avatar.webp` (`<= 128 KiB`, symlink-refused; SVGs from disk are never stored or served, and generated color SVGs are served with `Content-Security-Policy: default-src 'none'; sandbox` and `X-Content-Type-Options: nosniff`)

**What is NEVER synced or committed:**

- **Secrets, tokens, and private keys:** Every backed-up file is scanned before commit and secret-shaped lines, multiline continuations/heredocs/quotes, and PEM private keys are redacted fail-closed (omitting the file if redaction is ambiguous, or refusing raw secrets supplied in config).
- **MCP credentials, webhook tables, and runtime environments:** The read-only OpenBot collector queries a strict allowlist of non-secret metadata columns and **never** discovers or queries webhook tables (`projection_routine_webhooks`, `projection_channel_routine_webhooks`, or any `projection_webhook_*` table) or selects `headers_json`, `env_json`, `args_json`, `headers`, `env`, `token`, `secret`, `webhook_token`, `webhook_secret`, `auth*`, or `credentials`.
- **Database sidecars and symlinks:** Local SQLite collection opens `openbot.db` strictly read-only, refuses symlinks on the database or its `-wal`/`-shm`/`-journal` sidecars, and enforces bounded row, column, and file size caps.

> [!NOTE]
> **Read-only visibility in Dreaming:** When [Dreaming](/memory/#dreaming) runs, connected agent workspaces are visible as **read-only** context so Dreaming can stay consistent with your persistent agents without mutating their backed-up workspaces.

## Phase 2: Auto-discovery, remote probing, migration, bundles & opt-in two-way sync

- **Zero-config local discovery & batch import:** Paired machines report sanitized metadata and aggregate counts (`agents_discovered`, max 32 per machine, zero prompt/memory bodies or credentials) for local OpenBot, Grok Build, and Muse installs. Inspect unimported agents via `GET /api/admin/agents/discovered`, `mxtp agents discovered`, or Core MCP `list_discovered_agents`, and connect 1–32 agents atomically in one git commit via `POST /api/admin/agents/batch-connect` or `mxtp agents import-discovered`.
- **Remote endpoint probing & Hub-initiated sync:** Probe remote OpenBot/GrokBot/Muse endpoints (`GET /v1/agents`, `/v1/bots`, or Streamable HTTP MCP `resources/list` fallback) via `POST /api/admin/agents/probe` or `mxtp agents probe <url>`. Supply an existing keystore `secret_key` or pipe a write-only token via `--secret-stdin` (`secret_value`, immediately wiped from `[]byte` buffers and stored in the hub keystore without ever echoing back). Pull snapshots on demand via `POST /api/admin/agents/{slug}/sync-remote`.
- **Cross-platform migration, compensating undo & portable `.zip` bundles:** Preview any migration to `openbot`, `grokbot`, `muse`, `dot`, or `mixtape-global` (including schema-v1 `routines/` conversion and honest MCP-push notes when targeting `dot`) with exact/adapted/relink buckets and a deterministic `plan_hash` via `POST /api/admin/agents/{slug}/migrate/preview`, `mxtp agents migrate <slug> --target <target>`, or Core MCP `preview_agent_migration`. Apply with `--apply` (`POST /api/admin/agents/{slug}/migrate`): secret-bearing files block migration, all written files are strictly `0644` non-executable and symlink-refused, `move` mode marks the source `workspace.toml` `paused = true` without deleting backup files, and the pre-migration Knowledge `HEAD` SHA is stored in `<state_dir>/agents/<slug>.json` (`last_migration_undo_sha`). Undo cleanly via `POST /api/admin/agents/{slug}/migrate/undo` or `mxtp agents migrate-undo <slug>`, which creates a compensating git commit restoring the pre-migration snapshot (never `git reset --hard` or force-push). Download deterministic, secret-free `.zip` archives via `GET /api/admin/agents/{slug}/bundle.zip` or `mxtp agents export <slug>`.
- **Opt-in two-way sync, per-agent native skills, conflict resolution & dual-consent push worker:** Workspaces start in `backup` mode. Switching `backup` → `two-way` on `/agents/<slug>` (`POST /agents/{slug}/mode` or `POST /api/admin/agents/{slug}/mode`) enforces trust asymmetry — requiring explicit owner confirmation (`confirm=1`) and passkey verification — while downgrading `two-way` → `backup` works immediately on either owner passkey or CLI token.
  - **What two-way sync writes natively per provider:**
    - **Local OpenBot:** Pushes `INSTRUCTIONS.md` (`AGENTS.md`, or existing `CLAUDE.md`) and selected Mixtape skills natively into the OpenBot workspace (`.claude/skills/` for Claude providers, `.agents/skills/` otherwise) with `.mixtape-managed.json` ownership markers. Memories, routines, channels, MCP inventories, and `openbot.db` always stay strictly read-only backups and are never modified.
    - **GrokBot:** Pushes `AGENTS.md`, `memory/*.md`, `rules/*.md`, and selected Mixtape skills natively into `~/.grok/skills/` with `.mixtape-managed.json` ownership markers.
    - **Muse:** Pushes `AGENTS.md`, `memory/*.md`, and selected Mixtape skills natively into `~/.config/muse/skills/` with `.mixtape-managed.json` ownership markers.
  - **Per-agent Mixtape skills picker (`/agents/<slug>?tab=skills`):** Select which global Mixtape skills sync to an individual agent directly inside the **Skills** tab (`POST /agents/{slug}/skills` or `PUT /api/admin/agents/{slug}/skills`, committed as `skills = [...]` in `workspaces/<slug>/workspace.toml`). When signed out or viewing offline from the local cache in Mixtape Desktop, linked skills render read-only until you sign in with your Hub passkey. On paired machines with two-way sync and `allow_push = true`, `mxtp` materializes selected skills and prunes only skills carrying `.mixtape-managed.json` — OpenBot-managed (`.openbot-managed.json`, `.openbot/skills-lock.json`) and hand-created skills are never overwritten or deleted.
  - **Conflict resolution & `PlanHash`-bound push:** Resolve three-way conflicts directly in the **Open sync conflicts** panel on `/agents/<slug>` (`POST /agents/{slug}/conflicts/resolve` or `POST /api/admin/agents/{slug}/conflicts/resolve`) with **Keep Mixtape** (`keep-local`) or **Keep Remote** (`keep-remote`; **Keep Mixtape** is disabled on local-delete conflicts since Mixtape never deletes remote files). Review outgoing Markdown edits and confirm with a verified `PlanHash` in the **Review & send changes** modal via **Review changes** (`POST /agents/{slug}/push/preview` + `POST /agents/{slug}/push`, or `mxtp agents push <slug> [--apply]`). Endpoint-backed agents push directly with `If-Match` optimistic revision checks (handling `404`/`405` cleanly as push-unsupported). Paired-machine local OpenBot, GrokBot, and Muse workspaces enqueue a bounded, secret-free `0600` payload (15-minute TTL) under `<state_dir>/agents/push-queue/` delivered strictly to the owning paired machine (`GET /api/agents/pending-pushes` + `POST /api/agents/push-ack`), where `mxtp` enforces **dual consent** (only polling and applying when local `client.toml` has an explicit matching `[[agents]]` entry with `allow_push = true` AND synced `workspaces/<slug>/workspace.toml` has `mode = "two-way"`), re-checks secrets and symlinks, saves `0600` pre-overwrite backups under `~/.local/state/mixtape-client/replaced/agents/<slug>/`, writes only managed `0644` Markdown files (never `openbot.db`, `config.toml`, `settings.json`, or `mcp_credentials.json`), and ACKs back to the Hub. When viewing offline from the local cache in Mixtape Desktop, the read-only mode pill and open conflict count stay visible until you are online and signed in with your Hub passkey.

## Advanced / CLI & daemon configuration

Every Hub UI action has full CLI and MCP parity for headless servers and scripts:

- **CLI reference:** See [External agent workspaces (`mxtp agents`)](/cli/#external-agent-workspaces-mxtp-agents) for `mxtp agents list`, `show`, `connect`, `discovered`, `import-discovered`, `probe`, `sync`, `migrate`, `migrate-undo`, `export`, `push`, and `remove`.
- **MCP reference:** Agents connected to the built-in `mixtape` MCP server (including read-only `mixtape:read` OAuth grants) can inspect workspaces, discovered agents, and migration previews with [`list_agent_workspaces`](/mcp-tools/#listagentworkspaces), [`read_agent_workspace`](/mcp-tools/#readagentworkspace), [`list_discovered_agents`](/mcp-tools/#listdiscoveredagents), and [`preview_agent_migration`](/mcp-tools/#previewagentmigration). With write access (`mixtape:write` or a paired machine gateway token), OpenAI Dot backs up its workspace via [`backup_agent_workspace`](/mcp-tools/#backupagentworkspace). Owner-only mutations (applying migrations, changing sync modes, probing endpoints, and hub-initiated pushes) are never exposed on Core MCP.

### Automatic daemon backups & custom `client.toml` overrides

When you connect an **OpenBot** workspace on `/agents` with its **Machine** selected, `mxtp daemon` on that paired machine automatically discovers the local OpenBot data directory (`$XDG_CONFIG_HOME/OpenBot`, `~/.config/OpenBot`, `~/Library/Application Support/OpenBot`, or `~/.openbot`) and backs it up on schedule — with zero `client.toml` edits and zero overhead on machines without synced workspaces. You can also trigger an immediate backup from the terminal with `mxtp agents sync` (or `mxtp agents sync --slug <slug>`).

For non-standard data paths, custom workspace folders, or per-machine poll intervals, you can optionally add explicit `[[agents]]` overrides to `~/.config/mixtape/client.toml` (explicit entries always take precedence over auto-discovery for the same slug):

```toml
[[agents]]
slug = "grok-studio"
provider = "grokbot"
data_dir = "~/.grok"
# Optional overrides:
# workspace_dir = "~/.grok"
# external_id = "grok-local"
# interval_secs = 300
# Opt-in dual consent for local two-way push & native skills (OpenBot pushes INSTRUCTIONS.md + selected skills only; openbot.db stays read-only):
# allow_push = true
```

Sync state (`last_sync_at`, sanitized `last_error`, file SHA-256 baselines, and conflict metadata) is kept outside git in `<state_dir>/agents/<slug>.json` on the hub so routine syncs never pollute your git history unless a backed-up file actually changed.
