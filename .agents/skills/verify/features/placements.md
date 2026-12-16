# Placements (where skills go, per-agent switches, per-machine controls, project checkouts)

`<knowledge>/mixtape/placements.toml` lists exceptions: agents a skill is off for (`off`),
`only-projects`, and per-machine overrides (`machines-off`, `machines-on`); Send carries it
and mxtp applies it, also in each project checkout (documents/skills.md, decision 0027, T-106).

## Routes
- `GET /skills`
- `GET /skills/{home}/{name}`
- `GET /skills/{home}/{name}/drawer`
- `POST /skills/{home}/{name}/agents`
- `POST /skills/{home}/{name}/machines`
- `POST /skills/{home}/{name}/use`
- `POST /skills/bulk`
- `GET /skills/confirm`
- `POST /api/admin/skills/{home}/{name}/agents`
- `GET /api/admin/skills/{home}/{name}/machines`
- `POST /api/admin/skills/{home}/{name}/machines`
- `POST /api/admin/skills/{home}/{name}/scope`
- `POST /send/start`
- `POST /send/finish`
- `GET /api/release`

## Sub-features
- Per-agent switches: one switch per skill on its collapsed row (all agents), an **All agents** switch (`form.place-all`) plus per-agent switches on its detail page, per-agent switches in its drawer, and section/group **All on** / **All off** buttons on `/skills`. Every switch toggles in place: one press is one
  commit (sent by background sync with no tap), back on the same list or page with the
  row left open; there is no "Turn X off?" page any more. An agent that reads the same folder as another and has no setting of its own shows a
  locked switch with the reason behind an `(i)` (`<details class="info end"><summary>i</summary>`). On project skills, if Claude Code is wanted in `placements.toml` but `<project>/.claude/skills/<name>` is not linked locally (`project_claude_gap`), Claude and all-agents render OFF with an inline `.toggle-why.warn` gap/block note and flipping ON links locally.
