# Skill updates

Skills installed with `npx skills` (a `skills-lock.json` entry) are checked against their
GitHub source and updated in place (documents/skills.md).

## Routes
- `GET /skills/updates`
- `GET /updates` (alias to `GET /skills/updates`)
- `POST /skills/updates/check`
- `GET /skills/updates/all`
- `POST /skills/updates/all`
- `POST /skills/updates/auto`
- `GET /skills/{home}/{name}/update`
- `POST /skills/{home}/{name}/update`
- `GET /skills/add-github`
- `POST /skills/add-github/discover`
- `POST /skills/add-github/install`
- `POST /api/admin/skills/github`
- `GET /api/admin/skills/updates`
- `POST /api/admin/skills/updates/check`
- `POST /api/admin/skills/updates/apply`
- `GET /updates/status`
- `GET /updates/version`
- `POST /updates/check`
- `POST /updates/apply`
- `POST /updates/restart`

## Sub-features
- **Hub & `dist/` self-updater (`T-121a`)** (`GET /updates/status`, `GET /updates/version`, `POST /updates/check`, `POST /updates/apply`, `POST /updates/restart`): quiet background release check (15s startup delay + 6h cadence, skipped when `MIXTAPE_DISABLE_UPDATE_CHECK=1`, bumps `/ui/events` when a newer version is available), strict HTTPS allowlist (`api.github.com/repos/n0mahd/mixtape/releases...`, `github.com/n0mahd/mixtape/releases/...`, `objects.githubusercontent.com`, `release-assets.githubusercontent.com`), fail-closed `SHA256SUMS` + `--version` probe inside a `0700` staging directory, atomic `<state_dir>/dist/mxtp-*` staging + writable Hub binary swap (`versions/<sha16>` symlink or atomic sibling rename; read-only/Docker hubs still stage `dist/` cleanly), safe in-place `syscall.Exec` restart preserving PID under `Restart=on-failure`, and mandatory fresh-tap `CONFIRM_HUB_UPDATE` (`hub_update`) passkey grant (never callable via CLI or MCP tokens).
- **Unified bottom-left update button & popover (`T-121b`)** (`#rail-update`, `#rail-update-btn`, `#rail-update-pop` in `base.html`/`mixtape.js`/`mixtape.css`, plus Hub version & check/update controls in `/settings#updates`): 100% hidden when up to date; surfaces calm `[↑] Update` / `[↑] Updating…` / `[↻] Restart to update` / `[↻] Restarting…` in the bottom-left rail footer across expanded rail, collapsed icon-only rail (`html[data-rail-collapsed="true"]`), and phone drawer; opens an anchored popover covering Desktop, Hub (writable self-update or read-only `Stage updates`), and staged machine builds (`Send to machines` POSTing to `/send/review`) with zero GitHub/release/SHA-256 jargon and automatic post-restart reload via `GET /updates/version`.
- **Check for updates**: one check at a time over every source; a page after a check asks
  GitHub nothing.
- Per skill: unedited skills update; edited ones merge; a clash is shown and nothing is
  written. The lock entry moves to the new folder hash; an execute-bit change counts.
- **Update all** (`/skills/updates/all`): batch preview classifying every updatable skill
  as Clean, Merged, Conflict (enabled & unticked by default, with explicit opt-in overwrite controls:
  **Select all** / **Select none** when applicable + conflicts exist, **Select conflicts** / **Deselect conflicts**, live `N selected` counter, dynamic submit labels `Update & overwrite N conflict(s)` / `Overwrite N conflict(s)`, **Overwrite all conflicts (N)**, plus CLI parity
  via `mxtp skills updates apply --overwrite-conflicts`), Flagged (disabled — content scanner flag or added/changed executable `100755` script on the web check; CLI/admin check also flags oversized `>1 MiB` `not_scanned` and auto-starting files like `hooks/hooks.json`/`.mcp.json`; `Flagged` always beats `Conflict`) or Error (disabled);
  applies selected skills in one atomic commit per affected repo with stale-folder checks
  under the git lock.
- **Auto-update & held review items** (`POST /skills/updates/auto`): settings live in
  `mixtape/placements.toml` (`[updates] auto-update-all` and per-skill `auto-update`),
  surfaced on each tracked skill's drawer, Settings, and `/skills/updates` (note: see Gaps for a known per-skill form-field mismatch on `/skills/updates`). Held updates persisted in `<state>/auto-review.json` surface on Home's **To review** (filtered on render for still-existing skills).
