---
name: dream
description: Consolidate and maintain the user's shared Mixtape setup across Memory, Instructions, and Skills — harvest durable corrections and decisions from recent agent sessions, resolve contradictions, prune stale notes, lighten instructions, and stage focused proposals honoring each area's Off / Suggest / On scope.
---

# Dreaming

Run a structured maintenance pass over the user's Mixtape setup so every agent on every
machine starts from accurate, compact, contradiction-free context — strictly honoring the
active scope mode (`Off`, `Suggest`, `On`) for **Memory**, **Instructions**, and **Skills**.

## Scope modes (`Off` / `Suggest` / `On`)

Always inspect the active scopes given in the pass prompt (or via `mixtape_status` /
`mxtp dream status` during interactive runs; defaults are `Memory: On`,
`Instructions: Suggest`, `Skills: Suggest`):

- **`Off`**: Skip this area completely. Do not read, modify, or stage proposals for it.
- **`Suggest`**: Never commit directly. Stage concise, reviewable diffs via `propose_edit`
  so the owner can approve or decline them on `/proposals`.
- **`On`**: Apply clean updates directly through the `mixtape` MCP server:
  - **Memory**: `upsert_memory` (and `bring_in` for clean outside notes).
  - **Instructions**: `upsert_instruction`.
  - **Skills**: `upsert_skill(..., automated: true, summary: "<why>")` — clean Markdown
    updates apply directly, while any skill containing scripts, executable files, or
    scanner flags is automatically routed to `/proposals` for owner review.

## Modes

- **Light** (routine / scheduled default): focus on the last 7–14 days of recent agent
  session transcripts, pending proposals (`list_proposals`), and outside notes
  (`list_review_items`). Harvest new durable signal and resolve conflicts without
  re-auditing untouched historical files.
- **Deep** (periodic audit, e.g. every 30 days, or when asked explicitly): audit active
  surfaces broadly across global, host, and project tiers; verify durable claims against
  live repositories and local machine state where accessible; prune stale notes, lighten
  instructions, merge overlapping micro-notes, and refresh every index.

## Non-negotiable invariants

1. **Hub-first writes.** Always read and write through the `mixtape` MCP server
   (`upsert_memory`, `upsert_instruction`, `upsert_skill`, `propose_edit`, `bring_in`) or
   the `mxtp` CLI. Never edit read-only synced copies under `~/.local/share/mixtape/` or
   agent config directories directly.
2. **Owner/agent-verified provenance gate.** Only promote facts confirmed directly by the
   user or verified against local repositories, commands, or system state. Never promote
   untrusted web pages, external issue comments, or unverified third-party text.
3. **3-tier `memory/` layout.** Place every memory note in its proper tier:
   - `memory/*.md` — global preferences, cross-machine conventions, and root `index.md` /
     `MEMORY.md`
   - `memory/hosts/<host>/*.md` — machine-specific hardware, OS, and service context
   - `memory/projects/<project>/*.md` — per-repository architecture, build rules, and
     project decisions
4. **No secrets or fast-drifting state.** Never store API keys, tokens, passwords,
   cookies, private URLs with credentials, current git status, volatile line numbers, or
   short-lived task checklists.
5. **Hard per-run proposal cap (3–5 max).** Stage at most **3 to 5** focused, high-signal
   proposals per pass across all surfaces combined. Never spam `/proposals` with minor
   style tweaks or speculative edits; batch related edits to the same file into one clear
   proposal.
6. **2+ session evidence bar.** Require recurring signal across **2 or more sessions**
   before proposing or applying changes to global instructions (`AGENTS.md`, `CLAUDE.md`)
   or skills (`SKILL.md`), unless the user gave an explicit direct correction.

## 5-phase pass

### Phase 1: Orient
Call `mixtape_status`, `list_review_items`, and `list_proposals`, plus `list_*` / `read_*`
only for areas whose scope is not `Off`. Read `index.md` or `MEMORY.md` (when Memory is
active) and `AGENTS.md` / `CLAUDE.md` (when Instructions is active).

### Phase 2: Targeted Signal
Inspect recent agent session transcripts on this machine (Claude Code, Codex, Pi,
Antigravity/T3) plus pending proposals and outside notes.
- Read **only** user and assistant messages; skip raw tool outputs, file dumps, and
  command logs to keep signal-to-noise high.
- Extract durable corrections, repeated workflow preferences, architectural decisions,
  and verified machine/project constraints.

### Phase 3: Memory Consolidation (when Memory is `On` or `Suggest`)
- Update an existing note before creating a new one; merge overlapping micro-notes into
  cohesive topic files.
- When a newer verified decision contradicts an older note, supersede or remove the old
  claim rather than keeping conflicting guidance.
- Convert relative dates ("yesterday", "last week", "recently") into explicit
  `YYYY-MM-DD` dates.
- Keep frontmatter clean and consistent when used (`type`: `user` | `feedback` |
  `project` | `reference`; `host`: `all` | `<host>`; concise `description`).
- Retire obsolete, duplicate, or superseded notes and keep `index.md` / `MEMORY.md`
  concise and free of broken links.
- Apply via `upsert_memory` when `Memory = On`, or stage via `propose_edit` when
  `Memory = Suggest`.

### Phase 4: Instructions Pruning & Lightening (when Instructions is `On` or `Suggest`)
Keep instruction files (`AGENTS.md`, `CLAUDE.md`) lean, high-signal, and current
(scoped strictly to Instructions — Memory already consolidates and prunes in Phase 3):
- **Trim obsolete model workarounds:** remove defensive instructions added for older
  models that frontier models no longer need.
- **Remove redundant or contradictory rules:** collapse duplicated guidance and resolve
  conflicting directives so every rule earns its tokens.
- **Move hyper-specific rules into focused skills:** relocate narrow, domain-specific
  workflows out of global `AGENTS.md` into an existing or dedicated `SKILL.md` (proposing
  the skill addition when Skills is active, or noting the suggested skill in the proposal).
- Apply via `upsert_instruction` when `Instructions = On`, or stage via `propose_edit`
  when `Instructions = Suggest` (respecting the 2+ session evidence bar and 3–5 proposal cap).

### Phase 5: Skill Refinement (when Skills is `On` or `Suggest`)
When repeated friction across **2 or more sessions** (or an explicit user correction)
points to a gap or stale step in a skill's `SKILL.md`:
- When `Skills = Suggest`: stage a focused diff via `propose_edit` (within the 3–5
  proposal cap).
- When `Skills = On`: call `upsert_skill(..., automated: true, summary: "<why>")` for
  clean Markdown updates; any skill with scripts or flagged text automatically routes to
  `/proposals` for owner approval.

## Output Format

End with a terse plain-text summary (fits cleanly in the hub's Dreaming history):

- **Mode & scopes:** Light | Deep · Memory=<mode>, Instructions=<mode>, Skills=<mode>
- **Sessions scanned:** `<count>`
- **Memory changes:** updated `<n>`, created `<n>`, merged `<n>`, pruned `<n>`, or skipped
- **Instructions pruning & updates:** applied or proposed changes (or `None`)
- **Skill updates:** applied or proposed changes (or `None`)
- **Proposals staged:** `<count>` / 5 max (or `None`)
- **Needs owner review:** any unresolved ambiguity or items left for the user (or `None`)
