---
title: Memory & Proposals
nav_title: Memory
description: Store git-backed memory notes in your knowledge repo and bring notes written on other machines back through reviewed proposals.
section: Using Mixtape
order: 3
stripe: memory
---

Memory holds durable context your agents should remember across sessions and machines: personal preferences, project architecture notes, operational procedures, and feedback from past corrections.

## Store memory in your knowledge repo

Shared memory notes live as plain markdown files under `<knowledge>/memory/` (for example `memory/deploy-notes.md` or nested paths like `memory/hosts/laptop/disk.md`). Notes can include optional YAML frontmatter (`type`: `user`, `feedback`, `project`, or `reference`, and `host`: `all` or a machine name) so the hub and agents can filter them cleanly.

Every edit made through the hub UI, CLI (`mixtaped memory set`), or the built-in `mixtape` MCP server (`upsert_memory`) is committed directly to git.

```sh
# List memory notes
mixtaped memory list --json

# Read a note
mixtaped memory show deploy-notes

# Write or update a note from a file or stdin
mixtaped memory set deploy-notes --file ./deploy-notes.md

# Delete a note (refuses git-ignored files so nothing is lost)
mixtaped memory remove deploy-notes
```

## Cross-machine memory return (Proposals)

Agents like Claude Code write per-project memory notes locally on whichever machine you happen to be using. Because paired machines never push directly to your hub's git repository without review, `mixtaped` sends notes that Mixtape does not yet have back to the hub as **Proposals**:

1. On a paired machine, `mixtaped` scans local Claude Code memory notes (and any items you submit through Local Mixtape's `mixtaped ui`).
2. Proposals are sent to the hub (`POST /api/proposals`) — or queued in `~/.local/state/mixtape-client/outbox/` (mode `0600`) when offline and flushed on the next run.
3. On the hub, pending proposals are held outside git in `<state_dir>/proposals.json` and appear on **Home → To review** and under **Memory → From your machines** (never as red machine faults on the Machines page).
4. Each proposal shows which machine and login sent it, rendered safely as escaped text with scanner flags highlighted and hub-computed diffs.
5. **Import** (or `mixtaped proposals approve <id>`) commits the note to your knowledge repo; **Decline** (`mixtaped proposals decline <id>`) deletes the staged proposal.

> [!NOTE]
> If a machine has its own local checkout of your knowledge repo, you can set `memory_store = "~/Knowledge"` in `~/.config/mixtape/client.toml` (or pass `--memory-store ~/Knowledge` to `mixtaped pair`) so Claude Code's per-repo memory folders link directly into that checkout.

## Managing proposals from the CLI

```sh
mixtaped proposals list --json
mixtaped proposals approve <id>
mixtaped proposals decline <id>
```
