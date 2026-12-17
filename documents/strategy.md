# Strategy

## Purpose
One place for your complete agent setup: skills, instruction files, memory, hooks and MCP
servers, kept once in your own hub and carried to every machine, harness and login.
Slash commands and subagent definitions are in scope for every agent that has them
(decisions 0028 and "Slash commands and cross-agent subagents"); mxtp places them, and
the hub's pages for commands and cross-agent subagents follow.
Permissions and harness defaults (allowed tools, model, sandbox) need their own decision
first, because they are security-sensitive.

## Position
Tools like Toolport cover MCP servers, skills and rules for many harnesses through a local
gateway and a paid sync service. Mixtape covers fewer harnesses but the whole setup, memory and
hooks included, with a self-hosted hub as the source of truth instead of a hosted service.

## Priorities (in order)
1. Nothing is lost: every change is a git commit and can be undone.
2. Harnesses keep working when the hub is down (local copies, not live reads).
3. Easy to review and edit: one UI for skills, instructions, memory, hooks
   and MCPs.
4. One project owns everything. No second tool alongside it (no Toolport).

## Invariants
Each with what enforces it today. "Convention" means nothing fails when it is broken.
- Git is the store and the history. Files stay plain markdown/TOML so agents and editors
  can still edit them directly. Convention.
- The client writes only entries it manages in a harness's config and leaves hand edits.
  Enforced by the golden tests in `crates/mixtape-harness/tests/`.
- Nothing of the owner's is lost by a pass: whatever mxtp replaces or removes without the
  new content holding it byte for byte is kept first (`mixtape-client::keep`); a config file
  is written only if it still holds the bytes it was planned from; and what the plan shows
  (`mxtp run --dry-run`) names every line, hook or layout that goes. Enforced by
  `crates/mixtape-client/tests/suite/keep.rs` and `nothing_lost.rs`.
- Mixtape's local copies (files and folders) are read-only between checkouts, and a copy is
  updated only after everything in it that differs from the commit last checked out there
  (working tree, index or a commit made in it) is kept; if it can't be kept, the copy stays
  as it was. One pass at a time changes them, and each pass first puts back a copy an
  interrupted update left aside, whether or not the hub can be reached.
  Enforced by `crates/mixtape-client/tests/suite/copies.rs`, `kept_before_update.rs`,
  `nothing_lost.rs` and `crates/mixtape-git/tests/suite/git.rs`.
