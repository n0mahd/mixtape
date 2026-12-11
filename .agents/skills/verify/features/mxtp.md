# mxtp (apply, dry run, hand edits kept, every harness)

mxtp pulls the latest signed update, checks it, fetches the pinned trees and writes only
the entries it manages in each present harness (decisions 0020, 0023, 0026, 0028).
Each tree an update pins comes from the hub as a git pack of that tree alone
(`/api/source/{key}/{commit}`, machine token only, `VerifiedRelease`-pinned commits only,
validated for size/file caps and safe paths/symlinks), and from the source's remote when
the hub can't serve it and the update names one (decision 00XX).

## Routes
- `GET /install/{name}`
- `POST /api/pair`
- `GET /api/release`
- `GET /api/events`
- `GET /api/source/{key}/{commit}`
- `POST /api/report`
- `POST /api/proposals`
- `GET /api/proposals`
- `GET /machines`
- CLI API (CLI token only, `crates/mixtape-web/src/admin_api.rs`):
  `GET /api/admin/skills`, `POST /api/admin/skills/github`, `POST /api/admin/skills/import`,
  `POST /api/admin/skills/updates/check`, `POST /api/admin/skills/updates/apply`,
  `GET /api/admin/skills/{home}/{name}`, `PUT /api/admin/skills/{home}/{name}`,
  `DELETE /api/admin/skills/{home}/{name}`, `POST /api/admin/skills/{home}/{name}/agents`,
  `GET /api/admin/skills/{home}/{name}/machines`, `POST /api/admin/skills/{home}/{name}/machines`,
  `POST /api/admin/skills/{home}/{name}/scope`, `GET /api/admin/instructions`,
  `POST /api/admin/instructions/claude-mode`, `GET /api/admin/instructions/{scope}`,
  `PUT /api/admin/instructions/{scope}`, `GET /api/admin/memory`,
  `POST /api/admin/memory/import`, `GET /api/admin/memory/{*name}`,
  `PUT /api/admin/memory/{*name}`, `DELETE /api/admin/memory/{*name}`,
  `GET /api/admin/hooks`, `POST /api/admin/hooks/import`, `GET /api/admin/hooks/{scope}/{name}`,
  `PUT /api/admin/hooks/{scope}/{name}`, `POST /api/admin/hooks/{scope}/{name}/enabled`,
  `DELETE /api/admin/hooks/{scope}/{name}`,
  `GET /api/admin/mcp`, `GET /api/admin/mcp/outside`, `POST /api/admin/mcp/import`,
  `PUT /api/admin/mcp/{name}`, `DELETE /api/admin/mcp/{name}`,
  `GET /api/admin/mcp/secrets`, `PUT /api/admin/mcp/secrets/{name}`,
  `DELETE /api/admin/mcp/secrets/{name}`, `GET /api/admin/proposals`,
  `POST /api/admin/proposals/{id}/approve`, `POST /api/admin/proposals/{id}/decline`,
  `GET /api/admin/settings`, `PATCH /api/admin/settings`, `GET /api/admin/sync`,
  `POST /api/admin/sync/pause`, `POST /api/admin/sync/lock`

## Sub-features
- **The hub from the terminal** (decision 0098, "Full CLI parity and built-in mixtape
  agent skill"): `mxtp login <hub> [token]` (the token from stdin or a hidden prompt
  when not given) saves `~/.config/mixtape/cli.toml`; then `mxtp skills|instructions|
  memory|hooks|mcp|proposals|cookies|artifacts|settings|sync …` do what the hub's pages do,
  with `--json` for the hub's answer. Key additions: `mxtp skills updates apply --all --overwrite-conflicts`,
  `mxtp instructions agents <global|<project>>`, `mxtp hooks enable|disable|propose`,
  `mxtp mcp activity`, `mxtp cookies ...`, `mxtp artifacts ...`. 401 without a live CLI token
  (the message names `mxtp login`), 403 on a read-only hub. Each change is one commit with
  `Mixtape-Change: cli` and `Mixtape-Cli-Token: <id>` (never the token). With background sync
  on, every change, hooks and MCP servers included, is sent ("Saved to hub and sent to your
  machines as update N."); while it is paused or off, `{committed: true, sent: false,
  needs_passkey: true, hub_url}` and a message naming `<hub>/settings#sync`. `mxtp sync pause`
  (`lock`, its old name) pauses background sync; there is no resume, passkey or signing
  route for a token. `mxtp mcp secrets set <name>` reads the value from stdin or a no-echo
  prompt (a value as an argument is refused before anything is sent); the hub stores it in
  the keystore and never answers with it; `secrets list` gives names only.
