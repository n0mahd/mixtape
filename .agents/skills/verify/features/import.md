# Import and Tidy up

Skills, Claude's memory notes and hooks that agents have outside Mixtape come into Mixtape in
one click each, or all at once. Afterwards the agents point at Mixtape and the outside copy
is gone (decision 0030, documents/skills.md).

## Routes
- `GET /import` (`303 /skills#outside`)
- `POST /import/skill`
- `POST /import/skill/theirs`
- `POST /import/skills`
- `POST /import/note`
- `POST /import/stray-note`
- `POST /import/notes`
- `POST /import/instructions`
- `POST /import/hook`
- `POST /import/remote-hook`
- `POST /import/hooks`
- `POST /import/keep`
- `GET /import/compare`
- `GET /import/compare-copies`
- `GET /skills/tidy`
- `POST /skills/tidy`
- `GET /tidy` (alias for `/skills/tidy`)
- `POST /tidy` (alias for `/skills/tidy`)
- `POST /hooks/new/import`
- `POST /mcp/bring-in`
- `POST /mcp/bring-in/remote`
- `POST /mcp/bring-in/key`
- `POST /api/admin/skills/import`
- `POST /api/admin/instructions/import`
- `POST /api/admin/memory/import`
- `POST /api/admin/hooks/import`
- `POST /api/admin/mcp/import`
- `POST /api/admin/review/bring-in`

## Sub-features
- **Import** per skill, note or hook, and **Import all** per kind: the item is
  copied into the Knowledge repo (a skill without the links inside it; a note byte for
  byte; a hook as a valid `hook.toml` and executable script) and committed directly once;
  when background sync (decision 0108) is active, the hub queues the signed update in the
  background without interrupting on a pre-0108 check page (check-before-sending applies
  only when sync is paused or an owner-signed Send is needed). `mxtp` then replaces the
  outside copy, keeping a copy of anything not byte-identical under
  `~/.local/state/mixtape-client/replaced/<date>/`.
- **Universal Import Parity (T-108a–f)**:
  - **Skills (`skills.md`)**: hub-local & remote paired-machine outside skills on `/skills#outside` & `#skill-proposals`, passkey-confirmed **Copy into Mixtape** (`POST /import/skill` with `allow_tool=1`, grant `import_tool_skill`) for local tool-managed skills under `#built-in` (remote tool-managed skills under `#outside` approve their staged proposal via `POST /proposals/{id}/approve` with grant `approve_proposal:<id>`), and passkey-confirmed **Import all** (`POST /import/skills`, grant `import_all_skills` when staged remote proposals are included; local skips kept/tool/plugin/codex-system/blocked/existing/secret skills; remote proposals additionally skip script-bearing skills).
  - **Memory & Instructions (`memory.md`, `instructions.md`)**: hub-local stray Claude Code notes into Global `memory/<slug>.md` (`POST /import/stray-note`), remote paired-machine outside memory (`On other machines`) + atomic `/import/notes`, and atomic `/import/instructions` merging local + remote home instruction files into Global `AGENTS.md`.
  - **Hooks (`hooks.md`)**: hub-local outside hooks (explicit `allow_tool=1` for tool-owned hooks, and `~/.local/bin/*` owner recognition) plus remote outside hooks with calm neutral tool pills, **Review proposal** when staged, or passkey-confirmed direct **Import** (`POST /import/remote-hook`, grant `import_remote_hook`, defaulting to **Only on `<machine>`**). (Note: `outside_hooks.html` has template slots for `CleanupNotice`, `Project`, `Flag`, and `ShortenedOrRedacted`, but `hooks_handlers.go` does not currently populate them.)
  - **MCP, Cookies & Artifacts**: remote/keyed MCP import (`mcp.md`, `gateway.md`), zero-decryption browser cookie domain discovery (`cookies.md`), and `mxtp artifacts import` + signed-out `/artifacts` CTA (`artifacts.md`).
