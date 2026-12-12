---
title: Skills, Subagents & Commands
nav_title: Skills
description: Manage Global private, public, and project skills, per-agent switches, GitHub imports and auto-updates, subagents, and slash commands.
section: Using Mixtape
order: 1
stripe: skills
---

Skills are reusable instruction folders containing a `SKILL.md` file (with YAML frontmatter and markdown instructions) plus any supporting reference files or scripts. Mixtape keeps each skill once in git and links it into every agent's own skill folder on every paired machine.

## Skill scopes

Mixtape supports three places a skill can live:

| Scope | Location | How it syncs |
|---|---|---|
| **Global (Private)** | `<knowledge>/skills/<name>/SKILL.md` | Synced to paired machines in the next update. |
| **Global (Public)** | `<public_skills>/skills/<name>/SKILL.md` (when `public_skills` is set in `hub.toml`) | Synced in the next update. Mixtape never pushes the public repo for you — review and push it by hand. |
| **Project** | `<project>/.agents/skills/<name>/SKILL.md` (or the project's existing skill folder) | Committed to the project's `main` branch. Distributed through the project repo itself (optionally pushed when *Also push project repos after saving* is on). |

## Skill folder structure

```text
skills/
  code-review/
    SKILL.md
    references/
      checklist.md
```

A minimal `SKILL.md`:

```markdown
---
name: code-review
description: Structured code review checklist focusing on correctness, invariants, and test coverage.
---

# Code Review

1. Check invariants and error paths first.
2. Verify every behaviour change has a test.
```

You can edit `SKILL.md` as well as any supporting UTF-8 text file (up to 256 KiB) directly inside the hub UI, via the CLI (`mxtp skills edit`), or through the built-in `mixtape` MCP server (`upsert_skill`).

### Requiring local CLIs or paths (`requires`)

When a skill depends on a local CLI tool or path that isn't installed on every machine (for example, `ardia` or `cua-driver`), list it in `SKILL.md` frontmatter:

```yaml
---
name: ardia
description: Drive the user's Ardia browser with `ardia browse`.
requires: [ardia]
---
```

- Bare names (like `ardia`) are checked as executables on `PATH` plus `~/.local/bin`, `/opt/homebrew/bin`, and `/usr/local/bin`.
- Entries containing `/` (like `~/.local/bin/cua-driver`) are checked as paths (expanding leading `~/` or `$HOME/`).
- On machines where a requirement is missing, `mxtp` skips linking the skill cleanly (never turning **Machines** red) and shows its per-machine state on the skill's detail page under **Machines** and calmly in the **Skills** list.

### Per-machine overrides (`machines-off` / `machines-on`)

By default, every machine receives a skill automatically (subject to any `requires` check). Open a skill's page and expand **Machines** (automatically expanded whenever a machine is off or overridden, and collapsed to a quiet one-liner like **Machines · All 3** when every machine gets it) to turn the skill off on specific machines or turn it on even when a required tool isn't installed. Overrides are stored in `mixtape/placements.toml` (`machines-off` and `machines-on`), sync in the background, and can be reset in one click (**Use on all machines** / **Reset to automatic**) or from the terminal:

```sh
# Inspect per-machine status for a skill
mxtp skills machines apple-release

# Exclude a skill on one machine (silent, no warning)
mxtp skills machines code-review --off studio-mini

# Force-enable a requires-gated skill on a machine
mxtp skills machines apple-release --on workstation

# Return one machine, or all machines, to automatic rules
mxtp skills machines apple-release --auto workstation
mxtp skills machines apple-release --reset
```

> [!NOTE]
> A skill folder that bundles its own plugin manifest, MCP config, or hooks file is flagged and skipped by `mxtp` rather than installed blindly. Links inside a skill folder are followed only to plain files inside the same repository (never hidden paths like `.env` or `.git`).

## Per-agent switches and project limits

By default, every Global skill is available to every installed agent. Exceptions live in `mixtape/placements.toml` inside your knowledge repo and can be toggled live from the hub's Skills page (changes apply immediately and save in the background) or from the CLI:

- **Turn a skill off for specific agents:** Mixtape chooses the smallest set of skill folders that reaches only the wanted agents, and writes per-agent off switches (in Claude Code's `settings.json`, Codex's `config.toml`, OpenCode's `opencode.jsonc`, Pi's `settings.json`, Gemini CLI's `settings.json`, or Copilot CLI's `settings.json`) when a shared folder overlaps.
- **Limit a Global skill to specific projects:** restrict a Global skill to named projects (`only_projects`); `mxtp` links it into those checkouts under your `project_roots` and records the link in `.git/info/exclude` so `git status` stays clean.
- **Move project skills to Global:** open a project skill's drawer (or detail page) and click **Move to Global**, or click **Move to Global** on a project's `From owner/repo` group header to move the entire GitHub group at once after a confirmation preview. Mixtape moves the skill folders into your knowledge repo, removes them from the project repo, and carries their GitHub tracking records from `<project>/skills-lock.json` into your global `.skill-lock.json`.

```sh
# Turn off a skill for one agent
mxtp skills toggle pdf --agent codex --off

# Restrict a global skill to two projects
mxtp skills scope deploy --projects web,api

# Restore to global everywhere
mxtp skills scope deploy --global
```

## Importing skills and Tidy up

- **Outside Mixtape (`/skills#outside`) & Pending skill proposals (`/skills#skill-proposals`):** the Skills page surfaces unmanaged skills found in agents' home folders on both the hub machine and paired remote machines. Paired machines report zero-secret metadata (`Report.outside`, never raw bodies or secrets) and automatically stage new secret-clean, non-flagged owner skills as `Kind::Skill` proposals under `/skills#skill-proposals` (ledgered in `0600` `skills-returned.json`). Use 1-click passkey-confirmed **Import**, **Import all** (covering ready local and remote owner skills without touching tool-managed skills), or machine-qualified **Leave it outside** (`skill:<machine>:<path>` on remote machines so leaving a skill outside on one machine never hides another machine's copy). Manage them from the terminal with `mxtp skills outside|import|propose`.
- **Tool-managed skills (`Origin::Tool`):** skills installed by external tools (such as Omarchy or Homebrew) keep their calm neutral **Installed by `<tool>`** tag and are never uploaded automatically. Owners can opt in explicitly with passkey-confirmed **Copy into Mixtape** (or `mxtp skills import <name> --allow-tool` / `mxtp skills propose <name> --allow-tool`) alongside **Leave it outside**.
- **Secrets in skills:** Mixtape refuses skills or notes containing hardcoded keys or tokens. When `$mixtape` hits a refusal, it guides your agent to strip the secret out (replacing it with an environment variable or `{secret:<name>}`), offer `request_secret_link` (or `mxtp mcp secrets set <name>`) so you move the real value into **MCP → Secrets** without pasting it into chat, and save the cleaned skill.
- **Tidy up:** detects duplicate skills that exist in both Global and a project repo and lets you choose which copy to keep.

