# Skills

## Routes
- `GET /{$}`
- `GET /skills`
- `GET /skills/new`
- `POST /skills/new`
- `GET /skills/add-github`
- `POST /skills/add-github/discover`
- `POST /skills/add-github/install`
- `GET /skills/confirm`
- `POST /skills/bulk`
- `GET /skills/tidy`
- `POST /skills/tidy`
- `GET /tidy` (alias for `/skills/tidy`)
- `POST /tidy` (alias for `/skills/tidy`)
- `GET /skills/updates`
- `POST /skills/updates/check`
- `GET /skills/updates/all`
- `POST /skills/updates/all`
- `POST /skills/updates/auto`
- `GET /updates`
- `GET /skills/{home}/{name}`
- `GET /skills/{home}/{name}/drawer`
- `GET /skills/{home}/{name}/edit`
- `POST /skills/{home}/{name}/edit`
- `POST /skills/{home}/{name}/duplicate`
- `POST /skills/{home}/{name}/agents`
- `POST /skills/{home}/{name}/machines`
- `POST /skills/{home}/{name}/use`
- `GET /skills/{home}/{name}/update`
- `POST /skills/{home}/{name}/update`
- `GET /skills/{home}/{name}/files/{path...}`
- `GET /skills/{home}/{name}/edit/{path...}`
- `POST /skills/{home}/{name}/edit/{path...}`
- `GET /skills/{home}/{name}/add`
- `GET /skills/{home}/{name}/rename/{path...}`
- `GET /skills/{home}/{name}/delete/{path...}`
- `POST /skills/{home}/{name}/files`
- `GET /import`
- `POST /import/skill`
- `POST /import/skill/theirs`
- `POST /import/skills`
- `POST /import/keep`
- `GET /import/compare`
- `GET /import/compare-copies`
- `GET /proposals`
- `GET /from-machines` (alias for `/proposals`)
- `POST /proposals/{id}/approve`
- `POST /proposals/{id}/decline`
- `POST /flags/dismiss`
- `POST /flags/restore`
- `POST /preview/markdown`
- `POST /send/start`
- `POST /send/finish`
- `GET /static/{path...}`
- `GET /api/admin/skills`
- `POST /api/admin/skills/github`
- `GET /api/admin/skills/outside`
- `POST /api/admin/skills/import`
- `GET /api/admin/skills/updates`
- `POST /api/admin/skills/updates/check`
- `POST /api/admin/skills/updates/apply`
- `GET /api/admin/skills/{home}/{name}`
- `PUT /api/admin/skills/{home}/{name}`
- `DELETE /api/admin/skills/{home}/{name}`
- `POST /api/admin/skills/{home}/{name}/agents`
- `GET /api/admin/skills/{home}/{name}/machines`
- `POST /api/admin/skills/{home}/{name}/machines`
- `POST /api/admin/skills/{home}/{name}/scope`