- **Structured status, daemon, themes, overlays & stdio bridges**:
  - `mxtp status --json`: machine-readable status consumed by Mixtape Desktop and scripts,
    classifying benign `requires` misses with `is_benign_requires_skip` so they never show
    as faults.
  - `mxtp daemon`: long-lived warm apply daemon (`deploy/mxtp-daemon.service`) remembering
    checked copies in memory and reacting to `mxtp wake` pokes on its `0600` socket.
  - `mxtp mcp-stdio` & `ClaudeDesktop`: bridges `ClaudeDesktop` (`claude_desktop_config.json`,
    tracked in `claude-desktop-mcp.json`) to `/gateway/mixtape` without foreign keys;
    `mxtp mcp-proxy [server|all]` bridges Codex/Antigravity to the gateway.
  - `mxtp themes status|apply|remove`: manages Herdr Desktop Tactile Studio Look & Light/Dark
    themes and dual-mode T3 Code `mixtape.json` theme (with automatic `replaced/` backups).
  - `mxtp t3-overlay enable|disable|status|serve` and `mxtp herdr-overlay enable|disable|status`
    (see `t3-overlay.md` and `herdr-overlay.md`).
  - `mxtp dream status|run|maybe`: local Memory Dreaming runner and scheduler (see `memory.md`).
- **Always-on built-in skills (`mixtape` and `dream`, plus conditional `mixtape-artifacts`)**:
  every pass on a paired machine keeps `~/.local/share/mixtape/builtin-skills/mixtape/SKILL.md`
  and `dream/SKILL.md` (plus `mixtape-artifacts/SKILL.md` when Artifacts is on; all `0444`,
  written only when absent or different so an idle run writes nothing) and links them like
  Global skills (`~/.claude/skills/...`, `~/.agents/skills/...`). The owner's own skill of
  the same name wins; `placements.toml` or this machine's switches turn them off. They
  aren't counted on the Machines page and aren't offered under Bring in.
- **Instant wake** (decision 0094): `mxtp wake
  [--trigger=systemd|launchd|exec]` holds `GET /api/events` open with the machine token
  ("Listening to <hub> for new updates."). The hub sends `event: release` /
  `data: {"latest":N}` on connect and for each update stored (passkey or delegation), a
  `: keepalive` comment every 25 s, and nothing else; 401 without a paired token, 429 past
  4 streams per machine or 64 in all. When N is above `last_applied` the listener starts
  one pass ("The hub has a newer update; started a pass."), at most one every 5 s and three
  per update. Unpairing ends the stream at once; the listener then says "<hub> says this
  login isn't paired; waiting to be paired again" once and tries each minute. A lost
  stream is retried after 1, 2, 4… 60 s.
