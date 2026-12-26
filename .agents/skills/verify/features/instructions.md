# Instructions

## Routes
- `GET /instructions`
- `GET /instructions/{scope}/{file}`
- `GET /instructions/{scope}/{file}/edit`
- `POST /instructions/{scope}/{file}/edit`
- `POST /instructions/{scope}/{file}/agents`
- `POST /api/admin/instructions/{scope}/{file}/agents`
- `GET /api/admin/instructions/outside`
- `POST /api/admin/instructions/import`
- `POST /import/instructions`
- `GET /instructions/{scope}/{file}/{action}`
- `POST /instructions/{scope}/{file}/{action}`
- `POST /instructions/claude-agents-md`
- `POST /send/start`
- `POST /send/finish`

## Sub-features
- Content scanner (decision "Content scanner flags risky text without blocking"): a flagged
  instruction file shows the red `!` and a few words on its row in place of
  the reach flag, and its page has the flag at the top of the margin with its lines behind
  an expand, plus owner-only SHA-256-pinned **Dismiss** / **Restore** controls
  (`POST /flags/dismiss`, `POST /flags/restore` in `security.md`). Clean ones show nothing.
- List: Global section (`~/Knowledge/AGENTS.md`, compact byte size readout with exact
  bytes/lines tooltip and amber warn emphasis at `>= 16 KB` / Codex's `32 KB` cap,
  marks for agents reading it, expandable row drawer with per-agent toggle switches and
  per-agent **Ignore** button);
  supports `?scope=all` (Global + all projects), Global, a single project
  ("This project" first with the repo's `AGENTS.md` / `CLAUDE.md`, filtering out
  Mixtape-generated local bridge symlinks), and read-only **`?scope=agent:<slug>`**
  external agent workspace backups (refusing all writes with `405` via `refuseAgentScopeWrite`).
  Standalone `gemini-cli` (`~/.gemini/GEMINI.md`) is retired; project-level `GEMINI.md`
  remains only in harness reader/layout tables and admin file listings.
- File page: rendered text, **Copy raw markdown**, file path, `Size` fact row
  (`2.4 KB · 2,418 bytes · 54 lines`), interactive per-agent switches
  (`POST /instructions/{scope}/{file}/agents` for Global `global-off` opt-outs and Project
  local git-excluded bridges or per-agent **Ignore** / warning silence `off`, plus locked
  `(i)` explanations for native readers, shared bridges, and Cursor on Global),
  collapsible `Not installed (N)`, and the global `Claude reads AGENTS.md` rule surfaced
  on project `AGENTS.md` detail asides (with a 1-click "Have Claude read AGENTS.md" control).
  `CLAUDE.local.md` opens via disk fallback when present; unknown scopes or files return 404.
- CLI parity (`POST /api/admin/instructions/{scope}/{file}/agents`,
  `GET /api/admin/instructions/outside`, `POST /api/admin/instructions/import`):
  `mxtp instructions agents <global|<project>> [file] [--on <agent>...] [--off <agent>...] [--clear <agent>...]`,
  `mxtp instructions claude-mode` / `claude-reads-agents-md`,
  `mxtp instructions outside [--json]` (hub-local outside files),
  `mxtp instructions import [agent|key|--all] [--machine M] [--dry-run] [--json]` (no args imports all non-kept waiting local + remote instructions), and
  `mxtp instructions propose [agent|key|--all] [--dry-run] [--json]`.
- **Universal outside instruction discovery & merge** (`#instruction-proposals`, `#outside`, `POST /import/instructions`, `POST /import/keep`): paired machines report zero-secret bounded home instruction metadata (`OutsideInstructionSummary`) and `mxtp run` automatically stages clean, non-kept files via `instruction_return` (`instructions-returned.json` ledger, up to 10/pass) as `catalog.ProposalInstruction` proposals. `#instruction-proposals` shows preview, risk flags, `Already in Global` badge, **Merge into Global** (`POST /proposals/{id}/approve`), and **Decline** (`POST /proposals/{id}/decline`). `#outside` surfaces hub-local own files (`use-global`) and paired remote files with calm machine pills, 1-click **Merge into Global**, **Import all** (local + clean waiting remote proposals in one atomic commit), machine-qualified **Leave it outside** on remote rows (`instruction:<machine>:<shown>` so hub-local keeps never cross-hide remote files), collapsible CLI disclosure (`mxtp instructions propose <agent>`), and **Sign in to import** when signed out. Built-in MCP exposes `list_instructions`, `read_instruction`, `upsert_instruction`, `mixtape://instructions/global`, plus `list_review_items` / `bring_in` for clean local `instruction:<agent>` items and clean non-flagged `ProposalInstruction` proposals. Dreaming's `instructions` scope (configured under `/settings#dreaming`, default `Suggest`) governs autonomous instruction pruning and `propose_edit` suggestions.
- Edit and Save: tracked git files (`Global AGENTS.md`, project `AGENTS.md` / `CLAUDE.md`) commit in one commit (`Edit global AGENTS.md in Mixtape` / `Edit shop AGENTS.md in Mixtape`); global saves send via background sync.
- Changes, each confirmed on its own page (`GET …/{action}`) and made as one change (`POST …/{action}`): `use-global` (appends an agent's own home file's text into Global and commits; `mxtp` sync replaces the home link), `to-agents` (a project's `CLAUDE.md` becomes or merges into its `AGENTS.md`, unlinking an active Mixtape `AGENTS.md` bridge), `to-global` (move a project file's text into Global), `from-global` (copy Global into this project), `create` (with Edit/Preview tabs; `CLAUDE.local.md` goes to `.git/info/exclude`). Unknown actions are 404; no file is read before the session is checked.
- Claude's option (`POST /instructions/claude-agents-md`): Claude Code reads `AGENTS.md`, stored as `[instructions] claude-reads-agents-md` in `placements.toml` for every machine (surfaced under **More settings** on list views and on project `AGENTS.md` detail asides); turning it on autosaves and ships via background sync while Live.

