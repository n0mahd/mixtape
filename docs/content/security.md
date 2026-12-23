---
title: Security & Trust Model
nav_title: Security
description: How Mixtape protects your agents, passkeys, git repos, MCP secrets, and client machines — and what its boundaries are.
section: Reference
order: 3
---

Mixtape distributes instructions, skills, hooks, and MCP servers that shape what your agents execute. Its security model is designed around verifiable updates, strict separation of secrets, and fail-closed access control.

## Locks on the hub

The hub supports two authentication modes configured via `auth` in `hub.toml`:

1. **Tailscale mode (`auth = "tailscale"`, default — two locks):**
   - **Private Tailscale network (`allowed_logins` + `serve_uid`).** The hub never listens on a network port. It binds a private Unix socket fronted by `tailscale serve` over Tailscale HTTPS. Only Tailscale logins listed in `allowed_logins` can read the hub; other logins and tagged devices receive `403`. The hub trusts the `Tailscale-User-Login` header **only** on connections whose kernel socket peer UID (`SO_PEERCRED`) matches `serve_uid` (`0` / root by default).
   - **WebAuthn passkeys** guard every browser write and sensitive action.
2. **Standalone passkey mode (`auth = "passkey"` — fail-closed, no Tailscale):**
   - **Passkey sessions for all reads and writes.** Unauthenticated browser requests to hub pages redirect to `/signin` and never see catalog content, hub metadata, or navigation flags. `Tailscale-User-Login` and `X-Forwarded-User` headers are completely ignored, and setting `allowed_logins` or `serve_uid` is rejected at startup.
   - **No anonymous first-run window.** An exposed hub cannot be hijacked before setup: first-run browser registration without a setup token is disabled (`403`). On first start with zero passkeys, `mxtp hub` mints a single-use, 15-minute `/setup/<token>` link (and `mxtp hub setup` mints fresh ones anytime).
   - **Loopback by default.** Listens on `127.0.0.1:7443` (or an explicit `bind` / `socket`) behind your HTTPS reverse proxy or tunnel. Non-browser APIs (`/api/*`, `/gateway/*`) enforce their own constant-time hashed bearer tokens or rate-limited pairing codes and return `401` when unauthenticated.
   - **Stable-hostname outbound tunnels & zero-trust relay (`[tunnel]` / `mxtp relay`).** Ephemeral random-subdomain quick tunnels (like `*.trycloudflare.com`) are rejected because WebAuthn passkeys are bound to `rp_id` and break on restart. Tunnel tokens are never accepted plaintext in `hub.toml`, `token_file` must be `0600` (group/world-readable files are refused), and `cloudflared` receives its token only via `TUNNEL_TOKEN` env (never argv). `mxtp relay` authenticates hubs via constant-time SHA-256 token digests bound 1:1 to a single subdomain slug (preventing subdomain hijack) and is zero-trust with respect to updates and secrets: it cannot forge passkey- or delegation-signed updates checked by `mixtape-verify`, cannot decrypt MCP keystore secrets, and cannot bypass passkey sessions or bearer tokens.

In both modes, every browser write requires an authenticated passkey session (24 hours, `__Host-mixtape` `Secure; HttpOnly; SameSite=Strict` cookie) and a masked per-response CSRF token. Security-sensitive actions — adding or removing a passkey, creating a CLI token, lengthening the verification window, setting or removing MCP secrets, revoking a machine's gateway token, exporting keystore keys, changing Memory Dreaming settings, approving staged hook proposals, switching cookie sync to Blocklist or revoking all cookies — are covered by a configurable **sensitive-action verification window** (**Settings → Passkeys**: `Always ask`, `1 hour`, `8 hours`, `24 hours` default, or `7 days`):