- **Signed-out `/skills/updates` `next=` encoding**: signed-out links use single URL query encoding (`/signin?next=%2fskills%2f...`, zero `%252F` double-encoding).
- **Add from GitHub** (`/skills/add-github`): parses `owner/repo`, `https://github.com/owner/repo`, subfolder URLs (`/tree/<ref>/<folder>`), and direct `SKILL.md` links (`/blob/<ref>/<folder>/SKILL.md`), preserving any subfolder when **Branch or tag** is filled in. Discovers skills via `fetchGitHubTree` and REST `/git/blobs/{sha}` (admin CLI & MCP paths also enforce symlink `120000` / submodule `160000` refusal), runs the content scanner before adding, offers **Select all** / **Select none** + live `N selected` counter + `#add-github-filter` (when >5 discovered skills) + per-row **Open on GitHub** / **Copy URL** in Step 2 (skipping disabled "Already in Mixtape" rows; flagged skills start unticked), and installs into Global or a registered project in one atomic commit with v1.7.0 lock records.
- Project locks are written in the same project commit (single-skill update); the hub's global `.skill-lock.json`
  is updated atomically on disk after commit (creating parent `0700` dir, refusing symlinks on write)
  so updated or kept-mine global skills advance to the new tree hash and show
  `"Current, with your edits"` on subsequent checks rather than re-offering v1.
- Redirects stay on the API's origin (`githubCheckRedirect` in `internal/hubapi/state.go`). A passkey session is required to preview or apply updates (`handleSkillUpdatePreview` checks `requireOwnerPage` first and redirects unauthenticated requests to `/signin?next=...`).

- Update all's rows each have a tick (Clean and Merged ticked by default; Conflict unticked
  by default unless opted in with **Select conflicts** / individual tick / **Overwrite all conflicts**);
  an unticked row still posts its pins without `s{i}` and is skipped. Flagged and Error rows
  are disabled, with a pill and a **Review** link to the skill's own page.
- Home's To review lists each update the auto-update loop held ("Skill update X waits for
  you", the reason, **Review** to its update page).

## How to get to it (user POV)
- Left side banner → **Skills** → **Updates** (`/skills/updates`) → **Check for updates** → a skill with an update → **Preview** → **Update** (or **Update all (N)**).
- Left side banner → **Skills** → **Add from GitHub** (`/skills/add-github`) → paste `owner/repo`, a `/tree/<ref>/<folder>` URL, or a `/blob/<ref>/<folder>/SKILL.md` URL → **Discover skills** → **Select all** / **Select none** or tick rows → **Add selected**.
- Terminal: `mxtp skills add <owner/repo-or-url>`, `mxtp skills updates check`, `mxtp skills updates apply [<name> | --all] [--overwrite-conflicts]`.
- Built-in MCP: `add_skill_from_github`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`control-mixtape launch --run-id updates-check`) and `control-mixtape doctor --run-id updates-check` passed.

- **Open Add from GitHub and verify invalid URL rejection.** Run `control-mixtape browser --run-id updates-check goto /skills/add-github`, `control-mixtape browser --run-id updates-check fill --label "Repository" --value "https://gitlab.com/acme/extras"`, and `control-mixtape browser --run-id updates-check click --role button --name "Discover skills" --exact --wait-nav`. An alert reading `Only https://github.com/owner/repo URLs (or owner/repo) are supported.` appears without making any network request (then run `browser errors --clear` to clear the expected `400` console error).
- **Verify signed-out `/skills/updates` `next=` encoding.** Without a session cookie in Tailscale mode, inspect `/skills/updates` links and confirm single-encoded `next=%2fskills%2f...` (zero `%252F`).
- **Inspect Updates page.** Run `control-mixtape browser --run-id updates-check goto /skills/updates`, `control-mixtape browser --run-id updates-check snapshot --aria --path updates/list.aria.txt`, and `control-mixtape browser --run-id updates-check screenshot --path updates/list-desktop.png --viewport desktop`.
- **Full GitHub stand-in verification.** Run `cd e2e && npx playwright test journeys/catalog/updates.spec.mjs journeys/day-in-the-life/updates-fringe-cases.spec.mjs` to exercise Check for updates, Update all, conflict opt-in overwrite, clashes, Select all/none, and stale-pin refusal against the sandboxed fake GitHub server (`e2e/lib/github.mjs`).

