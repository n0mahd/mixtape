# Import and Tidy up

Skills, Claude's memory notes and hooks that agents have outside Mixtape come into Mixtape in
one click each, or all at once. Afterwards the agents point at Mixtape and the outside copy
is gone (decision 0030, documents/skills.md).

## Routes
- `POST /import/skill`
- `POST /import/skill/theirs`
- `POST /import/skills`
- `POST /import/note`
- `POST /import/notes`
- `POST /import/hook`
- `POST /import/remote-hook`
- `POST /import/hooks`
- `POST /import/keep`
- `GET /import/compare`
- `GET /import/compare-copies`
- `GET /skills/tidy`
- `POST /skills/tidy`

## Sub-features
- **Import** per skill, note or hook, and **Import all** per kind: the item is
  copied into the Knowledge repo (a skill without the links inside it; a note byte for
  byte; a hook as a valid `hook.toml` and executable script) and committed directly once;
  when background sync (decision 0108) is active, the hub queues the signed update in the
  background without interrupting on a pre-0108 check page (check-before-sending applies
  only when sync is paused or an owner-signed Send is needed). `mxtp` then replaces the
  outside copy, keeping a copy of anything not byte-identical under
  `~/.local/state/mixtape-client/replaced/<date>/`.
- Built-in and tool-bundled skills appear under the unified **Agent & tool skills**
  (`#built-in`) section on `/skills` rather than polluting **Outside Mixtape**.
- Cross-machine outside hooks reported by paired machines appear on `/hooks#outside` with
  machine provenance, calm neutral pills for tool-owned hooks (never red), **Sign in to
  import** when signed out, **Review proposal** when a matching pending `Kind::Hook` proposal
  is already waiting, or direct passkey-confirmed **Import** (`POST /import/remote-hook`,
  defaulting to **Only on `<machine>`**) and **Leave it outside** (`POST /import/keep`).
  Hub-local tool-owned hooks can also be imported explicitly (`allow_tool=1`), while
  `~/.local/bin/*` commands classify as owner hooks.
- A clash with an identical item in Mixtape copies nothing; a different one shows
  **Compare** (`/import/compare`) and can take theirs (`/import/skill/theirs`).
- **Leave it outside** (`/import/keep`): recorded in `placements.toml` `[keep]` and not
  offered again.
- **Tidy up** (`/skills/tidy`): duplicate copies across homes and repos, compared side by
  side (`/import/compare-copies`), fixed in one change with one commit per repo. Skills
  offers it in one line ("Tidy up: 2 outside skills, 1 project skill"), and Home lists it
  under To Review. A skill in a project and in Global has three radios: **Keep in
  <project>** (deletes Global's or the public repo's copy), **Keep in Global** (deletes
  the project's copy), **Keep both** (the default, changes nothing). A choice that would
  drop both copies of one skill is refused.
- Hooks brought into Mixtape are no longer listed under Outside Mixtape, nor counted for
  Import all.
- Refusals: a dirty store, an unknown item, no session. Nothing is changed.

## How to get to it (user POV)
- Skills → "Outside Mixtape" → **Import** / **Import all** / **Compare** /
  **Leave it outside**; Memory and Hooks have the same section. Skills → **Tidy up**.
- Built-in MCP: `list_review_items` and `bring_in` (stages hook bring-ins as proposals for passkey review).

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`control-mixtape launch --run-id import-check`) and `control-mixtape doctor --run-id import-check` passed.

- **Inspect Tidy up and Outside Mixtape sections.** Run `control-mixtape browser --run-id import-check goto /skills/tidy`, `control-mixtape browser --run-id import-check snapshot --aria --path import/tidy.aria.txt`, and `control-mixtape browser --run-id import-check screenshot --path import/tidy-desktop.png --viewport desktop` (`horizontalOverflow: false`, `errors: []`).

## Journeys
Driven by HTTP tests through the router with real git (`crates/mixtape-web/tests/suite/import.rs`):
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

mxtp's side (adoption, memory links, the replaced copies) is in `mxtp.md`.

## Evidence
Commits in the Knowledge repo (one per change), the files at `HEAD`, placements.toml
`[keep]`, and the outside copies left untouched by the hub. In the browser journeys also:
brought-in text equal to the original byte for byte, a linked skill copied as real files
(mode 100644), `memory/projects/shop/index.md` naming the hub, `hooks/<name>/run.sh` at
100755 and `hook.toml` with event, matcher, timeout and harnesses, the count of signed
updates (`releases/` in the hub's state) unchanged on Check before sending and one more
after Send, and Tidy up's `Tidy up: …` and `Tidy up shop: …` commits (Knowledge's no
later) with review dropped from shop and test-data moved to `.agents/skills`.

Tidy up's three-way choice: Keep in shop is one commit in Knowledge ("Tidy up: remove 1
duplicate from Global, forget 2 dropped copies") and one in the public skills repo ("Tidy
up: remove 1 duplicate from public skills"), shop untouched; Keep in Global is one commit
in shop ("Tidy up shop: drop 1 copy also in Global", the folder's files) and none in
Knowledge, so nothing is sent ("Tidied and committed.").

## Gaps
- Not driven in a browser: Use this copy for a note whose store copy differs; Leave it
  outside for a note or a hook; bringing a skill into its project's `.agents/skills`; a
  folder holding links ("A copy leaves out …"); a hook that looks like it holds a secret;
  Tidy up's Turn back on, Leave outside and Later, and its refusal when an item has gone
  or when two projects' choices would drop both copies of one skill (HTTP-tested in
  `crates/mixtape-web/tests/suite/import.rs`).

## Gotchas
- Under decision 0108 (full-scope background sync), bringing a hook in commits and queues
  background sync directly instead of landing on `/send/review/<id>`; `/send/review/<id>`
  only opens when sync is paused or when explicitly driving an owner-signed Send with
  `manualReview(owner)`.
- Hand-made outside items written during a journey need `SNAPSHOT_TTL_MS` before the
  next page load.
- The hub never deletes the outside copy itself; mxtp replaces it on the machine after
  the update arrives.
- A project-only Tidy up (Keep in Global) commits only the project's repo, and the hub
  sends only Knowledge changes: wait for `/skills/tidy?saved=<sha>`, not `sent=1`.