- **Self-update** (decision 0095): an update the owner's passkey
  signed names a SHA-256 per target (`client_builds`); when `~/.local/bin/mxtp` isn't
  that build, `mxtp run` downloads `/install/mxtp-<target>`, checks the digest
  before anything runs (a mismatch runs nothing, changes nothing, says "isn't the one your
  passkey signed" and waits an hour), checks `--version` (5 s), keeps the old build, swaps
  `~/.local/lib/mixtape/{current,previous}` and the bin link, and the new build runs the
  pass (`run --after-self-update`). A failed first run puts the previous build back, removes
  the new one, says "didn't work here … went back to build …" in the output and as a fault
  on Machines, and never downloads or runs that digest again. State in
  `~/.local/state/mixtape-client/update-state.json` (0600). An idle run on the signed build
  writes nothing; a bin link leading outside `versions/` is never replaced. A delegated
  update that changes the builds is refused ("requires a passkey tap"). `mxtp
  --version` prints `mxtp <version>`.
- Claude Code's notes and outside hooks go back to the hub (`memory_return` and
  `hook_return`): after a run that reached the hub, every `.md` note in Claude Code's memory
  folder of a project checked out here that is a real folder (not Mixtape's link), that
  Mixtape's copy doesn't hold byte for byte and that `[keep]` doesn't leave outside is queued
  in the outbox as a note proposal (key from project, file and bytes) and sent with
  `POST /api/proposals` ("Sent the proposal note staging to the hub."); cross-machine
  outside hooks are similarly returned via `hook_return` (or submitted manually via
  `mxtp hooks propose`) for owner passkey review. The keys handled are in
  `~/.local/state/mixtape-client/memory-returned.json` (0600), written only when they
  change: an idle run writes nothing and sends nothing; an edited note is a new proposal. A
  note holding a key, over 1 MB or not text stays on the machine, said once ("… looks like
  it holds a key (line 2) …", never the key). The hub refuses a key, a bad path or an
  oversized body (400/413), keeps one key per machine once (200 the second time), and says
  429 past 20 waiting per login or 200 in all.
- `mxtp pair <hub> <code> --machine NAME` (config mode 600), `mxtp run --dry-run`
  (changes no agent's files; before the first run it fetches the knowledge and public
  skills copies, Mixtape's own, and shows the whole first plan, the same steps the run then
  takes), `mxtp run`, `mxtp status` (hub, machine, last applied update, trusted
  passkeys, plan).
- Mixtape's copies (`~/.local/share/mixtape/sources/*`) are read-only after every run, files
  and folders: an edit, new file, rename or delete through a skill or `AGENTS.md` link
  fails. Anything that differs from the commit last checked out there (`refs/mixtape/applied`:
  an edit, a new or odd-named file, a commit or a staged file made in the copy) is kept under
  `~/.local/state/mixtape-client/replaced/<date>/` before a fresh tree is checked out, named as
  "Kept N files edited in Mixtape's read-only copies before updating them: …" in the
  output and summary, and in the report (`kept`, at most 50; `kept_edits`, the last seven
  days). A dry run says "would keep …". A link there refuses the update with the command
  that removes it. One pass at a time (`<sources>/.lock`, waiting up to 2 s); a stale git
  lock (any `*.lock` in a copy's `.git`) is cleared; each pass first puts back a copy an
  interrupted update left aside, even when the hub can't be reached. Entries git was told
  to hide (assume-unchanged, skip-worktree), a commit in a copy an older mxtp made, and a
  save into the old tree during the update are kept too; a mode-only change isn't an edit.
  A copy partly removed by hand refuses with the command that finishes removing it. A
  failed checkout keeps what was saved in its sealed new tree; an interrupted checkout is
  undone at the next pass (offline too) into the very tree it replaced, the recorded commit
  included; an old tree left for the owner is said once and carried in
  every report with a quoted `chmod -R u+w … && rm -rf …`; three busy runs in a row reach
  the report.
- A settings file saved between planning and writing is left as it is ("it changed since
  the plan was made, … the next run plans again"); the next run writes Mixtape's entries
  beside the saved setting.
- The plan names what goes: lines `~/.claude/CLAUDE.md` loses ("removing 1 line: `…`"),
  a hand-made hook a Mixtape hook replaces, a whole-file re-format; each keeps a copy, as
  do in-place edits of `~/.codex/config.toml` and `opencode.jsonc`. Only the import of the
  store's `AGENTS.md` (or an adopted folder's own) is Mixtape's; the owner's other imports stay.
- What a stopped run left (`.<name>.mixtape-<pid>-<n>`) is reported, never touched.
- A harness counts as present when its folder exists (`Layout::marker`): `~/.claude`,
  `~/.codex`, `~/.config/opencode`, `~/.pi/agent`, `~/.gemini/config` (Antigravity), `~/.config/amp`,
  `~/.config/muse`, `~/.grok`, `~/.cursor`, `~/.gemini/tmp` (Gemini CLI), `~/.copilot`,
  `~/.kiro`.
- Skill links in one folder per harness, in layout order: `~/.claude/skills`,
  `~/.agents/skills` (Codex), `~/.gemini/config/skills`, `~/.kiro/skills`; OpenCode, Pi,
  Amp, Muse, Grok Build, Cursor, Gemini CLI and Copilot CLI read an already linked folder
  and get none of their own.
- Instructions: `@<copy>/AGENTS.md` appended once to the owner's `~/.claude/CLAUDE.md`;
  links for `~/.codex/AGENTS.md`, `~/.config/opencode/AGENTS.md`, `~/.pi/agent/AGENTS.md`,
  `~/.gemini/config/AGENTS.md`, `~/.config/amp/AGENTS.md`, `~/.config/AGENTS.md`,
  `~/.config/muse/AGENTS.md`, `~/.grok/AGENTS.md`, `~/.gemini/GEMINI.md`,
  `~/.copilot/copilot-instructions.md`, `~/.kiro/steering/AGENTS.md` (Cursor has no home file).
- Hooks: a `# mixtape:<name>` matcher group in `~/.claude/settings.json` and
  `~/.codex/hooks.json`; a `mixtape:<name>` key in `~/.gemini/config/hooks.json`;
  `~/.grok/hooks/mixtape.json` only when Claude Code isn't set up; a `# mixtape:<name>` group
  under `hooks` in `~/.gemini/settings.json` (edited in place, comments kept);
  `~/.copilot/hooks/mixtape.json`; none for Muse, OpenCode, Pi, Cursor, Kiro.
- Slash commands and subagents: `<knowledge>/commands/<name>.md` linked for Claude Code
  (`~/.claude/commands`, shared by Grok Build), Grok Build (`~/.grok/commands`), Pi
  (`~/.pi/agent/prompts`), and rendered read-only into
  `~/.local/share/mixtape/sources/rendered/` and linked for OpenCode;
  `<knowledge>/agents/<name>.md` linked for Claude Code/Grok Build and rendered read-only
  and linked for OpenCode and Codex (`~/.codex/agents/<name>.toml`). Edited rendered copies
  are kept under `replaced/` before replacement.
- Owner's files kept: settings.json minus Mixtape's group is byte-for-byte the owner's;
  owner keys in Antigravity's hooks.json, Grok's own hook files, Muse settings, OpenCode
  `opencode.jsonc` (comments), Codex `config.toml` unchanged; an own skill folder at a
  managed name stays and is reported.
- Idempotent second run; drift (a removed link) shows in a dry run and is repaired by a run.
- Hub down: files and state unchanged, "couldn't reach the hub (...); harnesses keep using
  the local copies (update N)", exit 0; after the hub is back the next run applies.
- Reports: the Machines page shows each present harness's counts and the client's update.

## How to get to it (owner's view)
Machines → Pair → run the command on the machine; then `mxtp run`. Status shows on the
Machines page after each run.

## Journeys
`e2e/journeys/distribute/wake.spec.mjs`:
- a Save reaches a listening machine within five seconds, by passkey and by background sync
- unpairing the machine ends its wake stream, and the listener waits to be paired again

`e2e/journeys/distribute/mxtp.spec.mjs`:
- laptop: pair, dry run, run, status: every harness gets its files and the owner's stay
- harnesses that read both Claude's and Codex's folders see each skill once
- box: only Codex, OpenCode and Grok Build; Grok gets its own hook file
- hub down: harness files stay, mxtp says why, and recovers when the hub is back

`e2e/journeys/distribute/self-update.spec.mjs`:
- a machine on the signed build writes nothing
- a new build is shown on Home, Settings and Check before sending, signed, then swapped in
  on the machine (versions, links, 0600 state, Machines up to date, idle writes nothing)
- a build that fails its first run is rolled back, shown on Machines, and not downloaded again

`e2e/journeys/distribute/cli-parity.spec.mjs`:
- login, then skills add/list/toggle, memory set/list, a key set through stdin (never in
  output or git), settings show/set, sync status/lock, and the paired machine gets the
  built-in mixtape skill

`e2e/journeys/distribute/placements.spec.mjs`:
- Cursor, Gemini CLI, Copilot CLI and Kiro: skills, instructions, hooks, switches, owner comments/trailing commas kept, and brand marks on Machines and Instructions

## Evidence
- Files under `<world>/machines/{laptop,box,laptop-offline}`: the links, `CLAUDE.md`, hook
  files, owner files compared byte for byte; `mxtp output` attachments.
- Screenshots: machines: laptop reported, laptop one update behind, box reported,
  machines after the hub came back, skill counts per harness.

## Gaps
- Host-scoped memory: mxtp places no memory (decision 0008: memory goes straight to git);
  the journey only checks `memory/hosts/laptop/` arrives in the pinned knowledge copy.
- A dry run plans an existing copy as it stands, so it can't preview the files of a new
  update until a real run has checked that update out.
- Kept edits and the read-only copies are covered by `crates/mixtape-client/tests/suite/`
  (`nothing_lost.rs`, `copies.rs`, `kept_before_update.rs`), not yet by a journey.
- Release refusal paths (bad signature, rollback, tree mismatch, key rotation) are covered
  by `crates/mixtape-client/tests/suite/run.rs`, not by a journey: they need a forged release.
- Self-update on macOS and a hub serving a real release build over the 64 MiB cap are not
  driven: the journey's builds are small programs that run the debug mxtp. Swap,
  refusal, probe and rollback edges are in `crates/mixtape-client/tests/suite/self_update.rs`.
- `adopt` roots (taking over links an older script made) aren't driven end to end.

## Gotchas
- Use the async `mxtp(m, args)` from `e2e/lib/distribute.mjs`, not `machine().mxtp`.
- Sessions persist in `<state>/sessions.json` across restarts; only in-flight ceremonies
  and confirmation grants clear on `stopHub`/`startHub`.
