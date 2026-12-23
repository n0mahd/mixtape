# Security

The threats in `documents/architecture.md`, the trust model, `docs/content/security.md`
and the debt register's security notes, each driven against a real hub and a real mxtp.
These journeys play attackers, so they use raw HTTP (`request`, `rawRequest`); each test
says which attacker it plays. They assert through public interfaces only (HTTP, the UI,
mxtp, git remotes), never the hub's file layout: a compromised hub is played by
intercepting `GET /api/release` at the test proxy (`interceptRelease`), and expiry is
driven by a clock shim (`e2e/lib/clock-shim.c`, `restartHubWithClock`, `advanceClock`).
Only the secrets journey looks at files on disk, because leaked files are its subject. Every security spec currently passes (no active `test.fail()` entries remain).

## Routes
- `GET /`
- `GET /skills`
- `GET /skills/{home}/{name}`
- `GET /instructions`
- `GET /instructions/{scope}/{file}`
- `GET /memory`
- `GET /memory/{name}`
- `GET /hooks`
- `GET /mcp`
- `GET /machines`
- `GET /signin`
- `GET /setup/{token}`
- `POST /auth/enrol/start`
- `POST /auth/enrol/finish`
- `POST /auth/signin/start`
- `POST /auth/signin/finish`
- `POST /auth/signout`
- `GET /settings`
- `POST /settings`
- `POST /settings/keys/{id}/remove`
- `POST /settings/tokens`
- `POST /settings/tokens/{id}/remove`
- `GET /releases`
- `POST /send/start`
- `POST /send/finish`
- `POST /delegation/start`
- `POST /delegation/finish`
- `POST /delegation/revoke`
- `POST /settings/sync/pause`
- `GET /delegation/status`
- `POST /machines/pair`
- `POST /machines/forget`
- `POST /machines/{id}/remove`
- `GET /install`
- `GET /install/{name}`
- `POST /api/pair`
- `GET /api/release`
- `POST /api/report`
- `GET /api/admin/machines`
- `POST /api/admin/machines`
- `DELETE /api/admin/machines/{target}`
- `POST /api/admin/pair-code`
- `GET /skills/{home}/{name}/edit`
- `POST /skills/{home}/{name}/edit`
- `GET /memory/{name}/edit`
- `POST /memory/{name}/edit`
- `GET /instructions/{scope}/{file}/edit`
- `POST /instructions/{scope}/{file}/edit`
- `POST /flags/dismiss`
- `POST /flags/restore`
- `GET /static/{path...}`
- `GET /sw.js` (the installable app's service worker: no fetch handler, caches nothing)
- Additional security-audited routes in sibling feature files: Passkey confirmation & hand-off (`/auth/confirm/*`, `/auth/app/*`, `/settings/passkey-*`, `/settings/signout-everywhere` in `access.md`), OAuth 2.1 Remote MCP & Gateway (`/.well-known/oauth-*`, `/oauth/*`, `/gateway/*`, `/mcp`, `/api/gateway/token` in `gateway.md`), Proposals (`/proposals/*` in `memory.md`), Work Board (`/board`, `/board/preview/{machine_id}/{file}` in `board.md`), Artifacts (`/a/{site}/{rest...}`, `/s/{token}` in `artifacts.md`), Cookies (`/cookies/*`, `/api/cookies/*` in `cookies.md`), Agents (`/agents/*`, `/agents/{slug}/avatar`, `/api/agents/*`, `/api/admin/agents/*` in `agents.md`), and Routines (`/routines/*`, `/api/routines/sync` in `routines.md`).

## Sub-features
Threat table rows and the tests that prove them (all under `e2e/journeys/security/` and Go test suites):

| Threat / promise | Proven by |
|---|---|
| Hub compromise: the hub can't sign | `updates.spec.mjs`: edited update bytes refused; update signed by a key the machine never enrolled refused (with a control signed by the owner's key, accepted); `send.spec.mjs`: a stolen session can't finish a send without the passkey, and an old owner assertion can't sign a new update. Background sync's delegation (`POST /delegation/start`, `POST /delegation/finish`, Pause via `POST /settings/sync/pause` or `POST /delegation/revoke`, `GET /delegation/status`; also signed by the sign-in tap) uses hybrid `Ed25519 + ML-DSA-87`, requires a passkey tap, ends everywhere with Pause's revocation epoch, and can never change the trusted passkeys or mxtp builds on any client (`internal/crypto/`, `internal/client/security_regression_test.go`, `internal/signer/signer_test.go`); keystore startup automatically upgrades legacy X25519 files to hybrid `ML-KEM-768 + X25519` (`internal/keystore/{keystore,vault}.go`, `internal/crypto/secret.go`) |
| Standalone `AccessModePasskeyOnly` & rate limits | `internal/web/web_test.go`, `internal/hubapi/state_and_security_test.go`, `internal/webauth/auth_test.go`: fail-closed redirect/401 across browser/API routes ignoring spoofed `Tailscale-User-Login`/`X-Forwarded-User`, one-time setup link required for enrolment, unauthenticated `/auth/*` & `/setup/*` `429` rate limits + isolated `Auth.privFlows` (note: `handleNotFound` currently calls `Frame()` on HTML GETs — see `access.md`) |
| Passkey confirmation gates & verification window | `internal/webauth/auth_test.go` & `internal/web/security_regression_test.go`: single-use session/action-bound grants (`POST /auth/confirm/start`, `POST /auth/confirm/finish`, `POST /auth/app/confirm/start`, `POST /auth/app/confirm/{id}`), lockable verification window (`POST /settings/passkey-window`, `POST /settings/passkey-lock`, `POST /settings/signout-everywhere`), `app_signin:*` & `hub_update` always fresh tap, plus server-side passkey gates on bulk skill import & proposal approval |
| Passkey enrolment | `enrolment.spec.mjs`: first-run window closes after 30m (`mxtp hub setup`), setup link expires after 15m; first run claimed once; enrol needs a session and its CSRF token once a passkey exists; setup link works once; RP/origin derivation verified by `TestRefusesOriginWithoutHost` (`internal/signer/signer_test.go`) and `TestMaskedCSRFAndOriginValidation` (`internal/webauth/auth_test.go`) |
| Another tailnet device | `socket.spec.mjs` (no login, near-miss logins, stranger login, forged header replaced by the proxy, no first-run enrolment, socket 0600 in a 0700 folder); `sessions.spec.mjs`; `secrets.spec.mjs` (API tokens) |
| A taken-over hub reaching machines over SSH | The hub runs no SSH: `distribute/cli.spec.mjs` (the old `/machines/pair/ssh` route answers 404, `mxtp hub add-machine` gone, nothing reaches ssh); installs over SSH run only from the owner's computer with `mxtp machines add` |
| Poisoned content (skills, memory, hooks) | `paths.spec.mjs` (sanitised rendering, CSP stops a beacon, editor shows text; the content scanner's flag in Home's To review, on the skills and memory rows and each page, and on the check before sending; escaping hook flagged on the hub and never installed by mxtp); safe bounded file reads via `safefs.ReadBoundedRegular` (`internal/safefs/safepath.go`) and `blockCursor` parser bounds (`internal/core/scan/scan.go`) |
| Custom hooks & staged hook proposals (T-145a/b, decision 0109) | `internal/hubapi/{custom_hooks,hook_proposals}_test.go`, `internal/web/{custom_hooks,hook_proposals}_test.go`, `internal/client/custom_hooks_test.go`: `propose_hook` custom multi-event validation, multi-file script approval, secret refusal, `mixtape:read` block, and unconditional agent refusal on all proposal approvals |
| False-positive scanner alert dismissal | Owner-only `POST /flags/dismiss` and `POST /flags/restore` (passkey session + CSRF + same-origin, never via MCP; SHA-256-pinned over all scanned files in `<state_dir>/flag-acks.json`, mode `0600`, symlink-refused; any edit to any file invalidates the digest and re-surfaces the alert; read-only `content-flag` surfacing in `list_review_items`): `internal/hubapi/flag_acks.go` + `control-mixtape` Light/Dark desktop/phone visual proof |
| Remote MCP OAuth 2.1 + PKCE (`S256`) | `internal/hubapi/oauth_gateway_test.go` & `internal/web/web_test.go`: mandatory PKCE `S256`, owner passkey consent on `GET`/`POST` `/oauth/authorize` with strictly validated `FormActionOrigin` CSP extension, SHA-256-only persisted tokens in `0600` `oauth-tokens.json`, atomic refresh-token rotation with whole-family replay revocation, and 1-click revoke in Settings → Connected apps |
| Live Work Board isolation & preview sandbox | `e2e/journeys/board.spec.mjs` & `internal/hubapi/state_and_security_test.go` (`TestBoardPreviewRequiresAuthInPasskeyOnly`): ephemeral `<state_dir>/board/` (`0700`/`0600`, never git), collision-free `hubapi.CanonicalMachineID`, opt-in `remote_actions_enabled` (ignoring query params), `REV-135b` server-clock `finished_at` + per-machine lease isolation, unpair purge, fixed `?err=` allowlist, and opaque-origin `/board/preview/{machine_id}/{file}` sandbox CSP (`default-src 'none'`, zero `allow-same-origin`, `NoCompress`) |
| Artifact preview sandbox & public isolation | `e2e/journeys/artifacts/artifacts.spec.mjs`, `internal/web/artifacts_handlers.go` (`PublicHandler`) & `internal/web/web_test.go`: `/a/[~<grant>/]<slug>/…` & `/s/<token>/…` opaque-origin CSP without `allow-same-origin`, fetch-metadata + HMAC preview-grant fail-closed gate, and isolated `PublicHandler` stripping `Set-Cookie` |
| Cookie Sync vault, zero-decryption discovery & cookie-blind browser MCP | `e2e/journeys/cookies/{cookies,discover}.spec.mjs`, `internal/cookies/browser_mcp_test.go`, `internal/cookies/{discover,wire}.go`, `internal/keystore/vault.go`: per-domain encrypted vault `<state>/cookies/vault/*.age`, hub host & `__Host-mixtape` hard-blocked, read-only zero-decryption hostname discovery, and `mxtp cookies browser-mcp` closed 17-method CDP allowlist forbidding `Runtime.*`/`Network.*`/`Storage.*`/`Debugger.*`, live `cookies.json` allowlist + popup close (`Target.closeTarget`), Hub/private/Tailscale/metadata IP refusal, password/secret scrubbing, strict `Origin`/loopback `Host` `403`, and `0600` `--auth-token-file` Bearer auth for non-loopback `--listen` |
| Agent Workspaces SSRF, avatar validation & two-way trust | `internal/agents/{remote,openbot}_test.go`, `internal/web/agents_test.go`, `e2e/journeys/agents.spec.mjs`: dial-time SSRF/DNS-rebinding/redirect guard, strict PNG/JPEG/WebP raster avatar decode rejecting SVG/polyglots/oversized/symlinks served with `MarkNoCompress`, `CSP: default-src 'none'; sandbox`, `nosniff`, read-only OpenBot SQLite/sidecar symlink refusal + webhook/secret redaction, and passkey-gated `backup`→`two-way` + `plan_hash`/machine-scoped push queue |
| Routines backup isolation & zero-trust relay/tunnels | `internal/hubapi/routines_test.go` (closed 18-column read-only SQLite allowlist, machine-bound `POST /api/routines/sync`, non-executable `0644` `gate.sh`); `internal/relay/relay_test.go` (`0600` tunnel `token_file`, env-only `TUNNEL_TOKEN`, no ephemeral quick tunnels, SHA-256 slug-bound relay auth) |
| Pure core boundary | `.golangci.yml` `depguard` rule `core-purity` guards `**/internal/core/**` against Go stdlib/adapter I/O packages (`os`, `os/exec`, `net`, `net/http`, `syscall`, `golang.org/x/sys`, `internal/*`, `cmd`) |
| Secret leaks | `secrets.spec.mjs`: passkey private key, session cookie, CSRF token and used pairing code appear in no file of the world; each token only in its own 0600 machine file; hub state 0600/0700 |
| Bad client writes | `updates.spec.mjs`: every refusal leaves the machine's files byte-identical; `paths.spec.mjs` |
| Replay of an old release | `updates.spec.mjs`: update 1 after update 2 refused (no rollbacks); update 1 relabelled as 3 refused |
| Tampering in transit, at the hub's tree endpoint or at GitHub | `updates.spec.mjs`: force-pushed main ignored (the hub serves the pinned tree; with its tree endpoint down, the remote's pinned commit is used); with the tree endpoint down, pinned commit pruned from the remote refused and another commit stored under the pinned id refused. Hub tree verification and unsafe-tree refusals are also covered by `internal/client/e2e_sync_test.go`, `internal/hubapi/distribute_release_test.go`, and `internal/hubapi/trees_test.go` |
| Strict CSP, CSRF tokens, cookies & BREACH walls | `headers.spec.mjs`; `sessions.spec.mjs`; `internal/webauth/compress.go` & `internal/web/` (masked CSRF per response, `Sec-Fetch-Site` compression gate, `NoCompress` on secret/token/gateway/wake/OAuth/`/ui/events`/`/api/cookies/sync`/`/preview/markdown`/Remote MCP `/mcp`/`/mcp/approve/`/`/mcp/connect/`/`/mcp/{name}/oauth/*`/`/board/preview/`/artifact routes/`/agents/signin/probe`/`/api/admin/agents/probe`/`/agents/{slug}/avatar`/`/agents/{slug}/bundle.zip`/`/api/agents/pending-pushes`; HTTPS uses `__Host-mixtape; Secure; HttpOnly; SameSite=Strict` + HSTS while `http://localhost` uses non-`Secure` `mixtape=; HttpOnly; SameSite=Strict` and omits HSTS) |
| Live parts of a page (filters, polled lists, parts loaded later) | `live-swap.spec.mjs`: a hostile skill description stays text after a live filter and its drawer; a swapped fragment's `<script>` and inline handler never run; a cross-origin `data-poll`, `data-live` or `data-load` asks the other origin nothing; Back reloads; without script the filters are plain GETs |
| Signed-in pages kept in the browser by the installable app | `headers.spec.mjs`: `/sw.js` carries the headers, registers at scope `/`, serves no response itself (`fromServiceWorker()` false) and leaves CacheStorage empty after browsing signed in |
| Sessions last 24 hours; passkey ceremonies 5 minutes; an unsigned Send 10 minutes | `expiry.spec.mjs`: a session survives a hub restart within 24 h and writes, then is refused (403, pages signed out) after 24 h and stays refused after another restart; a sign-in and an added passkey finished after 5 minutes are refused with a clear message, a Send signed after 10 minutes is refused and stores nothing; each has a just-inside-the-window control that works |
| Install script checks the download | `distribute/install.spec.mjs`: a tampered mxtp download is refused: non-zero exit, nothing installed, no pairing, no units, the binary never runs, and the same pairing code still works with the genuine build; a hub with only another architecture's build says so and spends nothing |
| One-time pairing codes, 15 minutes | `pairing.spec.mjs`: single use, wrong codes, wrong hub address doesn't spend a code, 5/min rate limit, 20-wrong void, expiry (with a 14-minute control) |
| Per-machine tokens, removable | `secrets.spec.mjs`: missing/malformed/unknown/cross-kind tokens refused; unpaired machine loses access; revoked CLI token stops working |
| Socket open to others | `socket.spec.mjs`: the hub exits for folders 0755, 0770, 0701, 0707 |
| Another process on the hub machine | `socket.spec.mjs`: with the default `serve_uid` (root), the owner's login sent straight to the socket by a process of the hub's user is refused on pages, `/install`, the API and sign-in, and so is the proxy; the hub logs the refused user id; the same bytes get in when `serve_uid` is that user (control) |
| Links in the store (debt register) | `paths.spec.mjs`: links out of the repo and to hidden files skipped and flagged; a link to a plain file inside the repo followed |
| Path traversal | `paths.spec.mjs`: 25 encoded and plain traversals across every parameterised route read nothing; saves to traversal paths write nothing |
| A compromised MCP package run on the hub | Go tests in `internal/gateway/sandbox_test.go` (`TestOnlyNarrowUnhiddenPathsAreRead`, `TestHomeBehindSymlinkIsWalledOffTheSame`, `TestOnlyRootOwnedBwrapIsUsed`, `TestRealBwrapIsolationAndDaemonReap`, `TestRealBwrapSymlinkedHomeHidesKeystore`, `TestCheckIsolationSymlinkTOCTOU`) and `internal/gateway/gateway_test.go`; `hub-sandbox.spec.mjs`: a hub server reads none of the keystore, its identity, `hub.toml`, the repos or `~/.ssh`, sees only its own folder of the state, and still answers a tool call with its key; `hub-sandbox-refused.spec.mjs`: without bubblewrap none starts; `deploy/mixtape-hub.service` keeps hub systemd hardening compatible with root-owned `bwrap` |