- **Unified across passkey taps, browser, and Mixtape Desktop:** Any real passkey tap — signing in, confirming a sensitive action, sending a signed update, or enabling/resuming background sync — refreshes the owner's verification window across all active browser and Mixtape Desktop sessions. When the window is active, Mixtape Desktop completes sensitive actions directly without an extra browser hand-off.
- **Easy to tighten, guarded to loosen:** Shortening the window clamps any active unlocked period immediately, and clicking **Lock now** clears the verification window across all sessions at once (no passkey tap required). Lengthening the window requires passkey confirmation. Removing a passkey or clicking **Sign out everywhere** also clears the verification window immediately.
- **Hard boundaries stay per-tap:** Signing a brand-new Mixtape Desktop session into the hub still requires a fresh passkey tap — either with a passkey saved in Mixtape Desktop or via the browser confirmation code — and updates that change trusted passkeys or signed `mxtp` builds always require a direct passkey signature.

## Passkeys, background sync, and verified updates

Every update (`Manifest`) is a numbered JSON snapshot pinning each store repository's exact commit and git tree hash, plus the trusted `owner_keys` and `client_builds` SHA-256 digests:

- **One-tap background sync:** Signing in with your passkey (or clicking **Resume sync**) signs a full-scope delegation (`<state_dir>/delegation.json`, mode `0600`) backed by an ephemeral hybrid post-quantum `Ed25519 + ML-DSA-87` keypair (FIPS 204 Level 5; existing classical Ed25519 delegations remain supported until replaced, while direct passkey taps stay WebAuthn ES256/Ed25519). While background sync is on, the hub signs and publishes updates for page saves, CLI writes, built-in MCP writes, and outside commits without prompting on every save.
- **Hard owner-only boundaries:** Even with background sync on, `mxtp` cryptographically refuses any delegated update that changes `owner_keys` (trusted passkeys) or `client_builds` (signed `mxtp` digests). Those always wait for a direct passkey tap, and introducing a newly enrolled passkey must be signed once by an already-trusted passkey so paired machines can verify the hand-off (falling back to all enrolled keys only on Update 1 or if every previously trusted passkey has been removed).
- **Instant revocation:** Clicking **Pause sync** (or running `mxtp sync pause`) immediately destroys the delegation key, advances `delegations_not_before` (revocation epoch), and persists paused state across sign-ins.
- **Strict verification on every machine:** Before touching any local copy or harness file, `mxtp` verifies the cryptographic signature against trusted `owner_keys`, verifies the update number strictly increases (preventing replay), checks Linux clock synchronization (`timedatectl`) before trusting a delegated update, unpacks fetched tree packs with `git index-pack --strict` inside an isolated staging directory, verifies the exact signed tree hash, and enforces tree safety rules (file count, byte caps, regular/symlink modes only, no escaping symlinks).

> [!WARNING]
> **Understand the background sync trade-off:** While background sync is enabled, any commit to your knowledge repo — including one written by an agent through `/gateway/mixtape` or via a CLI token — reaches your paired machines automatically (including hooks and MCP servers, and hub-run MCP servers start immediately). If you want to review every change manually before it leaves the hub, keep background sync **Paused** and use **Settings → Updates → Send update** with your passkey.

## Native in-app passkeys in Mixtape Desktop

Mixtape Desktop supports native WebAuthn passkeys directly inside the app window so you can sign in, confirm sensitive actions, resume background sync, and sign updates without switching to your system browser:

- **Scoped, origin-locked bridge:** Passkey calls stay inside Mixtape Desktop over a scoped Tauri IPC channel (never a local HTTP port) restricted to the hub window's top frame on your exact paired hub origin.
- **Platform key custody:**
  - **macOS (Secure Enclave or Touch ID + Login Keychain):** Signed builds with Apple Developer Data Protection Keychain entitlements store private keys in Apple's Secure Enclave. Ad-hoc and self-built macOS apps automatically use native macOS Touch ID (`LocalAuthentication`, with Apple Watch and Mac password fallback) for every passkey creation and signature, storing private keys in the macOS Login Keychain (`dev.mxtp.passkey`) rather than in `passkeys.json` (rebuilding an ad-hoc Mac app may trigger a one-time macOS Keychain access confirmation when the code signature changes).
  - **Linux and Windows default (encrypted unlock PIN):** Works with zero root privileges or system packages; private keys are encrypted at rest with Argon2id + AES-256-GCM and unlocked with your local PIN when signing.
  - **Optional Linux Fingerprint / Touch ID (Polkit + `pam_fprintd` helper):** On root-owned system packages or digest-pinned release builds (`MIXTAPE_PASSKEY_HELPER_SHA256`), this can be enabled with one click from **This machine** or **Settings → Passkeys** via the native Linux Polkit prompt (zero terminal required; unverified user-writable binaries are never accepted, and the Polkit policy is embedded at compile time). Local dev builds can still install manually with `sudo sh desktop/linux/install-passkey-helper.sh`. A root-isolated Polkit helper holds the key custody under `/var/lib/mixtape-passkey/<uid>/` and verifies your fingerprint or desktop identity before signing.
  - **Seamless upgrade from PIN to biometrics:** If you enrolled a PIN-backed desktop passkey before enabling Touch ID or Linux Fingerprint unlock, **Settings → Passkeys** detects the mismatch and offers a one-click **Switch to Touch ID / Fingerprint** flow without locking you out.
- **Automatic fallback to your browser or password manager:** Until you enroll Mixtape Desktop under **Settings → Passkeys**, sign-in and sensitive-action confirmations fall back automatically to your system browser (for example, 1Password or a hardware security key) with no dead ends, and **Send update** offers links to add Mixtape Desktop as a passkey or finish in your browser. Real user cancellations always stop cleanly rather than redirecting unexpectedly.
- **Verified, path-scoped in-app self-updates:** Mixtape Desktop's in-app updater resolves releases over HTTPS-only GitHub Releases with strict redirect validation and verifies the release's `SHA256SUMS` digest before atomically replacing the app bundle or binary. Other paired Hub pages receive only read-only `getUpdateStatus()` (for the subtle rail dot); write actions (`checkForUpdates`, `installAppUpdate`, `restartToUpdate`) are strictly scoped to `/_desktop/this-machine` and the native unpaired window, and untrusted artifact/preview paths (`/a/*`, `/s/*`, `/board/preview/*`) receive no Desktop bridge at all.
- **Isolated local-first offline browsing:** Paired Mixtape Desktop serves read-only local pages and mirrored artifact previews from two separate ephemeral `127.0.0.1` loopback listeners inside the disposable UI window process, each guarded by a 256-bit random capability path, exact `Host` validation, `GET`/`HEAD`-only enforcement, and zero cookies. The local reader never reads machine tokens or CLI tokens, keeps passkeys strictly locked to the live Hub origin via separate IPC nonces, and sandboxes mirrored artifact previews (`Content-Security-Policy: sandbox` without `allow-same-origin`) inside subframes only.

## Native in-app passkeys in Mixtape iOS

Mixtape iOS embeds your hub directly in a chromeless native Hub tab with hardware-backed Face ID / Touch ID WebAuthn passkeys:

- **Secure Enclave key custody:** On physical iOS devices, ES256 (P-256) private keys are generated inside the Apple Secure Enclave (`WhenUnlockedThisDeviceOnly`, gated by biometry / user presence and a fresh `LAContext` Face ID, Touch ID, or device passcode prompt before every creation and signature). Credential metadata is stored in an app-private Keychain access group isolated from the Safari Web Extension.
- **Origin- and path-locked bridge:** The native passkey bridge is injected only into the main frame on your exact paired HTTPS hub origin and fails closed in Swift on subframes, non-HTTPS or cross-origin requests, untrusted artifact paths (`/a/*`, `/s/*`), or RP-ID mismatches. External links open in an in-app Safari sheet rather than navigating the passkey-capable hub view.
- **One-time 1Password / Safari bootstrap:** Before you add **Mixtape iPhone** under **Settings → Passkeys**, sign-in and sensitive-action requests reject immediately without prompting Face ID and open the hub's approval page in an in-app `SFSafariViewController` sheet (with full 1Password and iCloud Keychain AutoFill) that dismisses automatically the moment approval finishes.