## Sub-features
- **List & GitHub provenance grouping (`#global`, `#github`):** Global skills split into **Your skills** (`#global`, personal skills without a GitHub source) and **Imported from GitHub** (`#github`, grouping *every* GitHub-sourced skill—including 1-skill repos—into `From owner/repo` packs). Large clean packs (`>= 6` skills, no filter query, `0` pending updates, `0` flags) auto-collapse at rest (`data-default-folded="true" data-folded="true"`). Quiet pack headers show a GitHub icon, `<enabled> / <total> on`, `N update(s)` warn badge only when pending, and `AutoLabel` only when off (`"Auto-update off"`) or mixed (`"<k>/<n> auto"`), never a noisy green auto-update pill. Grouped rows suppress redundant repo-name `ToolTag` badges and emit exception-only `UpdateBadge` (`Update`, `Auto`, `Manual`). Pack actions (`Enable all (<ToggleableCount>)`, `Disable all (<ToggleableCount>)` — excluding `public` skills — `Check for updates`, `Remove group…`) sit inside `<details class="more-menu" data-more-menu>`; flat sections (`not .Groups`) show section-level `All on` / `All off`.
- **Pending proposals, tool skills & outside skills:** **Pending skill proposals** (`#skill-proposals`, staged `catalog.ProposalSkill` items from paired machines with passkey-confirmed Approve, Decline, and Review), collapsible **Agent & tool skills** (`#built-in`, tool/vendor-bundled skills on Web Hub; `internal/ui/screens_catalog.go` renders harness `SkillDirs` `SkillBuiltIn` entries on Desktop) with calm `tool_tag` badges plus passkey-confirmed **Copy into Mixtape** (`POST /import/skill` `allow_tool=1`) and **Leave it outside**, and **Outside Mixtape** (`#outside`) for both hub-local and paired remote-machine outside skills with machine pills, status badges (`Ready to import`, `Differs` with **Review proposal**, `Waiting to upload`, `Blocked`, calm neutral `Installed by <tool>`), collapsible CLI disclosures (`mxtp skills propose <name> [--allow-tool]`), 1-click passkey-confirmed **Import** / **Copy into Mixtape**, **Import all** (atomic commit excluding tool-managed, flagged, secret, and script-bearing remote proposals), machine-qualified **Leave it outside** (`skill:<machine>:<path>`), and **Sign in to import** when signed out.
- **Lazy row drawer (`GET /skills/{home}/{name}/drawer`) & compact agent logo chips:** collapsed rows show only summary + row switch + detail link (no `.row-desc`); expanding loads description, risk ack, compact clickable agent logo chips (`ul.toggles.agent-chips`, `All Agents` + present harnesses), **Use in…**, **Auto-update** switch (tracked skills), provenance (`Tool`/`Source`/`Author`/`Homepage`), `.drawer-machines` (**Manage machines**), file path/count, **Open on GitHub** / **Copy URL**, **Read the skill**, and **Delete…**.
- **Bulk select & modal remove:** Select bar (`#bulk`) posts to `/skills/bulk` with **Remove selected** (`data-confirm-bulk-delete`) and pack **Remove group…** (`data-confirm-modal`); with JS active, both open `openConfirmModal(...)` and post `confirmed=1` directly (falling back to `/skills/confirm` without JS).
- Filter box (`data-live`, matches name, description, and `tool_tag` / provenance fields;
  "No skill here matches.").
- **Showing** scope picker: `All`, Global, or a project; a project adds "This project"
  first and nav links carry `?scope=`. Unknown project names fall back to Global.
- Machine picker: when only the hub is selectable, it renders as muted context (`on <hub>`) instead of a dropdown with disabled options; a `<select>` appears only when switchable alternatives exist.
- Editor preview: markdown editors (`edit.html`, new instruction creation) offer a JS-only **Edit / Preview** tab backed by `POST /preview/markdown` (authenticated, CSRF-checked, Bluemonday-sanitised HTML, strips YAML frontmatter, resolves `[[wiki]]` links); without JS the form submits normally.
- Skill page: description, rendered body, "Lives in" (`Global, private` / `Global, public` / `The <project> repo`), provenance facts (`Source`, `Author`, `Homepage`) & **Open on GitHub** / **Copy URL**, file path, extra files, compact `.agent-chips` agents picker, Smart Hybrid **Machines** disclosure (`details#machines`), **Duplicate skill** (`POST /skills/{home}/{name}/duplicate`), and **Copy raw markdown**. Missing skills return `404` (styled Tactile Studio `not_found.html` `"Not in the mixtape."` + **Back to Home** for browser HTML requests; plain-text `"Not in the mixtape.\n"` for non-HTML callers).
- Per-skill **Move to Global** in `skill_place.html` moves a project skill folder to Global (`MoveSkillFolder` copies files and removes the source folder; it does not currently carry `.skill-lock.json` / `skills-lock.json` records, and project sections populate flat `Rows` rather than `From <source>` groups).
- Edit and Save (passkey session): one commit of exactly that file, `Edit skill <name> in
  Mixtape`, in the repo that owns it. Knowledge saves also send via background sync (or a
  passkey tap when sync is paused). Public saves are never pushed. Project saves commit to
  `main` and push only if the setting is on.
