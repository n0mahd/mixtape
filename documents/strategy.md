# Strategy

## Purpose
One place for your complete agent setup: skills, instruction files, memory, hooks and MCP
servers, kept once in your own hub and carried to every machine, harness and login.
Slash commands are in scope for every agent that has them (decision 0028); `mxtp` places
them, and the hub manages them alongside skills and hooks.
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
  Enforced by the 39/39 golden fixture tests in `internal/harness/testdata/fixtures/` and
  `internal/harness/golden_helpers_test.go`.
- Nothing of the owner's is lost by a pass: whatever `mxtp` replaces or removes without
  the new content holding it byte for byte is kept first (`internal/client/keep.go`); a
  config file is written only if it still holds the bytes it was planned from; and what
  the plan shows (`mxtp run --dry-run`) names every line, hook or layout that goes.
  Enforced by `internal/client/e2e_sync_test.go` and `internal/client/security_regression_test.go`.
- Mixtape's local copies (files and folders) are read-only between checkouts, and a copy is
  updated only after everything in it that differs from the commit last checked out there
  is kept; if it can't be kept, the copy stays as it was. Enforced by `internal/client/`
  and `internal/git/`.
- A pass with nothing to do writes nothing (decision 0042). Warm state between daemon
  passes lives in memory only (`internal/client/warm.go`).
- An update is applied only if the owner's passkey signed it — or an active, unexpired
  (or never-expiring) and unrevoked owner-signed full-scope delegation signed it within
  its scope, as `mxtp` checks for itself (`internal/client/release.go`, `internal/crypto/release.go`).
  A full-scope delegation (background sync, decision 0108) never changes `owner_keys` or
  `client_builds`. Every update's number must be strictly higher than the last one applied
  and its content must match the signed tree hash.
- Background sync signs only with the time taken after the git lock, pushes only the
  exact commit it checked and signed, and stores the update only after the push
  (`internal/hubapi/distribute.go`). Pause sync revokes the delegation immediately and
  advances `delegations_not_before`.
- The hub's two hottest paths stay cheap in git processes: enforced by
  `internal/hubapi/fork_budget.go`.
- The wake stream (`GET /api/events`) carries only the newest update's number, and
  `mxtp wake` acts on it only by starting an ordinary pass, at most once every 5 seconds
  (`internal/webauth/events.go`, `internal/client/wake.go`, `internal/client/daemon.go`).
- Secrets never enter git or rendered harness files except gateway token file references.
  MCP keys and cookie vault blobs live encrypted in the hub's keystore
  (`internal/keystore/keystore.go`, `internal/keystore/vault.go`) using hybrid
  `ML-KEM-768 + X25519` age encryption, held in wiped `[]byte` buffers in memory. Every
  front end refuses key-shaped lines before committing using the single detector in
  `internal/core/secret/`.
- The hub serves and runs user-configured MCP servers only from the latest signed update;
  never from the working copy or an unsent commit (`internal/hubapi/gateway_mount.go`).
- An agent writes less than the owner (decision 0109): `/gateway/mixtape` writes no hook
  or executable file of its own, refuses secrets or content-scanner flags, and brings in
  outside items only by reviewed ID (`internal/hubapi/core_mcp_tools.go`).
- A CLI token is never a passkey: through `/api/admin/*` (`internal/hubapi/admin_api.go`)
  it commits (`Mixtape-Change: cli`), sets MCP keys write-only, and can pause background
  sync, but can never resume sync, manage passkeys, or sign an update.
- **Universal Import Parity:** Every item Mixtape surfaces as outside Mixtape (Skills,
  Instructions, Memory, Hooks, MCP, Cookies, Artifacts — local or remote) must
  offer a clear UI import path alongside CLI parity (subject to passkey and security gates
  for executable or credentialed items), plus an explicit way to leave it outside when
  applicable.
- A hub-run MCP server runs only walled off inside bubblewrap (`internal/gateway/sandbox.go`,
  `e2e/journeys/security/hub-sandbox.spec.mjs`), out of sight of the hub's keystore, state,
  config, home and repos; without a working bubblewrap none runs.
- Every state-changing route checks the passkey session and CSRF token (or CLI token on
  `/api/admin/*`) before its handler runs (`internal/hubapi/change.go`,
  `internal/webauth/auth.go`).
- `Tailscale-User-Login` counts only on connections from `tailscaled`'s UID (`SO_PEERCRED`,
  `internal/tailscale/tailscale.go`, `e2e/journeys/security/socket.spec.mjs`).