## What the passkey does and does not protect against

- **Protects against:** stolen git remotes (GitHub is untrusted storage), another device on your tailnet, stolen browser sessions without a fresh tap for sensitive actions, and tampered downloads.
- **Does not protect against a compromised hub host:** the hub serves the page that asks for your tap, holds the active delegation key while background sync is on, and hands out `mxtp` and initial `owner_keys` during pairing. Treat the hub machine and its user account like a password manager host.
- **Hub machine's own Tailscale login:** because the installer adds the hub machine's login to `allowed_logins`, another local process on the hub machine connecting through `tailscale serve` carries that login and can read the hub (and enrol the first passkey during the first-run window). Run the hub on a machine only you use, or sign the hub machine into Tailscale with a tag or separate login not listed in `allowed_logins`.

## MCP gateway and hub-run sandbox

- **Secrets stay on the hub (post-quantum encrypted at rest and in transit):** MCP API keys (and synced cookie vault blobs) are encrypted one-per-file using hybrid post-quantum `ML-KEM-768 + X25519` (`age`, with transparent decryption and automatic crash-safe upgrade of legacy X25519 files on hub startup) in `<state_dir>/keystore/` and read only into zeroized secret wrappers in memory. HTTPS transport uses TLS 1.3 with hybrid `X25519MLKEM768` key exchange by default. Agents receive only their machine's gateway token (stored mode `0600` in `~/.local/state/mixtape-client/gateway/`), never upstream API keys.
- **Signed configs only:** the hub serves and starts user MCP servers only from the `mcp.toml` pinned by the latest cryptographically verified update — never uncommitted edits.
- **Optional Remote MCP over OAuth 2.1 (`/mcp`):** Cloud chat apps (ChatGPT Desktop Work, Claude Desktop Enterprise) can discover OAuth metadata (`/.well-known/oauth-*`), register public clients (`/oauth/register` with strict `https` or loopback-only `redirect_uri` validation), and authenticate to `<hub>/mcp` with opaque bearer tokens. Approving a connection on `/oauth/authorize` strictly requires the owner's signed-in passkey session and CSRF check (never auto-redirecting on invalid `client_id` or `redirect_uri`) and mandates PKCE `S256` with single-use 60-second authorization codes burned on the first exchange attempt. Only 256-bit SHA-256 token digests are stored on disk (`<state_dir>/oauth-tokens.json`, mode `0600`). Refresh tokens rotate atomically on every use, and replaying a rotated refresh token immediately revokes the entire grant family. Choosing **Read only** (`mixtape:read`) hides and blocks all write tools; **Settings → Connected apps** revokes any app in one click.
- **Bubblewrap sandbox for `kind = "hub"` servers:**
  - Read-only system binaries/libraries and the command's install directory; private writable server folder and `/tmp`.
  - Hub `$HOME`, keystore, passkeys, sessions, tokens, `hub.toml`, and git repos are hidden.
  - No Linux capabilities, `no_new_privs`, and child processes die with the server.
  - **Network caveat:** hub servers share the hub's network namespace, so they can reach the internet as well as services listening on the hub's loopback, LAN, or tailnet (and can read the hub's pages if the hub machine's login is in `allowed_logins`). Only run hub MCP servers you trust with network access, and avoid running sensitive loopback services (such as remote browser debugging ports) on the hub machine.

## Content scanner

Mixtape scans skills, instructions, memory, hooks, and incoming proposals for prompt-injection patterns, hidden/bidi characters, and credential shapes:

- Flags appear on item rows, item pages, and **Home → To review** without blocking your own edits.
- **Owner-only false-positive dismissals:** When a flag is a false positive (such as a benign example token in documentation), a signed-in hub owner can click **Dismiss alert** in the item's drawer or detail page (and **Restore alert** anytime). Dismissals are stored outside git in `<state_dir>/flag-acks.json` (mode `0600`) and pinned to the SHA-256 digest of all scanned files in that item—any edit to any file invalidates the pin and automatically re-surfaces the alert. Agents can see active flags as read-only `content-flag` entries in `list_review_items` but can never dismiss them.
- **Staged hook proposals (`propose_hook` & hook `bring_in`):** Agents can never commit live executable hooks directly over MCP. Both `propose_hook` (refused under read-only `mixtape:read` OAuth grants) and `bring_in` on hub-local `hook:*` / `hook-script:*` items validate manifests and scripts, hard-refuse secrets, and stage proposals non-executably outside git in `<state_dir>/proposals.json` (mode `0600`, capped at 20 open agent proposals) with any content-scanner warnings surfaced for the owner. Agents (`bring_in`) and CLI tokens (`mxtp proposals approve`) are unconditionally refused from approving hook proposals; only the signed-in owner with passkey confirmation (`approve_proposal:<id>`) can approve (**Approve & Enable** or **Approve Paused**) or **Reject**.
- **Owner-only approval for all agent-staged proposals & clean-Markdown automated skill boundary:** Agents can never self-approve *any* agent-staged proposal (`propose_edit`, `propose_hook`, or any other agent-created proposal across notes, instructions, skills, hooks, or edits). Every agent-staged proposal is marked `fix: "owner"` in `list_review_items` and unconditionally refused if an agent passes its id to `bring_in`; only the signed-in owner on the hub can approve or dismiss it (and edits carrying script files also require passkey confirmation). During automated background flows (`upsert_skill` with `automated: true`, used by Dreaming **Skills = On**), Mixtape enforces Decision 0109's clean Markdown-only boundary: only plain `.md` files with zero execute bits, zero auto-starting files, zero secrets, and zero content-scanner flags may auto-apply directly; any non-Markdown/script file, scanner warning, or public skill automatically falls back to staging an owner-reviewed `Kind::Edit` proposal with a unified diff on `/proposals`.
- GitHub auto-updates and agent `add_skill_from_github` calls refuse or hold flagged skills and runnable scripts for owner review.
- Secret detection is a best-effort guard for common credential formats; never rely on it alone to keep secrets out of git.

## `mxtp` safety invariants on client machines

- Runs as your normal user account, never root (with `ProtectSystem=strict` on Linux systemd).
- Never executes synced skills, instructions, or memory. The only binary it executes is a self-updated `mxtp` whose SHA-256 digest was signed by your owner passkey.
- Preserves any local file or edit it replaces under `~/.local/state/mixtape-client/replaced/` before writing.
- Keeps local repo copies read-only between checkouts and re-checks target bytes immediately before atomic writes so hand edits made concurrently are never clobbered.

## Cookie sync

[Cookie sync](/cookies/) is off by default and is the most sensitive thing Mixtape holds.