## How to get to it (owner's view)
- Send: any save, sent by background sync once the passkey was checked; while sync is
  paused, Settings → Updates → **Send update** (one passkey tap).
- Pair: Machines → **Add a machine** shows `curl … | sh -s -- <code>` in the Terminal drawer; the journeys run `mxtp pair <hub> <code>` with that code.
- CLI token: Settings → CLI tokens → name → **Create token**; revoke with the bin icon.
- Unpair: Machines → **Unpair** on a client row.
- Problems: the front page's **To Review**; hooks show **Script missing**.

## Journeys
- `e2e/journeys/security/gateway.spec.mjs` (MCP part 2; desktop only): a machine's gateway token reaches only the servers its `machines` list allows and only their `tools`, and each key goes only to its own server (with positive controls); an unsent edit to mcp.toml is never served (a repointed address gets no request, so no key; a new server isn't reachable); the use log holds no arguments or results, and no key is in any file, git history or page; no token, a made-up one or an mxtp token is refused at the gateway, and a gateway token can't fetch updates.
- `e2e/journeys/security/mcp.spec.mjs` (MCP slice 1; desktop only, nothing depends on the width): a key typed into the MCP form reaches no file, commit or log; a key held by a server set up by hand stays in that one file after Send and an mxtp run; a server written into mcp.toml outside Mixtape is shown on "Check before sending" before it can be signed, with a right-to-left override shown as `\u{202E}`; a server pushed while the check page is open is not sent, and waits for its own look.
- `e2e/journeys/security/hub-sandbox.spec.mjs` (desktop; screenshots at 1280 and 390, light and dark): a compromised hub-run MCP server, set up through the real hub with its key and sent in a signed update, tries to read the keystore identity, its own key's age file, `hub.toml`, the knowledge, skills and projects folders and `~/.ssh` and reads none; of the state folder it sees only `mcp-servers`; its tool call through the gateway still works and its key arrived; the check page flags it, by a red "!", with "Runs on the hub. Can use the network, read what Mixtape shows, and reach other services on this machine." (also the title of its "Hub" mark on the MCP page); a fake `bwrap` first on the hub's PATH is never run; the child's environment holds none of the hub's (its config path, `STATE_DIRECTORY`, a token) and a PATH of only folders it can see; the MCP page shows no warning.
- `e2e/journeys/security/hub-sandbox-refused.spec.mjs` (desktop; screenshots at 1280 and 390, light and dark): a hub whose PATH has no `bwrap` logs that hub-run servers won't start, never starts one (not even its folder), and the MCP page marks it with a red "!" titled "Not started: this hub can't isolate servers (install bubblewrap)"; also the short Outside Mixtape notes.
- `e2e/journeys/security/sessions.spec.mjs`: cookies are HttpOnly, SameSite=Strict host-only (`__Host-mixtape; Secure` over HTTPS; non-`Secure` `mixtape=` on `http://localhost`); every write is refused without a session, with a wrong CSRF token, or from another origin (14 routes × 8 attempts, plus a control); passkey ceremonies refuse another origin; a cross-site form in the owner's own browser can't write; the owner can find Sign out on every width; signing out ends the session: the old cookie replayed is refused.
- `e2e/journeys/security/live-swap.spec.mjs`: what the page's own live parts swap in never runs script or reaches another origin, and the filters work without script.
- `e2e/journeys/security/headers.spec.mjs`: every page, signed in and signed out, carries the headers and no inline script; pages render in the browser with no CSP violation; another site can't frame the hub.
- `e2e/journeys/security/paths.spec.mjs`: poisoned markdown renders inert, editor shows poison as text, scanner flags script/injected instructions/secrets across Home/Skills/Memory/detail/dark/Check before sending; traversal in any route's path is refused and reads nothing; a save to a traversal path writes nothing; links to hidden files or out of the repo are not followed, and are flagged; a memory note that links to a hidden file is flagged like a skill; a hook whose run climbs out of its folder is flagged; a machine never installs the escaping hook or the linked-out skills.
- `e2e/journeys/security/updates.spec.mjs`: the owner sends update 1 and a paired machine applies it; compromised hub: edited update bytes / key never enrolled / replay; the owner sends update 2 from an edit; compromised git host: force-pushed main, pinned commit gone, different commit under the pinned id; the owner sees each refusal on the Machines page.
- `e2e/journeys/security/enrolment.spec.mjs`: first-run window closes after 30 minutes (`mxtp hub setup`); setup link expires after 15 minutes; first run: the allowed login creates the first passkey; once a passkey exists, another device can't add one without a session; a signed-in owner adds a second passkey with CSRF required; a setup link adds a passkey once within 15 minutes.
- `e2e/journeys/security/pairing.spec.mjs`: five wrong codes in a minute refuse even a valid code; twenty wrong codes void every code; a pairing code works once; a wrong code gets nothing; a wrong hub address is refused without spending the code; a pairing code expires after 15 minutes.
- `e2e/journeys/security/send.spec.mjs`: closing the passkey prompt sends nothing; send needs the session, its CSRF token and the hub's origin; a stolen session without the passkey can't sign an update; the owner's passkey sends; its assertion can't be reused for another update.
- `e2e/journeys/security/secrets.spec.mjs`: full path (send, pair, run, CLI token); no secret is written where it shouldn't be; missing, malformed, unknown and cross-API tokens are refused on every API route; unpairing a machine and revoking a CLI token cut off access at once.
- `e2e/journeys/security/socket.spec.mjs`: no Tailscale login or differing login is refused on every route; socket 0600 in 0700 folder; stranger login is refused and forged login header replaced by proxy; an open socket folder stops the hub from starting; a local process can't claim the owner's login on the socket.
- `e2e/journeys/security/expiry.spec.mjs`: a session survives a restart within 24 hours and is refused after; a sign-in finished after 5 minutes is refused, a fresh one works; a Send signed after 10 minutes is refused and stores nothing, Send again works; adding a passkey finished after 5 minutes is refused, a fresh attempt adds it.
- `e2e/journeys/distribute/install.spec.mjs`: no-build refusal; other-architecture-only hub refuses without spending the code; tampered download is refused by SHA-256 and leaves the machine and code untouched; genuine download installs and pairs.
- `e2e/journeys/access/{access,readonly}.spec.mjs`: passkey auth flows, read-only hub enforcement, and CLI token revocation.

