# Instructions

## Routes
- `GET /instructions`
- `GET /instructions/{scope}/{file}`
- `GET /instructions/{scope}/{file}/edit`
- `POST /instructions/{scope}/{file}/edit`
- `POST /instructions/{scope}/{file}/agents`
- `GET /api/admin/instructions`
- `POST /api/admin/instructions/claude-mode`
- `GET /api/admin/instructions/{scope}`
- `PUT /api/admin/instructions/{scope}`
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
  an expand, plus owner-only SHA-256-pinned **Dismiss alert** / **Restore alert** controls
  (`POST /flags/dismiss`, `POST /flags/restore` in `security.md`). Clean ones show nothing.
- List: Global section (`~/Knowledge/AGENTS.md`, compact byte size readout with exact
  bytes/lines tooltip and amber warn emphasis at `>= 16 KB` / `24 KB` Codex approach tier / `32 KB` cap,
  marks for agents reading it, expandable row drawer with **Open `<file>`** / **Edit** links and per-agent toggle switches — the
  per-agent **Ignore** button renders only on **Project** instruction files; Global uses
  the toggle switch itself via `global-off`, and once the hub's machine has applied every update a
  "Not read by <agents>" or "No agent reads it" flag for installed agents that aren't opted out or bridged);
  supports `?scope=all` (Global + all projects) as well as Global or a single project
  ("This project" first with the repo's `AGENTS.md` / `CLAUDE.md` / `CLAUDE.local.md` /
  `GEMINI.md`, filtering out Mixtape-generated local bridge symlinks and
  `<!-- mixtape-instruction-bridge -->` import files).
- File page: rendered text, **Copy raw markdown**, file path, `Size` fact row
  (`2.4 KB · 2,418 bytes · 54 lines`; `< 1 KB` omits the duplicate byte count), interactive per-agent switches
  (`POST /instructions/{scope}/{file}/agents` for Global `global-off` opt-outs and Project
  local git-excluded bridges or per-agent **Ignore** / warning silence `off`, plus locked
  `(i)` explanations for native readers, shared bridges, and Cursor on Global),
  collapsible `Not installed (N)`, and the global `Claude reads AGENTS.md` rule surfaced
  directly on project `AGENTS.md` and `CLAUDE.md` detail asides (with a 1-click "Have
  Claude read AGENTS.md" control). 404 for unknown scopes or files.
- CLI parity (`POST /api/admin/instructions/{scope}/{file}/agents`,
  `GET /api/admin/instructions/outside`, `POST /api/admin/instructions/import`):
  `mxtp instructions list [--json]`,
  `mxtp instructions show [global|<project>] [--claude] [--json]`,
  `mxtp instructions set [global|<project>] --file <path|-> [--claude]`,
  `mxtp instructions agents <global|<project>> [file] [--on <agent>...] [--off <agent>...] [--clear <agent>...] [--json]`,
  `mxtp instructions claude-mode <when-no-claude-md|alongside|never>` (`claude-reads-agents-md` alias),
  `mxtp instructions outside [--machine M] [--json]`,
  `mxtp instructions import [agent|key|--all] [--machine M] [--dry-run] [--json]`, and
  `mxtp instructions propose [agent|key|--all] [--dry-run] [--json]`.
- **Universal outside instruction discovery & merge** (`#instruction-proposals`, `#outside`, `POST /import/instructions`, `POST /import/keep`): paired machines report zero-secret bounded home instruction metadata (`HarnessReport::instructions_outside`) and `mxtp run` automatically stages clean, non-kept files via `instruction_return` (`instructions-returned.json` ledger, up to 10/pass) as `Kind::Instruction` proposals. `#instruction-proposals` shows preview, risk flags, `Already in Global` badge, **Merge into Global** (`POST /proposals/{id}/approve`), and **Decline** (`POST /proposals/{id}/decline`). `#outside` surfaces hub-local own files (`use-global`) and paired remote files with calm machine pills, 1-click **Merge into Global**, **Import all** (rendered when `importable > 1 || (importable > 0 && !remote_own.is_empty())`; local + clean waiting remote proposals in one atomic commit), machine-qualified **Leave it outside** on remote rows (`instruction:<machine_lower>:<shown>` via `POST /import/keep` so hub-local keeps never cross-hide remote files), collapsible CLI disclosure (`mxtp instructions propose <agent>`), and **Sign in to import** when signed out. Built-in MCP exposes `list_instructions`, `read_instruction`, `upsert_instruction`, `propose_edit` (`target: "instruction"`, `scope: "global"|<project>`, `file: "AGENTS.md"|"CLAUDE.md"` — stages `Kind::Edit` proposals with unified diffs and per-file `edit_base` conflict checks on `/proposals`, not `/instructions#instruction-proposals`, with agent self-approval refused), `mixtape://instructions/global` (and embeds bounded Global `AGENTS.md` up to `7 KiB` in `initialize` `instructions`), plus `list_review_items` / `bring_in` for clean local `instruction:<agent>` items and clean non-flagged `Kind::Instruction` proposals.
- **Dreaming `Instructions` scope (T-107b)**: **Settings → Dreaming** (`mixtape/dream.toml` `scopes.instructions`: `Off` / `Suggest` / `On`) governs built-in `$dream` Phase 4 instruction pruning & lightening (`Suggest` → `propose_edit`, `On` → `upsert_instruction`, `Off` → excluded from headless MCP permissions).
- **T3 Code isolated Antigravity profiles (T-113)**: `mxtp` reconciles symlink-free `~/.t3/userdata/providers/antigravity/<64-hex>/config/AGENTS.md` (up to 32 profiles, honoring `[instructions] global-off`, preserving user-authored files, skipping symlinks to `~/.gemini/config/AGENTS.md` that resolve to the Global store while flagging foreign symlinks, and never creating root `<hash>/AGENTS.md`); `outside_instructions::scan` and `/api/admin/instructions/outside` also surface non-managed profile files.
- Edit and Save: tracked git files (`Global AGENTS.md`, project `AGENTS.md` / `CLAUDE.md`) commit in one commit (`Edit global AGENTS.md in Mixtape` / `Edit shop AGENTS.md in Mixtape`); global saves send via background sync. `CLAUDE.local.md` and `GEMINI.md` are view-only (`GEMINI.md` is listed and bridgeable but excluded from `edit`, `to-global`, and `create`).
- Changes, each confirmed on its own page (`GET …/{action}`) and made as one change (`POST …/{action}`): `use-global` (an agent's own home file's text goes into Global and the agent reads Global), `to-agents` (a project's CLAUDE.md becomes or merges into its AGENTS.md, cleanly unlinking an active Mixtape `AGENTS.md` bridge and pruning stale `CLAUDE.md` bridge rules), `to-global` (move a project file's text into Global), `from-global` (copy Global into this project), `create` (with Edit/Preview tabs; `CLAUDE.local.md` goes to `.git/info/exclude`). Unknown actions are 404; no file is read before the session is checked.
- Claude's option (`POST /instructions/claude-agents-md`): Claude Code reads AGENTS.md, stored as `[instructions] claude-reads-agents-md` in `placements.toml` for every machine (surfaced under **More settings** on Global, All, and Project list views when Claude Code is present, plus project `AGENTS.md`/`CLAUDE.md` detail asides); turning it on autosaves and ships via background sync while Live.

## How to get to it (user POV)
- Rail **Instructions** → filter/scope (`All`, Global, or project) → **More settings** (Claude Code option), `#instruction-proposals`, `#outside`, or a row → per-agent switches / **Ignore** → detail page (**Copy raw markdown**, pencil → **Save**).
- Terminal: `mxtp instructions list|show|set|agents|claude-mode|claude-reads-agents-md|outside|import|propose` (`import` with no args lists outside files).
- Built-in MCP: `list_instructions`, `read_instruction`, `upsert_instruction`, `propose_edit` (`target: "instruction"`), resource `mixtape://instructions/global`, and `list_review_items` / `bring_in`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`.agents/skills/verify/bin/control-mixtape launch --run-id instr-check`) and `.agents/skills/verify/bin/control-mixtape doctor --run-id instr-check` passed.

- **Inspect All scope and global AGENTS.md.** Run `.agents/skills/verify/bin/control-mixtape browser --run-id instr-check goto "/instructions?scope=all"`, `snapshot --aria --path instructions/list.aria.txt`, and `screenshot --path instructions/list-desktop-light.png --viewport desktop --theme light`, `--path instructions/list-desktop-dark.png --viewport desktop --theme dark`, and `--path instructions/list-phone-light.png --viewport phone --theme light` (`horizontalOverflow: false`, `errors: []`).
- **Verify detail page controls.** Open `/instructions/global/AGENTS.md` and confirm byte-size readout, per-agent switches, and **Copy raw markdown** render cleanly.

## Journeys
`e2e/journeys/catalog/instructions.spec.mjs`:
- the list shows the global file, and Showing adds the project's
- each file has its own page
- saving the global file commits it to Knowledge and sends it
- saving a project's file commits it to the project's main
- the file's page says how each agent reads the global file, and the list marks them (Claude Code linked to the store, Codex installed without it, then both linked)
- Use Global instead adds an agent's own file to Global, once
- project CLAUDE.md merges into AGENTS.md, and a solo CLAUDE.md becomes AGENTS.md
- Move to Global, Copy to this project, new CLAUDE.local.md (git-excluded), and Claude Code's `AGENTS.md` option (saved in one commit)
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
- Not driven in a browser (HTTP tests in `crates/mixtape-web/tests/suite/instructions.rs`): the
  confirmation's "Also let Claude read AGENTS.md beside CLAUDE.md" box, Use Global instead for Claude Code
  (its CLAUDE.md becomes the import), and Move to Global of a CLAUDE.local.md.
- On **Global** `AGENTS.md`, the `"Not read by <agents>"` flag shows only once the hub's own machine has applied every update (`snap.delivered`); no world runs `mxtp` on the hub's machine, so Global's flag isn't driven (project rows pass `delivered = true` and ARE driven in `instructions.spec.mjs`).

## Gotchas
- Containment is checked on the whole text: a file with one new line is appended in full.
  Confirmations name an agent's file by path (`~/.codex/AGENTS.md's text …`).
- `instructions.spec.mjs` runs in its own isolated `tag: "instructions"` world and seeds `~/.claude` and `~/.codex` on the hub for the serial tests in that file.
- Known hub-side read asymmetry on T3-only Antigravity installs: `instructions_manage::read_facts_for` / `views::instructions::own_rows` inspect `~/.gemini/config/AGENTS.md` rather than `t3_antigravity_config_dirs`, whereas `outside_instructions::scan`, `/api/admin/instructions/outside`, `POST /import/instructions`, and `list_review_items` do scan T3 isolated profiles.