- `internal/core` stays pure (no OS/network/process I/O). Enforced by `depguard`
  (`core-purity`) in `.golangci.yml` via `scripts/check-go.sh`.
- The content scanner's fast paths never change an answer: verified against the plain
  oracle in `internal/core/scan/oracle_test.go` and `internal/core/secret/oracle.go`.
- The docs describe the code: `internal/core/architecture_map_test.go` checks the package
  table and every repo path named in living docs; `node docs/build.mjs --check` checks
  internal links, every MCP tool in `internal/hubapi/core_mcp_schema.go`, all CLI nouns
  in `internal/client/admin.go`, and `docs/public/` freshness (enforced locally by
  `scripts/check.sh` and in manual `workflow_dispatch` CI workflows).
- No secret is compressed beside attacker-controlled text (BREACH): per-response masked
  CSRF tokens (`internal/webauth/auth.go`), fetch-metadata gated compression, and
  `NoCompress` on sensitive routes (`internal/webauth/compress.go`,
  `e2e/journeys/security/headers.spec.mjs`, `e2e/journeys/security/live-swap.spec.mjs`).
- Cookie values leave the hub's vault only toward a hub-assigned sink's dedicated Chromium
  browser over UID-checked DevTools (`internal/cookies/`), never into git, HTML, admin
  JSON, or logs. The hub's own host and `__Host-mixtape` are never synced.
- An artifact never runs on the hub's origin with `allow-same-origin`, the public listener
  serves no hub route and reads/sets no cookie, agent publishes to public/shared artifacts
  land in preview only, and artifacts stay outside git and non-executable
  (`internal/core/artifacts/`, `internal/store/artifacts_store.go`,
  `internal/store/artifact_mirror.go`, `internal/web/artifacts_handlers.go`).
- External agent workspaces default to `mode = "backup"` (read-only) and opt-in two-way
  sync enforces trust asymmetry plus dual consent: upgrading `backup` → `two-way` requires
  explicit owner confirmation and passkey verification on the hub (local OpenBot workspaces
  push only `INSTRUCTIONS.md` and selected Mixtape skills natively while memories, routines,
  and `openbot.db` stay strictly read-only backups; cloud-coordinated OpenAI Dot workspaces
  stay strictly `mode = "backup"` and push Markdown snapshots over write-scoped Core MCP
  `backup_agent_workspace` with provider-isolation refusal against overwriting non-`dot`
  workspaces and pre-write `core/secret` + `core/scan` secret rejection), every push is
  bound to a deterministic `PlanHash` with independent `secret.FirstLine` refusal and
  conflict checks, and paired-machine local pushes (`openbot`, `grokbot`, `muse`) apply
  only when the machine's explicit `client.toml` `[[agents]]` entry sets `allow_push = true`
  and the synced `workspace.toml` has `mode = "two-way"`, creating `0600` pre-overwrite
  backups under `~/.local/state/mixtape-client/replaced/agents/<slug>/` (`internal/core/agents/`,
  `internal/hubapi/agents_twoway.go`, `internal/web/agents_handlers.go`,
  `internal/client/agents.go`).
- Mixtape Desktop renders all 14 surfaces natively in Pure-Go Gio (`desktop/internal/nativeui/`,
  sharing `internal/core/ui/` design tokens and `internal/ui/` screen builders with Web —
  zero WebKitGTK, zero `WKWebView`, zero GTK3): resident `mixtape-desktop` stays pure-Go
  static (`<= 22 MiB` idle RSS on Linux, zero `internal/store`/`internal/webviews`/`gioui`/
  `nativeui` imports), disposable `mixtape-desktop-ui` stays `< 100 MiB` PSS while open and
  exits completely on window close, Frame 1 loads instantaneously offline via a byte-only
  allowlisted `client.toml` parser that never copies `token` into a Go `string`, and unified
  passkey auth signs in once, unlocks edits via `/api/ui/action`, enrolls device passkeys in
  one click, and reviews and signs **Send update** releases in-app (`GET /api/ui/send/review/{id}`
  before `POST /send/finish`, with browser fallback for external security keys) without any
  Local-vs-Live origin split.
- **Signed public releases (offline Ed25519 SSHSIG):** Every Go GitHub-release updater/installer
  (`internal/webauth/hub_update.go`, `desktop/internal/updater/updater.go`,
  `desktop/internal/app/install.go`) and all three shell installers (`deploy/get.sh`,
  `deploy/install.sh`, `site/public/install.sh`) verify `SHA256SUMS` + `SHA256SUMS.sig`
  fail-closed against Mixtape's two embedded offline Ed25519 public keys (`primary-2026` and
  `backup-2026` in `internal/crypto/public_release.go`), namespace `mixtape-release`, and Line 1
  tag header `# mixtape-release: <tag>` before trusting any checksum or downloading any archive,
  with zero trust-override environment variables in production installers (enforced by
  `TestPublicReleaseKeysMatchShellInstallers`).