## Evidence
- Screenshots per step in `target/verify/<run>/results/journeys-security-*/NN-*.png`: Send
  from Settings, the one-time pairing command, the CLI token shown once and revoked, the
  Machines page listing each machine's refusal reason, To Review listing skipped links
  and the escaping hook, the poisoned pages rendered inert, a stranger refused, the
  framed hub replaced by Chromium's error page.
- Side effects asserted: mxtp's exit code and its `"refused update N: …"` line; a hash
  of every file in the machine's home before and after a refused run; the hub state
  folder and each repo's HEAD before and after 112 refused writes (`14 routes × 8 attempts`); files under the world
  root searched for each secret; file modes of the state folder and token files.
- Annotations: `mxtp said` (substitution case), `mxtp` (paths), `frame url`, and historical `bug` regression annotations.

## Paper only: green here doesn't mean covered

These protections are real, but no journey would fail if they were removed. Each line
says why, so a green run isn't read as proof of them.

- **Tailscale identity (`tailscale serve`)**: the test proxy stands in for Tailscale and
  always adds the identity, so removing Tailscale's own check fails nothing. The proxy
  runs as the same user as the test, so a connection from a different user id that is
  accepted (real tailscaled, as root) is never made; `internal/tailscale/`
  has the same limit.
- **SSH target check and the target after `--`**: there is no real SSH host to attack; the
  fake `ssh` runs whatever it is given.