## Adding skills from GitHub and auto-updates

You can import skills directly from public GitHub repositories, specific skill folders (`/tree/<ref>/<folder>`), or direct `SKILL.md` links (`/blob/<ref>/<folder>/SKILL.md`) via **Skills → Add from GitHub**, `mxtp skills add owner/repo`, or the MCP tool `add_skill_from_github`:

```sh
mxtp skills add owner/repo --name pdf
```

- Every file is fetched and verified against its git blob SHA; nothing fetched is ever executed during import.
- The content scanner checks every imported file for prompt-injection patterns, secrets, and runnable scripts.
- **Update all skills (`/skills/updates/all`):** applies clean and cleanly merged updates in one atomic git commit per repo. Clean-scanned local-edit conflicts start unchecked as opt-in rows you can tick selectively (or overwrite in one click with **Overwrite all conflicts** when no clean updates remain); overwritten local edits stay recoverable in git history. Scanner-flagged, executable (`0755`), auto-starting, oversized, and errored updates are never applied in bulk and require individual review.
- **Auto-updates (opt-in):** enable in **Settings** (`mxtp settings set --auto-update true`) to track upstream GitHub skills automatically. Clean updates commit and sync; edited, conflicted, scanner-flagged, or executable updates wait in **Home → To review** for your approval.

```sh
mxtp skills updates check
mxtp skills updates apply --all
mxtp skills updates apply --all --overwrite-conflicts
```

## Subagents and slash commands

Mixtape also stores cross-agent subagents and slash commands once in Claude Code's markdown format inside your knowledge repo:

- **Subagents:** `<knowledge>/agents/<name>.md` (YAML frontmatter requiring `name` matching the filename and a `description`, plus the system prompt body). Enable **Settings → Subagents** on the hub to show the **Subagents** section below **MCP** in the navigation rail and on Home; while off, visiting `/subagents` offers a one-click button to turn it on, and existing definitions stay untouched.
- **Outside subagent discovery & cross-machine import:** `/subagents` discovers outside subagents across every subagent-capable harness (Claude Code `.md`, Codex `.toml`, OpenCode `.md`, and Grok Build `.md`) on both the hub and paired remote machines. Paired machines report zero-secret metadata (`subagents_outside`, never prompt bodies or secrets) and automatically stage new secret-clean outside subagents as pending proposals under `/subagents#subagent-proposals`. Use 1-click **Import**, **Import all**, or **Leave it outside** (machine-scoped so leaving an item outside on one machine never hides another machine's copy), or manage them from the terminal with `mxtp subagents list|outside|import|propose`.
- **Slash commands:** `<knowledge>/commands/<name>.md`.

`mxtp` links them directly for harnesses that read Claude Code's format (Claude Code, Grok Build, and Pi for commands) and renders native files into `~/.local/share/mixtape/sources/rendered/` for others (such as Codex `.toml` subagents and OpenCode `.md` subagents). See [Supported Agents & File Paths](/harnesses/#slash-commands-and-subagents) for exact details.

## Built-in Mixtape skills

Every paired machine automatically receives read-only built-in skills under `~/.local/share/mixtape/builtin-skills/` (listed under **Agent & tool skills** on **Skills** with an **Installed by Mixtape** tag):

- **`mixtape`** — teaches agents to edit skills, instructions, memory, hooks, and MCP servers through the hub rather than modifying local read-only copies.
- **`dream`** — consolidates memory, lightens instructions, and refines skills across agent sessions honoring each area's `Off` / `Suggest` / `On` scope (automatic scheduled dreaming remains opt-in under **Settings → Dreaming**).
- **`mixtape-artifacts`** *(when Artifacts is enabled)* — teaches agents to publish HTML pages, reports, diagrams, and static sites as Artifacts and share the hub link.

If you define your own Global skill named `mixtape`, `dream`, or `mixtape-artifacts` in `~/Knowledge/skills/`, your skill always overrides the built-in copy; `mixtape/placements.toml` also toggles each skill per agent.
