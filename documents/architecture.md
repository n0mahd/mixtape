# Architecture

The target is hexagonal, kept lean: a pure core with ports, adapters in their own crates,
and two binaries that wire them together (decision 0007). The code is part of the way
there. This page marks what is **built** and what is **planned**; a planned item protects
nothing yet, so never rely on one. `crates/mixtape-core/tests/suite/architecture_map.rs` fails
when this page and the code disagree about which crates exist or which paths it names.

## Start here
| Task | Read first |
|---|---|
| What Mixtape protects and where that stops (keys, passkeys, agents, the hub machine) | `documents/security.md` (user-facing), then the decision records it names |
| A page or form in the hub | `crates/mixtape-web/src/lib.rs` (routes), then the handler's module and `crates/mixtape-web/templates/` |
| Saving an edit as a commit | `crates/mixtape-web/src/edit.rs` (locates the file, then the one pipeline), `crates/mixtape-fs/src/change.rs`, `crates/mixtape-git/src/lib.rs` |
| Sign-in, sessions, passkeys | `crates/mixtape-web/src/auth.rs`, `crates/mixtape-signer/src/lib.rs`, the desktop app's browser hand-off in `crates/mixtape-web/src/app_signin.rs`; who a request is from: `crates/mixtape-tailscale/src/lib.rs` |
| Sending an update | `crates/mixtape-web/src/distribute.rs`, `crates/mixtape-web/src/distribute/worker.rs` (background sync's rounds: check and sign under the lock, push, store; the watcher for outside commits), `crates/mixtape-web/src/delegation.rs` (background sync's full-scope delegation, pause and resume, the sync key's state), `crates/mixtape-web/src/release.rs`, `crates/mixtape-core/src/release.rs`, `crates/mixtape-fs/src/review.rs` (what an update changes, for the check before sending and Local Mixtape) |
| Pairing and installing on a machine | `crates/mixtape-web/src/distribute.rs`, `crates/mixtape-web/src/qr.rs` (inline SVG pairing QR code for iPhone), `crates/mixtape-web/src/clients.rs` (who a paired machine is), `crates/mixtape-web/src/install.rs`, `crates/mixtape-client/src/ssh.rs` (`mxtp machines add`) |
| What mxtp does on a machine | `crates/mixtape-client/src/pass.rs` (one run), `crates/mixtape-client/src/self_update.rs` (swapping in the mxtp build the owner signed, with rollback), `crates/mixtape-client/src/scope.rs` (what a delegation's scope lets an update change), `crates/mixtape-client/src/clock.rs` (whether the clock can judge a delegation's expiry), `crates/mixtape-client/src/plan.rs`, `crates/mixtape-client/src/apply.rs`, `crates/mixtape-client/src/warm.rs` (what a long-lived mxtp remembers between passes, in memory only), `crates/mixtape-client/src/daemon.rs` (`mxtp daemon`: one pass at a time, every minute and when poked), `deploy/mxtp-daemon.service` (opt-in) |
| How a machine hears of a new update at once | `crates/mixtape-web/src/events.rs` (`GET /api/events`: the newest number only), `crates/mixtape-client/src/wake.rs` (`mxtp wake`, which pokes the daemon's socket or starts a pass with a fixed command), `deploy/mxtp-wake.service` |
| How open hub pages live-refresh with zero polling | `crates/mixtape-web/src/ui_events.rs` (`GET /ui/events`: owner-only monotonic generation counter `{"gen":N}`), `data-ui-gen` in `crates/mixtape-web/templates/base.html`, and the visibility/focus listener in `crates/mixtape-web/static/mixtape.js` |
| How a machine gets the pinned files | `crates/mixtape-web/src/trees.rs` (hub side, with `?have=` delta packs and the cache of verified packs), `crates/mixtape-client/src/sources.rs` (machine side), the pack and tree-validation functions in `crates/mixtape-git/src/lib.rs` |
| How one agent's config is written | `crates/mixtape-harness/src/lib.rs` and that format's module; golden files in `crates/mixtape-harness/tests/` |
| MCP servers | `crates/mixtape-core/src/catalog/mcp.rs` (rules), `crates/mixtape-core/src/catalog/secret.rs` (the one key detector), `crates/mixtape-fs/src/mcp.rs` (parsing, editing `mcp.toml`, scanning agents' own configs, `Unpinned`: which repo a path lives in), `crates/mixtape-fs/src/gitconfig.rs` (a checkout's remotes, read from `.git`), `crates/mixtape-harness/src/mcp/` (formats, and `outside.rs` reading agents' own servers), `crates/mixtape-client/src/plan/mcp.rs` (mxtp), `crates/mixtape-web/src/mcp.rs` (the page), `crates/mixtape-fs/src/review/mcp.rs` (the check before sending) |
| Reading the store and agent folders | `crates/mixtape-fs/src/catalog.rs` (scans run in parallel after the walk), `crates/mixtape-fs/src/harness.rs`, `crates/mixtape-fs/src/read_cache.rs` (the hub's scanner and folder-digest memo, the page watcher's fingerprint, and background sync's refs-only `commit_fingerprint`) |
| How the hub's pages share reads of the store | `crates/mixtape-web/src/snapshot.rs` (slices, generation, watcher), `AppState::snapshot`, `catalog`, `frame` and `machine_facts` in `crates/mixtape-web/src/lib.rs` |
| The content scanner and its flags | `crates/mixtape-core/src/scan.rs` (the checks and their fast paths; secrets go to `crates/mixtape-core/src/catalog/secret.rs`, its prefilters in `crates/mixtape-core/src/catalog/secret/quick.rs`; the test-only plain versions in `crates/mixtape-core/src/scan/oracle.rs` and `crates/mixtape-core/src/catalog/secret/oracle.rs`), `crates/mixtape-fs/src/catalog.rs` (each item's flags), `crates/mixtape-web/src/flag_acks.rs` (owner-only, SHA-256-pinned alert dismissals in `<state_dir>/flag-acks.json`), `crates/mixtape-web/src/views.rs` (`Risk`), `crates/mixtape-fs/src/review.rs` (`flagged_files`), `crates/mixtape-web/templates/risk.html` |
| Where a skill goes (agents, projects) | `documents/skills.md`, `crates/mixtape-core/src/catalog/placement.rs`, `crates/mixtape-harness/src/placement.rs`, `crates/mixtape-web/src/skills_place.rs` |
| A change that touches several files | `crates/mixtape-fs/src/change.rs` (the pipeline every save calls), `crates/mixtape-web/src/change.rs` (the hub's `Owner` extractor, session and CSRF, and the answer), `crates/mixtape-fs/src/library.rs` |
| Writing a whole file outside a repo (state, config) | `crates/mixtape-fs/src/atomic.rs` (`write_atomic`, `write_private`, `private_dir`, `write_in_dir`, `read_capped`), `crates/mixtape-fs/src/safe_path.rs` (`check_no_symlinks_along`, `read_bounded_regular`, `patch_json_object_atomic`) |
| Per-agent skill switches | `crates/mixtape-harness/src/switches.rs`, `crates/mixtape-harness/HARNESSES.md` |
| Slash commands and subagents | `crates/mixtape-harness/src/commands.rs` (formats), `crates/mixtape-client/src/defs.rs` (mxtp), `crates/mixtape-core/src/catalog/definition.rs` |
| Creating, moving, deleting skills | `crates/mixtape-web/src/skill_ops.rs`, `crates/mixtape-web/src/library_pages.rs` |
| Editing hooks and subagents | `crates/mixtape-web/src/hook_ops.rs` and `crates/mixtape-web/src/subagent_ops.rs` (the changes, no axum types), `crates/mixtape-web/src/hook_pages.rs` and `crates/mixtape-web/src/subagent_pages.rs` (the pages), `crates/mixtape-fs/src/hook_files.rs`, `crates/mixtape-fs/src/subagents.rs` (file rules) |
| Deleting memory notes and hooks | `crates/mixtape-web/src/memory_ops.rs`, `crates/mixtape-web/src/import.rs` (`delete_hook`) |
| Editing, adding, renaming a skill's files | `crates/mixtape-fs/src/skill_files.rs`, `crates/mixtape-web/src/skill_files.rs` |
| The look: design system, theme switch, folding, (i) popovers | `documents/design.md`, `crates/mixtape-web/static/mixtape.css`, `crates/mixtape-web/static/mixtape.js`, `crates/mixtape-web/templates/base.html` |
| Switches that change at once and save in the background | `crates/mixtape-web/static/optimistic.js` (the `data-optimistic` forms, the queue, the status pill), `crates/mixtape-web/src/change.rs` (`Done`, the JSON answer), `crates/mixtape-web/src/fragments.rs` (the parts of the page a save's answer carries) |
| Built-in files, their versioned URLs and the icon sprite | `crates/mixtape-web/src/assets.rs` (`/static/<version>/<name>`, cached for good; `url()` for templates; the `icons.svg` sprite built from `crates/mixtape-web/src/icons.rs`), `crates/mixtape-web/build.rs` (minifies the text files with `crates/mixtape-web/build/minify.rs` and compresses them with Brotli and gzip at build time; `crates/mixtape-client/build.rs` minifies Local Mixtape's copy), `crates/mixtape-web/static/fonts/LICENSES.md` (how the fonts are cut down) |
| Parts of a page that refresh themselves (filters, polled lists, parts loaded after the page) | the `data-live`, `data-poll` and `data-load` helper in `crates/mixtape-web/static/mixtape.js`; `e2e/journeys/security/live-swap.spec.mjs` |
| Compression of pages and its BREACH walls | `crates/mixtape-web/src/compress.rs` (the gate, the never list, `NoCompress`), `mask_csrf` and `csrf_matches` in `crates/mixtape-web/src/auth.rs` |
| A skill row's drawer, fetched when opened | `skill_drawer` in `crates/mixtape-web/src/lib.rs` (`/skills/{home}/{name}/drawer`), `crates/mixtape-web/templates/skill_drawer.html`, `ListPlace::lazy` in `crates/mixtape-web/src/skills_place.rs`, the loader in `crates/mixtape-web/static/mixtape.js` |
| Installing the hub as an app (PWA) | `crates/mixtape-web/static/manifest.webmanifest`, `crates/mixtape-web/static/sw.js` (served at `/sw.js` by `service_worker` in `crates/mixtape-web/src/assets.rs`; caches nothing), the install code in `crates/mixtape-web/static/mixtape.js` |
| Home: Get started, tiles, To review | `crates/mixtape-web/src/home.rs` (Get started), `crates/mixtape-web/src/views.rs` (`overview`), `crates/mixtape-web/templates/overview.html` |
| What a machine reports: Machines faults vs Home's To review | `crates/mixtape-core/src/distribution.rs` (`Report`, `ProblemKind`, `PROTOCOL_VERSION`), `crates/mixtape-web/src/views.rs` (`reported_lines`, then `classify_client_message` for older builds; `paired`, `machine_notes`; `ClientNote::headline`, a fault in a few words; decision 0089), `crates/mixtape-web/src/clients.rs` (each machine's build and protocol), `crates/mixtape-web/templates/machines_list.html` |
| How mxtp reaches the hub, and says when it can't | `crates/mixtape-client/src/http.rs` (`net_error_kind`, `Unreachable`), `crates/mixtape-client/src/pass.rs` (`said`, the contact state in `State`), `crates/mixtape-client/src/entry.rs` (clearing a reported outage) |
| What machines send back (proposals, Claude Code's notes) | `crates/mixtape-client/src/memory_return.rs` (mxtp), `crates/mixtape-core/src/proposal.rs` (rules), `crates/mixtape-web/src/proposals.rs` (store and machine API), `crates/mixtape-web/src/proposal_review.rs` (Import, Decline), `crates/mixtape-web/templates/from_machines.html` |
| Dreaming (3-way `Off`/`Suggest`/`On` scopes, Instruction Pruning, built-in `dream` skill, session counter, headless runner & scheduler) | `crates/mixtape-core/src/dream.rs` (pure policy `mixtape/dream.toml` with `DreamScopes`, cadences, allowlisted `DreamAgent`, Decision 0109 `check_skill_auto_apply`, report wire types), `crates/mixtape-web/src/dream.rs` (hub `/settings/dream`, backwards-compatible `/memory/dream`, `/api/dream/status`, `/api/dream/report`, pure `apply_admin_patch` for `/api/admin/dream`, bounded secret-masked run store), `crates/mixtape-web/src/edit/settings.rs` (Settings → Dreaming panel loaded via `s.machine_facts()`, never `s.snapshot()`), `crates/mixtape-client/src/builtin_dream.rs` and `crates/mixtape-client/assets/dream-skill/SKILL.md` (read-only built-in `dream` skill with 3-way scopes, 3–5 proposal cap, 2+ session evidence bar, and Instructions-only pruning & lightening), `crates/mixtape-client/src/dream.rs` (cross-harness `symlink_metadata` session counter, scope-derived dynamic Antigravity allowlist, strict allowlisted argv runner, `dream.lock`, 60-minute `dream-last-attempt` backoff, `mxtp dream status\|configure\|run\|maybe`, detached background scheduler) |
| Bringing things into Mixtape, Tidy up | `crates/mixtape-fs/src/outside.rs`, `crates/mixtape-web/src/import.rs`, `crates/mixtape-web/src/tidy.rs`; for agents, `crates/mixtape-web/src/core_mcp/review.rs` (`list_review_items`, `bring_in`: the same planners by id) |
| A hook's command and the script it carries | `crates/mixtape-core/src/catalog/hook_command.rs` (reading the line), `crates/mixtape-fs/src/hook_carry.rs` (copying the script), `crates/mixtape-web/src/hook_repair.rs` (Home's one-time repair), `crates/mixtape-client/src/desired.rs` (`keep_what_runs_here`) |
| Instruction files | `crates/mixtape-harness/src/readers.rs`, `crates/mixtape-harness/src/instructions.rs`, `crates/mixtape-web/src/instructions_manage.rs` |
| Skill updates & Add from GitHub | `crates/mixtape-fs/src/lock.rs`, `crates/mixtape-web/src/updates.rs`, `crates/mixtape-web/src/updates/batch.rs` (Update all & background auto-update), `crates/mixtape-web/src/updates/discover.rs` (Add from GitHub) |
| Projects and memory on each machine | `crates/mixtape-client/src/project.rs`, `crates/mixtape-client/src/tree.rs` |
| The MCP gateway and keys | `crates/mixtape-gateway/src/lib.rs` (one request), `crates/mixtape-gateway/src/mask.rs` (bounded response secret-masking), `crates/mixtape-gateway/src/catalog.rs` (cached tool catalog, effect badges, health checks), `crates/mixtape-gateway/src/approval.rs` (passkey-backed human tool approvals), `crates/mixtape-gateway/src/oauth.rs` (hub-managed OAuth2 PKCE + token refresh + 30-minute browser connection links), `crates/mixtape-gateway/src/meta.rs` (`/gateway/all` lazy `search`/`describe`/`call`/`resume`), `crates/mixtape-gateway/src/stdio.rs` and `crates/mixtape-gateway/src/sandbox.rs` (hub-run servers and their walls), `crates/mixtape-web/src/gateway.rs` and `crates/mixtape-web/src/mcp_gateway_ui.rs` (signed servers, tokens, approvals, OAuth2, activity, Try tool pages), `crates/mixtape-client/src/mcp_proxy.rs` (`mxtp mcp-stdio` and `mxtp mcp-proxy`), `crates/mixtape-web/src/core_mcp/mod.rs` (built-in Mixtape MCP server at `/gateway/mixtape` and `/mcp`: tools in `crates/mixtape-web/src/core_mcp/tools.json`, enriched `initialize` instructions, MCP prompts, and `mixtape://` resources in `crates/mixtape-web/src/core_mcp/context.rs`, read-only scope partitioning, and agent write limits in `crates/mixtape-web/src/core_mcp/write.rs`), `crates/mixtape-web/src/mcp_oauth.rs` (Optional Remote MCP over OAuth 2.1 + PKCE `S256` + RFC 9728/8414/7591 + passkey consent + Settings → Connected apps), `crates/mixtape-keystore/src/store.rs` (the key files and backups), `crates/mixtape-core/src/secret.rs` |
| The hub from the terminal (`mxtp skills …`, CLI tokens) | `crates/mixtape-web/src/admin_api.rs` (`/api/admin/*`: each route calls the same operation as its page), `crates/mixtape-web/src/change.rs` (`Actor`: who a change is from), `crates/mixtape-web/src/tokens.rs` (`CliAuth`), `crates/mixtape-client/src/cli/mod.rs` (the commands), `crates/mixtape-client/src/cli/io.rs` (hub, files, no-echo prompt) |
| The built-in `mixtape` skill on machines | `crates/mixtape-client/assets/mixtape-skill/SKILL.md`, `crates/mixtape-client/src/builtin.rs` (written read-only, added to the plan unless the owner has one) |
| Zero-fork T3 Code MCP, app themes (Herdr Desktop & T3 Code), keybindings, and overlays | `crates/mixtape-harness/src/mcp/t3.rs` (T3 `mcpServers` format, zero foreign keys, `Known` fingerprints), `crates/mixtape-harness/src/t3.rs` (theme & keybindings schema validators), `crates/mixtape-client/src/builtin_t3.rs` and `crates/mixtape-client/assets/t3-themes/` (built-in dual-mode `Mixtape` theme and legacy split-theme hashes), `crates/mixtape-client/src/plan/t3.rs` (regular-file T3 theme sync with `O_NOFOLLOW`-safe atomic writes, legacy split-theme cleanup, and zero-warning preservation of custom `mixtape.json`), `crates/mixtape-client/src/themes.rs`, `crates/mixtape-client/assets/herdr-themes/`, and `crates/mixtape-client/assets/herdr-look/` (`mxtp themes status\|apply\|remove` for Herdr Desktop Tactile Studio Look & Light/Dark themes and T3 Code, with automatic `replaced/` backups before overwriting custom `mixtape.json`), `crates/mixtape-client/src/t3_overlay/` (`mxtp t3-overlay`: `enable`/`disable`/`status` onboarding, shared user service & `desktop-settings.json` setup, `0600` `overlay-session.json` discovery, persistent ML-DSA-44 signed reverse proxy over `server-runtime.json`, strict Host/Origin/Bearer loopback API bridged to `/gateway/mixtape`), `crates/mixtape-client/assets/overlay-core.js` (shared non-DOM overlay client & SWR cache), `crates/mixtape-client/assets/t3-overlay/overlay.js` (closed Shadow-DOM pill & slide-over drawer), and `crates/mixtape-client/src/herdr_overlay.rs` + `crates/mixtape-client/assets/herdr-overlay/` (`mxtp herdr-overlay`: standalone GPUI `mods/mixtape-overlay/` mod, Mixtape Look `Files \| Changes \| Mixtape` panel sync, and shared-daemon coexistence) |
| Local Mixtape (`mxtp ui`) | `documents/local-mixtape.md`, `crates/mixtape-client/src/ui/mod.rs` (server), `crates/mixtape-client/src/ui/gate.rs` (who may reach it), `crates/mixtape-client/templates/ui/` |
| The desktop app (the hub in its window, native This machine tab, in-app self-updater, tray, first-run pairing) | "Mixtape desktop" below, `desktop/src/hub_window.rs` (the hub's own pages and strictly origin/path-scoped IPC bridge for `/_desktop/this-machine` plus read-only `get_update_status` on non-artifact paired pages), `desktop/src/updater.rs` (HTTPS-only GitHub Releases checker, `SHA256SUMS` verifier, macOS/Linux atomic swap, socket-safe relaunch), `desktop/src/app.rs` (commands, tray, close to tray), `desktop/src/status.rs` (what it reads, never the token), `desktop/src/pairing.rs` (the pasted install command), `desktop/tauri.conf.json` (CSP), `desktop/capabilities/hub-passkey.json`, `desktop/capabilities/default.json`, `crates/mixtape-web/templates/desktop_this_machine.html`, `crates/mixtape-web/static/this-machine.js`, `desktop/ui/` (unpaired onboarding, offline fallback, and compact update strip) |
| Cookie sync (decision 0110) | `crates/mixtape-core/src/cookies.rs` (pure rules: browsers, metadata, `SourceStatus`/`KeyringIssue`, the policy and hard blocks; never a value) and `crates/mixtape-core/src/cookies/port.rs` (the `CookieStore` port, pure metadata index DTOs, and `MemoryCookieStore` fake), `crates/mixtape-keystore/src/vault.rs` (encrypted per-domain entries), `crates/mixtape-web/src/cookies/` (hub: `CookieHub` adapter + `store.rs` `CookieStore` impl and vault-coupled sync ops with no axum types, `seal.rs` and `wire.rs`, the only files that read a value, `api.rs` for machines, `admin.rs` for the CLI, `pages.rs` for `/cookies`, readiness hints, and the Settings switch), `crates/mixtape-client/src/cookies/` (mxtp: `sqlite.rs` read-only SQLite + WAL, `chromium.rs`, `firefox.rs`, `keyring.rs` Secret Service + KWallet + macOS Keychain, `launch.rs` dedicated Chromium sink launcher, `ws.rs` + `cdp.rs` + `owner.rs` for UID-checked DevTools on `127.0.0.1`, `sink_state.rs`, `cli.rs`) |
| Artifacts (decision 0111) | `crates/mixtape-core/src/artifacts/` (pure: names, manifests, `config.rs`, `route.rs`, `dns.rs`, `policy.rs`, and `port.rs`, the `ArtifactStore` port), `crates/mixtape-fs/src/artifacts/` (`store.rs` on disk, `zip.rs` behind the `zip` feature), `crates/mixtape-web/src/artifacts/` (`pages.rs`, `serve.rs`, `gate.rs` headers and fetch-metadata gate, `public.rs` listener, `share.rs`, `domains.rs`, `settings.rs`), `crates/mixtape-web/src/artifacts_api.rs` (machines and the CLI), `crates/mixtape-web/src/core_mcp/artifacts.rs` (MCP tools), `crates/mixtape-client/src/cli/artifacts.rs` (`mxtp artifacts`), `crates/mixtape-client/src/builtin_artifacts.rs` (built-in skill and nudge hook), `crates/mixtape-client/src/artifacts/` and `crates/mixtape-fs/src/artifact_mirror.rs` (the read-only mirror) |
| Live Work Board | `crates/mixtape-core/src/board/` (pure bounded DTOs in `model.rs`, wire DTOs in `wire.rs`, zero-regex `.t3-project/board.md` parser in `board_md.rs`, assistant-question classifier & priority ordering in `classify.rs`, secret redaction in `redact.rs`, and the `BoardStore` port + `MemoryBoardStore` fake in `port.rs`), `crates/mixtape-fs/src/board.rs` (symlink-refused, `O_NOFOLLOW`-bounded readers for `.t3-project/board.md`, `environment-id`, and preview attachment paths), `crates/mixtape-web/src/board/` (ephemeral `<state_dir>/board/` `HubBoardStore`, paired-machine `/api/board/*` & CLI `/api/admin/board*` APIs, Tactile Studio `/board` UI, `/` Needs-you banner, and sandboxed `/board/preview/{machine_id}/{file}` serving), `crates/mixtape-client/src/board/` (read-only SQLite collector, allowlisted `t3` CLI action runner, WAL-debounced `mxtp daemon` sync with opt-in `board_remote_actions` consent, and `mxtp board` CLI) |
| Standalone passkey setup, outbound tunnels & relay | `crates/mixtape-hub/src/init.rs` (`mxtp hub init`), `crates/mixtape-hub/src/tunnel.rs` (Cloudflare & relay outbound adapters), `crates/mixtape-hub/src/tunnel_ws.rs` (RFC 6455 multiplexed framing), `crates/mixtape-hub/src/relay.rs` (`mxtp relay` server) |
| Public documentation site (`docs.mxtp.dev`, human HTML + agent `llms.txt` / `.md`) | `docs/content/` (source Markdown), `docs/build.mjs` (zero-dependency builder and `--check` drift verifier), `docs/verify.mjs` (Playwright phone/tablet/desktop layout & visual verification), `docs/assets/` (`docs.css`, `docs.js`), `docs/wrangler.jsonc` (`mixtape-docs` Worker), `docs/public/` |
| iOS companion app & Safari Web Extension (decision 0113) | `ios/Mixtape/` (SwiftUI app: pairing, Safari Sync status, hub WebView), `ios/MixtapeExtension/` (MV3 Safari Web Extension + native `SafariWebExtensionHandler.swift`), `ios/MixtapeShared/` (Keychain Access Group store, pairing parser, on-device cookie filter & hard blocks, ephemeral `URLSession` hub client), `ios/MixtapeTests/` |

## Components
- **mixtape-hub**: runs on whichever machine the user picks. Web UI over Tailscale
  (`auth = "tailscale"`, default) or standalone fail-closed passkey-only mode
  (`auth = "passkey"`, TCP `bind` and/or Unix socket), git working copies of the knowledge
  repo and of each registered project repo, the status store, the release builder, the MCP
  gateway and the keystore.
- **mxtp**: one per user account on every machine. Pulls signed releases from the hub,
  verifies them, computes a plan, writes each harness's files, reports status.
- **Local Mixtape**: `mxtp ui`, a page mxtp serves for its own login on `127.0.0.1`
  and opens in the system browser. See "Local Mixtape" below and `documents/local-mixtape.md`.
- **Mixtape desktop**: an optional app (Tauri v2, in `desktop/`, outside the Rust
  workspace) whose main window is the paired hub itself, with a tray and a "This machine"
  window that pairs a machine and shows how it syncs, by running the real mxtp. See
  "Mixtape desktop" below.

Clients store the hub's address at pairing time. No hostname appears in the code.

## Crates
Built:

| Crate | Role |
|---|---|
| `mixtape-core` | Domain types, wire formats and pure rules. No I/O, no tokio, no axum: `crates/mixtape-core/tests/suite/dependency_allowlist.rs` fails if it gains a dependency outside its allowlist. It defines three ports so far, `ArtifactStore` (`crates/mixtape-core/src/artifacts/port.rs`), `CookieStore` (`crates/mixtape-core/src/cookies/port.rs`), and `BoardStore` (`crates/mixtape-core/src/board/port.rs`), and no use cases yet. |
| `mixtape-harness` | One pure format per harness: desired entries + current bytes → new bytes. No I/O. Golden tests on real configs. |
| `mixtape-fs` | Reads the store, each harness's folders and each project's agent folders; writes edits atomically; `board` (`crates/mixtape-fs/src/board.rs`), symlink-refused bounded readers for `.t3-project/board.md`, `environment-id`, and preview attachments; `artifacts`, the `ArtifactStore` adapter on disk (with `.zip` in and out behind the hub-only `zip` feature), and `artifact_mirror`, a machine's read-only copy of them; `change`, the one way to commit a change to a store repo or a checkout (lock, branch, clean paths, one commit per repo, everything put back on failure), which the hub and Local Mixtape both call; and `review`, what an update changes from its pinned commits. Writes into a repo go through a cap-std directory handle; the read-only scans of agent folders use plain `std::fs`. |
| `mixtape-git` | Git through the `git` CLI: commit, push, clone, fetch and checkout of a pinned commit; a pack of one validated tree, or of what it adds to an earlier one (hub), and unpacking one into a staged copy, which may borrow the copy's own objects, before verifying the complete tree and moving it in (mxtp). Many reads go through one `git cat-file --batch` session (`crates/mixtape-git/src/objects.rs`), and `remote_info` reads a branch, its upstream and remote at once. Updating one of mxtp's copies moves its old tree aside, hands the caller every difference from the commit last checked out (`refs/mixtape/applied`) to keep, and only then checks out a fresh tree; the copy's files and folders are left read-only. |
| `mixtape-signer` | WebAuthn passkeys: enrolment, sign-in and signing an update. |
| `mixtape-verify` | Checks an update's passkey signature (ES256/Ed25519) or delegated signature (hybrid `Ed25519 + ML-DSA-87` via pure-Rust FIPS 204 `ml-dsa`, or legacy classical Ed25519) and returns a `VerifiedRelease`, the only form the hub stores; mxtp applies one, or the update it applied before. Pure, like the core. |
| `mixtape-web` | The hub's UI and API (axum + askama, with a small script of its own and no front-end framework). It also holds the write logic (saving, sending, pairing, tokens, sessions), which the target design puts behind ports in the core; cookie sync's hub adapter (`cookies/`, implementing `CookieStore` while quarantining raw values in the vault); the Live Work Board hub adapter (`board/`, implementing `BoardStore` in ephemeral `<state_dir>/board/` outside git, serving `/board` and sandboxed `/board/preview/{machine_id}/{file}`); and Artifacts' pages, preview, public listener and API, which call the core's `ArtifactStore` port. |
| `mixtape-client` | `mxtp`: fetch, verify, plan, apply, report; `mxtp wake`, which starts a pass when the hub stores a newer update; `mxtp daemon`, which runs the same passes from one process and remembers checked copies in memory; the `mxtp machines` workstation commands; cookie sync's source and sink (`cookies/`); `mxtp artifacts` and the Artifacts mirror; and Local Mixtape, the page `mxtp ui` serves on `127.0.0.1` (axum + askama, built with the hub's stylesheet, script and marks from `crates/mixtape-web/`). |
| `mixtape-tailscale` | Who a request is from: the login `tailscale serve` sets, believed only on a connection whose user id, as the kernel reports it (`SO_PEERCRED`), is tailscaled's. It doesn't call Tailscale's WhoIs: over a Unix socket the peer's address is only another header. |
| `mixtape-cli` | `mxtp`: the single release binary and source of truth. Runs client commands everywhere (`mixtape-client`), and on Linux also compiles in `mixtape-hub` (`mxtp hub …` and `mxtp relay …`). |
| `mixtape-hub` | The hub library and binary: configuration (`auth = "tailscale"` or `"passkey"`), zero-TOML `mxtp hub init`, Unix socket and TCP listeners, first run / bootstrap setup link, stable-hostname outbound tunnels (`cloudflare` and `relay`), and the self-hostable `mxtp relay` server. |
| `mixtape-keystore` | MCP keys on the hub: one age file per key (hybrid `ML-KEM-768 + X25519` via `age 0.13`, with transparent legacy X25519 decryption and crash-safe upgrade to the hub's own identity), read only into `Secret<T>` (re-exported from `mixtape-core`); export and restore of an encrypted backup; and `Vault`, opaque blobs encrypted to the same identity under hashed names, which cookie sync uses and `keystore export` leaves out. No serde, no web types. The key files are the default `store` feature; without it the crate only re-exports `mixtape_core::Secret`, so mxtp builds no `age`, scrypt or ML-KEM (`cargo tree -i age -p mixtape-client` finds nothing). `mixtape-fs` does not depend on `mixtape-keystore`. |
| `mixtape-gateway` | The MCP gateway: agents speak Streamable HTTP to it with their machine's gateway token; it checks the token and the server's scope and tool allowlist, adds the key from the keystore and forwards (remote servers) or bridges to a stdio child it runs walled off in a bubblewrap sandbox (hub servers). It reads only `method`, the tool name and `tools/list` results, and logs machine, server, tool and verdict, never arguments or results. |

Planned (none of these exists, and nothing below may assume they do):

| Crate | Role |
|---|---|
| `mixtape-testkit` | Fakes for every port plus a contract suite each adapter must pass. Waits on the ports. |

Phase 2 editing is live (decision 0016). Phase 3 is the client (`mxtp`, decision 0023).
Phase 4, slice 1 (decision 0055): `mixtape_core::catalog::mcp` (the `mcp.toml`
shapes and rules), `mixtape_fs::mcp` (parses it, for the hub's catalog and mxtp alike) and
`mixtape_harness::mcp` (one MCP format per harness), the MCP page (`mixtape-web::mcp`) and MCP
servers in the check before sending (`mixtape_fs::review::mcp`). No key is ever stored:
`mixtape_core::catalog::secret` refuses or hides one wherever a value passes.

Harnesses with a layout: Claude Code, Claude Desktop, Codex, OpenCode, Pi, Antigravity, Amp, Muse, Grok
Build, Cursor, Gemini CLI, Copilot CLI and Kiro. T3 Code and Herdr are hosts that run those agents, so their layouts have no skill/instruction/hook folders; T3 Code additionally receives zero-fork sync of `mcpServers` (`~/.t3/userdata/settings.json`), built-in and store-backed themes (`~/.t3/userdata/themes/`), and optional `keybindings.json`. Claude Desktop consumes skills, memory, and global instructions over MCP (`mxtp mcp-stdio` in `claude_desktop_config.json`, zero foreign keys, tracked via `claude-desktop-mcp.json`).

`mixtape-hub` and `mxtp` are the composition roots. No DI framework. Read-only screens
query the store directly instead of going through use cases.

## Rules to keep
- `mixtape-core` and `mixtape-harness` do no I/O. Both are enforced by
  `crates/mixtape-core/tests/suite/dependency_allowlist.rs`.
- Production code runs `git` only through `mixtape-git`.
- Only `mixtape-hub` and `mxtp` read configuration and the environment. The desktop
  app (`desktop/`) reads mxtp's files read-only and never its token.
- New write logic goes in a function that takes no axum or `AppState` types, so it can
  move behind a port later; the handler takes its session through an extractor, calls
  it and renders. Do not add to the handlers that mix the two.
- Every state-changing route checks the passkey session and the CSRF token before it
  reads or changes anything: a page's handler takes its body through `change::Owner`
  (`crates/mixtape-web/src/change.rs`), which refuses a read-only hub, a missing session,
  a cross-origin request or a wrong token before the handler runs; `/api/admin/*`
  handlers take `Cli` (`crates/mixtape-web/src/admin_api.rs`), a live CLI token. Only
  the passkey ceremonies and the editor's save (whose refusal keeps the owner's text)
  check by hand.
- A hook is checked in one place, `hook_ops::checked` (`crates/mixtape-web/src/hook_ops.rs`),
  whichever front end wrote it; an event's id is `HookEvent::id` and its parse.
- Whole files outside a repo are written only through `mixtape_fs::atomic` (including
  `mixtape-keystore`, `mixtape-signer`, and cap-std `Dir` writers via `write_in_dir`).

## Contexts
In `mixtape-core` today:
- **Catalog**: skills, instruction files, memory, hooks, slash commands, subagents, placements, MCP servers.
- **Release**: numbered, signed snapshots of what goes out to machines.
- **Distribution**: what a machine reports (its problems with their kinds, its build and
  protocol, its last contact with the hub) and what pairing exchanges.
- **Scanning** (`mixtape_core::scan`): the content scanner's pure checks. It judges secrets
  with `mixtape_core::catalog::secret` (`secret_lines`), the one key detector, and keeps no
  second list of what a key looks like.
- **Cookies** (`mixtape_core::cookies`): which browser a machine reads, a cookie's
  metadata and the policy that keeps it, the hard blocks, and the vault-absent
  `CookieStore` port (`crates/mixtape-core/src/cookies/port.rs`). Never a value.
- **Artifacts** (`mixtape_core::artifacts`): slugs and file paths safe on every disk and in
  every URL, a version's manifest, a site's config, how a path resolves, who may do what
  (`policy::may`), and the store's port. Data outside git, unlike the Catalog.
- **Live Work Board** (`mixtape_core::board`): strictly bounded machine work reports,
  workstream phases honoring `Merged != Done`, allowlisted typed remote actions, zero-regex
  `.t3-project/board.md` parsing, deterministic assistant-question classification, secret
  redaction via `mixtape_core::catalog::secret`, and the `BoardStore` port
  (`crates/mixtape-core/src/board/port.rs`) with `MemoryBoardStore`.
- **Shared kernel** (kept tiny): IDs, `Scope`, `HarnessKind`, `TreeHash`.

Elsewhere or planned:
- **Access** (logins, passkeys, sessions, machine and CLI tokens) lives in `mixtape-web`
  and `mixtape-signer`. Each session names the passkey that opened it; adding or removing
  a passkey and creating a CLI token also need a fresh tap, which yields a single-use
  grant for that action and session (decision 0038). One-time codes are checked and used
  under one lock (decision 0039). A CLI token reaches the CLI API (`/api/admin/*`,
  `mixtape-web::admin_api`) and nothing else that writes. There is no audit log yet.
- **Gateway** (`mixtape-gateway`, wired in `mixtape-web::gateway` and `mixtape-web::core_mcp`): MCP servers from the latest
  signed update, the built-in Mixtape MCP server at `/gateway/mixtape` (read tools and git-committed proposals that still wait for a passkey tap), tool allowlists, a gateway token per paired client and the use log.

## How a change travels
1. An edit in the UI becomes a git commit.
2. The content scanner flags anything risky; it never blocks (decision "Content scanner
   flags risky text without blocking"). It runs with every read of the store
   (`crates/mixtape-fs/src/catalog.rs` keeps each item's flags), so a flag shows on the
   item's row, on its page and in Home's To review; and on the files an update adds or
   changes, read at the pinned commits, which opens the check page before the tap (step 4).
3. Save sends (decision 0024): the hub builds update N (a signed release underneath),
   pinning Knowledge at its local HEAD when ahead of upstream or when it has no remote
   (otherwise its upstream) and public skills at their upstream commit (or HEAD when it
   has no remote), with their tree hashes, without pushing anything to a git remote; the
   `remote` field is left out of the manifest when a repo has none (decision 00XX).
   Project repos aren't pinned: the update only names each project and its remote, so
   mxtp can find its checkouts (decision 0027).
4. The same Save asks for one passkey tap, which signs the update. When the update adds or
   changes a hook, an MCP server or the passkeys machines trust, or carries a new or
   changed file the scanner flags, the owner first sees a check page built from the exact
   manifest bytes being signed (decision 0040); nothing
   leaves the hub before the tap. Once the passkey signature checks out, the hub pushes
   only the exact Knowledge commit the update pins (when Knowledge has a remote and its
   upstream doesn't already hold it) and then stores the update; if the push fails,
   nothing is stored. The UI calls these "updates", never "releases".
5. mxtp pulls the update, at its timer's next minute or at once when `mxtp wake`
   hears the new number on `GET /api/events` and starts a pass (decision "Instant sync wake
   over server-sent events"), and checks the signature and that N is higher than the last
   one it applied. For each pinned tree its copy lacks it asks the hub
   (`GET /api/source/{key}/{commit}`, its machine token, never following redirects): the
   hub answers only for a commit a stored `VerifiedRelease` pins for that source, after
   checking tree safety limits (file count, total bytes, file/symlink modes only, safe
   paths, no escaping symlinks) under a concurrency cap, with a bounded git pack of that
   tree alone (no commit objects), streamed from `git pack-objects` or, for an update
   machines fetch together, kept once and shared; with `?have=<tree>` naming a tree a
   verified update pins for that source, only what that tree lacks. mxtp unpacks the
   pack with `git index-pack --strict` inside an isolated staging repo, verifies the
   complete signed tree hash and tree safety checks before moving the pack into the copy,
   and checks out a fixed parentless commit of it. When the hub fails and the update names
   a remote, it fetches the pinned commit from there and checks its tree the same way. One
   pass at a time: before bringing a local copy to the pinned tree it keeps everything in
   it that differs from the commit it last checked out there, then checks out a fresh
   tree; the copy's files and folders are read-only between checkouts. A copy already at
   its tree and clean downloads and writes nothing (decision 0042).
6. mxtp computes a pure plan, viewable as a dry run: home skill folders per skill from
   `mixtape/placements.toml`, then each project checkout it finds under `project_roots`
   (links, its `.git/info/exclude` block, Claude Code's memory link), then every switch
   file once (decision 0027).
7. mxtp writes only the entries it manages, atomically, re-checking each destructive
   step (an exact copy is moved aside and checked again before it goes; a file is written
   only if it still holds what the plan read), and reports status, with the skills it saw
   outside Mixtape and the edits it kept.

Memory skips steps 3–5 by default: agents write it straight to git (decision 0008).
Claude Code's notes written on another machine come back as proposals: mxtp sends
each one Mixtape lacks to the hub, which keeps it out of git until the owner brings it in
(a normal commit, then steps 2–7) or declines it (decision "Hub proposals storage and
cross-machine memory return"). A machine never commits.

## Trust model
- The hub proposes; the user's passkey authorises (decision 0007). Nobody can send a
  change to the machines without the owner's passkey: not a stolen session, not another
  device on the Tailscale network, not GitHub. Since decision 0108 the authorising tap is
  made once: the sign-in tap (or Resume sync) also signs a full-scope delegation with no
  expiry over a domain-separated challenge (`<state>/delegation.json`, mode `0600`, with
  an OS-CSPRNG zeroized ephemeral hybrid `Ed25519 + ML-DSA-87` keypair), and from then on background sync sends
  every saved change on its own: page saves, CLI and agent writes, outside commits the
  watcher sees (`distribute::worker::watch`, every 2 s on the store repos' refs, with a
  doubling retry after a failed push), and clean GitHub auto-updates. The worker signs
  under the git lock with the time read after it, pushes exactly the signed commit and
  stores the update only after that push (decision "Coalesced Live release worker,
  batched git reads, and cached delta tree packs"), then reloads the MCP gateway so a new
  server is live on the hub at once. It never signs a new passkey list or a new mxtp
  build: those wait for the owner's own Send. Pause sync (`/settings/sync/pause`) drops
  the key, advances `revoked_before` (the next update's `delegations_not_before`) and is
  remembered in `<state>/delegation-revoked.json`, so a later sign-in doesn't resume it.
  Every client machine (`crates/mixtape-client/src/scope.rs`) cryptographically verifies
  the delegation (enforcing any signed expiry on its local clock and the owner-signed
  revocation epoch, which is the only end of a never-expiring one) and refuses a
  delegated update that changes `owner_keys` or `client_builds`. Legacy pre-0108
  routine-only delegations are retired: `mixtape-verify` refuses them with an actionable
  error and the hub discards any legacy `delegation.json` on startup so the next sign-in
  mints a fresh full-scope delegation. Any violation is refused without modifying any copy
  or harness. A machine that refuses a delegated update waits for one the passkey signs:
  Machines says so, and Send signs the newest content again when only the delegation
  signed it (decision "Send signs again after an update the delegation signed").
- The limit of that promise: the hub serves the page that asks for the tap, so a hub
  machine or account that has itself been taken over can misuse the owner's next tap.
  The passkey protects against everyone who cannot get the owner to tap; it does not
  make a compromised hub harmless. Anything that can run script on the hub's origin counts
  as taking it over, and one misused tap can be permanent: an update can replace the keys
  machines trust with one the hub holds, after which the way back is pairing every
  machine again. Local Mixtape's signing view (planned) shows what is being signed from
  the machine's own checked copies and catches a mismatch afterwards on that machine, but
  cannot stop a hub that is taken over from misusing a tap (`documents/local-mixtape.md`).
- Who can act is guarded by a tap too: once a passkey exists, adding another, removing
  one and creating a CLI token each need a fresh tap from an enrolled passkey, and an
  enrolment finishes only under the authority it started with (decision 0038).
- The hub trusts its own machine's Tailscale login: the installer puts it in
  `allowed_logins`. The peer-credential check stops a local process sending a made-up
  login to the hub's socket; it doesn't stop any local process on the hub machine (another
  local user included) opening the hub's own Tailscale address, where `tailscale serve`
  attaches that login. Such a process can read the hub, and in the first-run window enrol
  the first passkey. The mitigations are a hub machine only the owner uses, or a Tailscale
  tag or separate login for the hub machine that isn't in `allowed_logins`.
- A CLI token (made in Settings with a fresh tap) can do what the pages' Save buttons do
  through `/api/admin/*`: commit changes, set or remove an MCP key (write-only; its value
  never comes back), pause background sync, and, while sync is on, have its changes sent
  as delegated updates like a Save. It can't sign anything: there is no route for it to
  turn sync on or resume it, enrol or remove a passkey, or sign an update (decision "Full
  CLI parity and built-in mixtape agent skill", decision 0108).
- GitHub is untrusted storage, and so is the hub as a file server: whatever arrives,
  from either, must have the tree hash the owner signed (decision 00XX).
- A machine token (never a gateway or CLI admin token) reads the client API, and since
  decision 00XX also the files of each tree a stored `VerifiedRelease` pins, for Knowledge
  and public skills: that tree only, never a commit, history, an unverified release or an
  unpinned tree. Unpairing a machine ends its token, and its open `GET /api/events` stream
  with it. That stream carries only the newest update's number, which `/api/release`
  already gives the same token; `mxtp wake` acts on it only by starting an ordinary
  pass, at most once every five seconds: a poke carrying nothing to the daemon's socket
  (0600, in a 0700 folder) when one listens, else a fixed command (`systemctl --user
  start`, `launchctl kickstart` or its own `run`).
- The hub also reads public GitHub repos (no sign-in) when the owner checks skills for
  updates, adds skills from GitHub, or enables opt-in skill auto-updates in
  `mixtape/placements.toml`; every file is checked against its git SHA, nothing fetched is
  run, and auto-update never applies edited, conflicted, flagged or executable skills
  without owner review (decision 0030 and "Updatable skills").
- mxtp runs as a user service, never as root, and never executes content it receives.
  The one binary it runs is an mxtp build whose SHA-256 an owner-signed update names
  for its target (`Manifest::client_builds`), checked before it is made runnable; a
  delegated update can't change those digests, and a build that fails its first run is
  rolled back to the previous one (`crates/mixtape-client/src/self_update.rs`, decision
  "Signed self-updating mxtp").
  A local stdio MCP server starts, and a hook is installed, only if it arrived in a
  signed release (decisions 0009, 0010).
- The hub serves an MCP server through its gateway, and starts a hub-run one, only from
  the `mcp.toml` pinned by the latest stored update whose signature it has checked again
  (`mixtape_web::gateway::signed_servers`). Unsent edits are never served or run.
- The owner sees every hook an update adds or changes, and every change to the trusted
  passkeys, before signing it; the hub signs exactly the bytes that page was built from
  (decision 0040).
- A machine trusts the hub once, at pairing: the installer and the mxtp build come
  from the hub, checked only against the hub's own checksum, and the owner keys a
  machine will accept arrive then. After that a machine runs only the mxtp build whose
  digest an update those keys signed names.
- MCP keys never leave the hub. They are age files in the hub's keystore, read only into
  `Secret<T>`, and the gateway adds each one only to requests for its own server, at the
  URL in the signed config (no redirects), or to its hub-run server's environment. Agents
  hold only a reference to their machine's gateway token file, which the owner can revoke
  with a passkey tap.
- A hub-run server (`kind = "hub"`) runs on the hub walled off in a bubblewrap sandbox
  (`crates/mixtape-gateway/src/sandbox.rs`): the system read-only, its own command's files
  read-only, its own folder under `<state>/mcp-servers/<name>/` and its own `/tmp`
  writable, and `bwrap` started from a cleared environment with `HOME`, `PATH` and plain
  env vars passed via `--setenv`, loader/libc variables (`LD_*`, `MALLOC_*`, `GCONV_PATH`,
  `GLIBC_TUNABLES`, etc.) refused by `loader_env()`, and only its own `{secret:…}` entries
  inherited so they stay off `/proc/<pid>/cmdline`. The hub's home, state folder (keystore
  and identity, sessions, tokens), config and repos are out of its sight; files inside
  `$HOME` named in `args` must sit in a narrow folder; it has no capabilities or new
  privileges, and it dies with its server. Paths are judged in one place, as given and with
  links resolved. Its network is shared by default (`--share-net`) so servers that call
  outside APIs work, and can be cut off per server with `network = false` in `mcp.toml`
  (dropping `--share-net`). When network is on, it can reach whatever the hub's machine
  can: services on its loopback, the LAN and the tailnet, and it can read the hub's pages
  (a request from the hub's machine carries the owner's login); every place a hub server is
  shown says so in one line. A hub without a
  working bubblewrap starts none (found once at start). The hub's own unit (`deploy/mixtape-hub.service`)
  therefore has no setting that needs a mount namespace (PrivateTmp, ProtectSystem and the
  like): in a user service each maps only the hub's user, so bwrap no longer looks root's
  and none would start (`crates/mixtape-hub/tests/suite/service_unit.rs`). It starts only from a signed update
  the owner was shown, never from a file in the knowledge or public skills repo; the check
  page says where it runs. Setting, replacing or removing a key, and moving one in from an
  agent's file, each need a fresh tap; the page never holds a key.

## Types that carry security rules
Built: `Untrusted<Markdown>` (`crates/mixtape-core/src/untrusted.rs`; raw text is reached
only by the sanitiser and by templates that escape it) and mxtp's `Plan`
(`crates/mixtape-client/src/plan.rs`; what a run will write, computed before anything is
written and shown by `mxtp run --dry-run`), and `VerifiedRelease`
(`crates/mixtape-verify/src/lib.rs`; an update whose passkey or owner-delegated signature
was checked in the call that made it, `mixtape_verify::verify_release` or
`mixtape_verify::verify_release_at`, which always checks the signature before reading the
manifest and records `TrustLevel::Owner` vs `TrustLevel::Delegated`). The hub's store (`mixtape_web::release::Store::save`) takes only that type.
mxtp's apply path (`mixtape_client::sources::sync` and `existing`, then
`pass::apply_release`) takes an `ApplicableRelease`: a `VerifiedRelease`, or the exact
update mxtp applied before (`mixtape_verify::already_applied`, matched by number and
digest), which the store doesn't take. Skipping the check doesn't compile; doctests marked
`compile_fail` prove it.
Owner keys have one type, `mixtape_core::release::OwnerKey`, which the signer makes,
manifests and mxtp's state carry, and `mixtape-verify` checks with.

`Secret<T>` (`crates/mixtape-core/src/secret.rs`, re-exported by `mixtape-keystore`): no Debug, Display, Serialize or
Clone, zeroed on drop, reached only through `expose()`, whose production call sites
`crates/mixtape-gateway/tests/suite/expose_sites.rs` lists.

`Actor` (`crates/mixtape-web/src/change.rs`): who a change is from, and so which commit
trailer it carries. `Owner` is a passkey session with its CSRF token (`Mixtape-Change:
hub`); `Cli` holds a `CliAuth` (`crates/mixtape-web/src/tokens.rs`), which only
`CliTokens::check` makes from a live token (`Mixtape-Change: cli`, plus the token's id);
`Agent` is a built-in MCP call (`Mixtape-Change: mcp`; sent by background sync like any
save since decision 0108).
Every operation the pages and the CLI API share takes one, so the two can't drift.

`Publisher` (`crates/mixtape-core/src/artifacts/mod.rs`): who is changing an artifact,
the owner (pages), the CLI token or an agent (a machine's token or gateway token). Every
changing method of `ArtifactStore` takes one and checks `policy::may` first, so an
agent's narrower powers hold whichever front end it came through.

Planned: `ScopedPath`.

## Web UI (from phase 1)
- Two access modes (`Access` in `crates/mixtape-web/src/lib.rs`, configured via `auth` in
  `hub.toml`):
  - **Tailscale (`auth = "tailscale"`, default):** reachable on the hub's Tailscale address
    over HTTPS with a ts.net certificate. The hub listens on a Unix socket fronted by
    `tailscale serve` (`deploy/`). Reading allows Tailscale logins listed in `allowed_logins`
    from `Tailscale-User-Login` (decision 0012), believed only on connections from
    tailscaled's user id (`serve_uid`, root by default; a process of the hub's own user
    forging the header gets `403`, `mixtape-tailscale`). Writing requires a passkey session
    as well (decision 0016).
  - **Standalone passkey-only (`auth = "passkey"`):** zero Tailscale dependency; listens on
    TCP (`bind`, defaulting to `127.0.0.1:7443`) and/or a Unix socket (`socket`) behind an
    HTTPS reverse proxy, Cloudflare Tunnel, or on loopback for local testing. Fails closed on
    both reads and writes: unauthenticated browser GETs redirect to `/signin?next=<path>`
    with zero catalog content, anonymous first-run registration is disabled (first start
    mints a one-time 15-minute `/setup/<token>` link), `Tailscale-User-Login` and
    `X-Forwarded-User` headers are ignored, and `/api/*` + `/gateway/*` enforce bearer tokens
    or rate-limited pairing codes.
- Strict CSP with no inline script, CSRF tokens (masked afresh in every page),
  `SameSite=Strict` cookies. Pages and JSON are gzip-compressed only for the hub's own
  pages (`Sec-Fetch-Site`), never where a one-time secret or a stream is (`compress.rs`);
  built-in files are served from versioned URLs, compressed at build time (Brotli and gzip)
  and cached for good (`assets.rs`, `build.rs`). The page's live parts fetch only
  same-origin GETs and drop any script in what they swap in (`static/mixtape.js`).
- Markdown is sanitised; askama auto-escapes everything else.
- Pairing: the Machines page (or `mixtape-hub pair-code`) issues a one-time code such as
  `K7QF-9XMR2D` and shows `curl <hub>/install | sh -s -- <code>`; the hub takes at most
  five wrong codes a minute (decision 0039). The hub runs no SSH: from the owner's own
  computer, `mxtp machines add you@host` gets a code with a CLI token and runs the
  install there over that computer's `ssh` (`crates/mixtape-client/src/ssh.rs`; decision
  "Remove SSH from the hub"). With no mxtp build in `<state>/dist/` none
  of them issues a code; the page says how to add a build. The script checks for user
  services, pairs, prints the first pass's plan (`mxtp run --dry-run`), asks once when a
  person is at a terminal, runs the first pass in the foreground with `mxtp run
  --summary`, then starts the timer or launchd agent.

## Local Mixtape
Design: `documents/local-mixtape.md` (decision "Local Mixtape is `mxtp ui`").

Built:
- `mxtp ui` serves this login's page on `127.0.0.1` behind a per-start secret path,
  with `Host`, `Origin` and CSRF checks (`crates/mixtape-client/src/ui/gate.rs`), opens
  the system browser through a 0600 redirect file, reuses a running one only while it
  holds its lock, and stops after an hour unused.
- This machine: its agents, what Mixtape manages here, what is outside Mixtape, the last
  update that changed something (`mixtape-client::last`, written only by such a run) and
  the dry run of what the hub has now. An update not applied yet is shown from its own
  pinned trees, verified and planned in a preview checkout
  (`crates/mixtape-client/src/preview.rs`), never by changing what agents read.
- Machine-only overrides (`~/.config/mixtape/overrides.toml`) only turn skills or hooks
  off on this machine and are reported to the hub.
- Project skills in checkouts under `project_roots` are edited locally and committed to
  `main` through `mixtape_fs::change`.
- Proposals queue in `~/.local/state/mixtape-client/outbox/` (0600) and flush to the hub
  when reachable; the hub exposes `GET /api/pending` and `GET /send/check` with a matching
  check code.
- The hub keeps proposals in `<state>/proposals.json` (`POST`/`GET /api/proposals`), and
  the owner brings them in or declines them on Memory's From your machines and
  `/proposals` (decision "Hub proposals storage and cross-machine memory return").
- It holds no MCP keys and logs no requests.

Planned:
- The full signing view in Local Mixtape, showing a pending update from commits this
  machine checked, opening the hub only for the tap, and checking afterwards that the
  stored update is the one shown.

## Mixtape desktop
Decision "Tauri v2 desktop onboarding and tray app".

Built (Linux; macOS compiles from the same code but is not yet packaged):
- `desktop/` is its own Cargo workspace with its own `desktop/Cargo.lock`, so the
  workspace at the root (the hub, mxtp, musl builds, `cargo deny`) never pulls in GTK,
  WebKitGTK or AppIndicator. It depends on `mixtape-core` (`ContactError`) and
  `mixtape-harness` (`layouts()`, the agent markers) by path, so it keeps no second copy of
  either. Its own checks: `cd desktop && cargo fmt --check && cargo clippy --all-targets
  -- -D warnings && cargo test`.
- No Mixtape logic of its own. Everything that changes something runs the real mxtp
  (`desktop/src/process.rs`: no shell, fixed arguments, a time limit, the token blanked
  out and terminal codes dropped from what it prints): `pair`, `run --summary`, `status`,
  `cookies enable|disable --source|--sink`, `cookies sync`, `cookies launch`,
  `themes status --json`, `themes apply|remove <herdr-desktop|t3>`, `t3-overlay`, `--version`. What it shows it
  reads from `client.toml`, `state.json` and `last-update.json` (`desktop/src/status.rs`);
  the `Status` the window gets carries local cookie consent flags (`Status.cookies`) and
  detected App themes (`Status.app_themes`) and has no field that could hold the token.
- Once paired, **only the single `"hub"` webview** is shown (`desktop/src/hub_window.rs`),
  hosting both the Hub's own pages and the native **This machine** tab
  (`/_desktop/this-machine`, rendered from `crates/mixtape-web/templates/desktop_this_machine.html`
  with `crates/mixtape-web/static/this-machine.js`). The `"hub"` webview receives only the
  scoped `desktop/capabilities/hub-passkey.json` capability (`"webviews": ["hub"]`, zero
  `core:*`, shell, fs, opener, or onboarding permissions), and Rust fails closed on exact
  paired origin (and exact `/_desktop/this-machine` path for dashboard IPC). Navigation
  stays on the hub's origin, and other links and new windows open in the system browser.
  `"main"` (`desktop/ui/`) is used strictly full-window for unpaired onboarding and offline
  fallback when no paired hub exists or `"hub"` cannot open.
- The tray: a status line ("Synced · Update 14", "Not paired", "Attention · …"), Open
  Mixtape (the hub window, or pairing when not paired), This machine, Open Mixtape in
  browser, Sync now, Quit. It rereads the files every 15 seconds;
  the window asks for the full status every 15 seconds only while it is visible. Closing the
  window hides it to the tray.
- First run (no `client.toml`): pair with an existing hub from the pasted install command
  or an address and code (`desktop/src/pairing.rs` accepts only an `https` origin and a
  plain code, and refuses anything else a shell would run), or set up a new hub here: it
  checks Tailscale, `mixtape-hub` and its service, shows the README's install line, and
  opens the one-time passkey link from `mixtape-hub setup` straight in the system browser
  (`desktop/src/setup.rs`); the window never sees the link.
- Every passkey tap happens in the system browser (WebKitGTK has no WebAuthn), while the
  "This machine" window's hub links (`open_hub_path`, such as `/cookies`) navigate the
  desktop `hub` window directly on its validated hub origin (whose WebView `User-Agent`
  carries `MixtapeDesktop/2 MixtapeClient/<client_id>` so `/cookies` gates local-machine
  actions to that machine only). The desktop companion no longer launches Local Mixtape (`mxtp ui`),
  keeping the hub as the single web UI. The window's CSP allows only its own files and
  Tauri's IPC; its capability (`desktop/capabilities/default.json`) grants only the app's
  own commands and listening for events: no shell, file system or opener permission. The
  Rust side opens a checked `https://` or `http://127.0.0.1` address with the system's own
  opener (`desktop/src/browser.rs`: `xdg-open` or `open`, one argument, no shell, the child
  reaped on its own thread); there is no opener plugin.
- It carries no copy of the hub's files: `desktop/tauri.conf.json` lists the window's own
  `desktop/ui/` files and the hub's mark and fonts from `crates/mixtape-web/static/`, which
  Tauri serves flat beside them, and the tray and bundle icons are the hub's `favicon.png`
  and `icon-512.png`. Tauri is built without its default features beyond the window, tray,
  PNG icons, compression and D-Bus (which reads the desktop's dark or light setting).

Planned: CI and release builds for it, a macOS app bundle, starting at login, and one
instance at a time.

## Moving the hub
Restore the git store and the keystore on the new machine, then point clients at it.
The keystore key needs an offline backup that isn't tied to one machine's hardware.
Machines without a built-in passkey sign with a phone (hybrid QR) or a hardware key.
Enrol at least two authenticators.

## Supply chain
Built: a committed `Cargo.lock`, a pinned toolchain (`rust-toolchain.toml`), a local CI gate
(`scripts/check.sh`) plus manual `workflow_dispatch` CI workflows
(`.github/workflows/ci.yml`) covering fmt, clippy and the tests on x86_64
and arm64 Linux, the Mac crates' tests on Apple Silicon macOS, and the desktop journeys in
two shards (`.github/workflows/nightly.yml` adds phone width, perf and real VMs), and a
release workflow (`.github/workflows/release.yml`) that builds static Linux musl and macOS
binaries with `SHA256SUMS` and, on `v*` tags, GitHub build-provenance attestations; every
workflow action is pinned by commit. CI also runs cargo-deny (`deny.toml`): it fails on a
known advisory or yanked crate, a licence outside the allowed list, a crate from anywhere
but crates.io, or a second version of a crate that isn't listed with its reason. Shared
dependencies are declared once, in the workspace `Cargo.toml`, which also sets the release
profile: fat LTO, one codegen unit, `opt-level = "s"` and stripped symbols, with every hot
crate (the core and its scanner, signature checks, hashing, TLS through `aws-lc-rs`,
JSON, compression) kept at `opt-level = 3`, and `panic = "unwind"` left as it is, since
saves roll back and the hub's workers survive a panic by unwinding. `deploy/get.sh` and
`deploy/install.sh` check `SHA256SUMS` from the same release before installing anything
(catching corrupted or mismatched files; the trust root is the release and
`deploy/get.sh` on `main`).
Paired machines take a newer mxtp only by a digest the owner's passkey signed
(decision "Signed self-updating mxtp").
Planned: signing release binaries with a separate owner key, and verifying
signatures/attestations automatically in the installers.

## Threats
| Threat | Mitigation |
|---|---|
| Hub compromise | Not solved. Ordinary edits sync automatically via the passkey-authorized delegation key while background sync is on; sensitive boundaries (changes to trusted owner passkeys, new `mxtp` client binary digests, and any update while sync is paused) always require the owner's own passkey tap. A hub machine that is taken over still holds any active delegation key, serves the page that asks for the next tap, can withhold updates, and is trusted by any machine paired afterwards. MCP keys are in the hub's keystore, which no page shows and no session can read, and which no hub-run server can see. Planned: signing in Local Mixtape, signed `mxtp` builds. |
| Reverse-tunnel relay (`mxtp relay`) | Zero-trust with respect to updates and secrets: hubs authenticate with constant-time SHA-256 token digests bound 1:1 to a single allowed subdomain slug (preventing subdomain hijack), and ephemeral quick-tunnel hostnames are rejected so WebAuthn `rp_id` stays stable. The relay forwards HTTP/SSE without modifying passkey cookies, bearer tokens, or signed manifests; a compromised relay still cannot forge owner-signed or delegated updates (`mixtape-verify` rejects them) or decrypt MCP keystore secrets. |
| Another tailnet device | Only listed Tailscale logins can read; changes need a passkey session; each machine has its own token. tailscaled replaces any login header a client sends. |
| Another process on the hub machine | The login header counts only on connections from tailscaled's user id (root or the hub's own user; nothing else can open the socket), so a process of the hub's user can't claim the owner's login on the socket. Not solved: any local process, another user's included, can open the hub's own Tailscale address, where `tailscale serve` attaches the hub machine's login, which the installer allows; it can read the hub and, in the first-run window, enrol the first passkey (mitigation: a hub machine only the owner uses, or a tag or separate login for it outside `allowed_logins`). Also, the hub's user can edit `hub.toml` (say, `serve_uid`) or the hub binary and restart the hub, and can write to the repos directly. The hub warns at start when `serve_uid` is its own user id. |
| A taken-over hub reaching machines over SSH | The hub runs no SSH and needs no SSH access to any machine (decision "Remove SSH from the hub"). Installs over SSH run only from the owner's own computer (`mxtp machines add`), with its own keys; the target is checked strictly and passed after `--`, never through a shell. |
| Poisoned content (skills, memory, hooks) | `Untrusted<Markdown>` and sanitised rendering keep it from running in the hub's pages. The content scanner (`crates/mixtape-core/src/scan.rs`) flags injected instructions, hidden characters, script or HTML and download-and-run commands on the item and before sending; it flags and never blocks, and its short pattern lists catch the common forms, not every rewording. A skill's other text files are scanned too. A file too large to check (over 1 MiB, or past a read budget) is flagged "Not scanned", never passed as clean. |
| Secret leaks | Tokens are stored as hashes; secret-looking values in hook commands are masked on screen (`mask_secrets`). MCP keys are age-encrypted, read only into `Secret<T>`, never logged or returned, and reach only their own server. The scanner flags secret-looking values in skills, instructions, memory and hooks (judged by `mixtape_core::catalog::secret`, the one key detector), without repeating them, but doesn't stop the save or the send. |
| A compromised MCP package run on the hub | It runs walled off: no sight of the keystore, the hub's state, config, home or repos, no privileges, and it dies with its server. It holds its own key and the hub's network: loopback services, the LAN and the tailnet stay in reach (debt register). |
| A stolen agent config | It holds that machine's gateway token, not a key: the owner revokes it on Machines with a passkey tap, and each server's `machines` and `tools` lists bound what it can reach. |
| Bad client writes | Pure plans, dry runs, managed entries only, atomic writes. |
| Replay of an old release | Release numbers must increase. |
| A hub flooding wake events | The stream holds only a number; `mxtp wake` starts at most one ordinary pass every 5 seconds (three per update), reads 4 KiB lines at most, and never passes anything it hears to a command or the daemon's socket. The daemon reads nothing from a connection, and a flood of pokes is one more pass at most every 5 seconds. Each machine holds at most 4 streams and the hub 64. |
| Tampering in transit, at the hub's file server or at GitHub | Signature and tree-hash checks in mxtp; packs from the hub are unpacked with `--strict` in an isolated staging repo and checked against the signed tree hash and tree safety limits before moving into the live copy. |
| Cookie values (decision 0110, amended) | Source capture needs both the hub's role and the machine's own local consent (`[cookies] source = true`); receiving as a sink is hub-controlled while Cookie Sync is enabled and injects only into Mixtape's dedicated UID-checked CDP browser; in Allowlist mode, non-allowlisted domains and counts never leave a source or enter hub state (and empty allowlists skip opening browser DBs); the hub's host and `__Host-mixtape` are hard-blocked; values are `Secret`s, sealed per domain in the vault, read only in the `.expose()` sites the test lists, and `/api/cookies/sync` is never compressed or stored. Not solved: a taken-over hub holds live sessions for every kept domain until the owner signs out there. |
| A hostile artifact (decision 0111) | The hub's preview runs it in an opaque origin (`sandbox` without `allow-same-origin`) behind a fetch-metadata gate; the public listener holds none of the hub's routes and no cookie; share passwords unlock a signed path grant, not a cookie; an agent's publish to what others see lands in preview. Residual: previews share the hub's origin by URL, and siblings under one wildcard base can toss cookies at each other. |
| Supply chain | Locked dependencies, pinned toolchain, local `scripts/check.sh` + manual `workflow_dispatch` CI with pinned actions, cargo-deny (`scripts/check.sh --full` / `ci.yml`), and release builds with `SHA256SUMS` and tag-only GitHub build-provenance attestations. Planned: a separate owner signing key checked by the installers. |

## Verification
`e2e/` (Playwright, dev-only) runs the real hub and mxtp in throwaway worlds and drives
every feature as the owner would. The project skill `.agents/skills/verify` explains how
to run it and how to read the evidence, and its `features/` map defines coverage; the
`feature_map` test in `mixtape-web` keeps the map in step with the router (decision 0043).
The VM level (`e2e/vm/`, `e2e/lib/vm.mjs`) runs the install script and mxtp on stock
Ubuntu, Debian and Arch machines under KVM, against the same throwaway hub and owner;
`e2e/vm/macos-apfs.sh` covers a real Mac without a VM.

## Data on disk (source of truth, in git)
| Item | Location |
|---|---|
| Global skills | `<knowledge>/skills/<name>/SKILL.md`, public ones in a separate skills repo |
| Project skills | `<repo>/.agents/skills/<name>/SKILL.md` |
| Instructions | `<knowledge>/AGENTS.md`; each project's `AGENTS.md` / `CLAUDE.md` |
| Memory | `<knowledge>/memory/**.md` (frontmatter: name, description, metadata.type/host); Claude Code's per-repo notes under `memory/projects/<project>/` |
| Where each skill goes | `<knowledge>/mixtape/placements.toml`: only exceptions (agents off, only-projects, items kept outside); see `documents/skills.md` |
| Hooks | `<knowledge>/hooks/<name>/` and `<repo>/.agents/hooks/<name>/`: a manifest (event, matcher, harnesses, optional machines) plus its script and any script it carries |
| Slash commands | `<knowledge>/commands/<name>.md` in Claude Code's format; linked, or rendered into mxtp's `sources/rendered/` and linked, for each agent that has commands (`crates/mixtape-harness/HARNESSES.md`) |
| Subagents | `<knowledge>/agents/<name>.md` in Claude Code's format (frontmatter `name` and `description`, then the prompt), placed the same way for Claude Code, Codex, OpenCode and Grok Build (decisions 0028, 0078, 0079); listed and edited on the Subagents page (`/subagents`) |
| MCP servers | `<knowledge>/mcp.toml`: local (stdio) servers, written into each harness's MCP config by mxtp (decision 0055); hub and remote servers, which the hub's gateway serves only from the commit the latest signed update pins, plus the built-in `mixtape` server (`/gateway/mixtape`), which mxtp writes into Claude Code's, OpenCode's and Pi's configs as the gateway's address plus a reference to the machine's token file |
| MCP keys | `<state>/keystore/<name>.age` and `identity.txt` on the hub, never in git |
| Cookie sync | `<state>/cookies/index.json` (metadata only) and `<state>/cookies/vault/<hash>.age` (one domain's sealed cookies) on the hub; `~/.local/state/mixtape-client/cookies.json` (what a sink injected, keys only) on a machine; never in git |
| Artifacts | `<state>/artifacts/` on the hub (blobs, one manifest per version, comments, shares, domains, 30-day trash), never in git; the switch is `<knowledge>/mixtape/artifacts.toml`; a machine's read-only mirror in `~/.local/share/mixtape/artifacts/` |
| A hub-run server's own folder | `<state>/mcp-servers/<name>/`: `home` (its `HOME` and download cache) and `work` (where it starts); the only part of the hub's files it sees |
| Proposals from machines | `<state>/proposals.json` on the hub (0600), out of git: the content until the owner decides, then only the record |
| Notes a machine already sent | `~/.local/state/mixtape-client/memory-returned.json` (0600): keys only |
| The daemon's wake socket | `$XDG_RUNTIME_DIR/mixtape/apply.sock` (0600 in a 0700 folder), else `~/.local/state/mixtape-client/run/apply.sock`: carries nothing; what the daemon remembers is in memory only |
| mxtp builds on a machine | `~/.local/lib/mixtape/versions/<sha256-16>/mxtp` (with `.install-complete`), `current` and `previous` links to them, `~/.local/bin/mxtp` linking to `current`; how the last swap went in `~/.local/state/mixtape-client/update-state.json` (0600) |
| A machine's gateway token | `~/.local/state/mixtape-client/gateway/` on each machine (0600): the token in the three forms agents read it in; agents' configs name the files |
| Projects, machines | `mixtape.toml` in the hub's data repo |

`<knowledge>` is the user's knowledge repo, configured on the hub.

On each machine, mxtp copies anything it replaces that the new content doesn't hold byte
for byte to `~/.local/state/mixtape-client/replaced/<UTC date>/<path in the home>` first, and
its report names each copy (`mixtape-client::keep`; decision "mxtp keeps a copy of what it replaces").
Files edited or added in its own copies (`~/.local/share/mixtape/sources`, read-only between
checkouts) are kept the same way before a copy is reset (decision "Mixtape's local copies are
read-only, and nothing is reset or overwritten before it is kept").