- **`kernel.SecretBytes` / `SecretString` (explicit `.Clear()`, masked logging/serialization)**: a type-level rule (`internal/core/kernel/untrusted.go`, `internal/crypto/secret.go`); the
  secrets journey only sees what reaches a file or log, not values held in memory.
- **Atomic writes in mxtp**: nothing injects a crash mid-write, so a non-atomic write
  would still pass every journey.
- **mxtp's own tree-hash comparison**: git's object check refuses a tampered tree
  first, so removing mxtp's comparison fails no journey.
- **Supply chain (`.golangci.yml` `gosec`/`depguard`, `go.sum`, pinned actions, signed binaries)**: outside
  what an end-to-end run can exercise.
- **Content scanner patterns**: the journeys check that flags show and never block; each
  pattern, and what must not be flagged, is covered by the table tests in
  `internal/core/scan/scan.go` (and secrets by `internal/core/secret/secret_test.go`),
  not end to end.

## Gaps
- mxtp's own tree-hash comparison is not reached: an object stored under the pinned id
  is refused earlier by git's object hash check. Reaching it needs a SHA-1 collision.
- Install builds aren't signed yet (debt register): the checksum arrives in the script
  over the same connection as the binary, so the journey covers a swapped download, not a
  swapped script.
- Expiry is driven through sign-in, adding a passkey from Settings and Send; first-run and
  setup-link enrolment finish through the same ceremony timer but aren't expired
  separately.

