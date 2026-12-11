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
  per-agent **Ignore** button, and once the hub's machine has applied every update a
  "Not read by <agents>" flag for installed agents that aren't opted out or bridged);
  supports `?scope=all` (Global + all projects) as well as Global or a single project
  ("This project" first with the repo's `AGENTS.md` / `CLAUDE.md` / `CLAUDE.local.md` /
  `GEMINI.md`, filtering out Mixtape-generated local bridge symlinks and
  `<!-- mixtape-instruction-bridge -->` import files).
- File page: rendered text, **Copy raw markdown**, file path, `Size` fact row
  (`2.4 KB · 2,418 bytes · 54 lines`), interactive per-agent switches
  (`POST /instructions/{scope}/{file}/agents` for Global `global-off` opt-outs and Project
  local git-excluded bridges or per-agent **Ignore** / warning silence `off`, plus locked
  `(i)` explanations for native readers, shared bridges, and Cursor on Global),
  collapsible `Not installed (N)`, and the global `Claude reads AGENTS.md` rule surfaced
  directly on project `AGENTS.md` and `CLAUDE.md` detail asides (with a 1-click "Have
  Claude read AGENTS.md" control). 404 for unknown scopes or files.
- CLI parity (`POST /api/admin/instructions/{scope}/{file}/agents`,
  `GET /api/admin/instructions/outside`, `POST /api/admin/instructions/import`):
  `mxtp instructions agents <global|<project>> [file] [--on <agent>...] [--off <agent>...] [--clear <agent>...]`,
  `mxtp instructions claude-mode` / `claude-reads-agents-md`,
  `mxtp instructions outside [--machine M] [--json]`,
  `mxtp instructions import [agent|key|--all] [--machine M] [--dry-run] [--json]`, and
  `mxtp instructions propose [agent|key|--all] [--dry-run] [--json]`.
- **Universal outside instruction discovery & merge** (`#instruction-proposals`, `#outside`,
  `POST /import/instructions`): surfaces local and paired remote machines' separate home
  instruction files (zero-secret bounded metadata via `HarnessReport::instructions_outside`),
  calm machine pills, 1-click **Merge into Global**, **Import all** (local + clean waiting
  remote `Kind::Instruction` proposals in one atomic commit), machine-qualified
  **Leave it outside** (`instruction:<machine>:<shown>` so hub-local keeps never cross-hide
  remote files), collapsible CLI disclosure, and **Sign in to import** when signed out.
  Built-in MCP `bring_in` supports clean local `instruction:<agent>` items and clean
  non-flagged `Kind::Instruction` proposals, never bypassing secrets or content-scanner checks.
- Edit and Save: one commit (`Edit global AGENTS.md in Mixtape` / `Edit shop AGENTS.md in
  Mixtape`); global saves send via background sync.
- Changes, each confirmed on its own page (`GET …/{action}`) and made as one change
  (`POST …/{action}`): `use-global` (an agent's own home file's text goes into Global and
  the agent reads Global), `to-agents` (a project's CLAUDE.md becomes or merges into its
  AGENTS.md), `to-global` (move a project file's text into Global), `from-global` (copy
  Global into this project), `create`. Unknown actions are 404; no file is read before
  the session is checked.
- Claude's option (`POST /instructions/claude-agents-md`): Claude Code reads AGENTS.md,
  stored as `[instructions] claude-reads-agents-md` in `placements.toml` for every machine;
  turning it on autosaves and ships via background sync while Live.

## How to get to it (user POV)
- Rail **Instructions** → filter/scope (`All`, Global, or project) → a row → per-agent switches / **Ignore** → detail page (**Copy raw markdown**, pencil → **Save**).
- Terminal: `mxtp instructions agents <global|<project>> ...`, `mxtp instructions claude-mode`.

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
- the file's page says how each agent reads the global file, and the list marks them
  (Claude Code linked to the store, Codex installed without it, then both linked)
- Use Global instead adds an agent's own file to Global, once
- a project's CLAUDE.md merges into its AGENTS.md
- a project's only CLAUDE.md becomes its AGENTS.md
- Move to Global adds the project's text to Global, then deletes the project's file
- Copy to this project puts Global's text in the project's AGENTS.md; Global stays
- a new CLAUDE.local.md is written in the project but kept out of git
- Claude Code's AGENTS.md option is one commit of placements.toml

## Evidence
Screenshots; git commit subject, single file, text at HEAD, Knowledge remote after send.
Changes: each confirmation page, commit subjects and files per repo (Global before the
project for Move to Global), the `<!-- mixtape: from … -->` marker and text at HEAD, git
seeing CLAUDE.md → AGENTS.md as a rename, `/CLAUDE.local.md` in `.git/info/exclude` with
nothing committed and the repo clean, the `[instructions]` table in placements.toml, and
the hub's own Codex file left for mxtp.

## Gaps
- Not driven in a browser (HTTP tests in `crates/mixtape-web/tests/suite/instructions.rs`): the
  confirmation's "Also let Claude read AGENTS.md" box, Use Global instead for Claude Code
  (its CLAUDE.md becomes the import), and Move to Global of a CLAUDE.local.md.
- With a project's CLAUDE.md seeded (instructions-manage), the list's "reads the other
  file" note still isn't asserted.
- The "Not read by <agents>" flag shows only once the hub's own machine has applied every
  update (`snap.delivered`); no world runs mxtp on the hub's machine, so it isn't driven.

## Gotchas
- Containment is checked on the whole text: a file with one new line is appended in full.
  Confirmations name an agent's file by path (`~/.codex/AGENTS.md's text …`).
- The agents journey creates `~/.claude` and `~/.codex` in the hub's sandbox home and
  removes them afterwards; other files on the same worker see them for that test only.
