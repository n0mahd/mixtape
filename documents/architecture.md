# Architecture

The target is hexagonal, kept lean: a pure core with ports (`internal/core/`), adapters
in focused packages under `internal/`, a single pure-Go binary (`cmd/mxtp/`) that wires
client, hub, and relay together, and a two-process Go desktop app (`desktop/`).
`internal/core/architecture_map_test.go` fails when this page and the workspace disagree
about which `internal/` packages exist or when any living doc names a path that isn't there.

## Start here
| Task | Read first |
|---|---|
| What Mixtape protects and where that stops (keys, passkeys, agents, the hub machine) | `documents/security.md` (user-facing), then the decision records it names |
| A page or form in the hub | `internal/web/server.go` (routes), then the handler file in `internal/web/` and `internal/webviews/templates/` |
| Saving an edit as a commit | `internal/hubapi/change.go`, `internal/store/change.go`, `internal/git/repo.go` |
| Sign-in, sessions, passkeys | `internal/webauth/auth.go`, `internal/webauth/passkeys.go`, `internal/signer/passkey.go`, the desktop app's browser hand-off in `internal/webauth/app_signin.go`; who a request is from: `internal/tailscale/tailscale.go` |
| Sending an update | `internal/hubapi/distribute.go` (background sync worker, check & sign under lock, push, store), `internal/signer/delegation.go` (full-scope delegation, pause and resume), `internal/hubapi/release.go`, `internal/crypto/release.go`, `internal/store/review.go` |
| Pairing and installing on a machine | `internal/hubapi/distribute.go`, `internal/webauth/qr.go` (inline SVG pairing QR code for iPhone), `internal/hubapi/clients.go`, `internal/hubapi/install.go`, `internal/hubapi/install_script.go`, `internal/client/ssh.go` (`mxtp machines add`) |
| What mxtp does on a machine | `internal/client/pass.go` (one run), `internal/client/self_update.go` (signed self-update with rollback), `internal/client/release.go` (delegation scope and clock verification), `internal/client/plan.go`, `internal/client/apply.go`, `internal/client/warm.go` (in-memory warm cache), `internal/client/daemon.go` (`mxtp daemon`), `deploy/mxtp-daemon.service` |
| How a machine hears of a new update at once | `internal/webauth/events.go` (`GET /api/events`), `internal/client/wake.go` (`mxtp wake`), `deploy/mxtp-wake.service` |
| How open hub pages live-refresh with zero polling | `internal/webauth/ui_events.go` (`GET /ui/events`: owner-only monotonic generation counter `{"gen":N}`), `data-ui-gen` in `internal/webviews/templates/base.html`, and the visibility/focus listener in `internal/webviews/static/mixtape.js` |
| How a machine gets the pinned files | `internal/hubapi/trees.go` (hub side, with `?have=` delta packs and pack cache), `internal/client/sources.go` (machine side), `internal/git/pack.go` |
| How one agent's config is written | `internal/harness/layout.go` and that format's file; golden files in `internal/harness/testdata/fixtures/` and `internal/harness/HARNESSES.md` |
| MCP servers | `internal/core/catalog/` (rules), `internal/core/secret/` (the one key detector), `internal/store/mcp.go`, `internal/store/gitconfig.go`, `internal/harness/` (MCP formats), `internal/client/plan.go`, `internal/web/mcp_handlers.go`, `internal/store/review_mcp.go` |
| Reading the store and agent folders | `internal/store/catalog.go`, `internal/store/harness.go`, `internal/store/read_cache.go` |
| How the hub's pages share reads of the store | `internal/hubapi/snapshot.go` (slices, generation, watcher), `internal/hubapi/state.go` |
| The content scanner and its flags | `internal/core/scan/scan.go`, `internal/core/secret/quick.go`, `internal/core/secret/oracle.go`, `internal/store/catalog.go`, `internal/hubapi/flag_acks.go` (SHA-256-pinned dismissals), `internal/store/review.go`, `internal/webviews/templates/risk.html` |
| Where a skill goes (agents, projects) | `documents/skills.md`, `internal/core/catalog/`, `internal/harness/`, `internal/web/skills_handlers.go` |
| A change that touches several files | `internal/store/change.go` (the pipeline every save calls), `internal/hubapi/change.go` (owner/CLI/agent actors, session & CSRF), `internal/store/library.go` |
| Writing a whole file outside a repo (state, config) | `internal/safefs/atomic.go`, `internal/safefs/safepath.go`, `internal/safefs/root.go`, `internal/safefs/lock.go`, `internal/safefs/seal.go` |
| Per-agent skill switches | `internal/harness/` and `internal/harness/HARNESSES.md` |
| Slash commands | `internal/harness/`, `internal/client/desired.go`, `internal/core/catalog/` |
| Creating, moving, deleting skills | `internal/web/skills_handlers.go`, `internal/store/skill_folder.go`, `internal/store/skill_files.go` |
| Editing hooks | `internal/web/hooks_handlers.go`, `internal/store/hook_files.go` |
| Deleting memory notes and hooks | `internal/web/instructions_memory_handlers.go`, `internal/web/hooks_handlers.go` |
| The look: design system, theme switch, folding, (i) popovers | `documents/design.md`, `internal/core/ui/` (shared Tactile Studio tokens, declarative `Screen` model, safe routes & Markdown parser), `internal/ui/` (shared local-cache & live Hub `Screen` builders), `internal/webviews/static/mixtape.css`, `internal/webviews/static/mixtape.js`, `internal/webviews/templates/base.html` |
| Switches that change at once and save in the background | `internal/webviews/static/optimistic.js`, `internal/hubapi/change.go`, `internal/webviews/fragments.go` |
| Built-in files, their versioned URLs and the icon sprite | `internal/webviews/` (`/static/<version>/<name>`, cached for good; `icons.svg` sprite built from `internal/webviews/icons.go`), `internal/webviews/static/fonts/LICENSES.md` |
| Parts of a page that refresh themselves | `data-live`, `data-poll`, `data-load` in `internal/webviews/static/mixtape.js`; `e2e/journeys/security/live-swap.spec.mjs` |
| Compression of pages and its BREACH walls | `internal/webauth/compress.go` (`NoCompress`, fetch-metadata gate), `internal/webauth/auth.go` (masked CSRF) |
| Installing the hub as an app (PWA) | `internal/webviews/static/manifest.webmanifest`, `internal/webviews/static/sw.js`, `internal/webviews/static/mixtape.js` |
| Home: Get started, tiles, To review | `internal/web/home_handlers.go`, `internal/webviews/templates/overview.html` |
| What a machine reports: Machines faults vs Home's To review | `internal/core/kernel/`, `internal/hubapi/clients.go`, `internal/web/board_cookies_machines_settings.go`, `internal/webviews/templates/machines_list.html` |
| How mxtp reaches the hub, and says when it can't | `internal/client/http.go`, `internal/client/pass.go`, `internal/client/entry.go` |
| What machines send back (proposals, Claude Code's notes) | `internal/client/memory_return.go`, `internal/client/skill_return.go`, `internal/client/instruction_return.go`, `internal/hubapi/proposals.go`, `internal/webviews/templates/from_machines.html` |
| Dreaming (3-way `Off`/`Suggest`/`On` scopes, Instruction Pruning, built-in `dream` skill, session counter, runner) | `internal/core/dream/`, `internal/hubapi/dream.go`, `internal/client/builtins.go`, `internal/client/dream.go` |
| Bringing things into Mixtape, Tidy up | `internal/store/outside.go`, `internal/hubapi/tidy.go`, `internal/hubapi/core_mcp_tools.go` (`list_review_items`, `bring_in`) |
| A hook's command and the script it carries | `internal/core/catalog/`, `internal/store/hook_carry.go`, `internal/client/desired.go` |
| Instruction files | `internal/harness/`, `internal/store/outside_instructions.go`, `internal/web/instructions_memory_handlers.go` |
| Skill updates & Add from GitHub | `internal/store/lock.go`, `internal/web/skill_updates_handlers.go` |
| Projects and memory on each machine | `internal/client/projects.go`, `internal/store/project_links.go` |
| The MCP gateway and keys | `internal/gateway/gateway.go`, `internal/gateway/mask.go`, `internal/gateway/catalog.go`, `internal/gateway/approvals.go`, `internal/gateway/oauth.go`, `internal/gateway/meta.go`, `internal/gateway/stdio.go`, `internal/gateway/sandbox.go`, `internal/hubapi/gateway_mount.go`, `internal/web/mcp_handlers.go`, `internal/client/mcp_proxy.go`, `internal/hubapi/core_mcp.go`, `internal/hubapi/core_mcp_schema.go`, `internal/hubapi/core_mcp_tools.go`, `internal/hubapi/mcp_oauth.go`, `internal/keystore/keystore.go`, `internal/crypto/age.go` |
| The hub from the terminal (`mxtp skills …`, CLI tokens) | `internal/hubapi/admin_api.go` (`/api/admin/*`), `internal/hubapi/change.go`, `internal/webauth/tokens.go`, `internal/client/admin.go` |
| The built-in `mixtape` skill on machines | `BuiltinMixtapeSkillMD` in `internal/client/builtins.go` (written read-only, `<= 90` lines checked by `internal/client/builtins_test.go`) |
| Zero-fork T3 Code MCP, app themes (Herdr Desktop & T3 Code), keybindings, and overlays | `internal/harness/`, `internal/overlay/themes.go`, `internal/overlay/onboarding.go`, `internal/overlay/proxy.go`, `internal/overlay/api.go`, `internal/overlay/herdr.go`, `internal/overlay/assets/` |
| Local Mixtape (`mxtp ui`) | `documents/local-mixtape.md`, `internal/client/ui/`, `internal/client/ui_backend.go` |
| The desktop app (two-process Go daemon + WebView child, local-first offline browsing, native This machine tab, in-app self-updater, tray, first-run pairing) | "Mixtape desktop" below, `desktop/cmd/mixtape-desktop/`, `desktop/cmd/mixtape-desktop-ui/`, `desktop/cmd/mixtape-passkey-helper/`, `desktop/internal/app/`, `desktop/internal/localui/`, `desktop/internal/policy/`, `desktop/internal/policy/local_bridge.js`, `desktop/internal/ipc/`, `desktop/internal/updater/`, `desktop/internal/passkey/`, `desktop/internal/control/`, `desktop/internal/tray/`, `desktop/internal/webview/`, `desktop/ui/`, `internal/webviews/local_builders.go`, `internal/webviews/templates/desktop_this_machine.html`, `internal/webviews/static/this-machine.js` |
| Cookie sync (decision 0110) | `internal/core/cookies/` (pure rules & `CookieStore` port; never a value), `internal/keystore/vault.go` (encrypted per-domain entries), `internal/hubapi/cookies.go`, `internal/web/board_cookies_machines_settings.go`, `internal/cookies/` (pure-Go read-only SQLite + WAL, Chromium/Firefox, keyring, sink launcher, UID-checked CDP) |
| Artifacts (decision 0111) | `internal/core/artifacts/` (pure rules, policy & `ArtifactStore` port), `internal/store/artifacts_store.go`, `internal/store/artifact_mirror.go`, `internal/hubapi/artifacts_api.go`, `internal/web/artifacts_handlers.go`, `internal/hubapi/core_mcp_tools.go`, `internal/client/admin.go`, `internal/client/builtins.go` |
| Live Work Board | `internal/core/board/` (bounded DTOs, zero-regex `.t3-project/board.md` parser, classifier, redactor, `BoardStore` port), `internal/store/board_store.go`, `internal/hubapi/board.go`, `internal/web/board_cookies_machines_settings.go`, `internal/board/` (read-only SQLite collector, allowlisted `t3` CLI runner, WAL-debounced daemon sync, `mxtp board` CLI) |
| External agent workspaces | `internal/core/agents/` (workspace config, bounded snapshots, discovery, migration, 3-way reconciler & `PlanHash` push confirmations, `StateStore` & `Provider` ports across `openbot`, `grokbot`, `muse`, and `dot`), `internal/agents/` (`FileStateStore` under `<stateDir>/agents/`, read-only OpenBot SQLite collector, local GrokBot & Muse adapters, non-pulling `DotProvider` in `dot.go`, SSRF/Tailnet remote client, portable `.zip` bundle builder), `internal/store/workspaces.go`, `internal/hubapi/agents.go`, `internal/hubapi/agents_migrate.go`, `internal/hubapi/agents_twoway.go` (`POST /api/agents/sync`, `GET /api/agents/pending-pushes`, `POST /api/agents/push-ack`, `/api/admin/agents*`, read-only Core MCP tools plus write-scoped `backup_agent_workspace` for Dot), `internal/web/agents_handlers.go` (Flows 1A–4 including guided Connect Dot via MCP, `/mode`, `/conflicts/resolve`, `/push/preview`, `/push`), `internal/webviews/views_agents.go`, `desktop/internal/localui/` (offline `/agents`, `/agents/{slug}`, & grouped scope picker), `internal/client/agents.go` (`mxtp agents`, opt-in daemon sync & dual-consent `allow_push = true` push worker with `replaced/agents/<slug>/` backups, skipping MCP-push-only `dot` workspaces) |
| Routines (scheduled tasks backup) | `internal/core/routines/` (schema v1 `routine.toml` parser/formatter, slug derivation, backup-only 3-way reconciler, `StateStore` port), `internal/routines/` (`FileStateStore` under `<stateDir>/routines/`, read-only T3 `scheduled_tasks` SQLite collector), `internal/store/routines.go` |
| Standalone passkey setup, outbound tunnels & relay | `internal/hub/init.go` (`mxtp hub init`), `internal/relay/tunnel.go`, `internal/relay/frame.go`, `internal/relay/relay.go` (`mxtp relay`) |
| Public documentation site (`docs.mxtp.dev`, human HTML + agent `llms.txt` / `.md`) | `docs/content/`, `docs/build.mjs` (zero-dependency builder and `--check` drift verifier), `docs/verify.mjs`, `docs/assets/`, `docs/wrangler.jsonc`, `docs/public/` |
| iOS companion app & Safari Web Extension (decision 0113) | `ios/Mixtape/`, `ios/MixtapeExtension/`, `ios/MixtapeShared/`, `ios/MixtapeTests/` |

## Components
- **`mxtp` (`cmd/mxtp/`)**: single static pure-Go binary (`CGO_ENABLED=0`) for every
  supported OS. Runs client commands everywhere (`mxtp status`, `mxtp run`, `mxtp daemon`,
  `mxtp wake`, `mxtp ui`, `mxtp skills`, …), the hub server and commands (`mxtp hub …`,
  or when invoked via a `mixtape-hub` symlink), and the self-hostable relay (`mxtp relay`).
- **Local Mixtape**: `mxtp ui`, a page `mxtp` serves for its own login on `127.0.0.1`
  and opens in the system browser. See "Local Mixtape" below and `documents/local-mixtape.md`.
- **Mixtape desktop (`desktop/`)**: an optional two-process Go desktop app in its own
  Go module (`desktop/go.mod`) — a pure-Go background daemon (`mixtape-desktop`, tray +
  control socket + updater + IPC policy) that spawns a disposable WebView child
  (`mixtape-desktop-ui`) only while a window is open, plus the optional Linux Polkit
  passkey helper (`mixtape-passkey-helper`).

Clients store the hub's address at pairing time. No hostname appears in the code.

## Packages
Built:

| Package | Role |
|---|---|
| `internal/core` | Pure domain types, wire formats, content scanner (`scan/`), secret detector (`secret/`), catalog rules (`catalog/`), dreaming policy (`dream/`), shared UI model & Tactile Studio tokens (`ui/`), shared kernel (`kernel/`), and hexagonal ports (`agents/`, `artifacts/`, `cookies/`, `board/`, `routines/`). Zero I/O enforced by `depguard` in `.golangci.yml` (with `internal/core/architecture_map_test.go` verifying doc/repo parity). |
| `internal/crypto` | Post-quantum and classical cryptography: hybrid `ML-KEM-768 + X25519` age encryption, strict Ed25519 + FIPS 204 ML-DSA-87 release/delegation signing & verification (`VerifiedRelease`), WebAuthn COSE/ES256/EdDSA verification, T3 overlay ML-DSA-44 proofs, and PBKDF2 share passwords. |
| `internal/safefs` | Symlink-refused bounded file I/O (`Lstat` + `O_NOFOLLOW|O_NONBLOCK` + `(dev, ino)` check), `os.Root` containment, crash-safe atomic writes (`O_CREATE|O_EXCL` + `Sync` + `Rename`), advisory `flock` locking, and read-only sealing (APFS-safe rename-before-`0555` order). |
| `internal/git` | Git through the `git` CLI (`exec.go`, `repo.go`, `objects.go`, `pack.go`, `checkout.go`, `trailers.go`): commit, push, clone, fetch, batched `git cat-file --batch`, bounded tree packs with `?have=` deltas, and strict staging unpack + tree-hash verification. |
| `internal/harness` | Pure config formatters and layout definitions for every supported harness (Claude Code, Claude Desktop, Codex, OpenCode, Pi, Antigravity, Amp, Muse, Grok Build, Cursor, Copilot CLI, Kiro, T3 Code, Herdr). Golden fixtures in `internal/harness/testdata/fixtures/` and layout spec in `internal/harness/HARNESSES.md`. |
| `internal/store` | Reads the knowledge/skills/project stores and harness folders, computes update reviews (`review.go`, `review_mcp.go`), commits multi-file changes atomically (`change.go`), implements `ArtifactStore` (`artifacts_store.go`), `artifact_mirror.go`, and `board_store.go`, and caches page reads (`read_cache.go`). |
| `internal/keystore` | Encrypted hub keystore (`keystore.go`, hybrid `ML-KEM-768 + X25519` age files with transparent legacy X25519 upgrade, export/restore backups) and `Vault` (`vault.go`) for per-domain encrypted cookie blobs. |
| `internal/tailscale` | Verifies `Tailscale-User-Login` strictly on Unix socket connections whose kernel peer UID (`SO_PEERCRED`) matches `tailscaled` (`serve_uid`). |
| `internal/signer` | WebAuthn passkey enrolment, sign-in, update signing, setup links, and background-sync delegation key management. |
| `internal/relay` | Outbound Cloudflare Tunnel & WebSocket relay client adapters (`tunnel.go`, `ws.go`, `frame.go`) and the self-hostable `mxtp relay` server (`relay.go`). |
| `internal/gateway` | MCP gateway: Streamable HTTP routing, response secret masking (`mask.go`), cached tool catalog (`catalog.go`), passkey tool approvals (`approvals.go`), OAuth2 PKCE upstream connections (`oauth.go`), `/gateway/all` meta-tools (`meta.go`), and bubblewrap-sandboxed hub stdio servers (`stdio.go`, `sandbox.go`). |
| `internal/webauth` | Hub sessions, masked CSRF tokens, passkey ceremonies, fresh-tap verification windows, CLI tokens, desktop browser sign-in hand-off (`app_signin.go`), BREACH-gated compression (`compress.go`), SSE streams (`events.go`, `ui_events.go`), QR codes, and hub self-updater (`hub_update.go`). |
| `internal/webviews` | Embedded HTML templates (`templates/`), versioned static assets (`static/`), precomputed gzip/Brotli serving, inline SVG icon sprite (`icons.go`), safe Markdown rendering (`markdown.go`), persistent agent workspace views (`views_agents.go`), and optimistic POST fragment rendering (`fragments.go`). |
| `internal/hubapi` | Hub state, snapshot cache, release builder & background sync worker (`distribute.go`), client/machine APIs, tree pack serving (`trees.go`), `/api/admin/*` CLI API (`admin_api.go`), built-in 43-tool Core MCP server (`core_mcp*.go`, `mcp_oauth.go`), agent workspace sync & Dot `backup_agent_workspace` (`agents.go`), proposals, cookies, artifacts, board, dreaming, tidy, and install script serving. |
| `internal/ui` | Shared declarative `Screen` builders (`internal/core/ui/`): `BuildLocalScreen` for instant frame-0 offline Desktop rendering and `BuildHubScreen` for all 13 live Hub surfaces served via `/api/ui/screen`. |
| `internal/web` | Hub HTML web UI routes and handlers (`server.go`, `home_handlers.go`, `skills_handlers.go`, `skill_updates_handlers.go`, `instructions_memory_handlers.go`, `hooks_handlers.go`, `agents_handlers.go`, `mcp_handlers.go`, `artifacts_handlers.go`, `auth_handlers.go`, `board_cookies_machines_settings.go`, `ui_api_handlers.go`). |
| `internal/hub` | Hub composition root (`server.go`), `hub.toml` loader (`config.go`), `mxtp hub init` (`init.go`), and `mxtp hub keystore` (`keystore_cmd.go`). |
| `internal/cookies` | Client-side pure-Go cookie sync engine: zero-CGO read-only SQLite + WAL parser (`sqlite.go`), Chromium/Firefox decryption, OS keyring adapters, dedicated sink launcher, and UID-checked loopback DevTools injection (`cdp.go`, `ws.go`). |
| `internal/board` | Client-side Live Work Board collector (`t3_sqlite.go`, `coord_sqlite.go`, `collector.go`), allowlisted `t3` CLI action runner (`actions.go`), WAL-debounced sync (`sync.go`), and `mxtp board` CLI (`cli.go`). |
| `internal/agents` | External agent workspace adapters: symlink-safe atomic `FileStateStore` (`state_store.go`) under `<stateDir>/agents/`, read-only OpenBot SQLite/workspace collector (`openbot.go`), local GrokBot & Muse pull/push adapters (`grokbot.go`, `muse.go`), non-pulling OpenAI Dot MCP-push adapter (`dot.go`), SSRF/Tailnet-hardened remote provider (`remote.go`), and deterministic secret-free `.zip` bundle builder (`bundle.go`). |
| `internal/routines` | Scheduled tasks and routines adapters: symlink-safe atomic `FileStateStore` (`state_store.go`) under `<stateDir>/routines/` and read-only T3 Code `scheduled_tasks` SQLite collector (`t3_collector.go`). |
| `internal/overlay` | T3 Code & Herdr Desktop overlays and app theme installer (`proxy.go`, `api.go`, `herdr.go`, `themes.go`, `onboarding.go`, `session.go`, `crypto.go`, and embedded JS/CSS/theme assets in `assets/`). |
| `internal/client` | `mxtp` client composition root (`entry.go`), sync pass (`pass.go`, `plan.go`, `apply.go`, `desired.go`, `sources.go`, `keep.go`, `warm.go`), `daemon.go`, `wake.go`, `self_update.go`, `mcp_proxy.go`, `dream.go`, `ssh.go`, `admin.go`, built-in skills (`builtins.go`), and Local Mixtape (`ui/`). |

Harnesses with a layout: Claude Code, Claude Desktop, Codex, OpenCode, Pi, Antigravity, Amp, Muse, Grok
Build, Cursor, Copilot CLI and Kiro. T3 Code and Herdr are hosts that run those agents, so their layouts have no skill/instruction/hook folders; T3 Code additionally receives zero-fork sync of `mcpServers` (`~/.t3/userdata/settings.json`), built-in and store-backed themes (`~/.t3/userdata/themes/`), and optional `keybindings.json`. Claude Desktop consumes skills, memory, and global instructions over MCP (`mxtp mcp-stdio` in `claude_desktop_config.json`, zero foreign keys, tracked via `claude-desktop-mcp.json`).

`cmd/mxtp/` is the composition root. No DI framework. Read-only screens query the store directly instead of going through use cases.

## Rules to keep
- `internal/core` does no I/O. Enforced by `depguard` (`core-purity`) in `.golangci.yml`.
- Production code runs `git` only through `internal/git`.
- Only `internal/hub` and `internal/client` read configuration and the environment. The
  desktop app (`desktop/`) reads `mxtp`'s files read-only and never its token.
- Every state-changing route checks the passkey session and CSRF token (or, on
  `/api/admin/*`, a live CLI token) before it reads or changes anything (`internal/hubapi/change.go`,
  `internal/webauth/auth.go`, `internal/hubapi/admin_api.go`).
- Whole files outside a repo are written only through `internal/safefs/` (`atomic.go`,
  `safepath.go`, `root.go`).
- Zero CGO SQLite (`mattn/go-sqlite3` is never imported): cookie DBs use the pure-Go
  read-only B-tree + WAL parser (`internal/cookies/sqlite.go`) and T3 `statev2.sqlite`
  / `.t3-project/coord.db` use read-only `sqlite3 -init /dev/null -bail -readonly -json`
  (`internal/board/t3_sqlite.go`, `internal/board/coord_sqlite.go`).

## Contexts
In `internal/core`:
- **Catalog** (`internal/core/catalog/`): skills, instruction files, memory, hooks, slash commands, placements, MCP servers.
- **Scanning & Secrets** (`internal/core/scan/`, `internal/core/secret/`): pure content scanner checks and the single key detector.
- **Cookies** (`internal/core/cookies/`): browser metadata, policy, hard blocks, and the vault-absent `CookieStore` port. Never a value.
- **Artifacts** (`internal/core/artifacts/`): safe slugs/paths, manifests, routing, policy (`May`), and `ArtifactStore` port. Data outside git.
- **Live Work Board** (`internal/core/board/`): bounded machine work reports, zero-regex `.t3-project/board.md` parser, assistant-question classifier, secret redaction, and `BoardStore` port.
- **Agent Workspaces** (`internal/core/agents/`): external agent workspace config (`workspace.toml`), bounded remote snapshots, deterministic three-way reconciliation, and `StateStore` / `Provider` ports.
- **Routines** (`internal/core/routines/`): schema v1 routine config (`routine.toml`), deterministic slug derivation, bounded remote snapshots, backup-only three-way reconciliation with independent secret refusal and scanning, and `StateStore` port.
- **Dreaming** (`internal/core/dream/`): `mixtape/dream.toml` policy, 3-way `Off`/`Suggest`/`On` scopes, allowlisted agents, and report wire types.
- **Shared UI** (`internal/core/ui/`): embedded Tactile Studio Light/Dark design tokens (`tokens.json`), declarative JSON-serializable `Screen`/`Shell`/`Section`/`BoardScreen` view models, canonical 14-surface route validation, and zero-I/O safe Markdown block parsing shared by Web and native Desktop.
- **Shared kernel** (`internal/core/kernel/`): IDs, `Scope`, `HarnessKind`, `TreeHash`, problem kinds, contact errors.

## How a change travels
1. An edit in the UI, CLI, or built-in MCP server becomes a git commit via `internal/store/change.go`.
2. The content scanner (`internal/core/scan/scan.go`) flags anything risky without blocking.
3. Save sends (decision 0024): the hub builds update N (a signed release underneath),
   pinning Knowledge and public skills at their commits and tree hashes; project repos
   name each project and its remote so `mxtp` can find local checkouts.
4. Under background sync (decision 0108), the owner's sign-in tap signs a full-scope
   hybrid `Ed25519 + ML-DSA-87` delegation (`<state>/delegation.json`, mode `0600`) so
   routine edits sync automatically; sensitive boundaries (`owner_keys`, `client_builds`,
   or any update while sync is paused) always wait for the owner's own passkey tap.
5. `mxtp` pulls the update (on its timer or immediately via `mxtp wake` on `GET /api/events`),
   verifies the signature and strictly increasing release number, fetches missing trees
   from `GET /api/source/{key}/{commit}` (or the optional git remote), unpacks in an
   isolated staging repo with `git index-pack --strict`, verifies the signed tree hash,
   preserves any local edits under `~/.local/state/mixtape-client/replaced/`, computes a
   pure plan (`internal/client/plan.go`), writes managed entries atomically, and reports
   status back to the hub.

## Trust model
- The hub proposes; the user's passkey authorises (decision 0007). Since decision 0108,
  sign-in (or Resume sync) mints an ephemeral hybrid `Ed25519 + ML-DSA-87` delegation
  for background sync; `owner_keys` and `client_builds` always require an owner passkey
  tap, and **Pause sync** revokes the delegation and advances `delegations_not_before`.
- Every client machine (`internal/client/release.go`, `internal/crypto/release.go`)
  cryptographically verifies every release and delegation before touching any file.
- Secrets (MCP keys and cookie vault blobs) stay on the hub encrypted with hybrid
  `ML-KEM-768 + X25519` (`internal/keystore/`, `internal/crypto/age.go`), stored in wiped
  `[]byte` buffers in memory, and never enter git or agent configs.
- Hub-run MCP servers (`kind = "hub"`) run walled off inside bubblewrap
  (`internal/gateway/sandbox.go`) with cleared environment, no capabilities, and no
  access to the hub's home, state, keystore, config, or repos.

## Web UI
- Two access modes (`auth = "tailscale"` default over Unix socket + `SO_PEERCRED`, or
  `auth = "passkey"` standalone fail-closed over TCP/socket).
- Strict CSP (no inline script/style), per-response masked CSRF tokens, `SameSite=Strict`
  cookies, BREACH-gated compression (`internal/webauth/compress.go`), versioned immutable
  static assets (`internal/webviews/`), and sanitized Markdown rendering.

## Local Mixtape
Design: `documents/local-mixtape.md`. Served by `mxtp ui` (`internal/client/ui/`) on
`127.0.0.1` behind a per-start random secret path with `Host`, `Origin`, and CSRF gates.

## Mixtape desktop
Built in `desktop/` as an independent Go module (`desktop/go.mod`, `replace github.com/n0mahd/mixtape => ..`):
- Two-process architecture: `desktop/cmd/mixtape-desktop` (pure-Go daemon: system tray,
  single-instance `control.sock`, in-app self-updater, IPC origin/path policy, native
  passkey bridge — zero `localui`, `internal/store`, `internal/webviews`, or WebKit imports,
  tuned to `GOGC=25` / `GOMEMLIMIT=16 MiB`, deduplicated D-Bus/AppKit tray updates,
  macOS `@autoreleasepool` + zero-capacity `NSURLCache`, and adaptive `15s` → `60s` idle
  tray poller backoff, keeping idle RSS `<= 22 MiB`) spawns `desktop/cmd/mixtape-desktop-ui`
  only while a window is open, so closed-to-tray background RSS stays minimal.
- Zero-WebKit native passkey PIN modal (`desktop/internal/webview/prompt.go`,
  `desktop/internal/webview/prompt_linux.go`, `desktop/internal/webview/prompt_darwin.go`,
  `desktop/internal/webview/prompt_darwin.m`, `desktop/internal/webview/prompt_other.go`):
  in `policy.ModePasskeyPrompt`, `mixtape-desktop-ui` renders a native GTK3 / AppKit PIN
  dialog directly over the authenticated Unix-socket IPC (`passkey_prompt_info`,
  `passkey_prompt_submit`, `passkey_prompt_cancel`) with zero WebKit subprocesses and no
  loopback HTTP server.
- Universal low-RAM engine & two-stage background hibernation (`desktop/internal/webview/`,
  `desktop/cmd/mixtape-desktop-ui/`, `desktop/internal/localui/`): Linux WebKitGTK 4.1
  injects overridable low-RAM/cross-GPU defaults (`WEBKIT_DISABLE_DMABUF_RENDERER=1`,
  DFG/FTL JIT disabled, `MALLOC_ARENA_MAX=2`, glibc trim/mmap tunables), configures
  per-process `WebKitMemoryPressureSettings` (`32 MiB` NetworkProcess / `96 MiB`
  WebProcess), disables unused WebCore subsystems, and runs a rate-limited 12s
  unresponsive-renderer watchdog; macOS `WKWebView` bounds `NSURLCache` (`4 MiB` RAM /
  `16 MiB` disk), uses `nonPersistentDataStore` for onboarding/PIN windows, and purges only
  memory/disk caches on idle; `ModeHub` windows run two-stage background hibernation
  (Stage 1 Soft Idle at `MIXTAPE_IDLE_SECS=30` pausing `localui` polling and Hub
  reachability probes, Stage 2 Deep Hibernation at `MIXTAPE_HIBERNATE_SECS=300` guarding
  passkey/unsaved-form state before terminating the WebProcess or releasing `WKWebView` and
  restoring URL + scroll position on wake), while `mixtape-desktop-ui` bounds its Go heap
  (`GOGC=25`, `GOMEMLIMIT=16 MiB`), skips pre-allocating static gzip buffers via
  `webviews.SetPrecompressAssets(false)`, bounds `localui` `ReadCache`, and enforces a 60s
  IPC safety timeout in `desktop/internal/policy/` bridges (excluding passkey ceremonies).
- Local-first browsing inside `mixtape-desktop-ui`: `desktop/internal/localui/` serves
  read-only synced pages (`Home`, `Skills`, `Instructions`, `Memory`, `Hooks`, `MCP`,
  `Agents`, `Artifacts`, `This machine`) directly from local synced files using shared
  read-only builders in `internal/webviews/local_builders.go` and `internal/webviews/views_agents.go`, over dual loopback listeners
  (`LocalOrigin` + sandboxed `ArtifactOrigin` on `127.0.0.1:0` with distinct 256-bit
  capability bases), refreshing live via `EventLocalSynced` → `/ui/events` SSE and switching
  in the same window to `HubOrigin` for live-only pages, edits, or `?live=1`.
- Optional Linux root-isolated Polkit Fingerprint/Touch ID helper
  (`desktop/cmd/mixtape-passkey-helper`, installed via `desktop/linux/install-passkey-helper.sh`
  and `desktop/linux/dev.mxtp.passkey.policy`).
- Strict dual-origin IPC policy (`desktop/internal/policy/`, `desktop/internal/policy/local_bridge.js`):
  separate 256-bit nonces (`BridgeNonce` for `HubOrigin`, `LocalBridgeNonce` for
  write-once-registered `LocalOrigin`); `/_desktop/this-machine` IPCs run only on the exact
  paired hub or registered local origin and path; passkey ceremonies stay locked to
  `HubOrigin`; untrusted artifact/preview paths (`/a/`, `/s/`, `/board/preview/`) and
  `ArtifactOrigin` receive zero Desktop IPC capabilities and enforce `RESPONSE`-stage
  main-frame walls on Linux and macOS.
- Icons and packaging assets live in `desktop/icons/` and `desktop/linux/`.

## Supply chain
- Committed `go.sum` and `desktop/go.sum`, pinned toolchain in `mise.toml` and `go.mod`.
- Local CI gate (`scripts/check.sh` + `scripts/check-go.sh`) enforces `gofmt`, `go vet`,
  `golangci-lint` (including `gosec`, `depguard`, `exhaustive`, `gochecksumtype`),
  `nilaway`, `go test -race` across root and `desktop/`, `node docs/build.mjs --check`,
  and `deploy/test-install.sh`.
- Manual `workflow_dispatch` GitHub workflows (`.github/workflows/ci.yml`,
  `.github/workflows/nightly.yml`, `.github/workflows/release.yml`) build static
  `CGO_ENABLED=0` `mxtp` binaries across Linux (`x86_64`, `aarch64`) and macOS
  (`x86_64`, `aarch64`) plus Desktop bundles with `SHA256SUMS` and tag-only build
  provenance attestations.

## Verification
`e2e/` (Playwright, dev-only) builds the static Go `mxtp` binary (`e2e/lib/world.mjs`)
and drives the real hub and client in throwaway worlds. `.agents/skills/verify/SKILL.md`
and `.agents/skills/verify/features/` define coverage and visual proof gates.
`e2e/lib/vm.mjs` runs stock Ubuntu, Debian, and Arch VMs under KVM; `e2e/vm/macos-apfs.sh`
covers real macOS APFS checks.

## Data on disk (source of truth, in git)
| Item | Location |
|---|---|
| Global skills | `<knowledge>/skills/<name>/SKILL.md`, public ones in a separate skills repo |
| Project skills | `<repo>/.agents/skills/<name>/SKILL.md` |
| Instructions | `<knowledge>/AGENTS.md`; each project's `AGENTS.md` / `CLAUDE.md` |
| Memory | `<knowledge>/memory/**.md`; Claude Code's per-repo notes under `memory/projects/<project>/` |
| Where each skill goes | `<knowledge>/mixtape/placements.toml` (see `documents/skills.md`) |
| Hooks | `<knowledge>/hooks/<name>/` and `<repo>/.agents/hooks/<name>/` |
| Slash commands | `<knowledge>/commands/<name>.md` (`internal/harness/HARNESSES.md`) |
| Agent workspaces | `<knowledge>/workspaces/<slug>/` (`workspace.toml`, `INSTRUCTIONS.md`, `memory/*.md`, `channels/*.md`, `routines/*.md`, `mcp-servers.md`, `skills.md`) |
| Routines | `<knowledge>/routines/<slug>/` (`routine.toml`, `PROMPT.md`, optional non-executable `0644` `gate.sh`) |
| MCP servers | `<knowledge>/mcp.toml` |
| MCP keys & Cookie vault | `<state>/keystore/` and `<state>/cookies/` on the hub, never in git |
| Artifacts | `<state>/artifacts/` on the hub (switch in `<knowledge>/mixtape/artifacts.toml`); mirror in `~/.local/share/mixtape/artifacts/` |
| Proposals | `<state>/proposals.json` on the hub (0600), out of git |
| Client state & backups | `~/.local/state/mixtape-client/` (`state.json`, `last-update.json`, `replaced/`, `gateway/`, `outbox/`) |
| Projects, machines | `mixtape.toml` in the hub's data repo |