- Remote access stays 100% self-hosted (Tailscale, Cloudflare Named Tunnel, or the user's
  own `mxtp relay` — never a Mixtape-hosted multi-tenant relay). Outbound tunnel tokens are
  write-only, held strictly in wiped `[]byte` buffers and `0600` files, and never echoed in
  HTML, JSON, or logs; changing tunnel settings requires a fresh passkey tap
  (`ConfirmTunnelConfig`) while 1-click Disconnect requires only a signed-in session + CSRF.
  One-time passkey recovery codes are stored only as salted SHA-256 hashes in
  `<stateDir>/recovery-codes.json` (`0600`), shown once over `no-store` uncompressed
  responses, fresh-tap gated for generate/rotate/revoke (`ConfirmRecoveryGenerate` /
  `ConfirmRecoveryRevoke`), and never sign in directly (`internal/hub/tunnel_manager.go`,
  `internal/signer/recovery.go`, `internal/web/settings_tunnel_handlers.go`,
  `internal/web/recovery_handlers.go`).

## Direction
Build order: (1) read-only hub, (2) editing, (3) client service and local app, (4) MCP
gateway and keystore, (5) pure-Go single-binary + two-process desktop cutover (complete;
legacy Rust workspace retired at commit `bd4120a7` / tag `v0.1.4`).

Next milestones:
- **Full signing view in Local Mixtape:** polling `/api/pending` and pinning the checked
  manifest SHA-256 locally before the owner taps on the hub.
- **Desktop packaging & login autostart polish:** streamlined macOS `.app` and Linux
  packaging from `desktop/` with `mxtp status --json` typed problem reporting.

## Debt register
Structure first, ranked by what it costs the next change:
1. Repo, secret, and ops write use cases now live in shared `internal/hubapi/write_*.go`
   and `internal/web/write_*.go` adapters behind one passkey gate (with Agents, Artifacts,
   Cookies, Routines, and Board behind ports in `internal/core/`), and Web↔Desktop parity
   is enforced across all 12 routes by `internal/web/parity_contract_test.go`. Continuing
   to extract remaining hub-state use cases behind `internal/core/` ports remains optional
   incremental work as areas are touched.
2. `mxtp` client daemon (`deploy/mxtp-daemon.service` / `deploy/mxtp-daemon.plist`) is
   still opt-in; the pairing installer defaults to the minute timer (`deploy/mxtp.timer`).
3. Hub-run MCP servers share the hub's network namespace unless `network = false` is set
   in `mcp.toml`; an egress-filtered network namespace remains planned.
4. `mxtp`'s local git copies do not run periodic `git gc --prune` yet, and `?have=` delta
   packs are served by the hub while clients still request full trees on updates.
5. Fonts in `internal/webviews/static/fonts/` are subsetted by hand (`LICENSES.md` holds
   the `fonttools` recipe); adding weights below 400 or non-`MIXTAPE` slab wordmarks
   requires re-subsetting.
6. Global skill lock records (`.skill-lock.json`) live outside git on the hub machine
   only; moving or mirroring them into `<knowledge>` remains an open design question.
7. `desktop/internal/app/status.go` reads `mxtp`'s local state files directly rather than
   consuming a single typed `mxtp status --json` contract for every field.

## Open decisions (the owner's)
- When remaining write logic moves out of `internal/hubapi/` and `internal/web/`, should
  application use cases live in a dedicated application package or inside existing
  domain subpackages under `internal/core/`?
- Should global skill lock records (currently in the out-of-git `.skill-lock.json` on the
  hub machine for `npx skills` compatibility) also move into `<knowledge>` so moving hubs
  preserves upstream tracking without copying local state?

## Keeping this true
Change this page and `documents/architecture.md` in the same commit as the code that
moves a package, a boundary or an invariant, and update `docs/content/` (rebuilding with
`node docs/build.mjs`) and `BuiltinMixtapeSkillMD` in `internal/client/builtins.go` in the
same commit as any user- or agent-facing change.
`go test ./internal/core/...` runs `internal/core/architecture_map_test.go`,
`node docs/build.mjs --check` verifies the public docs, `scripts/check.sh` runs both
locally, and `.github/workflows/ci.yml` remains available for manual `workflow_dispatch`
runs.
