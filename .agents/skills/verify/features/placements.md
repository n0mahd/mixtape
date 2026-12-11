# Placements (where skills go, per-agent switches, project checkouts)

`<knowledge>/mixtape/placements.toml` lists exceptions: agents a skill is off for and
`only-projects`; Send carries it and mxtp applies it, also in each project checkout
(documents/skills.md, decision 0027).

## Routes
- `GET /skills`
- `GET /skills/{home}/{name}`
- `GET /skills/{home}/{name}/drawer`
- `POST /skills/{home}/{name}/agents`
- `POST /skills/{home}/{name}/machines`
- `POST /skills/{home}/{name}/use`
- `POST /send/start`
- `POST /send/finish`
- `GET /api/release`

## Sub-features
- Per-agent switches: one switch per skill on its collapsed row (all agents) and one per
  agent in its drawer and on its page. Every switch toggles in place: one press is one
  commit (sent by background sync with no tap), back on the same list or page with the
  row left open; there is no "Turn X off?" page any more. An agent that reads the same folder as another and has no setting of its own shows a
  locked switch with the reason behind an ⓘ.
- mxtp: an agent a skill is off for gets no link, or, when it reads a folder that must
  hold the skill for others, its own setting: Claude Code `skillOverrides`, Codex
  `[[skills.config]] enabled = false` (home and project skills, keyed by path), OpenCode
  `permission.skill.<name> = "deny"` (comments kept), Pi `-skills/<name>/SKILL.md`. The
  owner's entries stay.
- A closed row on the Skills list carries only its summary, its row switch and a link to
  the skill's page; its drawer (agent switches, Use in…, auto-update) loads when the row is
  opened by click, Enter or Space (`GET /skills/{home}/{name}/drawer`). `?open=<key>` still
  draws that row's drawer on the page, and without script the link reaches every switch.
- "Use in…": this project only (moves the folder), globally, only these projects
  (`only-projects`: a global skill linked into the listed projects' checkouts, not home).
  A project skill limited to some projects is one change (both repos). On project skills,
  **Move to Global** appears beside **Use in…** (carrying any lock entry to global
  `.skill-lock.json`).
- Project checkouts under `project_roots` (`~/Projects`): project skills are linked into
  `.claude/skills` as relative symlinks listed in `.git/info/exclude`; hub-side saves and
  moves apply `.claude/skills` symlinking and `.git/info/exclude` updates immediately on
  the hub machine as well as via `mxtp` on paired machines.
- Refusals (session ended, dirty file, locked index) show their reason in place; the form
  posts once; nothing is left changed on disk.

## How to get to it (user POV)
Skills → open a row (or the skill's page) → the switches, **Use in…**, and **Move to Global**
(on project skills). Each change saves, commits `mixtape/placements.toml` (and repo moves
when moving scopes), and ships automatically through background sync while Live (no per-save
passkey tap).

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`control-mixtape launch --run-id place-check`) and `control-mixtape doctor --run-id place-check` passed.

- **Toggle a skill switch optimistically.** Run `control-mixtape browser --run-id place-check goto /skills`, toggle a row's switch (`control-mixtape browser --run-id place-check click --role switch --nth 0`), reload `/skills`, and confirm the new switch state persists and `control-mixtape git --run-id place-check knowledge -- log -1 --stat` shows `mixtape/placements.toml`.
- **Inspect lazy drawer and Use in…** Expand a skill row, verify `GET /skills/{home}/{name}/drawer` populates per-agent switches and **Use in…**, and capture desktop/phone PNG proof (`horizontalOverflow: false`, `errors: []`).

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

`e2e/journeys/distribute/placements.spec.mjs` and `e2e/journeys/harnesses/harnesses.spec.mjs`:
- switches in placements.toml reach each agent's own setting; the owner's entries stay
- a switch flipped on the skill page reaches the machine's agent settings, and back (the
  whole path in the UI: switch off → sent → `mxtp run` → that agent no longer loads it;
  switch on → it loads it again, its other switch stays)
- a checkout of shop gets its project skill linked, kept out of git
- the real harnesses: a skill switched off for Claude Code, Codex and Pi isn't loaded by
  them and still is by the others; the shop checkout lists `stock` for every agent

## Evidence
- Screenshots: Skills with a row open (switches), a skill page with a locked agent's ⓘ open.
- Commits: `mixtape/placements.toml` per switch ("Turn … off for … in Mixtape"), touching
  only that file, the `[global.<skill>]` table (`off = ["codex"]`,
  `only-projects = ["notes"]`) gone again after turning back on or Globally, and
  Knowledge's remote at that commit (sent). This project only: a commit in Knowledge
  (folder gone) and one in shop (`.agents/skills/pdf-tools/SKILL.md`).
- Files on the machine: the harness folders and switch files checked per agent.

## Gaps
- Browser journeys drive the skill page's switches, the list row's all-agents switch, a
  drawer's per-agent switch and Use in… (global skill). Not driven in a browser (HTTP
  tests in `crates/mixtape-web/tests/suite/placement.rs`): locked switches (needs OpenCode on the
  hub), Only these projects on a project's own skill, the section and group All on / All
  off, and an unreadable placements.toml.

## Gotchas
- The solver usually needs no switch in the home folders (an off agent just gets no link);
  only OpenCode, which reads Claude's and Codex's folders, needs its `permission.skill`.
  The journey checks the outcome per agent (`sees`: a readable link and no switch) rather
  than which mechanism mxtp picked.
- Switch names are short: "Claude uses pdf-tools", not "Claude Code". A switch on the
  list comes back to `/skills?scope=global&open=private%2Fdeploy&turned=…`: match `open=`
  URL-encoded. A row's drawer also holds Use in…'s `<summary>`, so open the row with
  `:scope > summary`. Switches show only for agents whose
  home folder exists on the hub's machine (`agentsOnHub` in `e2e/lib/library.mjs`).
- Adding OpenCode's `permission.skill` after the owner's last key puts a comma before
  their comment; the mxtp journey allows exactly that change to their lines.
- The all-agents switch on a list row sits outside the row's `<details>` (`form.row-switch`),
  so it works with the row closed.