- **Two-key sharing consent, hub-controlled receiving.** A sharing machine reads its browser only when you gave it a **Shares sign-ins** (or **Both**) role on the hub *and* it agreed locally (`mxtp cookies enable --source`, stored in its `client.toml`). Receiving cookies (**Receives sign-ins** / **Both**) is controlled from the hub while Cookie sync is on, and injects only into Mixtape's dedicated UID-checked local Chromium browser.
- **Strict allowlist privacy.** In the default **Only allowed sites** mode, non-allowed domains and counts never leave a sharing machine or enter hub state, and empty lists skip opening browser cookie databases altogether.
- **Taps to widen, one click to stop.** Turning cookie sync on, switching to **All except blocked** mode and **Revoke all** need a fresh passkey tap. Turning it off, switching back to **Only allowed sites** and blocking one site never do. A CLI token can only take away.
- **Never synced:** the hub's own address and its session cookie `__Host-mixtape`, whatever the policy says. The hub and each machine both enforce this. A source drops refused cookies before anything is sent.
- **Encrypted at rest.** Each kept site's cookies are one age-encrypted file in `<state_dir>/cookies/vault/`, encrypted to the keystore's key and named by a hash. No value goes in git, a page, the CLI's output, a log or `keystore export`. The sync answer is never compressed or cached.
- **Local injection only.** A sink injects only through DevTools on `127.0.0.1`, after checking that the listening browser runs as the same OS user.
- **Cookie-blind browser MCP (`mxtp cookies browser-mcp`).** Optional stdio/HTTP MCP server over UID-checked loopback DevTools that exposes 8 minimal browsing tools with zero raw cookie access (`Network.*`/`Storage.*` forbidden), zero arbitrary JS execution (`Runtime.*`/`Debugger.*` forbidden), live `cookies.json` allowlist checks on every call (navigating off-allowlist or revoked tabs immediately to `about:blank` and closing spawned popups via `Target.closeTarget`), Hub host and private/Tailscale/metadata IP refusal, fail-closed password and secret redaction, `403` on any `Origin` header (even empty) or non-loopback `Host` header on loopback listeners, and mandatory `0600` `--auth-token-file` Bearer auth for non-loopback `--listen`.
- **What it costs.** Whoever takes over the hub holds live sessions for every kept site. Revoke removes Mixtape's copies from the hub and your agent machines' browsers, but the session stays valid at the site until you sign out there. After a suspected compromise, sign out at each site.

## Artifacts

[Artifacts](/artifacts/) are off by default. Every published page is treated as untrusted.

- **No hub powers.** The hub's preview (`/a/…`) runs each page in a sandbox with an opaque origin, never the hub's own. Its scripts can't read the hub's cookies or storage or call the hub as you. Its files load only through a short-lived signed preview grant, other web sites can't load them, and hub pages can't run them.
- **A separate public listener.** Public artifacts and share links are served by `artifact_bind`, which has none of the hub's routes and never reads or sets a cookie. Wildcard domains serve only public artifacts, and versioned addresses serve only versions that went live while public, never unpromoted previews.
- **Share links** keep only a hash of their token. Passwords are stored as PBKDF2-HMAC-SHA256 with 600,000 rounds, with five tries per link every 15 minutes, and unlock a signed 12-hour path grant instead of a cookie.
- **Agents publish to preview.** An agent's publish to a public or shared artifact never goes live on its own. On paired machines `mxtp artifacts` acts as the machine unless you pass `--as-owner` in a terminal. Agents can't change who sees an artifact, share links, domains or the Artifacts switch, or delete anything.
- **No secrets.** Every uploaded file is scanned for text that looks like a key, token or password; a match refuses the whole publish.
- **Never code.** Artifacts stay outside git and signed updates. The read-only copy on each machine is never executable.

## Agent Workspaces

[Agent Workspaces](/agent-workspaces/) keeps external persistent agent discovery, remote probing, backups, migrations, and opt-in two-way sync isolated and secret-free:

- **Keystore-only credentials & wiped buffers:** `workspace.toml` stores only an optional keystore key name (`secret_key`), never raw tokens or URL passwords. Remote probes (`POST /api/admin/agents/probe`) accept write-only `secret_value` only alongside a validated `secret_key` name, store it directly into the encrypted hub keystore from wiped `[]byte` buffers, and never echo tokens in responses, errors, or logs. Validation errors on `/agents` never echo secret-shaped input back in HTML, and rendered sync errors are scrubbed of secrets, URL userinfo, and local paths.
- **Dual-layer SSRF, Tailnet, DNS-rebinding & redirect guard:** `NewAgentHTTPClient` validates every remote request at BOTH URL validation (`ValidateEndpointWithOptions`) and TCP dial time after DNS resolution (`gateway.IsInwardIP` rules), dialing the validated IP directly to block DNS rebinding. Link-local/cloud metadata (`169.254.0.0/16`, `fe80::/10`), unspecified (`0.0.0.0/8`, `::`), multicast/broadcast, RFC1918 LAN, non-Tailscale ULA, DNS-resolved loopback, and IPv4-mapped/compatible IPv6 equivalents are unconditionally refused even when `allow_tailnet = true`. Plain `http://` is permitted strictly to explicit loopback IP literals (`127.0.0.1`, `[::1]`) or (when `allow_tailnet = true`) explicit Tailscale IP literals (`100.64.0.0/10`, `fd7a:115c:a1e0::/48`); hostnames (including `*.ts.net`) always require `https://`. HTTP redirects are unconditionally disabled (`http.ErrUseLastResponse`) so `Authorization: Bearer` tokens never leak across redirects, and response bodies are capped at 4 MiB with 10 s connect / 20 s total timeouts.
- **Read-only collection, non-executable migrations & fail-closed redaction:** Local OpenBot, Grok Build, and Muse collectors open data strictly read-only, refuse symlinks (including OpenBot `-wal`/`-shm`/`-journal` sidecars), exclude webhook tables and credential/session/env fields, and scrub bodies fail-closed via `secret.RedactFailClosed` (also applied on every remote `Fetch`). Migrations refuse any secret-blocked file, write strictly `0644` non-executable files via `safefs`, preserve source backups on `move`, and undo via compensating git commits (never `git reset --hard` or force-push).
- **Two-way trust asymmetry & machine-isolated push queue:** Upgrading a workspace from `backup` → `two-way` requires explicit owner confirmation and passkey verification (while downgrading `two-way` → `backup` succeeds immediately on owner CLI or passkey). Executing a push requires a matching TOCTOU-safe `plan_hash`, zero open conflicts, `mode == "two-way"`, and independent `secret.FirstLine` refusal before transmitting. Local-collector push payloads live under `<state_dir>/agents/push-queue/` (`0600`, 15-minute TTL, bounded, secret-free) and `GET /api/agents/pending-pushes` / `POST /api/agents/push-ack` are strictly scoped to `client.Machine` so machine A can never read or ACK machine B's pushes. All mutating agent actions stay owner-only and are never exposed on Core MCP.

## Routines

[Routines](/routines/) (scheduled task backups) enforces strict isolation between runtime task databases and git-backed Knowledge files:

- **Closed SQL & JSON allowlists:** Local T3 Code collection opens `statev2.sqlite` strictly read-only (`PRAGMA query_only = ON`), refuses symlinks on the directory, database, and `-wal`/`-shm`/`-journal` sidecars, and queries only 18 allowlisted non-secret columns on `scheduled_tasks` plus sanitized project titles from `projection_projects`. It never queries `webhook_token`, `webhook_secret`, `last_run_error`, `last_run_webhook_delivery_id`, `scheduled_task_webhook_*`, `workflow_hooks`, `task_folders`, or `workflow_triggers`, reduces `schedule_json.signature` to boolean `has_signature` only, and strips unknown JSON keys.
- **Machine binding & independent Hub secret refusal:** `POST /api/routines/sync` requires paired-client authentication, caps payloads at 4 MiB, enforces `snapshot.machine == client.machine` (refusing spoofed machine names), and independently runs `secret.FirstLine` on `routine.toml`, `PROMPT.md`, and `gate.sh` (`SkipSecretRefused`) alongside `scan.Scan` (`FormatMarkdown` / `FormatCode`).
- **Non-executable `gate.sh` & backup-only reconciliation:** Optional `gate.sh` backups are always written mode `0644` (never executable, refused by the store loader if execute bits are set) and never run by Mixtape. Local hand-edits are preserved without silent overwrites, and remote deletions never delete git backups.

## Release provenance

Prebuilt GitHub releases include `SHA256SUMS` (checked by `https://mxtp.dev/install.sh`, `deploy/get.sh`, and `deploy/install.sh`) and GitHub build-provenance attestations on tagged releases. You can verify any release artifact manually with:

```sh
gh attestation verify <file> \
  -R n0mahd/mixtape \
  --signer-workflow n0mahd/mixtape/.github/workflows/release.yml \
  --source-ref refs/tags/<tag>
```