- Per-machine controls (`machines-off`, `machines-on`, T-106 Smart Hybrid): skill detail pages render `<div id="machines-slot"><details id="machines">` whenever ≥2 machines are paired or 1 machine has a `requires` skip/override (collapsed `All N` on normal skills; auto-expanded on exceptions or `?open=machines`; `requires` is ignored for project skills' machine status). Each machine switch is a reversible 1-click optimistic toggle (`Auto` ↔ `Off`, or `Auto`-missing-`requires` ↔ `On` using `data-on-value`/`data-off-value`), with a 1-click `Reset to automatic` / `Use on all machines` button and zero-JS POST-Redirect-GET fallback. `/skills` shows calm `.row-meta` (`X of N machines`, `Off on all machines`, `Missing <tool>`, `Missing <M> tools`, `Turned off`) only when not active on all machines, plus conditional `.drawer-machines` (**Manage machines** link `/skills/{home}/{name}?open=machines#machines` renders only when at least one paired machine is inactive, or when `!requires.is_empty()` and overrides exist — omitted whenever every paired machine is active and `requires` is empty). When the hub itself does not receive a skill (`machines-off` or missing `requires`), bogus local missing-agent flags, `.marks`, and `#machine-diff-slot` are suppressed.
- mxtp: an agent a skill is off for gets no link, or, when it reads a folder that must
  hold the skill for others, its own setting across **6 native switch-off harnesses**: Claude Code `skillOverrides` (`~/.claude/settings.json` and repo `.claude/settings.local.json`), Codex `[[skills.config]] enabled = false` (home and project skills, keyed by path), OpenCode `permission.skill.<name> = "deny"` (comments kept), Pi `-skills/<name>/SKILL.md`, Gemini CLI `skills.disabled` (`~/.gemini/settings.json`), and Copilot CLI `disabledSkills` (`~/.copilot/settings.json`). The owner's entries stay. During `mxtp run`, `Desired::keep_what_runs_here` enforces `MachineMode::{Off,On,Auto}` (recording `Report::missing_requires` even when forced `On`), `project::place` disables project skills with `MachineMode::Off`, and `unlink_unused_skill_dir` prunes stale symlinks in unused skill folders pointing into Mixtape's store or `<adopt_root>/skills/...` for any excluded skill.
- A closed row on the Skills list carries only its summary, its row switch and a link to
  the skill's page; its drawer (provenance, risk ack, agent switches, Use in…, Move to Global, auto-update, `.drawer-machines` / **Manage machines**) loads when the row is
  opened by click, Enter or Space (`GET /skills/{home}/{name}/drawer`). `?open=<key>` still
  draws that row's drawer on the page, and without script the link reaches every switch.
- "Use in…": this project only / **One project only** (moves the folder), globally, only these projects
  (`only-projects`: a global skill linked into the listed projects' checkouts, not home).
  A project skill limited to some projects is one change (both repos). On project skills (and project `From <source>` groups),
  **Move to Global** appears beside **Use in…** (posting `action=move&to=private` to `/skills/bulk` through `/skills/confirm`, carrying any lock entry to global
  `.skill-lock.json`).
- Project checkouts under `project_roots` (`~/Projects`): project skills are linked into
  `.claude/skills` as relative symlinks listed in `.git/info/exclude`; hub-side per-agent
  switches (`skills_place::set_agents_with_local`, including CLI `mxtp skills toggle`, bulk on/off, and MCP `set_skill_agents`) apply
  `.claude/skills` symlinking and `.git/info/exclude` updates immediately on the hub
  machine, while skill folder moves (`skill_ops::move_skills`) and MCP `set_skill_placement`
  leave local `.claude/skills` linking to the next `mxtp run`.
- Refusals (session ended, dirty file, locked index) show their reason in place; the form
  posts once; nothing is left changed on disk.

## How to get to it (user POV)
- Skills → open a row (or the skill's page) → per-agent switches, **Use in…**, **Move to Global** (on project skills), and **Machines** (`details#machines`, or **Manage machines** from the drawer). Each change saves, commits `mixtape/placements.toml` (and repo moves when moving scopes), and ships automatically through background sync while Live (no per-save passkey tap).
- Terminal: `mxtp skills toggle <name> --agent <agent|all> --on|--off [--project P] [--public] [--json]`, `mxtp skills machines <name> [--off M|--on M|--auto M|--reset] [--project P] [--public] [--json]`, `mxtp skills scope <name> --global|--projects a,b [--public] [--json]` (sets/clears `only-projects` on Global skills; moving skill folders between Global and a project is web-UI-only via **Use in…** / **Move to Global**).

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`.agents/skills/verify/bin/control-mixtape launch --run-id place-check`) and `.agents/skills/verify/bin/control-mixtape doctor --run-id place-check` passed.

- **Toggle a skill switch optimistically.** Seed at least one hub agent marker dir so per-agent and row switches render (`mkdir -p target/verify/place-check/world/home/.claude target/verify/place-check/world/home/.codex`, waiting ~2.5 s for the store snapshot watcher), then run `.agents/skills/verify/bin/control-mixtape browser --run-id place-check goto /skills`, toggle a row's switch (`click --role switch --nth 0`), reload `/skills` (`goto /skills`), and confirm the new switch state persists and `git --run-id place-check knowledge -- log -1 --stat` shows `mixtape/placements.toml`.
- **Pair two machines & test T-106 per-machine controls.** Pair `laptop` and `mini` (`pair --run-id place-check laptop`, `pair --run-id place-check mini`), open `/skills/private/deploy?open=machines#machines`, click `--role switch --name "Use deploy on mini"`, confirm `mixtape/placements.toml` records `machines-off = ["mini"]`, run `mxtp --run-id place-check mini -- run`, and capture desktop/phone PNGs in Light & Dark (`horizontalOverflow: false`, `errors: []`).

## Journeys
`e2e/journeys/catalog/library.spec.mjs` (Claude Code, Codex and Pi set up on the hub; a
second project, notes):
- a per-agent switch turns a skill off and back on for that agent, one commit each
- turning every agent off toggles directly without another page
- on the Skills list, a row's switch toggles in place: no confirm page, one commit
- a per-agent switch in a Skills row's drawer toggles in place and keeps the row open
- Use in… only these projects records them; Globally takes it back
- Use in… one project only moves the skill's folder into that project

`e2e/journeys/catalog/skill-machines.spec.mjs`:
- Smart Hybrid `Machines` disclosure on skill detail pages (collapsed `All 3` on normal skills, auto-expanded on `requires`-skipped or overridden skills), reversible 1-click toggles (`Auto` ↔ `Off`, `Auto`-missing ↔ `On`), 1-click Reset, `/skills` calm row meta + drawer `Manage machines` link, zero-JS POST-Redirect-GET, and real `mxtp` enforcement + stale adopted-symlink pruning

`e2e/journeys/day-in-the-life/optimistic-ui.spec.mjs`:
- a closed row's drawer loads when opened by click and by keyboard, its switches work
- rapid toggles settle from the saves' own answers: no second read of `/skills`

`e2e/journeys/distribute/placements.spec.mjs`, `e2e/journeys/distribute/cli-parity.spec.mjs`, and `e2e/journeys/harnesses/harnesses.spec.mjs`:
- switches in placements.toml reach each agent's own setting; the owner's entries stay
- a switch flipped on the skill page reaches the machine's agent settings, and back (the
  whole path in the UI: switch off → sent → `mxtp run` → that agent no longer loads it;
  switch on → it loads it again, its other switch stays)
- a checkout of shop gets its project skill linked, kept out of git
- Cursor, Gemini CLI, Copilot CLI and Kiro get their files, keep hand edits and show their marks (`off = ["gemini", "copilot"]` switch files)
- the real harnesses: a skill switched off for Claude Code, Codex and Pi isn't loaded by
  them and still is by the others; the shop checkout lists `stock` for every agent

## Evidence
- Screenshots: Skills with a row open (switches), a skill page with a locked agent's ⓘ open, and `details#machines` expanded in Light & Dark.
- Commits: `mixtape/placements.toml` per switch ("Turn … off for … in Mixtape", `machines-off`/`machines-on`), touching
  only that file, the `[global.<skill>]` table (`off = ["codex"]`,
  `only-projects = ["notes"]`, `machines-off = ["mini"]`) gone again after turning back on or Globally/Reset, and
  Knowledge's remote at that commit (sent). This project only: a commit in Knowledge
  (folder gone) and one in shop (`.agents/skills/pdf-tools/SKILL.md`).
- Files on the machine: the harness folders, switch files, and pruned adopted symlinks checked per agent.

## Gaps
- Browser journeys drive the skill page's switches, `details#machines`, the list row's all-agents switch, a
  drawer's per-agent switch, Use in… (global skill), and `All off` (`perf/big-store.spec.mjs`). Not driven in a browser (covered in `crates/mixtape-web/tests/suite/placement.rs`, `crates/mixtape-web/src/views/tests/library.rs`, `crates/mixtape-web/src/admin_api.rs`, `crates/mixtape-client/src/project.rs`, and `crates/mixtape-client/src/cli/mod.rs`): locked switches (e.g. Grok on a project skill — OpenCode now has native home switch-off and locks only at project scope), Only these projects on a project's own skill, project-skill `project_claude_gap` unlinked/blocked UX, project-skill `machines-off` enforcement, `mxtp skills machines` / `mxtp skills scope` CLI/API, and an unreadable placements.toml. Built-in MCP `set_skill_placement` does not yet write `machines_off`/`machines_on`.

## Gotchas
- The solver usually needs no switch in the home folders (an off agent just gets no link);
  OpenCode, Gemini CLI, and Copilot CLI (alongside Claude Code, Codex, and Pi) have native switch files when a shared folder must hold the skill for another agent.
  The journey checks the outcome per agent (`sees`: a readable link and no switch) rather
  than which mechanism mxtp picked.
- Switch names are short: `"Claude uses pdf-tools"`, not `"Claude Code"`; machine switch names are `"Use <skill> on <machine>"`. In non-JS PRG mode, a per-agent drawer switch returns to `/skills?scope=global&open=private/deploy&turned=…` (raw `/`, not URL-encoded; row `agent=all` switches omit `open=`); in JS optimistic mode the page stays in place. A row's drawer also holds Use in…'s `<summary>`, so open the row with `:scope > summary`. Switches show only for agents whose home folder exists on the hub's machine (`agentsOnHub` in `e2e/lib/library.mjs`).
- `details#machines` is hidden when `0` machines are paired or when `1` machine is paired with no `requires` skip/override. Clicking a forced-ON (`MachineMode::On`) switch when `requires` is missing returns it to `auto` (not `off`). Stale adopted-symlink pruning requires `adopt = [...]` in `client.toml`.
- Adding OpenCode's `permission.skill` after the owner's last key puts a comma before
  their comment; the mxtp journey allows exactly that change to their lines.
- The all-agents switch on a list row sits outside the row's `<details>` (`form.row-switch`),
  so it works with the row closed.