- Save refusals: the file has uncommitted hand edits; the file changed since the editor
  opened (text kept in the editor); saving identical text commits nothing.
- Markdown sanitising: `<script>`, `on*=` handlers and `javascript:` links render inert.
- Content scanner (decision "Content scanner flags risky text without blocking"): a flagged skill (its `SKILL.md` or
  another text file in its folder) shows the red `!` and a few words on its row (before
  Conflict and placement flags), its lines (place, label, reason; never a secret) first in
  the drawer, and counts in **Needs attention**; the skill page has the same flag at the
  top of the margin, its lines behind an expand, plus owner-only SHA-256-pinned
  **Dismiss** / **Restore** controls (`POST /flags/dismiss`, `POST /flags/restore` in
  `security.md`) that suppress false positives until any file in the skill changes. Clean
  skills show nothing.
- Library (decision 0027): **New skill** (name, one-line description, Global or this
  project; a taken or invalid name is refused in place), **Delete…** with a confirmation,
  **Select** with a bulk bar (turn on or off for one or every agent, move to Global or a
  project, delete), each one change through `/skills/confirm`; groups "From owner/repo"
  for skills installed with `npx skills`; a **Conflict** mark for same-named skills with
  different text; **Needs attention** with a reason per skill; a skill no machine will
  install (a link out of its own folder) is flagged "Machines skip it" (a project's skill
  "Not linked for every agent") with mxtp's reason.
- File viewer: the skill page lists its files; a text file opens read only (bounded,
  escaped); only files the catalog listed open, so `..`, links and made-up paths are 404.
- Skill files (signed in): **Edit** any other text file (the pencil beside its
  title); saving follows the SKILL.md rules (one commit `Edit <skill>/<path> in
  Mixtape`, dirty and changed-since-opened refusals, the same text commits nothing) and keeps
  the execute bit. **Add a file…** (skill page) and **Rename…** ask for a path, then
  confirm; **Delete…** confirms. Each is one commit. Refused: `..`, absolute paths, hidden
  names (`.git`), a path through or onto a link, NUL or invalid UTF-8, over 256 KiB,
  renaming onto a file, renaming or deleting SKILL.md. New files aren't executable; a
  renamed one stays so, and the "has scripts" note follows execute bits. In a store skill
  whose SKILL.md declares hooks, the confirmation says the change shows on the check before
  sending, and it does.

- **Optional `requires` & per-machine controls (`T-106`, decision 0121)**: `SKILL.md` YAML frontmatter accepts `requires: [ardia]` or `requires: ardia`. Each machine checks every entry on `PATH` (plus `~/.local/bin`, `/opt/homebrew/bin`, `/usr/local/bin`) or as an absolute/`~/` path; missing binaries skip the skill cleanly as a non-fault `SkillSkipped` report. On `/skills`, calm `.row-meta` summarizes machine state (`"<k> of <n> machines"`, `"Off on all machines"`, `"Missing <tool>"`, or `"Turned off"`, omitted when all machines receive it) and `.drawer-machines` links **Manage machines** to `/skills/{home}/{name}?open=machines#machines`. On `/skills/{home}/{name}`, a Smart Hybrid `details#machines` disclosure (`POST /skills/{home}/{name}/machines`) stays hidden for 0 paired or 1 normal machine, collapses (`Machines · All N`) for 2+ normal machines, and auto-expands whenever `hasOverrides || activeCount < n` (including `n == 1` with an exception or `?open=machines`), offering reversible 1-click toggles (`Auto` ↔ `Off`, `Auto`-missing ↔ `On`), 1-click `Use on all machines` / `Reset to automatic`, suppression of bogus local missing-agent flags/marks/`machine_differs` when the hub itself does not receive the skill, and client pruning of stale adopted symlinks.
- Toolbar (signed in): **Updates** (`/skills/updates`) and **Add from GitHub** (keeps `?scope=<project>`). A tracked skill's drawer has its Auto-update switch (see `updates.md`).