## How to get to it (user POV)
- Rail **Instructions** → filter/scope (`All`, Global, project, or `agent:<slug>` read-only) → **More settings** (Claude Code option), `#instruction-proposals`, `#outside`, or a row → per-agent switches / **Ignore** → detail page (**Copy raw markdown**, pencil → **Save**).
- Terminal: `mxtp instructions list|show|set|agents|claude-mode|claude-reads-agents-md|outside|import|propose`.
- Built-in MCP: `list_instructions`, `read_instruction`, `upsert_instruction`, resource `mixtape://instructions/global`, and `list_review_items` / `bring_in`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`control-mixtape launch --run-id instr-check`) and `control-mixtape doctor --run-id instr-check` passed.

- **Inspect All scope and global AGENTS.md.** Run `control-mixtape browser --run-id instr-check goto "/instructions?scope=all"`, `control-mixtape browser --run-id instr-check snapshot --aria --path instructions/list.aria.txt`, and `control-mixtape browser --run-id instr-check screenshot --path instructions/list-desktop.png --viewport desktop` + `--path instructions/list-phone.png --viewport phone` (`horizontalOverflow: false`, `errors: []`).
- **Verify detail page controls.** Open `/instructions/global/AGENTS.md` and confirm byte-size readout, per-agent switches, and **Copy raw markdown** render cleanly.

## Journeys
`e2e/journeys/catalog/instructions.spec.mjs`:
- the list shows the global file, and Showing adds the project's
- each file has its own page
- saving the global file commits it to Knowledge and sends it
- saving a project's file commits it to the project's main
- the file's page says how each agent reads the global file, and the list marks them (Claude Code linked to the store, Codex installed without it, then both linked)
- Use Global instead adds an agent's own file to Global, once
- project CLAUDE.md merges into AGENTS.md, renames when alone, and Claude's AGENTS.md option saves in one commit
- Move to Global, Copy to this project, and new CLAUDE.local.md (git-excluded)
- per-agent switches toggle Global opt-out, project bridges, and refresh project rows live (including `"Not read by <agents>"` on project rows)

`e2e/journeys/catalog/instructions-memory-outside-import.spec.mjs`:
- T-108d zero-secret remote outside instruction discovery, `/machines` zero-fault check, signed-out calm machine pills + **Sign in to import**, machine-qualified **Leave it outside**, remote 1-click **Merge into Global**, and `/instructions` **Import all**

## Evidence
Screenshots; git commit subject, single file, text at HEAD, Knowledge remote after send.
Changes: each confirmation page, commit subjects and files per repo (Global before the
project for Move to Global), the `<!-- mixtape: from … -->` marker and text at HEAD, git
seeing CLAUDE.md → AGENTS.md as a rename, `/CLAUDE.local.md` in `.git/info/exclude` with
nothing committed and the repo clean, the `[instructions]` table in placements.toml, and
the hub's own Codex file left for mxtp.

## Gaps
- Not driven in a browser (HTTP tests in `internal/web/instructions_memory_handlers_test.go`): the
  confirmation's "Also let Claude read AGENTS.md" box, Use Global instead for Claude Code
  (its CLAUDE.md becomes the import), and Move to Global of a CLAUDE.local.md.
- On **Global** `AGENTS.md`, `handleInstructionsPageInner` currently skips `instructionUnreadFlag` for Global rows (project rows render `"Not read by <agents>"` and ARE driven in `instructions.spec.mjs`).
- Note on current Go parity: `store.Catalog.Instructions` lists `AGENTS.md` and `CLAUDE.md` (not `CLAUDE.local.md` or `GEMINI.md`), `GET /api/admin/instructions/outside` ignores `?machine=` and returns hub-local files only, and `handleInstructionsPageInner` filters local bridge symlinks (not `<!-- mixtape-instruction-bridge -->` import files).

## Gotchas
- Containment is checked on the whole text: a file with one new line is appended in full.
  Confirmations name an agent's file by path (`~/.codex/AGENTS.md's text …`).
- `instructions.spec.mjs` runs in its own isolated `tag: "instructions"` world and seeds `~/.claude` and `~/.codex` on the hub for the serial tests in that file.