## Journeys
Driven by HTTP tests through the router against a stand-in GitHub API with real git
(`internal/web/skill_updates_handlers_test.go`, `internal/web/home_handlers_test.go`).

`e2e/journeys/catalog/updates.spec.mjs` drives the real hub binary against the stand-in in
`e2e/lib/github.mjs` (the hub's `HTTPS_PROXY` points at it; it answers only
`api.github.com`, with a throwaway CA in `SSL_CERT_FILE`, from a git repo in the world;
`acme/skills` has tone, layout and charts at v1 and v2):
- nothing is asked until Check for updates; a check lists the source once
- the preview shows each change and writes nothing; Update takes the new version
- an update to a skill the owner edited merges both edits
- a project skill's update commits the folder and its skills-lock.json to the project

## Evidence
Commits in the owning repo, the lock file at `HEAD`, and the stand-in's request log. In
the browser journeys: no request before the check, one tree listing per check, no
refused proxy target, `check.sh` still 100755, Knowledge's remote at the update, the
global `.skill-lock.json` updated atomically on disk, and shop's `computedHash` matching.

`e2e/journeys/distribute/background-sync.spec.mjs`:
- Auto-update: the default switch in Settings' Background sync commits
  `auto-update-all = true`; tone's drawer on Skills shows "On · follows the default", turns
  off as its own setting ("Off (override)") and goes back with **Use the default**
- Update all after a check: tone ticked with a Clean pill and background-sync footer (`"Background sync sends these updates to your machines on its own."`); Update
  selected commits "Update tone from acme/skills" (axe clean, no sideways scroll)
- Add from GitHub: Find, then Choose: tone "Already in Mixtape" and disabled, brief ticked
  and Clean, runner Flagged with its 0755 script and unticked, three `pin` inputs; Add
  selected commits only brief

`e2e/journeys/day-in-the-life/updates-fringe-cases.spec.mjs` (acme/skills with seven
tracked skills: three clean, one merged, two clashing on the owner's edited line, one
gaining a 0755 script; acme/extras for Add from GitHub):
- a check sorts the day's updates (clean, "you edited it")
- Update all: `"4 ready to apply · 2 with conflicts (opt-in) · 1 flagged for review (skipped)."` — conflict rows enabled & unticked by default (with **Select conflicts**, selective overwrite, and 1-click **Overwrite all conflicts (N)**); flagged rows disabled with **Review** links; the first
  applicable row unticked; one commit holding exactly the other three; their lock
  records at the new tree, every skipped skill's file and record untouched
- a preview whose skill is changed and committed by hand before **Update** is refused in
  place ("changed since the preview … nothing changed"): no commit, the hand edit kept, a
  clean tree, the lock untouched
- a clash shows both sides (`-alpha (mine)` / `+alpha (theirs)`, one line each) with
  neither choice made; **Keep my edits** commits nothing, keeps the file and records the
  new tree in the lock, and the next check says "Current, with your edits"
- **Use the new version** commits "Update clash-b from acme/skills" with upstream's text
- Add from GitHub refuses `https://gitlab.com/…` before asking anything; a skill changed
  upstream after discovery is refused ("'checklist' changed on GitHub since you looked;
  discover again …") with no commit, no folder and the lock untouched; discovering again
  adds the new version

## Gaps
- Not driven in a browser (HTTP tests only): a file removed upstream, an edited project
  skill, rate limits and unknown repos.
- Known product/Go parity gaps (observed during audit; do not paper over):
  - `updates.html` posts `scope` and `name` as separate form fields, while `handleSkillUpdatesAuto` splits `scope` on `"/"` and ignores `name` (making per-skill auto-update toggles on `/skills/updates` a no-op; the skill drawer works because it packs `home/name`).
  - The 6h background skill auto-update loop (`CommitAutoUpdate`) and T-111 404-before-signin check on `GET /skills/{home}/{name}/update` are not yet wired in the Go hub.
  - `handleSkillUpdatesAllApply` updates only global `.skill-lock.json` (single-skill update writes project `skills-lock.json`).

## Gotchas
- Keep-my-edits / merged global skills advance their tree hash in `.skill-lock.json` on
  disk so subsequent checks report `"Current, with your edits"` instead of looping on the
  same upstream commit; if the global lock file is missing or symlinked, updates refuse or
  leave it unchanged rather than following a symlink.
