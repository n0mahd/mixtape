# Skill updates

Skills installed with `npx skills` (a `skills-lock.json` entry) are checked against their
GitHub source and updated in place (documents/skills.md).

## Routes
- `GET /skills/updates`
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
- `POST /api/admin/skills/updates/check`
- `POST /api/admin/skills/updates/apply`

## Sub-features
- **Check for updates**: checks up to 20 tracked repos per run (`MAX_REPOS = 20`, 4 concurrent, oldest/unchecked first; remaining repos wait for the next check); cached listings mean subsequent page loads ask GitHub nothing.
- Per skill: unedited skills update; edited global skills (v3 `.skill-lock.json` `skillFolderHash`) 3-way merge (`diffy::merge`), while edited project skills (v1 `skills-lock.json` SHA-256 `computedHash` only) or clashing lines require per-file **Keep my edits** / **Use the new version** and write nothing on preview. The lock entry advances to the new folder/content hash; an execute-bit change counts.
- **Update all** (`/skills/updates/all`): batch preview classifying every updatable skill
  as Clean, Merged, Conflict (enabled & unticked by default, with explicit opt-in overwrite controls:
  **Select all** / **Select none** when applicable + conflicts exist, **Select conflicts** / **Deselect conflicts**, live `N selected` counter, default submit labels **Update selected** / **Overwrite selected** plus dynamic labels `Update & overwrite N conflict(s)` / `Overwrite N conflict(s)`, **Overwrite all conflicts (N)**, plus CLI parity
  via `mxtp skills updates apply --overwrite-conflicts`), Flagged (disabled — content scanner flag, oversized `>1 MiB` `not_scanned`, added/changed executable `0755` script, or auto-starting file such as `hooks/hooks.json`/`.mcp.json`; `Flagged` always beats `Conflict`) or Error (disabled);
  applies selected skills in one atomic commit per affected repo with stale-folder checks
  under the git lock.
- **Auto-update & held review-item pruning (T-111)** (`POST /skills/updates/auto` + 6h hub background loop): settings live in
  `mixtape/placements.toml` (`[updates] auto-update-all` and per-skill `auto-update`),
  surfaced as the top **Auto-update** global switch (`aria-label="Auto-update all tracked skills"`) and per-row **Auto** (`aria-label="Auto-update <name>"`) switches on `/skills/updates` as well as each
  tracked skill's drawer and Settings (**Auto-update tracked skills**, when sync is configured). Strictly commits only unedited, clean, unflagged,
  non-executable, non-auto-starting updates with trailer `Mixtape-Change: auto-update`; edited, clashing,
  flagged or executable updates persist in `<state>/auto-review.json` across restarts and surface in Home's **To review**. Stale held entries (deleted, moved, or unlocked skills) are proactively cleared on skill delete/move (`skill_ops.rs`), filtered and pruned on Home render (`Updates::review_items_for`), and pruned on every auto-update tick (`Updates::prune_review_items`), removing `auto-review.json` when empty.
- **Add from GitHub** (`/skills/add-github`): parses `owner/repo`, `https://github.com/owner/repo`, subfolder URLs (`/tree/<ref>/<folder>`), and direct `SKILL.md` links (`/blob/<ref>/<folder>/SKILL.md`), preserving any subfolder when **Branch or tag** is filled in and falling back cleanly for slash-containing branch names (`release/v1`). Discovers skills via `GitHub::list_tree`, fetches public file blobs from `raw.githubusercontent.com` verified against each file's exact `git_blob_sha` (with REST blob API fallback so large repos use 1 REST API request), refuses symlinks, submodules, unsafe slugs, oversized folders, and auto-starting files (`hooks/hooks.json`, `.mcp.json`) in `#refused`, runs the content scanner before adding, offers **Select all** / **Select none** + live `N selected` counter + `#add-github-filter` (when >5 discovered skills) + per-row **Open on GitHub** / **Copy URL** in Step 2 (skipping disabled "Already in Mixtape" rows; flagged skills start unticked), and installs into Global or a registered project in one atomic commit with v1.7.0 lock records.
- Project locks are written in the same project commit; the hub's global `.skill-lock.json`
  is updated atomically on disk after commit (creating parent `0700` dir, refusing symlinks)
  so updated or kept-mine global skills advance to the new tree hash and show
  `"Current, with your edits"` on subsequent checks rather than re-offering v1.
- Rate limits say when to try again; redirects stay on the API's origin; a folder hash
  that doesn't add up is refused. A passkey session is needed to preview or apply updates; however, `GET /skills/{home}/{name}/update` checks writability and skill existence/lock status *before* checking the session in Tailscale mode (returning `404` directly for missing/unlocked skills instead of redirecting to `/signin`), while staying fail-closed (redirecting to `/signin`) in `PasskeyOnly` mode (T-111).

