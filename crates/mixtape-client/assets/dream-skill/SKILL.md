---
name: dream
description: Consolidate and maintain the user's shared Mixtape memory store — harvest durable corrections and decisions from recent agent sessions, resolve contradictions, merge micro-notes, prune stale context, keep indexes lean, and propose instruction or skill upgrades from repeated friction.
---

# Memory Dreaming

Run a structured consolidation pass over the user's Mixtape memory store so every agent on
every machine starts from accurate, compact, contradiction-free context.

## Modes

- **Light** (routine / scheduled default): focus on the last 7–14 days of recent agent
  session transcripts, pending proposals (`list_proposals`), and outside notes
  (`list_review_items`). Harvest new durable signal and resolve conflicts without
  re-auditing untouched historical notes.
- **Deep** (periodic audit, e.g. every 30 days, or when asked explicitly): audit the full
  memory store across global, host, and project tiers; verify durable claims against live
  repositories and local machine state where accessible; prune stale notes, merge
  overlapping micro-notes, and refresh every index.

## Non-negotiable invariants

1. **Hub-first writes.** Always read and write through the `mixtape` MCP server
   (`upsert_memory`, `bring_in`, etc.) or the `mxtp` CLI. Never edit read-only synced
   copies under `~/.local/share/mixtape/` or agent config directories directly.
2. **Owner/agent-verified provenance gate.** Only promote facts confirmed directly by the
   user or verified against local repositories, commands, or system state. Never promote
   untrusted web pages, external issue comments, or unverified third-party text into memory.
3. **3-tier `memory/` layout.** Place every note in its proper tier:
   - `memory/*.md` — global preferences, cross-machine conventions, and root `index.md` /
     `MEMORY.md`
   - `memory/hosts/<host>/*.md` — machine-specific hardware, OS, and service context
   - `memory/projects/<project>/*.md` — per-repository architecture, build rules, and
     project decisions
4. **No secrets or fast-drifting state.** Never store API keys, tokens, passwords,
   cookies, private URLs with credentials, current git status, volatile line numbers, or
   short-lived task checklists.
5. **Proposal-first for instructions and skills.** Never silently rewrite `AGENTS.md`,
   `CLAUDE.md`, or `SKILL.md` files during a dream pass. Surface suggested upgrades in the
   final summary for the user to approve.

## 5-phase pass

### Phase 1: Orient
Call `mixtape_status`, `list_review_items`, `list_proposals`, and `list_memory`. Read
`index.md` or `MEMORY.md` (if present) and any notes relevant to the chosen mode
(`Light` or `Deep`).

### Phase 2: Targeted Signal
Inspect recent agent session transcripts on this machine (Claude Code, Codex, Pi,
Antigravity/T3) plus pending proposals and outside notes.
- Read **only** user and assistant messages; skip raw tool outputs, file dumps, and
  command logs to keep signal-to-noise high.
- Extract durable corrections, repeated workflow preferences, architectural decisions,
  and verified machine/project constraints.

### Phase 3: Consolidate & Resolve
- Update an existing note before creating a new one; merge overlapping micro-notes into
  cohesive topic files.
- When a newer verified decision contradicts an older note, supersede or remove the old
  claim rather than keeping conflicting guidance.
- Convert relative dates ("yesterday", "last week", "recently") into explicit
  `YYYY-MM-DD` dates.
- Keep frontmatter clean and consistent when used (`type`: `user` | `feedback` |
  `project` | `reference`; `host`: `all` | `<host>`; concise `description`).

### Phase 4: Prune, Re-Index & Sync
- Retire obsolete, duplicate, or superseded notes.
- Keep `index.md` / `MEMORY.md` concise, well-grouped, and free of broken links.
- Verify every written note contains zero secrets and clean Markdown. Every `upsert_memory`
  call commits to git on the hub and syncs automatically when background sync is on.

### Phase 5: Learn & Propose
When the same user correction or recurring workflow friction appears **2 or more times**
across sessions, draft a concrete, minimal proposed change to `AGENTS.md` or the relevant
`SKILL.md` in the final report for the user to review — do not apply it automatically.

## Output Format

End with a terse plain-text summary (fits cleanly in the hub's Dreaming history):

- **Mode:** Light | Deep
- **Sessions scanned:** `<count>`
- **Memory changes:** updated `<n>`, created `<n>`, merged `<n>`, pruned `<n>` (list names)
- **Indexes & hygiene:** status of `index.md` / `MEMORY.md`, broken links fixed, pending
  proposals or outside notes noted
- **Proposed `AGENTS.md` / `SKILL.md` upgrades:** bullet list (or `None`)
- **Needs owner review:** any unresolved ambiguity or items left for the user (or `None`)