- A clash with an identical item in Mixtape copies nothing; a different one shows
  **Compare** (`/import/compare`) and can take theirs (`/import/skill/theirs`).
- **Leave it outside** (`POST /import/keep`): validates and records local and machine-qualified remote `[keep]` keys in `placements.toml` across all five domains (`skill:`, `memory:`, `hook:`, `instruction:`, `mcp:`) so items are not offered again.
- **Tidy up** (`/skills/tidy`, aliased at `/tidy`): duplicate copies across homes and repos, compared side by
  side (`/import/compare-copies`), fixed in one change with one commit per repo. Skills
  offers it in one line (`"<n> skill(s) outside Mixtape on <HubName>, <m> project skill(s) to tidy"`). A skill in a project and in Global has three radios: **Keep in
  <project>** (deletes Global's or the public repo's copy), **Keep in Global** (deletes
  the project's copy), **Keep both** (the default, changes nothing).
- Hooks brought into Mixtape are no longer listed under Outside Mixtape, nor counted for
  Import all.
- Refusals: a dirty store, an unknown item, no session. Nothing is changed.

## How to get to it (user POV)
- Skills, Instructions, Memory, Hooks, and MCP → **Outside Mixtape** (`#outside`) → **Import** / **Import all** / **Compare** / **Leave it outside**; Skills → **Tidy up**; Cookies → **From your browsers** (`#signin-discovered`); Artifacts → **Publish** / **Upload new version**.
- Terminal: `mxtp {skills,instructions,memory,mcp} outside|import`, `mxtp hooks import [--allow-tool]`, `mxtp {skills,hooks,instructions,memory,mcp} propose`, `mxtp cookies discover`, and `mxtp artifacts import`.
- Built-in MCP: `list_review_items` and `bring_in` (supports `skill:`, `instruction:`, `note:`, `stray-note:`, `mcp:`, and `hook:` ids; MCP `bring_in` stages `hook:` as a pending proposal for owner passkey review, whereas Admin CLI `POST /api/admin/review/bring-in` commits `hook:` directly as owner).

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`control-mixtape launch --run-id import-check`) and `control-mixtape doctor --run-id import-check` passed.

- **Inspect Tidy up and Outside Mixtape sections.** Run `control-mixtape browser --run-id import-check goto /skills/tidy`, `control-mixtape browser --run-id import-check snapshot --aria --path import/tidy.aria.txt`, and `control-mixtape browser --run-id import-check screenshot --path import/tidy-desktop.png --viewport desktop` (`horizontalOverflow: false`, `errors: []`).

## Journeys
Driven by HTTP tests through the router with real git (`internal/store/outside.go`):
- a skill is copied and committed without the links inside
- home skills and Tidy count outside Mixtape the same way
- an identical clash copies nothing; a different clash is compared and theirs can replace
  Mixtape's
- Claude's notes come in byte for byte and identical ones are skipped
- a hook becomes a valid hook.toml and script
- left outside is recorded and not offered again
- changes are refused when the store is dirty or the item is unknown
- Tidy up commits once per repo

`e2e/journeys/catalog/import.spec.mjs` (on the hub's machine: Claude Code with a real
skill folder, a linked one, two hand-made Stop hooks and per-repo memory for shop; Codex
with a different copy of pdf-tools; Pi with lint-notes; `~/.agents` with scratchpad):
- Outside Mixtape lists what agents have that Mixtape doesn't; Import copies one
  into Global
- Compare shows both copies; Keep Mixtape's changes nothing, Take this machine's replaces it
- Leave it outside records the item in [keep] and stops offering it
- Import all copies every skill left, a linked folder as real files
- a note, then all notes, come into memory/projects byte for byte
- Import all on Hooks brings every hand-made hook directly into Knowledge (sent by
  background sync when Live, or via Check before sending when sync is paused)