- Update all's rows each have a tick (Clean and Merged ticked by default; Conflict unticked
  by default unless opted in with **Select conflicts** / individual tick / **Overwrite all conflicts**);
  an unticked row still posts its pins without `s{i}` and is skipped. Clean and Merged rows link **Preview**; Conflict, Flagged, and Error rows link **Review** to the skill's own page (Flagged and Error checkboxes are disabled with a pill).
- Home's To review lists each update the auto-update loop held ("Skill update X waits for
  you", the reason, **Review** to its update page).

## How to get to it (user POV)
- Left side banner → **Skills** → **Updates** (`/skills/updates`, signed-in toolbar; also per-source **Check for updates** on `/skills` and per-skill **Check for updates** on `/skills/{home}/{name}`) → **Check for updates** → a skill with an update → **Preview** → **Update** (or **Update all (N)**).
- Left side banner → **Skills** → **Add from GitHub** (`/skills/add-github`, signed-in toolbar, preserving `?scope=<project>`) → paste `owner/repo`, a `/tree/<ref>/<folder>` URL, or a `/blob/<ref>/<folder>/SKILL.md` URL → **Discover skills** → **Select all** / **Select none** or tick rows → **Add selected**.
- Terminal: `mxtp skills add <owner/repo-or-url> [--name N] [--project P] [--json]`, `mxtp skills updates [check] [--json]`, `mxtp skills updates apply <name|--all> [--overwrite-conflicts] [--json]`, `mxtp settings set --auto-update true|false`.
- Built-in MCP: `add_skill_from_github`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`.agents/skills/verify/bin/control-mixtape launch --run-id updates-check`) and `.agents/skills/verify/bin/control-mixtape doctor --run-id updates-check` passed.

- **Open Add from GitHub and verify invalid URL rejection.** Run `.agents/skills/verify/bin/control-mixtape browser --run-id updates-check goto /skills/add-github`, `fill --label "Repository" --value "https://gitlab.com/acme/extras"`, and `click --role button --name "Discover skills" --exact --wait-nav`. An alert reading `Only https://github.com/owner/repo URLs (or owner/repo) are supported.` appears without making any network request (then run `browser errors --clear` to clear the expected `400` console error).
- **Verify T-111 404-before-signin.** Without a session cookie in Tailscale mode, request `GET` `/skills/missing-home/missing-skill/update` via `curl -i` and confirm HTTP `404` directly (no `303 /signin` redirect).
- **Inspect Updates page.** Run `.agents/skills/verify/bin/control-mixtape browser --run-id updates-check goto /skills/updates`, `snapshot --path updates/list.aria.txt`, and `screenshot --path updates/list-desktop-light.png --viewport desktop --theme light`.
- **Full GitHub stand-in verification.** Run `cd e2e && npx playwright test journeys/catalog/updates.spec.mjs journeys/day-in-the-life/updates-fringe-cases.spec.mjs` to exercise Check for updates, Update all, conflict opt-in overwrite, clashes, Select all/none, and stale-pin refusal against the sandboxed fake GitHub server (`e2e/lib/github.mjs`).

## Journeys
Driven by HTTP tests through the router against a stand-in GitHub API with real git
(`crates/mixtape-web/tests/suite/updates.rs`).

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
refused proxy target outside the expected `raw.githubusercontent.com` → `api.github.com` fallback, `check.sh` still 100755, Knowledge's remote at the update, the
global `.skill-lock.json` updated atomically on disk, and shop's `computedHash` matching.

`e2e/journeys/distribute/background-sync.spec.mjs`:
- Auto-update: the default switch in Settings' **Sync & updates** (`#sync-and-updates`) commits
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
- Update all: `"4 ready to apply · 2 with conflicts (opt-in) · 1 flagged for review (skipped)."` — conflict rows enabled & unticked by default (with **Select conflicts** and selective overwrite when applicable rows also exist; 1-click **Overwrite all conflicts (N)** renders in conflicts-only mode when `applicable == 0`); flagged rows disabled with **Review** links; the first
  applicable row unticked; one commit holding exactly the other three; their lock
  records at the new tree, every skipped skill's file and record untouched
- a preview whose skill is changed and committed by hand before **Update** is refused in
  place (`"The skill or its source changed since the preview. Open it again; nothing was updated."` / `"The skill changed since the preview. Open it again."`): no commit, the hand edit kept, a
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
- Not driven in a browser: an edited project skill, rate limits, Home held **To review** items & T-111 stale-item pruning / 404-before-signin, and Add from GitHub `/tree/` subpath, `/blob/.../SKILL.md`, `#add-github-filter`, `#refused`, and project installs (HTTP tests in `crates/mixtape-web/tests/suite/updates.rs` only); a file removed upstream (unit tests in `updates/plan.rs` and `updates/batch.rs` only); unknown-repo errors; and `/skills/updates` inline global/per-row Auto-update switches.

## Gotchas
- Keep-my-edits / merged global skills advance their tree hash in `.skill-lock.json` on
  disk so subsequent checks report `"Current, with your edits"` instead of looping on the
  same upstream commit; a missing global lock file is created fresh as a v3 lock on write,
  while a symlinked global lock file is refused on write and left untouched with a warning.