## Gotchas
- mxtp must run asynchronously: the proxy runs in the test's own event loop, so a
  synchronous mxtp that talks to the hub deadlocks. These specs use `mxtp(m, ...)`
  from `e2e/lib/security.mjs`.
- Before restarting a stopped hub, delete its stale socket, or the wait for the socket
  returns before the new hub listens.
- mxtp writes nothing on a machine without a harness; `pairedMachine` creates
  `~/.claude` so a run has something to write.
- To make a pinned commit unreachable, amend it (rewrite history); a commit on top keeps
  it reachable and `git gc` won't prune it.
- A POST with a body that the login middleware refuses can come back as 502 from the test
  proxy (the hub answers before reading the body). Send such probes without a body.
- Playwright's `response.headers()` hides `set-cookie`; use `headerValue("set-cookie")`.
- `test.use` with worker options must be top-level, so the stranger world is its own file.
- One virtual authenticator can't enrol a second passkey for the same hub (WebAuthn's
  excludeCredentials); add a fresh authenticator, as the owner would use another device.
- The clock shim moves the wall clock and the monotonic clock. Run `mxtp hub setup`
  through `hubCliWithClock` so the link is issued on the hub's clock.
- To expire a ceremony, hold the browser's finish request with `page.route` and move the
  hub's clock inside the handler (`lateFinish` in `expiry.spec.mjs`); `restartHubWithClock`
  resets the clock unless given `{ keepClock: true }`.
- The browser keeps an expired session's cookie (its Max-Age runs on the browser's real
  clock); the hub is what refuses it.
- `owner.goto("/settings#x")` while on `/settings` is a same-page jump with no reload, so
  the page shows stale content. Go to `/settings` instead.
- Creating a CLI token via `POST /settings/tokens` returns a `303` redirect to `/settings#cli-tokens`, where the subsequent `GET /settings` renders the one-time token `(shown once)`.
- Header values are trimmed by HTTP, so `"owner@github "` is the allowed login, not a
  near miss.