## How to get to it (user POV)
- Left side banner → **Skills** (or the red-striped Skills tile on Home).
- Expand a skill row → **Read the skill** → pencil (**Edit <name>**) → edit → **Save**, or **Manage machines** (`#machines`).
- Toolbar → **New skill** (`/skills/new`), **Select** (bulk bar), **Updates** (`/skills/updates`), or **Add from GitHub** (`/skills/add-github`).
- Terminal: `mxtp skills list|show|add|edit|toggle|machines|scope|outside|import|propose|updates|remove`.
- Built-in MCP: `list_skills` (including `machines_off`/`machines_on`), `read_skill`, `upsert_skill`, `delete_skill`, `set_skill_placement`, `set_skill_agents`, `add_skill_from_github`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`control-mixtape launch --run-id skills-check`) and `control-mixtape doctor --run-id skills-check` passed.

- **Open Skills and create a skill.** Run `control-mixtape browser --run-id skills-check goto /skills`, `control-mixtape browser --run-id skills-check click --role link --name "New skill"`, `control-mixtape browser --run-id skills-check fill --label "Name" --value "smoke-skill"`, `control-mixtape browser --run-id skills-check fill --label "One-line description" --value "Verify Mixtape end to end."`, and `control-mixtape browser --run-id skills-check click --role button --name "Create" --exact --wait-nav`. The browser lands on `/skills/private/smoke-skill`.
- **Confirm persistence from a second view.** Run `control-mixtape browser --run-id skills-check goto /skills` and `control-mixtape browser --run-id skills-check snapshot --aria --path skills/list.aria.txt`. `smoke-skill` appears under Global skills.
- **Confirm git & client sync side effects.** Run `control-mixtape git --run-id skills-check knowledge -- log -1 --stat` (shows `skills/smoke-skill/SKILL.md`), then `control-mixtape pair --run-id skills-check laptop` and `control-mixtape mxtp --run-id skills-check laptop -- status`. The paired machine applies the update and links `~/.agents/skills/smoke-skill`.
- **Capture visual proof.** Run `control-mixtape browser --run-id skills-check screenshot --path skills/list-desktop.png --viewport desktop` and `--path skills/list-phone.png --viewport phone` (`horizontalOverflow: false`, `errors: []`).

## Journeys
`e2e/journeys/catalog/skills.spec.mjs`:
- the list shows every global skill, and the filter narrows it
- Showing picks a project's skills; non-switchable machine renders as muted context
- each kind of skill has its own page
- saving a private skill commits it to Knowledge and sends it
- saving a public skill commits to the Skills repo and never pushes it
- saving a project skill commits to the project's main
- saving the same text commits nothing
- a save refuses a file with uncommitted hand edits
- a save refuses a file that changed since the editor opened
- markdown in a skill renders inert: no script, handler or javascript: link

`e2e/journeys/catalog/library.spec.mjs` (Claude Code and Codex on the hub; four
throwaway private skills):
- New skill: the browser refuses a bad name, the hub refuses a taken one
- New skill in Global commits it to Knowledge and sends it
- New skill in a project commits it to the project's .agents/skills
- the file viewer shows a skill's files read only; paths outside the folder are 404
- a skill's other files can be added, edited, renamed and deleted, one commit each (the
  script stays executable; a path out of the skill and deleting SKILL.md are refused;
  raw `../` paths on the editor and confirmations never reach outside the folder)
