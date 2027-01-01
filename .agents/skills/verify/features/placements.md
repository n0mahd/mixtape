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
- `GET /skills/confirm`
- `POST /skills/bulk`
- `POST /api/ui/action` (`skill_agents`, `skill_machines`, `skill_use`, `skills_bulk_agents`)
- `POST /api/admin/skills/{home}/{name}/agents`
- `GET /api/admin/skills/{home}/{name}/machines`
- `POST /api/admin/skills/{home}/{name}/machines`
- `POST /api/admin/skills/{home}/{name}/scope`
- `POST /send/start`
- `POST /send/finish`
- `GET /api/release`

## Sub-features
- **Compact "Who gets it" clickable agent logo chips & per-agent switches (`internal/webviews/templates/skill_place.html`, `internal/ui/screens_catalog.go`):** one switch per skill on its collapsed row (all agents, `aria-label="Every agent uses <name>"`) and a compact `ul.toggles.agent-chips` strip inside the drawer and skill detail page (**All Agents** chip + clickable logo chips for present harnesses on Web Hub; Desktop/iOS emits all 12 chips: `All Agents` + all 11 agent harnesses regardless of hub install state, without Web Hub's project-skill locks). Every chip/switch toggles optimistically in place: one press is one commit (sent by background sync with no tap). On project skills, `buildSkillPlace` (`internal/web/skills_handlers.go`) locks the 6 `.agents/skills/` harnesses (`codex`, `antigravity`, `amp`, `cursor`, `copilot`, `kiro`) with an inline reason. Flat list sections (`not .Groups`) show `All on`/`All off` (note: flat-section `All off` omits `confirmed=1`, so `optimistic.js` follows `done.go` to `/skills/confirm`); GitHub packs (`From owner/repo`) place `Enable all (<ToggleableCount>)` / `Disable all (<ToggleableCount>)` (with `confirmed=1`) inside `details.more-menu`. `POST /skills/bulk` requires `confirmed=1` or redirects to `/skills/confirm` for `off`, `delete`, and `move`.
- Per-machine controls (`machines-off`, `machines-on`, T-106 Smart Hybrid): skill detail pages render `<div id="machines-slot"><details id="machines">` whenever ≥2 machines are paired or 1 machine has a `requires` skip/override (collapsed `All N` on normal skills; auto-expanded on exceptions or `?open=machines`). Each machine switch is a reversible 1-click optimistic toggle (`Auto` ↔ `Off`, or `Auto`-missing-`requires` ↔ `On` using `data-on-value`/`data-off-value`), with a 1-click `Reset to automatic` / `Use on all machines` button and zero-JS POST-Redirect-GET fallback. `/skills` shows calm `.row-meta` (`X of N machines`, `Off on all machines`, `Missing <tool>`, `Turned off`) only when not active on all machines, plus `.drawer-machines` and a **Manage machines** link (`/skills/{home}/{name}?open=machines#machines`).
- mxtp: an agent a skill is off for gets no link, or, when it reads a folder that must
  hold the skill for others, its own setting across **5 native switch-off harnesses** (`internal/harness/switches.go`): Claude Code `skillOverrides` (`~/.claude/settings.json` and repo `.claude/settings.local.json`), Codex `[[skills.config]] enabled = false` (home and project skills, keyed by path), OpenCode `permission.skill.<name> = "deny"` (comments kept), Pi `-skills/<name>/SKILL.md`, and Copilot CLI `disabledSkills` (`~/.copilot/settings.json`). The owner's entries stay. During `mxtp run`, `Desired.KeepWhatRunsHere` (`internal/client/desired.go`) enforces `MachineMode::{Off,On,Auto}` (recording `MissingRequires` even when forced `On`), `internal/client/plan.go` disables project skills with `MachineModeOff`, and `harness.PlanSkillLinksAdopting` prunes stale symlinks in unused skill folders pointing into Mixtape's store or `<adopt_root>/skills/...` for any excluded skill.
- A closed row on the Skills list carries only its summary, its row switch and a link to
  the skill's page; its drawer (provenance, risk ack, compact agent chips, Use in…, Move to Global, auto-update, `.drawer-machines` / **Manage machines**) loads when the row is
  opened by click, Enter or Space (`GET /skills/{home}/{name}/drawer`). `?open=<key>` still
  draws that row's drawer on the page, and without script the link reaches every switch.
- "Use in…": this project only / **One project only** (moves the folder), globally, only these projects
  (`only-projects`: a global skill linked into the listed projects' checkouts, not home; in Web Hub / `/api/ui/action`, `only` writes `OnlyProjects` under `pl.Global[name]` in `mixtape/placements.toml` without moving a project repo, while MCP `set_skill_placement` rejects `only_projects` on non-Global skills). On project skills,
  **Move to Global** appears beside **Use in…** (commits destination and removes source tree via `MoveSkillFolder`).
- Project checkouts under `project_roots` (`~/Projects`): `mxtp` uses `.agents/skills` as `projectOwnSkillsDir` and runs `harness.SolvePlacement(..., ReachProject, ...)` so harnesses that cannot read `.agents/skills` (such as Claude Code) receive relative symlinks in `.claude/skills` listed in `.git/info/exclude`.
- Refusals (session ended, dirty file, locked index) show their reason in place; the form
  posts once; nothing is left changed on disk.

## How to get to it (user POV)
- Skills → open a row (or the skill's page) → per-agent switches, **Use in…**, **Move to Global** (on project skills), and **Machines** (`details#machines`, or **Manage machines** from the drawer). Each change saves, commits `mixtape/placements.toml` (and repo moves when moving scopes), and ships automatically through background sync while Live (no per-save passkey tap).
- Terminal: `mxtp skills toggle`, `mxtp skills machines <name> [--off M|--on M|--auto M|--reset]`, `mxtp skills scope`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`.agents/skills/verify/bin/control-mixtape launch --run-id place-check`) and `.agents/skills/verify/bin/control-mixtape doctor --run-id place-check` passed.

- **Toggle a skill switch optimistically.** Run `.agents/skills/verify/bin/control-mixtape browser --run-id place-check goto /skills`, toggle a row's switch (`click --role switch --nth 0`), reload `/skills` (`goto /skills`), and confirm the new switch state persists and `git --run-id place-check knowledge -- log -1 --stat` shows `mixtape/placements.toml`.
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

`e2e/journeys/distribute/placements.spec.mjs` and `e2e/journeys/harnesses/harnesses.spec.mjs`:
- switches in placements.toml reach each agent's own setting; the owner's entries stay
- a switch flipped on the skill page reaches the machine's agent settings, and back (the
  whole path in the UI: switch off → sent → `mxtp run` → that agent no longer loads it;
  switch on → it loads it again, its other switch stays)
- a checkout of shop gets its project skill linked, kept out of git
- Cursor, Copilot CLI and Kiro get their files, keep hand edits and show their marks (`off = ["copilot"]` switch file)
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
  drawer's per-agent switch, Use in… (global skill), and `All off` (`perf/big-store.spec.mjs`). Not driven in a browser (HTTP/unit tests in `internal/web/skills_handlers_test.go`, `internal/ui/agent_chips_test.go`, and `internal/hubapi/admin_parity_test.go` / `write_ops_test.go`): locked switches, Only these projects on a project's own skill, project-skill `machines-off` enforcement, `mxtp skills machines` CLI/API, and an unreadable `placements.toml`. Built-in MCP `set_skill_placement` does not yet write `machines_off`/`machines_on`. Desktop `skill-machines` (`internal/ui/screens_catalog.go`) renders whenever `len(machines) > 0` with a boolean toggle rather than Web Hub's Smart Hybrid gating/missing-`requires` states.

## Gotchas
- The solver usually needs no switch in the home folders (an off agent just gets no link);
  OpenCode and Copilot CLI (alongside Claude Code, Codex, and Pi) have native switch files when a shared folder must hold the skill for another agent.
  The journey checks the outcome per agent (`sees`: a readable link and no switch) rather
  than which mechanism mxtp picked.
- Switch names are short: `"Claude uses pdf-tools"`, not `"Claude Code"`; machine switch names are `"Use <skill> on <machine>"`; the leading All Agents chip uses `aria-label="All agents for <name>"` in the list drawer vs `"Every agent uses <name>"` on detail/row. In non-JS PRG mode, `handleSkillAgents` (`back=list`) redirects to `/skills` via `finishSave` (appending `sent=`); in JS optimistic mode the page stays in place. A row's drawer also holds Use in…'s `<summary>`, so open the row with `:scope > summary`.
- **Fresh `control-mixtape` hub has no agent markers in `world/home/`:** Web Hub's **Who gets it** chip strip checks harnesses installed on the **hub machine itself** (`world/home/.claude`, `.codex`, etc.) rather than paired client machines (`world/machines/<name>/`). In a fresh `control-mixtape` world without `.claude`/`.codex` created inside `world/home/`, skill detail pages show `"No agent set up on this machine reads skill folders."` (`agentsOnHub` in `e2e/lib/library.mjs` creates those markers when needed).
- `details#machines` is hidden when `0` machines are paired or when `1` machine is paired with no `requires` skip/override. Clicking a forced-ON (`MachineMode::On`) switch when `requires` is missing returns it to `auto` (not `off`). Stale adopted-symlink pruning requires `adopt = [...]` in `client.toml`.
- Adding OpenCode's `permission.skill` after the owner's last key puts a comma before
  their comment; the mxtp journey allows exactly that change to their lines.
- The all-agents switch on a list row sits outside the row's `<details>` (`form.row-switch`),
  so it works with the row closed.