- A pass with nothing to do writes nothing (decision 0042). What makes idle passes fast is
  kept in memory only, never in a file (decision "Fast mxtp idle passes and warm apply
  daemon"): a copy is taken as checked without git only when its whole stamp and its
  `HEAD` and applied ref are exactly as a full check left them, and any difference is the
  full check, keeping first. Enforced by `crates/mixtape-client/tests/suite/run.rs`,
  `nothing_lost.rs` and `warm.rs`.
- An update is applied only if the owner's passkey signed it — or an active, unexpired
  (or never-expiring) and unrevoked owner-signed full-scope delegation signed it within
  its scope, as mxtp checks for itself (`crates/mixtape-client/src/scope.rs`). A
  full-scope delegation (background sync, decision 0108) never changes the trusted owner
  passkeys or the mxtp builds; it may carry a machine's first update and every content and
  config change. Legacy pre-0108 routine-only delegations are retired and refused cleanly.
  Every update's number must be higher than the last one applied and its content must
  match the signed tree hash, whether it came from the hub or a remote. Enforced by the
  tests in `crates/mixtape-verify/tests/` and `crates/mixtape-client/tests/`, and by the
  type system: the hub's store takes only a `VerifiedRelease`, and the apply path only one
  of those or the update already applied.
- Background sync signs only with the time taken after the git lock, pushes only the
  exact commit it checked and signed (never `HEAD`), and stores the update only after the
  push, under the lock again, with the delegation still active and no other update stored
  since. It never signs a new passkey list or a new mxtp build: those, and every
  change while sync is paused, wait for the owner's own tap. Pause sync ends the
  delegation at once, advances the revocation epoch the next update carries, and stays
  paused across sign-ins until the owner resumes it with a passkey tap. Enforced by the
  tests in `crates/mixtape-web/src/distribute/worker.rs`,
  `crates/mixtape-web/src/delegation.rs` and `crates/mixtape-client/tests/suite/full_delegation.rs`.
- The hub's two hottest paths stay cheap in git processes: a toggle synced in the
  background at most 18, an owner-signed Send at most 20. Enforced by `crates/mixtape-web/src/fork_budget.rs`.
- The wake stream (`GET /api/events`) carries only the newest update's number, and
  `mxtp wake` acts on it only by starting an ordinary pass, at most once every 5
  seconds: a poke carrying nothing to the daemon's 0600 socket when one listens, else a
  fixed command; it writes nothing itself. Enforced by `events::tests` in
  `crates/mixtape-web/src/events.rs`, `wake::tests` in
  `crates/mixtape-client/src/wake.rs` and `daemon::tests` in
  `crates/mixtape-client/src/daemon.rs`.
- Secrets never enter git or the client's rendered files except where a harness needs a
  token to reach the hub's MCP gateway. MCP keys live only in the hub's keystore as
  `Secret<T>`; enforced by the tests in `crates/mixtape-keystore/tests/` and
  `crates/mixtape-gateway/tests/` (no key in any answer, log or file, `expose()` call sites
  listed). Every front end refuses a key-shaped line before it commits (the hub's editors
  through `change::no_secret`, hooks, `mcp.toml`, the CLI, MCP, proposals), judged by the
  one detector in `crates/mixtape-core/src/catalog/secret.rs`; enforced by
  `edit::tests::a_secret_in_an_editor_save_is_refused_and_nothing_is_committed` and the
  `core_mcp` and `hook_ops` tests. Elsewhere convention.
- The hub serves and runs user-configured MCP servers only from the latest signed update
  (owner-signed, or signed under a full-scope delegation whose owner signature checks out
  against the hub's passkeys); never from the working copy or an unsent commit. The
  built-in `mixtape` MCP server (`/gateway/mixtape`) commits changes to git
  (`Mixtape-Change: mcp`) and background sync sends them like any other save while it is
  on. Enforced by `the_hub_runs_a_command_only_from_the_signed_update` in
  `crates/mixtape-web/src/gateway.rs`, `crates/mixtape-web/tests/suite/core_mcp.rs` and
  `crates/mixtape-web/src/delegation.rs`.
- An agent writes less than the owner (decision 0109): `/gateway/mixtape` writes no hook
  or script of its own, never sets or keeps an execute bit on what it sends, and refuses a
  secret or any text the content scanner flags in a skill, instruction file or memory
  note. What its `bring_in` folds in (decision 0118) is
  named by id and copied from the hub's own scan, byte for byte with its execute bits,
  through the owner's Bring in planners; an item holding a key-shaped line or text the
  scanner flags is left for the owner, and a key moves only through the owner's Import.
  Enforced by `crates/mixtape-web/tests/suite/core_mcp.rs` and the `core_mcp::write` and
  `core_mcp::schema` tests in `crates/mixtape-web/src/core_mcp/`.
- A CLI token is never a passkey: through `/api/admin/*` it commits (`Mixtape-Change:
  cli`), sets MCP keys write-only and can pause background sync, and its changes go out
  only under a delegation the owner's passkey already signed; it can't turn sync on or
  resume it, enrol or remove passkeys, or sign an update. Enforced by
  `a_cli_token_syncs_saves_in_the_background_but_never_resumes_it`,
  `an_mcp_key_is_write_only` and `refused_without_a_live_token_and_on_a_read_only_hub` in
  `crates/mixtape-web/src/admin_api.rs`, and `e2e/journeys/distribute/cli-parity.spec.mjs`.
- Everything the hub's pages change can be changed from the terminal (`mxtp skills|
  instructions|memory|hooks|mcp|proposals|settings|sync`), through the same operations.
  Convention, helped by `Actor`: an operation the pages and the CLI share takes one.
- **Universal Import Parity:** Every item Mixtape surfaces as outside Mixtape (Skills,
  Instructions, Memory, Hooks, MCP, Subagents, Cookies, Artifacts — local or remote) must
  offer a clear UI import path alongside CLI parity (subject to passkey and security gates
  for executable or credentialed items), plus an explicit way to leave it outside when
  applicable. Convention, reinforced by route and browser journeys.
- A hub-run MCP server runs only walled off, out of sight of the hub's keystore, state,
  config, home and repos, and dies with its server; without a working bubblewrap none
  runs. Enforced by `crates/mixtape-gateway/tests/suite/sandbox.rs`,
  `e2e/journeys/security/hub-sandbox.spec.mjs` and, for the hub's unit not breaking
  bubblewrap, `crates/mixtape-hub/tests/suite/service_unit.rs`.
- Project skills belong to their project repo; Mixtape commits edits there (to `main`).
  Enforced by tests in `crates/mixtape-web`.
- Every front end that writes hooks refuses the same ones: the hub's editor and the CLI
  check a hook through `hook_ops::checked` (`hook_files::manifest_text`, `check_script`,
  the secret check); the built-in MCP server writes none of its own (decision 0109), and
  brings in only hooks found outside Mixtape, through `import::plan_bring_hooks` and
  `hook_repair` like the owner's Bring in. Enforced by the `core_mcp::write` tests in
  `crates/mixtape-web/src/core_mcp/write.rs` and
  `an_agent_brings_in_hooks_and_the_scripts_they_run_from_outside` in
  `crates/mixtape-web/tests/suite/core_mcp.rs`.
- Every state-changing route checks the passkey session and CSRF token (or, on
  `/api/admin/*`, a CLI token) before its handler runs, through the `change::Owner` and
  `admin_api` `Cli` extractors; the passkey ceremonies and the editor's save check by
  hand first. Convention for new routes; the extractor makes it the easy path.
- The `Tailscale-User-Login` header counts only on connections from tailscaled's user id.
  Enforced by `crates/mixtape-web/tests/suite/peer.rs` and `e2e/journeys/security/socket.spec.mjs`.
- A red line on a Machines card is a machine-level sync, trust, or I/O fault to fix on
  that machine, nothing else: notes to bring in go to Home's To review, hooks skipped go
  nowhere on Machines (decision 0089), and skill, instruction, subagent, or hand-configured
  MCP conflicts (unmanaged links, own folders, `mcp_by_hand`) belong on Home or their own
  Skills / Instructions / Hooks / MCP tabs rather than Machines; routed by each problem's
  kind when mxtp sends kinds and by its words for older builds and untyped `other`
  lines; a machine merely quiet reads as asleep or offline, in muted
  text (decision "Client versions, typed problem reports, and honest machine contact
  state"). Enforced by
  `machines_page_shows_only_machine_faults_never_imports_or_skipped_hooks`,
  `typed_problems_are_routed_by_their_kind_not_their_words` and
  `a_quiet_machine_is_asleep_unless_its_last_report_says_it_was_failing` in
  `crates/mixtape-web/src/views.rs`,
  `a_global_skill_its_only_project_shadows_shows_on_home_and_skills_not_machines` in
  `crates/mixtape-web/tests/suite/library.rs`, and
  `e2e/journeys/day-in-the-life/hooks-and-machines-day.spec.mjs`.
- `mixtape-core` stays pure. Enforced by
  `crates/mixtape-core/tests/suite/dependency_allowlist.rs`.
- The content scanner's fast paths never change an answer: each skip is a necessary
  condition of the check it skips, and a test-only copy of the plain scanner
  (`crates/mixtape-core/src/scan/oracle.rs`, `crates/mixtape-core/src/catalog/secret/oracle.rs`)
  must give the same flags and secret lines on the repo's files and on generated text
  seeded with every trigger. Enforced by the `the_fast_paths_change_no_answer_*` tests in
  `crates/mixtape-core/src/scan.rs`.
- What the hub's pages remember of the store (`crates/mixtape-web/src/snapshot.rs`,
  `crates/mixtape-fs/src/read_cache.rs`) never feeds what is sent or signed: building an
  update, the check before sending, delegation scope and the MCP key check read pinned
  commits from git, and the builds an update names are hashed afresh. A save through
  Mixtape is seen by the very next page, and the Settings and Machines pages never read
  the catalog. Enforced by `a_save_is_seen_by_the_very_next_request`,
  `a_read_begun_before_a_save_never_answers_after_it` and
  `the_light_pages_never_read_the_catalog` in `crates/mixtape-web/src/snapshot.rs`, and
  `the_page_cache_reads_the_store_as_a_fresh_read_would` in
  `crates/mixtape-fs/tests/suite/store.rs`; that release building takes no cache is convention.
- Release builds unwind on a panic, never abort: a save rolls back through
  `catch_unwind` (`crates/mixtape-fs/src/change.rs`), background sync survives a panicking
  check and each request's task is isolated. Their size comes from LTO, one codegen unit,
  `opt-level = "s"` and stripping instead, with the scanner, signatures, TLS (`aws-lc-rs`,
  for post-quantum key exchange), JSON and compression kept at `opt-level = 3` (root
  `Cargo.toml`). Enforced for root `Cargo.toml` by
  `crates/mixtape-core/tests/suite/dependency_allowlist.rs`; `readelf -S` on a release hub
  still shows `.gcc_except_table`.
- The docs describe the code. `crates/mixtape-core/tests/suite/architecture_map.rs` checks the
  crate tables and every repo path the living docs name; `node docs/build.mjs --check`
  checks internal links, MCP tool and CLI noun coverage, and that `docs/public/` matches
  `docs/content/` and `docs/assets/` (enforced locally by `scripts/check.sh` and via manual
  `workflow_dispatch` in `.github/workflows/ci.yml`); the rest is
  convention.

- No secret is compressed beside text another site can make the page reflect (BREACH):
  the CSRF token in a page is masked afresh in every answer (`auth::mask_csrf`), only
  requests the browser marks `Sec-Fetch-Site: same-origin` or `none` (or a client without
  the header and without the session cookie) get compressed answers (gzip; Brotli only for
  built-in files), and the gateway, the
  wake stream, tree packs, pairing, tokens, the setup link and a page showing a new secret
  are never compressed (`crates/mixtape-web/src/compress.rs`, `NoCompress`). Built-in
  files are versioned by content and cached for good; dynamic pages stay `no-store`.
  The page's own live parts (`data-live`, `data-poll`, `data-load` in
  `crates/mixtape-web/static/mixtape.js`) fetch only same-origin GETs and never run script
  from what they swap in, and every such form still works as a plain GET without script.
  Enforced by the tests in `compress.rs`, `crates/mixtape-web/tests/suite/wire.rs`,
  `e2e/journeys/security/headers.spec.mjs` and `e2e/journeys/security/live-swap.spec.mjs`.
- A cookie's value leaves the hub's vault only toward a hub-assigned sink's dedicated
  Chromium browser over UID-checked DevTools, never into git, HTML, a drawer, the admin
  JSON or a log. Source capture starts on a machine only with both keys: the owner's
  `Source`/`Both` role on the hub and its own local consent (`[cookies] source = true` in
  `client.toml`), while receiving as a sink (`Sink`/`Both`) is hub-controlled while Cookie
  Sync is enabled (decision 0110, amended by decision 00XX). In Allowlist mode (default),
  non-allowlisted domains and counts never leave a source device (an empty allowlist skips
  opening or decrypting browser databases entirely) and are dropped and pruned from hub
  state. The hub's own host and `__Host-mixtape` are never synced.
  Enforced by `crates/mixtape-web/tests/suite/cookies.rs` (canary values searched for in the
  answers and in every file under the hub's state) and the `.expose()` list in
  `crates/mixtape-gateway/tests/suite/expose_sites.rs`.
- An artifact never runs on the hub's origin with `allow-same-origin`, and the public
  artifact listener serves no hub route and reads or sets no cookie (decision 0111).
  Enforced by `crates/mixtape-web/src/artifacts/gate.rs`'s tests and
  `crates/mixtape-web/tests/suite/artifacts.rs`.
- An agent's publish never moves `live` on a public or shared artifact: it lands in
  preview for the owner to promote, and an agent never changes who sees an artifact.
  Enforced by `mixtape_core::artifacts::policy::may`, which the store checks on every
  change, and `crates/mixtape-web/tests/suite/artifacts_api.rs`.
- Artifacts are data: never in git, never in a signed update, never placed in a harness
  folder, never executable (blobs 0444, the mirror's folders 0555). Only the switch,
  `mixtape/artifacts.toml`, is in git. Enforced by `crates/mixtape-fs/tests/suite/artifact_mirror.rs`
  and the store's layout (`crates/mixtape-fs/src/artifacts/store.rs`); that nothing
  places them in a harness folder is convention.

## Direction
Build order: (1) read-only hub, (2) editing, (3) client service and local
app, replacing `~/Knowledge/bin/sync` and `link-agents`, (4) MCP list, gateway and
keystore. Each phase must work on its own. The hub is not tied to one machine.

Roadmap after that, in order:
- **Signed self-updating `mxtp`: built** (decision "Signed self-updating mxtp").
  An update the owner's passkey signs names each target's build by SHA-256
  (`Manifest::client_builds`, hashed from `<state>/dist/`); background sync carries them
  forward and machines refuse a delegated update that changes them. mxtp checks the
  digest before anything runs, swaps the build in under `~/.local/lib/mixtape/versions/`,
  keeps the previous one and rolls back on its own when the new one fails its first pass.
  Next: signing builds with a separate key, so the install script's first download needs
  no trust in the hub either.

- **Desktop app: first slice built** (decision "Tauri v2 desktop onboarding and tray
  app"). A tray icon and one window in `desktop/` pair a machine on first run and show how
  it syncs, by running mxtp. Its main window now shows the hub itself and signs in
  through a browser hand-off (decision "The desktop app shows the hub itself and signs in
  through the browser"); passkey taps stay in the system browser.
  Next: CI and release builds, a macOS bundle, start at login, and a `mxtp status
  --json` so the desktop stops reading mxtp's files itself.

## Debt register
Structure first, ranked by what it costs the next change (measured 2026-11-27 on the
skills work about to land):
1. Write logic lives in `mixtape-web`: about 3,300 lines of saving, importing, placing,
   instruction moves, update checks and pairing sit in modules whose entry points take
   HTTP types, and `mixtape-core` defines two ports so far. A second front end (Local Mixtape, an MCP
   server) would have to copy them. Fix in steps: split each module into operations with
   no axum types and pages; then move the operations behind traits in an application
   crate; then build `mixtape-testkit`. First moves, for Local Mixtape: the commit pipeline
   (`mixtape_fs::change`), the update review (`mixtape_fs::review`), and the "can act on
   it" rule (`OutsideSkill::actionable`), reusing `mixtape_core::catalog::secret`; they go
   to the application crate when it exists. The CLI API (`admin_api.rs`) is the third
   front end: it reuses the page operations through `change::Actor` instead of copying
   them, which is the first step done for those operations (skills, placements, memory,
   instructions, hooks, MCP servers, proposals, updates); the rest still take HTTP types.
   Artifacts (decision 0111) went straight to the target: `ArtifactStore`
   (`crates/mixtape-core/src/artifacts/port.rs`) is the core's first port, implemented
   in `mixtape-fs`, so its pages, API and MCP tools share one store and one policy.
   Cookie sync now follows the same pattern: `CookieStore`
   (`crates/mixtape-core/src/cookies/port.rs`) is the core's second port (metadata,
   policy, roles, and vault-absent domain operations only; cookie values never enter
   `mixtape-core`), implemented by `mixtape-web`'s `CookieHub`
   (`crates/mixtape-web/src/cookies/store.rs`), so `/cookies`, `/api/admin/cookies*` and
   `/api/cookies/policy` talk to `dyn CookieStore` while raw values stay quarantined in
   the hub's vault and `/api/cookies/sync`.
2. Eleven source files are over 800 lines; `mixtape-web`'s `views.rs`, `edit.rs` and
   `distribute.rs` are over 1,500 each and hold four or more jobs apiece.
3. Retired (decision "Unified hook validation, data-driven MCP schema, single commit
   pipeline, and auth extractors"): the editor's save goes through `mixtape_fs::change`
   like every other change, and `mixtape-keystore` and `mixtape-signer` now use
   `mixtape_fs::atomic`. Left: the grant check of decision 0038 is still called by hand
   after the session extractor.
4. Retired (same decision): handlers take `change::Owner` (passkey session and CSRF) or
   `admin_api`'s `Cli` (CLI token) as extractors; the passkey ceremonies in `edit.rs`
   and the editor's save, whose refusal keeps the owner's text, still check by hand.
5. `mixtape-hub`'s tests cover where its state folder is, the keystore commands and its
   systemd unit; configuration, the socket and first run have none, and the passkey
   ceremonies are tested only through the hub's pages.
6. Planned protections the architecture page lists as not built: builds signed with a
   separate key (machines already take a new mxtp only by a passkey-signed digest). (Tailscale WhoIs is no longer planned: it can't tie a request to a
   peer over a Unix socket. The hub checks the socket peer's user id instead.)
7. Retired: whole private files and `cap-std` directory writes are now consolidated in
   `mixtape_fs::atomic` (`write_atomic`, `write_private`, `private_dir`, `write_in_dir`),
   shared by `mixtape-fs`, `mixtape-keystore`, `mixtape-signer`, and `mixtape-hub`, with
   `Secret<T>` moved to `mixtape-core` so `mixtape-fs` no longer depends on
   `mixtape-keystore`.

Then the standing items:
- mxtp runs every minute (decision 0042), and also at once when `mxtp wake` hears
  of a newer update (decision "Instant sync wake over server-sent events"); the timer stays
  the fallback. Under systemd a start asked for while the timer's pass runs merges into it,
  so that update waits for a retry 20 seconds later (three at most) or the next minute.
  The hub keeps open streams in memory only, one task each. An idle run prints nothing, and a standing
  problem (an unreachable hub, a file left alone) is printed only when the set of problems
  changes (`pass::Said`, kept in `problems-said.json`); every report to the hub still
  carries them all. A problem whose wording changes each run (one naming a count) still
  prints each time, and `~/Library/Logs/mxtp.log` on a Mac is still never rotated.
- `mxtp daemon` (decision "Fast mxtp idle passes and warm apply daemon") runs the
  same passes from one long-lived process and remembers checked copies between them, but
  only a login that installs `deploy/mxtp-daemon.service` (or the plist) by hand gets
  it: the install script still sets up the minute timer, whose one-shot passes remember
  nothing. Its idle pass still runs three git commands (opening the knowledge copy and
  listing its tree for the hook check), and `?have=` costs a second fetch until
  mixtape-git's staging can take a partial pack.
- Reading trusts the `Tailscale-User-Login` header from `tailscale serve` (decision 0012),
  but only on connections from tailscaled's user id (`serve_uid`, root by default); writes
  need a passkey (0016). A process running as the hub's user can still reach the socket,
  but it can't claim a login there. It can still edit `hub.toml` or the hub binary and
  restart the hub, or write to the repos directly, so that account is still trusted. When
  tailscaled runs as the hub's own user, the check can't tell them apart (the hub warns
  at start). The check doesn't stop any process on the hub machine, another local user's
  included, from opening the hub's own Tailscale address: `tailscale serve` attaches the
  hub machine's login, which the installer puts in `allowed_logins`, so that process can
  read the hub and, in the first-run window, enrol the first passkey. Mitigations: a hub
  machine only the owner uses, or a Tailscale tag or separate login for it that isn't in
  `allowed_logins`.
- Passkey ceremonies, confirmation grants and a just-created CLI token waiting to be
  shown live in memory, so a hub restart in the middle of one means starting it again.
  Sessions are kept on disk (decision 0034) and name the passkey that opened them (decision 0038).
- Pages share reads of the store, slice by slice, for 3 seconds (decision "Parallel
  content scanner, sliced snapshot cache, and non-blocking gateway I/O"); saves through
  Mixtape mark them stale at once. A change made outside Mixtape shows once the watcher
  sees it: a poll of `lstat` every 2 seconds, not inotify (`notify` would need a licence
  exception in `deny.toml`). Past its 50,000 entries, a change further on waits for the
  3-second expiry, served stale meanwhile. The header's problem dot on Settings and
  Machines counts the last catalog read, so it shows none until a page has read one.
- The first-run window trusts any allowed Tailscale login while no passkey exists
  (decision 0018); finishing re-checks it (decision 0038), and the local app's first-run wizard
  takes onboarding over in phase 3.
- Saving runs `git` in project repos the owner also works in by hand; a save refuses when
  the file has other uncommitted changes, but can't stop the owner committing meanwhile.
- Links inside a repo are followed unless they point at a hidden file (`.env`, `.git`).
  For a skill mxtp installs, a link out of its own folder is followed only to a plain
  file (not a folder) inside the same repo or checkout, with no hidden part in its path
  (`mixtape_fs::library::installable_folder`). Stricter would be "only files git tracks";
  revisit when edits commit through Mixtape.
- Self-update (decision "Signed self-updating mxtp") replaces only what
  `~/.local/bin/mxtp` leads to; a machine installed some other way (a package, a build
  folder) is upgraded by hand. A machine upgraded by hand from a build without
  `last_client_builds` waits for one owner-signed update before it takes delegated ones.
  The hub can't show a build's version, only its digest. `update-state.json` remembers one
  swap, so a build rolled back and then a different broken one re-tries the first if an
  update names it again.
- A delegated update is accepted until its delegation expires by this machine's wall clock.
  On Linux a pass refuses a new delegated update while the kernel says the clock isn't
  synchronized (`mixtape_client::clock`, via `timedatectl`), and still takes owner-signed
  ones. Where nothing answers (macOS, containers without systemd) the clock is trusted as
  before; `MIXTAPE_SKIP_CLOCK_SYNC_CHECK` turns the check off for a machine that keeps time
  some way the kernel doesn't report.
- The fonts are cut down by hand with fonttools (`crates/mixtape-web/static/fonts/LICENSES.md`
  holds the recipe): a new weight under 400, a new numeric feature or a wordmark that
  isn't `MIXTAPE` needs them cut again. `crates/mixtape-web/tests/suite/wordmark.rs` catches the
  last; the others show only as a fallback rendering. The icon sprite is drawn at start
  and only gzipped, since the Brotli encoder now runs only at build time in this crate.
- Switches change at once and save in the background (`static/optimistic.js`, decision
  "Optimistic background updates and live skill placement toggles"). The status pill shows
  a generic message rather than each save's own words. A round's last save carries the
  touched parts of the page in its answer (decision "Immutable static assets, BREACH-gated
  compression, SVG sprites, lazy drawers, and POST fragment settles"); only pages
  `crates/mixtape-web/src/fragments.rs` doesn't draw still read the whole page again, and
  the hub draws the whole page to cut those parts out, so the saving is on the wire and in
  the browser, not on the hub. Background sync's push runs after
  the save answers (decision "Coalesced Live release worker, batched git reads, and cached
  delta tree packs"), so a save answers `sent` before its push lands; a failed push shows
  as a calm "Not synced yet" row on Home and the sync key turning amber, and the watcher
  retries it on a doubling pause (30 s up to 15 min). A save made while an earlier push
  runs answers `Saved` with no verdict. A page-level wake when the update lands would fix
  both.
- Background sync (decision 0108) trusts the hub more than per-update taps did: while it
  is on, anything that commits to the store repos (an agent through `/gateway/mixtape`, a
  CLI token, an outside commit, a clean GitHub auto-update) reaches every machine without
  the owner looking at it, hooks, scripts and MCP servers included, and an MCP server it
  carries runs on the hub's gateway at once. A prompt-injected agent with MCP write access
  can therefore get code run on the owner's machines. What still bounds it: the passkey
  list and the mxtp builds stay owner-signed, Pause sync ends it everywhere, every
  update is recorded in Settings → Updates, flagged GitHub updates still wait in To review,
  and hub-run servers stay walled off. Pairing doesn't record `last_client_builds`, so on
  a hub whose updates name builds a newly paired machine refuses background updates
  until the next owner-signed Send (Settings offers it while a build waits). A machine
  on an mxtp from before 0108 refuses a full-scope delegation (an unknown scope) and
  waits for an owner-signed Send or an upgrade.
- mxtp's Linux service runs with `ProtectSystem=strict`: only the home stays writable.
  A `project_roots` or `memory_store` folder outside the home gets a `ReadWritePaths=` line
  when the install script writes the unit (`mxtp sandbox-paths`); one added to
  `client.toml` later needs the script run again, which `mxtp status` says.
- One hook script and matcher can't serve every harness: Antigravity names tools
  differently (`run_command`, not `Bash`) and sends different JSON. For now `harnesses` in
  `hook.toml` limits a hook; per-harness matchers would fix it properly.
- Mixtape adds an `@` import to Claude's `CLAUDE.md` but has no way yet to remove it when a
  machine stops being managed.
- Machines install mxtp with `curl <hub>/install | sh -s -- <code>`; the hub serves
  builds it keeps in `<state>/dist/`, checked by SHA-256 in the script.
  `.github/workflows/release.yml` builds static Linux musl binaries (`mixtape-hub` and
  `mxtp`, x86_64 and aarch64) and macOS `mxtp` binaries (x86_64 and aarch64, built on
  GitHub's macOS runners because the TLS stack links Apple's Security framework) with
  `SHA256SUMS` and, on `v*` tags, GitHub build-provenance attestations. `deploy/get.sh`
  and `deploy/install.sh --download` resolve the latest release tag once and check
  `SHA256SUMS` from that release (catching corrupted or mismatched files; the trust root
  is the repository's release and `deploy/get.sh` on `main`). Builds aren't signed with a
  separate owner signing key yet, and the installers don't check attestations
  automatically. Once paired, a machine takes a newer mxtp only from an update the
  owner's passkey signed, by digest (decision "Signed self-updating mxtp"). macOS
  clients run from a launchd agent instead of a systemd timer (decision 0033).
- The hub's systemd unit has no file-system sandbox (no PrivateTmp or ProtectSystem): in a
  user service each such setting maps only the hub's user into a user namespace, so
  `/usr/bin/bwrap` looks owned by nobody and the gateway's "root's alone" check refuses it
  (decision "Remove SSH from the hub"). The hub runs as its own user, who can't write
  `/usr` or `/etc` anyway, so little is lost. Restoring it needs that check to accept the
  overflow owner when root isn't mapped, which also accepts any other user's file there.
- Harness folder paths in `mixtape-harness` for Claude Code and Codex come from the existing
  `link-agents` script, not from each harness's docs (Amp, Muse and Herdr were checked,
  decision 0021; Grok Build, 0022; OpenCode, Pi, Cursor, Gemini CLI, Copilot CLI and Kiro,
  00XX). Kiro's rows are documentation only: its agent engine needs a sign-in to run.
- The placement search (`placement::search`) tries every set of folders and gives up past
  16 distinct ones; the home layouts now name 15. The next agent with its own folder needs
  the search bounded another way, or the simple pass decides alone.
- Skill placements (decision 0027): bringing in items seen only on other machines needs
  Local Mixtape or a reviewed upload, since the hub reads only its own machine. A wanted
  agent can still get a skill from two folders it reads when the cheapest set of folders
  overlaps (OpenCode reads both `~/.claude/skills` and `~/.agents/skills`, as before
  0027); harnesses show the copy once by name, but it is untidy. `mixtape/placements.toml`
  is rewritten by Mixtape, so comments in it are lost.
- The content scanner (decision 0077) uses
  short pattern lists, so a reworded injection passes unflagged, and it reads only what
  Mixtape holds (not agents' own files outside it). Its secrets come from
  `mixtape_core::catalog::secret`, which is tuned for scripts: in prose it misses a key
  without a known shape written as `name = value` with spaces and no quotes, and a long
  random string with no known prefix. Mixtape's own install command
  (`curl <hub>/install | sh`) is flagged wherever a note or skill quotes it; that is the
  pattern working, not a false flag.
- Slash commands and subagents (decision 0078): the hub has no Commands or Subagents pages yet,
  the check before sending doesn't list a command or subagent that can run something by itself
  (`Definition::runs_by_itself` is ready for it), and mxtp's report from other machines
  doesn't name the ones outside Mixtape there. Antigravity's, Muse's, Cursor's, Gemini CLI's,
  Copilot CLI's and Kiro's commands/subagents aren't written yet.
- The check before sending (decision 0040) covers hooks, trusted passkeys and files the
  content scanner flags. Phase 4's
  local MCP servers (`mcp.toml`) run by themselves too and join the "runs by itself"
  group in `mixtape_fs::review`.
- Frontmatter is parsed with `serde_yaml_ng`, which sits on `unsafe-libyaml`, now
  unmaintained (RUSTSEC-2024-0449, ignored in `deny.toml` with its reason). A YAML parser
  in safe Rust would remove the ignore.
- Hub-run servers run walled off in bubblewrap (decision "Hub-run servers run walled
  off"), but their network is the hub's own. Every service on the machine's loopback is in
  reach (here: a Chromium remote-debugging port, which gives full control of that browser,
  T3 Code's server, `sshd`, `adb`), as are the LAN and the tailnet; and a request from the
  hub's own node through `tailscale serve` carries the owner's login, so a server can read
  the hub's pages. A server can also listen on loopback, LAN and tailnet addresses and bind
  abstract Unix sockets (it shares the hub's network namespace), and it shares the hub
  user's kernel keyrings. Two fixes, each worth doing: a private network namespace whose
  only way out is filtered, either an egress proxy in the hub (CONNECT over a socket in the
  server's folder, refusing loopback, private, link-local, CGNAT/tailnet and the machine's
  own addresses after resolving) or pasta with `--no-map-gw` where installed (which still
  leaves the tailnet open); and, once `tailscale-whois` lands, the hub recognising a request
  from its own node and asking for a passkey session before showing pages to it, which
  closes "reads the hub's pages" for every local process, walled or not. There is no
  seccomp filter beyond the hub unit's.
- The hub's own memory is kept small by settings, not measured by a test: four tokio
  workers, at most 16 MiB of kept tree packs, and in its unit two malloc arenas, early
  trim and no transparent huge pages (`deploy/mixtape-hub.service`; the verify skill reads
  the live hub's RSS). The malloc variables act only on a glibc build; the static musl
  release hub ignores them. Built-in files are still Brotli-compressed at start, at the
  largest window whatever the file's size, so the hub still carries a Brotli encoder;
  compressing them at build time would drop both.
- Hub-run servers share the hub unit's `TasksMax=512` and `MemoryMax=2G`, enough for
  several node servers, but one that misbehaves can still starve the hub. A slice or
  per-server limits would separate them.
- A command found as a mise or asdf shim doesn't see the installs it leads to, and mise
  then downloads the tool again into the server's own home (about 446 MB for `npx` or
  `uvx` through a shim). The owner should name the install's own path; the MCP page could
  say so when a command resolves to a shim.
- A folder named in a hub server's arguments is shown whole; a socket inside it (not named
  itself) stays reachable through the read-only mount.
- The hub-run walls compare paths after following links, so they can't see a second mount
  of the same folder, a hard link, or a case-folding filesystem. They also assume an
  absolute `HOME` (systemd always sets one); a hub started by hand with a relative one
  starts no hub server rather than a walled one. The hub keeps bubblewrap's path as
  given, so a link to it is followed at every start; keeping the resolved path, and
  moving a server's old home aside before wiping it, are one-line changes.
- The gateway's message checks are spread across a few places; one strict validator (a
  string method, a reply carrying a result or an error and nothing else) would replace
  them. Until then a message without a string method passes as a reply, notifications
  pass with any params, a bodiless GET or DELETE carries the `Mcp-*` headers unchecked,
  integers wider than 64 bits are rewritten as floats, and a failing answer loses the
  server's own error text.
- A JSON-RPC error inside a successful answer is passed on as the server wrote it; a
  server that repeats its key there would show it to the agent.
- A key set with `mixtape-hub keystore set` while the hub runs reaches its hub-run servers
  only at their next start; the MCP page's Set and Replace restart them at once.
- The gateway has no per-token rate or concurrency limit and no upstream timeout beyond
  the connect timeout; the use log keeps the last 500 entries, so a flood can push older
  ones out (while its writer is behind, repeated refusals fold into one entry and past
  1,000 waiting entries uses are counted, never dropped unsaid). The stdio bridge holds at
  most 1,024 calls waiting for one child and answers more as busy; a call its caller gave
  up on frees its place within 30 seconds.
- `crates/mixtape-gateway/tests/suite/expose_sites.rs` matches `.expose()` as text; a call written
  another way (a method path, a line break) would get past it.
- Codex and Antigravity get no hub or remote servers: they take a bearer token only inline
  or from their environment, and Mixtape writes tokens only by file reference. A stdio bridge
  in mxtp (`mxtp mcp-proxy <server>`, reading the token file itself) would reach them.
- Bring in with its key edits Pi's, Antigravity's and Codex's own files; `OpenCode`'s keep
  comments and Claude Code's `~/.claude.json` is never edited, so those move by hand.
- mxtp learns what the hub holds for its gateway token from each `/api/release`
  answer (a hash, decision "mxtp replaces a gateway token the hub no longer holds") and
  fetches a fresh one when the hub no longer holds its own; a revoked token is reported,
  never replaced, until the machine is paired again. The files stay when no gateway server
  is meant for the machine, and after a revocation, so agents get 401 rather than a
  missing file.
- `mixtape-web::gateway`'s tests reuse `distribute.rs`'s test hub (`SendHub`), which is now
  `pub(crate)`; a shared test hub belongs in `mixtape-testkit`.
- A 2026-07-28-only client (no `initialize` fallback) can't use a hub-run server: the bridge
  speaks the `initialize` handshake to its child. Remote servers pass either version.
- The hub's hook editor rewrites `hook.toml` from its fields, so comments in it are lost
  (as with `placements.toml`). The hub checks a subagent's frontmatter before saving it,
  mxtp doesn't (decision 0028): a definition made outside Mixtape with a bad header
  still links, and the hub lists it with the reason. The Subagents page and Home's
  Subagents tile read `<knowledge>/agents` on every request rather than the shared
  snapshot; cheap at today's sizes (500 files at most).
- The hook editor edits Global hooks only; a project's hooks (`.agents/hooks`) are edited
  in its repo by hand. Its secret check is the script detector Bring in uses, with the same
  known gaps (listed below).
- Every git process runs with `maintenance.auto=false`, so the hub's repos and machines'
  copies never repack on their own; nothing runs `git maintenance` or `gc` for them yet.
  Fine at today's sizes; a weekly `git maintenance run` per repo would bound it.
- Each update still reads every project's remote (`remote_url`, two git processes per
  project); a hub with many projects pays for each on every background-sync save.
- MCP slice 1 (decision 0055) writes local servers for Claude Code, Codex, OpenCode, Pi and
  Antigravity only; Amp (`amp.mcpServers`), Muse (`mcpServers` in its `settings.json`) and
  Grok Build (`[mcp_servers]` in `.grok/config.toml`) come later. OpenCode's MCP format
  hasn't been run against OpenCode yet (Claude Code, Codex, Pi and Antigravity have, with
  `e2e/lib/mcp-probe.mjs`).
- In Claude Code, Mixtape's servers come from a plugin, so their tools are named
  `mcp__plugin_mixtape-mcp_<server>__<tool>`, not `mcp__<server>__<tool>`; permission rules
  or prompts naming the old form need updating.
- A server the owner also set up by hand is only reported: the owner must remove their
  copy themselves (Claude Code otherwise runs both). Mixtape never writes `~/.claude.json`.
- Servers that need a key can't be managed by Mixtape until the keystore and gateway arrive;
  they stay in each agent's own settings. The key detector errs towards "secret", so an
  ordinary long value can be refused; the owner renames or moves it.
- The MCP checks read text, so they have known edges, all within the decision's "What this
  can't see": the key detector reads comments line by line (not after a multi-line
  string's close, and an unquoted flag and value inside a comment); a repo is recognised by its common remote URL forms (not host aliases,
  `insteadOf` rewrites or checkouts with no `.git` folder); inline code is flagged only
  when the shell or interpreter is the command itself (not behind a wrapper such as
  `timeout` or `xargs`, or in a `data:` URL); and the check page escapes control and bidi
  characters but not every invisible one. Each is a small, separate fix.
- "Outside Mixtape" on the MCP page reads only the hub's own machine; servers set up by hand
  on other machines show only as "also set up by hand" in the grid.
- Codex drops Mixtape's `# mixtape:` marks when it rewrites `[mcp_servers]` itself, so mxtp
  keeps its own record (`~/.local/state/mixtape-client/codex-mcp.json`). A lost record makes
  Mixtape's tables read as the owner's (reported, never overwritten) until removed by hand.
- Per-agent skill switches rely on marks in each agent's file (`mixtape:` keys in Claude
  Code's and Pi's JSON, comments in Codex's TOML and OpenCode's JSONC). If an agent
  rewrites its file and drops the mark (Claude Code's `/skills` menu rewriting
  `settings.local.json`, OpenCode saving an `opencode.json`), Mixtape's "off" entries read as
  the owner's and stay off. Not yet checked against those rewrites; the fix would be
  mxtp remembering what it wrote.
- Updating one of mxtp's copies renames the old tree aside and checks out a fresh one in
  its place, so for that moment (about 20 ms, seconds with thousands of files) links into it
  point at nothing. Checking out into a hidden staging folder and renaming it into place
  would remove that gap.
- The rule for what may be installed from a repo is written twice over two inputs: mxtp
  checks files on disk (`mixtape_fs::library::{installable_file, installable_folder,
  links_in}`), the check before sending checks git tree entries (`mixtape_fs::review`, used
  by the hub and Local Mixtape).
  They agree today by tests on each side; one pure verdict over a list of entries (path,
  kind, mode, where a link leads) in `mixtape-core` would let both use it.

- Deletes have two planners: `skill_ops::plan_delete` (skill pages, bulk) also drops the
  `skills` CLI's lock record, but Tidy up's Keep in a project (Global's copy goes) and Keep
  in Global (the project's copy goes) write their own removals and leave any lock record.
  One delete planner shared by both would fix it.
- Deleting a memory note or hook, and Tidy up's drops, refuse anything git ignores (it
  couldn't be undone), and `change::run` puts back a removal git had nothing to record.
  The skill page's delete and move (`skill_ops`) still take files git ignores inside a
  folder that git also tracks, unrecorded.
- A project named `global`, `private` or `public` shares an address with Global's items:
  hook delete refuses `global`, but a skill switch at `/skills/private/<name>` changes
  Global's skill of that name. Reserving those names in `mixtape_fs::discover_projects`
  would fix it at the source.
- A Private and a Public skill of one name share one `[global.<name>]` entry, so one
  switch changes both (Tidy up keeps a dropped twin's entry for the other).
- Tidy up's Keep in <project> deletes Global's copy, which every agent and other projects
  use; the page doesn't say who else loses it. The owner's call.
- If the machine stops while mxtp writes an update that adds a symlink, recovery compares
  the half-written tree with the old HEAD only and can take the new link for a save it
  can't keep, so the skill stays missing and updates are refused until the owner steps in.
  The fix: record the new commit in `mixtape-undo` and count a path as a save only if it
  differs from both commits.
- A stop between the index rename and the `.git` rename can leave a stray
  `index.mixtape-old` after put-back, and the next pass then points the owner at the live
  copy. The fix: when a tree is put back, put back its index and remove `mixtape-undo`.
- `mixtape-web` `remote::tests::a_hung_install_is_stopped` is flaky: it relies on 300 ms.
- Hooks carry only the script their command runs; a script using a file beside it is kept
  on the hub's machine, files it opens by other paths aren't seen, and the line reader
  refuses rather than guesses, so some hooks that would work elsewhere are limited to the
  hub's machine. `~/.config/<x>` paths in a hook's command mark it as a tool's
  (`hook_owner`), so such a hook isn't offered.
- Bring in follows a link to a script in the home (`canonicalize`) and copies the file it
  leads to only when that is a regular file in the home; whether a link should be carried
  at all, or refused, is still open.
- Reading a script to carry opens it by path after checking it, not with a no-follow,
  non-blocking open, so a file swapped for a link or a FIFO in between is read as found.
- Left by the last review of the script checks: without the hyphenated-words exemption,
  config lines under key names are refused (`api_key_header = "x-api-key"`,
  `credential_helper = "git-credential-manager"`); `os.environ.setdefault(…)`, upper-case
  `R`/`B` and `rf`/`fr` string prefixes, `${KEY:- value}` and Ruby `config[:k] =` are
  missed; `password = r"C:\…"` is flagged; `names_folder` is over-cautious on other
  variables' paths, comments and import words; `{word}` inside a real value reads as a
  template; and `mixtape-web::review` reads a hook's script twice.
- The script secret check and the check for files beside a carried script are best-effort
  guards, kept to the corpus in `crates/mixtape-core/tests/suite/script_secrets.rs`. Shapes known
  to get past them: keys passed positionally or through a library call
  (`Client("…", "…")`, `server.login(…)`, `TeleBot("…")`, `HTTPBasicAuth`,
  `setdefault`, argparse `default=`, `config.get(…, "…")`), a key in a CLI flag with a
  space (`--api-key VALUE`) or after `docker login -p`, `redis-cli -a`, `sudo -S`,
  base64-encoded credentials, short or word-only passwords (`letmein`, passphrases with
  spaces), keys of providers without a known prefix (`gsk_`, `tk_`, `pypi-`, `o.`), keys
  in a heredoc's INI body, an unquoted YAML value holding a `.`, a ruby `=>` hash, a
  bcrypt hash and a public key line (taken for keys). For files beside a script: a 2-letter
  module (`from db import x`), `require('./config')` resolving to `config.json`, a script
  run after `cd`, globs (`*.sh`), names built from `$0`, `joinpath`, names held in a
  variable, and a `.env` beside it.
- A carried script's use of files beside it is found by name and by import lines only:
  a package folder beside it (`import rules` with `rules/__init__.py`) and imports by
  string (`importlib.import_module("guardlib")`) aren't seen, so such a script is carried
  without them.
- The hook refusals read with the update (an empty `machines` list, a `run.sh` calling a
  copy not in its folder, a script that isn't executable) are printed by every pass, every
  minute, unlike "skipped here", which is said once.
- A wrapper is recognised only with a plain `#!/bin/sh`, `#!/bin/bash` or `env sh|bash`
  shebang; one with options (`#!/bin/sh -e`) or more than one command line isn't read, so
  mxtp doesn't check what it runs.
- `mixtape-client` tests `run.rs` `a_dry_run_changes_nothing` and
  `a_dry_run_shows_subagent_links` are flaky under load: git refreshes the public-skills
  copy's index while the test compares it.
- Machines fetch each pinned tree from the hub (decision 00XX), so a new owner needs no
  remote. Claude Code's notes written on other machines now come back as proposals
  (decision "Hub proposals storage and cross-machine memory return"); notes an agent
  writes straight into Knowledge's `memory/` on another machine still need its remote. Each tree the hub sends a copy is still a full
  pack: the hub sends only what's new for `?have=<tree>` and mixtape-git can unpack that
  onto a copy (`import_verified_pack_onto`), but mxtp doesn't ask yet. Nothing prunes
  old packs: a copy grows by about one tree per update;
  `git gc --prune` in a copy every so many updates would bound it. mxtp builds from
  before decision 00XX can't read a manifest whose source has no remote, so update those
  machines before sending from a repo without one.
- Proposals live in one JSON file, rewritten whole on each change; the caps (20 open per
  machine, 200 on the hub, 100 decided) keep it small, but a store per machine would be
  needed for more. Home stops saying "N notes on <machine> aren't in Mixtape yet" for a
  machine once it has sent any note, so a note it held back (a key, over 1 MB) shows only
  in that machine's log. Skill, subagent, hook and edit proposals have a review page
  (`/proposals`) but nothing on a machine sends them yet, so no journey drives them.
- Global skill lock records (`.skill-lock.json`, v3 for `npx skills`) still live outside
  git on the hub machine only (`$XDG_STATE_HOME/skills/.skill-lock.json` or
  `~/.agents/.skill-lock.json`). The hub updates that file atomically on add/update so the
  CLI stays in sync, while auto-update switches live in git (`mixtape/placements.toml`),
  but moving the hub to a new machine or inspecting tracked global skills from another
  machine doesn't carry `.skill-lock.json` through git. Whether global lock records should
  also live inside `<knowledge>` (e.g. `mixtape/skill-sources.toml` or mirroring into
  Knowledge) is an open question.
- A current mxtp sends each problem's kind (`Report::problem_items`), and the hub
  routes by it (`views::reported_lines`). Reports from mxtp builds before protocol 2
  carry only English sentences, which the hub still reads by substring
  (`views::classify_client_message`, and `views::paired` for a refused delegated update);
  a test pins those wordings to `mixtape-client`'s source, and an unknown line counts as a
  fault. The fallback goes once no paired machine runs a build older than protocol 2. On
  the client, kinds are attached where a problem is found, by its words in a side list
  (`pass::Outcome::kinds`); most problem sources still return plain strings and are typed
  `other` (a fault), which is right for routing but loses detail. Typed problem lists all
  the way down would remove the side list.
- The hub learns a machine couldn't reach it only from the report after the outage, so a
  machine that never gets through again reads as asleep or offline unless its last report
  had just come back from failing (decision "Client versions, typed problem reports, and
  honest machine contact state"). `NetErrorKind` is read from the network library's error
  text for DNS and TLS, which a library upgrade could reword; `http::tests` checks each
  kind against real sockets.

- The desktop app (`desktop/`) reads three of mxtp's files itself, mirroring the few
  fields it shows (`desktop/src/status.rs`), and tells a fault from a note in
  `last-update.json` by mxtp's words, since that file keeps problems as plain text. A
  `mxtp status --json` carrying typed problems would make mxtp the only reader.
  Its stylesheet repeats the hub's tokens from `crates/mixtape-web/static/mixtape.css`
  (one window doesn't need the hub's 80 KB), so a token change is made in both; its fonts
  and mark are the hub's own files. Opening the browser by hand (`desktop/src/browser.rs`)
  has no Windows build to test it on. It isn't
  in CI, `cargo deny` or the release workflow yet, and pairing from the window doesn't
  install the background services (the dashboard says so; the install script does).

## Open decisions (the owner's)
- When the write logic moves out of `mixtape-web`, does it go into `mixtape-core` or a new
  application crate? The allowlist test assumes the core stays free of I/O crates.
- Should global skill lock records (currently in the out-of-git `.skill-lock.json` on the
  hub machine for `npx skills` compatibility) also move into `<knowledge>` so moving hubs
  preserves upstream tracking without copying local state?

## Keeping this true
Change this page and `documents/architecture.md` in the same commit as the code that
moves a crate, a boundary or an invariant, and update `docs/content/` (rebuilding with
`node docs/build.mjs`) and `crates/mixtape-client/assets/mixtape-skill/SKILL.md` in the
same commit as any user- or agent-facing change.
`cargo test -p mixtape-core` runs the map test, `node docs/build.mjs --check` verifies
the public docs, `scripts/check.sh` runs both locally, and `.github/workflows/ci.yml`
remains available for manual `workflow_dispatch` runs.