- bringing one hook in commits it as `hook.toml` and `run.sh` (sent directly by background
  sync when Live; Check before sending only when an explicit owner-signed Send is triggered)
- a hook already brought into Mixtape isn't offered again
- Tidy up plans each change, compares copies, and runs as one commit per repo
- Tidy up three-way choice (copies of Global's pdf-tools, deploy, and public review in shop):
  each copy offers Keep in shop, Keep in Global and Keep both (Keep both chosen);
  Keep in shop deletes Global's copy and keeps the project's;
  Keep in Global deletes the project's copy and keeps Global's

Universal import parity E2E specs (T-108a–f):
- `e2e/journeys/catalog/hooks-outside-import.spec.mjs`
- `e2e/journeys/catalog/mcp-outside-import.spec.mjs`
- `e2e/journeys/catalog/instructions-memory-outside-import.spec.mjs`
- `e2e/journeys/catalog/skills-outside-import.spec.mjs`
- `e2e/journeys/cookies/discover.spec.mjs`

mxtp's side (adoption, memory links, the replaced copies) is in `mxtp.md`.

## Evidence
Commits in the Knowledge repo (one per change), the files at `HEAD`, placements.toml
`[keep]`, and the outside copies left untouched by the hub. In the browser journeys also:
brought-in text equal to the original byte for byte, a linked skill copied as real files
(mode 100644), `memory/projects/shop/index.md` naming the hub, `hooks/<name>/run.sh` at
100755 and `hook.toml` with event, matcher, timeout and harnesses, signed update count
(`releases/`) incremented via background sync (`sent=1`), and Tidy up's `Tidy up: …` and
`Tidy up shop: …` commits (Knowledge's no later) with review dropped from shop and
test-data moved to `.agents/skills`.

Tidy up's three-way choice: Keep in shop is one commit in Knowledge ("Tidy up: remove 1
duplicate from Global, forget 2 dropped copies") and one in the public skills repo ("Tidy
up: remove 1 duplicate from public skills"), shop untouched; Keep in Global is one commit
in shop ("Tidy up shop: drop 1 copy also in Global", the folder's files) and none in
Knowledge, so nothing is sent ("Tidied and committed.").

## Gaps
- Not driven in a browser: Use this copy for a note whose store copy differs; hub-local
  Leave it outside for a note or hook (remote Leave outside IS driven in
  `hooks-outside-import.spec.mjs` and `instructions-memory-outside-import.spec.mjs`);
  bringing a skill into its project's `.agents/skills`; a hub-local secret hook (secret stray/remote notes, instructions, and skills
  ARE driven in the T-108 specs); Tidy up's Turn back on, Leave outside and
  Later, and its refusal when an item has gone.

## Gotchas
- Under decision 0108 (full-scope background sync), bringing a hook in commits and queues
  background sync directly instead of landing on `/send/review/<id>`; `/send/review/<id>`
  only opens when sync is paused or when explicitly driving an owner-signed Send with
  `manualReview(owner)`.
- Passkey confirmation grants (`internal/webauth/auth.go`: `ConfirmImportRemoteHook`, `ConfirmImportToolSkill`, `ConfirmImportAllSkills`) are required for `import_remote_hook`,
  `import_tool_skill`, and `import_all_skills` (when `remotePropIDs` is non-empty).
- Hand-made outside items written on disk during a journey are picked up by the hub's sliced
  3 s snapshot cache / adaptive disk watcher (`SnapshotWatchInterval = 2s` / `SnapshotWatchIdleInterval = 30s` in `internal/hubapi/snapshot.go`);
  poll with `expect.poll(...)` rather than assuming instant visibility.
- The hub never deletes the outside copy itself; mxtp replaces it on the machine after
  the update arrives.
- A project-only Tidy up (Keep in Global) commits only the project's repo, and the hub
  sends only Knowledge changes: wait for `/skills/tidy?saved=<sha>`, not `sent=1`.