- Delete… asks first, then removes the folder in one commit
- Select: turning several skills off for an agent asks first, then one commit
- Select: moving skills into a project asks first; the project commits first
- Select: deleting skills asks first and removes them in one commit
- Select with nothing chosen is refused in place
- Duplicate skill copies its folder in one commit and Copy raw markdown is present
- per-agent, every-agent, list-row and drawer switches toggle optimistically in one commit each
- Use in… scopes to chosen projects, returns globally, or moves folder into one project

`e2e/journeys/catalog/skill-machines.spec.mjs`:
- T-106 Smart Hybrid `Machines` disclosure, optimistic autosave, zero-JS PRG, real `mxtp` enforcement, and stale adopted-symlink pruning

`e2e/journeys/catalog/skills-outside-import.spec.mjs`:
- T-108e zero-secret remote outside skill discovery, signed-out `#skill-proposals` / `#outside` / `Installed by Omarchy` / `Blocked` / `Sign in to import`, machine-qualified `Leave it outside`, passkey-confirmed `Import` & local/remote tool `Copy into Mixtape`, and `Import all`

## Evidence
Screenshots per state in `results/<test>/NN-*.png`. Side effects asserted with git: the
commit subject and that it touches exactly one file, the new text at `HEAD`, Knowledge's
bare remote at the new commit after send, the Skills and shop remotes untouched, an
unrelated hand edit in Knowledge left uncommitted, and no commit after a refusal.
Library: the created `SKILL.md` at HEAD, shop clean after a project create, folders gone
after a delete, `mixtape/placements.toml` tables after bulk off and on, one commit in shop
and one in Knowledge after a move (shop's no later), Knowledge's remote after each sent
change, and raw-path GETs of `../`, `..%2f`, `%2e%2e/` and `scripts/../../` all 404
without the file's text.

## Gaps
- Library browser journeys cover new, delete, confirm, bulk (off/on, move, delete) and
  the file viewer. Not driven in a browser (HTTP tests in
  `internal/web/skills_handlers_test.go` only): moves Project → Global or to the public repo,
  the Conflict mark, groups other than
  From owner/repo (`updates.md`), and Copy path. Needs attention is driven only for a
  skill machines skip (`security/paths.spec.mjs`). Switches and "Use in…" are in
  `placements.md`; Import and Tidy up in `import.md`; Check for updates in
  `updates.md`.
- Go unit/contract tests (`internal/ui/skills_ux_test.go`, `internal/ui/agent_chips_test.go`, `internal/web/skills_handlers_test.go`) cover GitHub provenance grouping, quiet pack cues, auto-collapse (`>=6`), `More` menu actions, `Remove group…`, and compact agent logo chips; Playwright browser journeys do not yet drive those flows end to end.
- Saving on a project repo that isn't on `main` (refused) is covered by unit tests only.

## Gotchas
- One world per worker, shared by every spec file on it: assert membership, not totals
  that other files may change, and undo hand edits (`git checkout`).
- The hub uses a sliced 3 s stale-while-revalidate snapshot cache plus an adaptive filesystem watcher (`SnapshotWatchInterval = 2s` / `SnapshotWatchIdleInterval = 30s` in `internal/hubapi/snapshot.go`); after an out-of-band hand edit on disk, poll (`expect.poll(...)`) rather than asserting immediately. The editor itself reads the file fresh.
- A refused save answers 409, which Chrome logs as a console error: use
  `allowConsole(owner, /409/)`. With the page script it answers JSON `{error}` and the
  reason shows in place (posted once); a plain form post gets the HTML page.
- The bulk bar's buttons are named `action`, which shadows `form.action`; the page script
  posts to `getAttribute("action")`.
- Skill pages have two `<h1>`s (masthead and the body's `# name`): use `header.masthead h1`.
- A change that comes back to the same address (bulk on from `/skills?select=1`) can't be
  awaited with `waitForURL`; `press()` in `e2e/lib/library.mjs` waits for the next
  navigation.
- The file viewer's traversal check sends raw paths through the proxy: the browser and
  Playwright's request fold `../` and `%2e%2e` away first.
