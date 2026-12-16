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
- `GET /_desktop/this-machine`
- `POST /auth/confirm/start`
- `POST /auth/confirm/finish`
- `POST /auth/app/start`
- `POST /auth/app/poll`
- `GET /auth/app/approve/{id}`
- `POST /auth/app/approve/{id}`
- `POST /auth/app/confirm/start`
- `POST /auth/app/confirm/poll`
- `GET /auth/app/confirm/{id}`
- `POST /auth/app/confirm/{id}`
- `POST /settings/signout-everywhere`
- `POST /settings/passkey-window`
- `POST /settings/passkey-lock`
- `GET /board/preview/{machine_id}/{file}`
- `GET /static/{*path}`
- `GET /sw.js` (the installable app's service worker: no fetch handler, caches nothing)

## Sub-features
Threat table rows and the tests that prove them (all under `e2e/journeys/security/`):

| Threat / promise | Proven by |
|---|---|
| Hub compromise: the hub can't sign | `updates.spec.mjs`: edited update bytes refused; update signed by a key the machine never enrolled refused (with a control signed by the owner's key, accepted); `send.spec.mjs`: a stolen session can't finish a send without the passkey, and an old owner assertion can't sign a new update; bounded exhaustive update-acceptance model check in `crates/mixtape-client/tests/suite/model.rs` (`no_sequence_of_hub_answers_breaks_the_update_rules`, 5 invariants over `release::check`). Background sync's delegation (`POST /delegation/start`, `POST /delegation/finish`, Pause via `POST /settings/sync/pause` or `POST /delegation/revoke`, `GET /delegation/status`; also signed by the sign-in tap) uses hybrid `Ed25519 + ML-DSA-87`, requires a passkey tap, ends everywhere with Pause's revocation epoch, and can never change the trusted passkeys or mxtp builds on any client (`crates/mixtape-verify/tests/verify.rs`, `crates/mixtape-client/tests/suite/full_delegation.rs`, `crates/mixtape-client/tests/suite/delegation.rs`, `crates/mixtape-web/src/delegation.rs`); keystore startup automatically upgrades legacy X25519 files to hybrid `ML-KEM-768 + X25519` (`crates/mixtape-keystore/tests/{keystore,secret,vault}.rs`) |
| Standalone `Access::PasskeyOnly`, rate limits & zero-leak 404 | `crates/mixtape-web/src/passkey_only_tests.rs` & `crates/mixtape-web/tests/suite/http.rs`: fail-closed redirect/401 across all browser/API routes ignoring spoofed `Tailscale-User-Login`/`X-Forwarded-User`, one-time setup link required for enrolment, unauthenticated `/auth/*` & `/setup/*` `429` rate limits + isolated `privileged_flows`, and fail-closed minimal HTML 404 without store reads (plain-text 404 on API/gateway/static/install/preview/OAuth paths) |
| Passkey confirmation gates & verification window | `crates/mixtape-web/src/edit/tests/confirm.rs` & `crates/mixtape-web/src/auth.rs`: single-use session/action-bound grants (`POST /auth/confirm/start`, `POST /auth/confirm/finish`, `POST /auth/app/confirm/start`, `POST /auth/app/confirm/poll`, `GET`/`POST /auth/app/confirm/{id}`), Desktop/iOS sign-in hand-offs (`POST /auth/app/start`, `POST /auth/app/poll`, `GET`/`POST /auth/app/approve/{id}`), lockable verification window (`POST /settings/passkey-window`, `POST /settings/passkey-lock`, `POST /settings/signout-everywhere`), `app_signin:*` always fresh tap |
| Passkey enrolment | `enrolment.spec.mjs`: first-run window closes after 30m (`mxtp hub setup`), setup link expires after 15m; first run claimed once; enrol needs a session and its CSRF token once a passkey exists; setup link works once; RP/origin derivation verified by `crates/mixtape-client/src/release.rs` (`origin_and_rp`) |
| Another tailnet device | `socket.spec.mjs` (no login, near-miss logins, stranger login, forged header replaced by the proxy, no first-run enrolment, socket 0600 in a 0700 folder); `sessions.spec.mjs`; `secrets.spec.mjs` (API tokens) |
| A taken-over hub reaching machines over SSH | The hub runs no SSH: `distribute/cli.spec.mjs` (the old `/machines/pair/ssh` route answers 404, `mxtp hub add-machine` gone, nothing reaches ssh); installs over SSH run only from the owner's computer with `mxtp machines add` |
| Poisoned content (skills, memory, hooks) | `paths.spec.mjs` (sanitised rendering, CSP stops a beacon, editor shows text; the content scanner's flag in Home's To review, on the skills and memory rows and each page, and on the check before sending; escaping hook flagged on the hub and never installed by mxtp); safe bounded file reads via `read_bounded_regular` (`crates/mixtape-fs/src/safe_path.rs`) and `BlockCursor` parser bounds |
| False-positive scanner alert dismissal | Owner-only `POST /flags/dismiss` and `POST /flags/restore` (passkey session + CSRF + same-origin, never via MCP; SHA-256-pinned over all scanned files in `<state_dir>/flag-acks.json`, mode `0600`, symlink-refused; any edit to any file invalidates the digest and re-surfaces the alert; read-only `content-flag` surfacing in `list_review_items`): `crates/mixtape-web/tests/suite/flag_acks.rs` + `control-mixtape` Light/Dark desktop/phone visual proof |
| Agent write limits, Decision 0109 & self-approval guard (T-107a) | `crates/mixtape-core/src/dream.rs` (`check_skill_auto_apply`), `crates/mixtape-web/src/core_mcp/{write,review}.rs`, `crates/mixtape-web/src/proposal_review.rs` (`approve_with_mode`), and `crates/mixtape-web/tests/suite/core_mcp.rs`: non-automated agent writes enforce `agent_scan`, strip execute bits, and never push project repos; `upsert_skill(..., automated: true)` auto-applies only clean `.md`-only private/project skills with zero scanner flags, hard-refuses secrets and `starts_by_itself`, and stages non-Markdown/script/flagged/public writes on `/proposals`; `approve_with_mode` unconditionally refuses `Actor::Agent` on any agent-staged proposal (`stored.is_agent()`), `Kind::Hook` (also refused for `Actor::Cli`), `Kind::Subagent`, `Kind::Edit`, replacing/existing targets, scripted skills, and flagged/secret proposals, mirrored by `list_review_items` emitting `fix: "owner"` (`id: null`) |
| Headless Dreaming runner isolation (T-107b) | `crates/mixtape-client/src/dream.rs` & `crates/mixtape-client/tests/suite/dream.rs`: zero-shell hardcoded executable + explicit argv with option termination (`--`, `--print=`, `--prompt=`), least-privilege MCP tool allow/deny scoping (`agy --settings=`, `claude --disallowedTools`) intersected with local signed `dream.toml` (`intersect_stricter`), `MIXTAPE_DREAM_ACTIVE=1` recursion guard, `0600` symlink-refused `dream.lock`, metadata-only symlink-refused bounded session scan, and 15m timeout + 64 KiB rolling-tail capture with ANSI/PEM/secret redaction |
| Remote MCP OAuth 2.1 + PKCE (`S256`) | `crates/mixtape-web/tests/suite/mcp_oauth.rs` & `crates/mixtape-web/src/mcp_oauth.rs`: mandatory PKCE `S256`, owner passkey consent on `GET`/`POST` `/oauth/authorize` with strictly validated `FormActionOrigin` CSP extension, SHA-256-only persisted tokens in `0600` `oauth-tokens.json`, atomic refresh-token rotation with whole-family replay revocation, and 1-click revoke in Settings → Connected apps |
| Live Work Board isolation, opt-in replies & preview sandbox | `e2e/journeys/board.spec.mjs`, `crates/mixtape-web/tests/suite/board.rs`, `crates/mixtape-client/tests/suite/board.rs`, `crates/mixtape-client/src/board/{sync,actions}.rs` & `passkey_only_tests.rs`: ephemeral `<state_dir>/board/` (`0700`/`0600`, never git), collision-free `canonical_machine_id`, dual hub+client opt-in `board_remote_actions` (`false` by default — hub ignores query params and client never executes actions unless locally opted in, T-118), zero-shell allowlisted `t3` CLI action runner (`BoardAction::validate`, `stdin` piping for `ReplyThread`, `--` termination, 15s timeout, sanitized results), `REV-135b` server-clock `finished_at` + per-machine lease isolation, unpair purge, fixed `?err=` allowlist, and opaque-origin `/board/preview/{machine_id}/{file}` sandbox CSP (`default-src 'none'`, zero `allow-same-origin`, `NoCompress`) |
| Artifact preview sandbox & public isolation | `e2e/journeys/artifacts/artifacts.spec.mjs`, `crates/mixtape-web/src/artifacts/{gate,public}.rs`, `crates/mixtape-web/tests/suite/artifacts.rs` & `passkey_only_tests.rs`: `/a/[~<grant>/]<slug>/…` & `/s/<token>/…` opaque-origin CSP (`SANDBOX_HUB`/`SANDBOX_SHARED`) without `allow-same-origin`, fetch-metadata + HMAC preview-grant fail-closed gate in `PasskeyOnly`, and isolated `public_router` stripping `Set-Cookie` |
| Cookie Sync vault & zero-decryption discovery | `e2e/journeys/cookies/{cookies,discover}.spec.mjs`, `crates/mixtape-web/tests/suite/cookies.rs`, `crates/mixtape-client/src/cookies/discover.rs`: per-domain encrypted vault `<state>/cookies/vault/*.age`, values quarantined to `seal.rs`/`wire.rs`, hub host & `__Host-mixtape` hard-blocked, and read-only zero-decryption hostname discovery (refusing symlinks, never touching OS keychains, purged when Cookies off) |
| Pure core boundary | `crates/mixtape-core/tests/suite/dependency_allowlist.rs` enforces that `mixtape-core` stays pure (no I/O, tokio, or axum) |
| Secret leaks | `secrets.spec.mjs`: passkey private key, session cookie, masked CSRF token and used pairing code appear in no file of the world (raw session `csrf` is persisted in `0600` `sessions.json` so sessions survive restarts); each token only in its own 0600 machine file; hub state 0600/0700 |
| Bad client writes | `updates.spec.mjs`: every refusal leaves the machine's files byte-identical; `paths.spec.mjs` |
| Replay of an old release | `updates.spec.mjs`: update 1 after update 2 refused (no rollbacks); update 1 relabelled as 3 refused |
| Tampering in transit, at the hub's tree endpoint or at GitHub | `updates.spec.mjs`: force-pushed main ignored (the hub serves the pinned tree; with its tree endpoint down, the remote's pinned commit is used); with the tree endpoint down, pinned commit pruned from the remote refused and another commit stored under the pinned id refused. A hub serving a wrong or unsafe tree is covered by `crates/mixtape-client/tests/suite/run.rs` (`a_tree_the_hub_changed_is_refused`, `a_hub_tree_with_an_escaping_symlink_is_refused`) and `crates/mixtape-web/src/distribute/tests/` (`the_hub_refuses_what_no_update_pins_and_wrong_auth`, `the_hub_refuses_unverified_releases_unsafe_trees_and_excess_concurrency`) |
| Strict CSP, CSRF tokens, cookies & BREACH walls | `headers.spec.mjs`; `sessions.spec.mjs` (runs on `http://localhost`, asserting non-`Secure` `mixtape` and no HSTS); `crates/mixtape-web/src/change.rs` (`Owner<E>` structural session/CSRF/same-origin extractor, `no_secret`); `crates/mixtape-web/src/compress.rs` & `crates/mixtape-web/tests/suite/wire.rs` (masked CSRF per response, `Sec-Fetch-Site` compression gate, `compress::never()` path denylist incl. `/api/source/`, `/install`, `/install/`, `/gateway`, `/mcp`, `/oauth/*`, `/api/events`, `/ui/events`, `/api/cookies/sync`, `/preview/markdown`, plus dynamic `NoCompress` on `/board/preview/`, artifacts, secrets/tokens); HTTPS (`__Host-mixtape; Secure` + HSTS) vs `http://localhost` (non-`Secure` `mixtape=` + omitted HSTS) proven in `crates/mixtape-web/src/auth.rs`, `edit/tests/local_http.rs`, `tests/suite/http.rs`, and `lib.rs` (`security_header_tests`) |
| Live parts of a page (filters, polled lists, parts loaded later) | `live-swap.spec.mjs`: a hostile skill description stays text after a live filter and its drawer; a swapped fragment's `<script>` and inline handler never run; a cross-origin `data-poll`, `data-live` or `data-load` asks the other origin nothing; Back reloads; without script the filters are plain GETs |
| Signed-in pages kept in the browser by the installable app | `headers.spec.mjs`: `/sw.js` carries the headers, registers at scope `/`, serves no response itself (`fromServiceWorker()` false) and leaves CacheStorage empty after browsing signed in |
| Sessions last 24 hours; passkey ceremonies 5 minutes; an unsigned Send 10 minutes | `expiry.spec.mjs`: a session survives a hub restart within 24 h and writes, then is refused (403, pages signed out) after 24 h and stays refused after another restart; a sign-in and an added passkey finished after 5 minutes are refused with a clear message, a Send signed after 10 minutes is refused and stores nothing; each has a just-inside-the-window control that works |
| Install script checks the download | `distribute/install.spec.mjs`: a tampered mxtp download is refused: non-zero exit, nothing installed, no pairing, no units, the binary never runs, and the same pairing code still works with the genuine build; a hub with only another architecture's build says so and spends nothing |
| One-time pairing codes, 15 minutes | `pairing.spec.mjs`: single use, wrong codes, wrong hub address doesn't spend a code, 5/min rate limit, 20-wrong void, expiry (with a 14-minute control) |
| Per-machine tokens, removable | `secrets.spec.mjs`: missing/malformed/unknown/cross-kind tokens refused; unpaired machine loses access; revoked CLI token stops working |
| Socket open to others | `socket.spec.mjs`: the hub exits for folders 0755, 0770, 0701, 0707 |
| Another process on the hub machine | `socket.spec.mjs` + `crates/mixtape-tailscale/src/lib.rs` (`Serve::login`) + `crates/mixtape-web/tests/suite/peer.rs` (incl. `Refused::Funnel` and `Refused::SeveralLogins`): with the default `serve_uid` (root), the owner's login sent straight to the socket by a process of the hub's user is refused on pages, `/install`, the API and sign-in, and so is the proxy; the hub logs the refused user id; the same bytes get in when `serve_uid` is that user (control) |
| Links in the store (debt register) | `paths.spec.mjs`: links out of the repo and to hidden files skipped and flagged; a link to a plain file inside the repo followed |
| Path traversal | `paths.spec.mjs`: 25 encoded and plain traversals across every parameterised route read nothing; saves to traversal paths write nothing |
| Mixtape Desktop in-app updater, IPC scoping & control socket (T-119a/b) | `desktop/Cargo.toml` (`unsafe_code = "forbid"`), `desktop/tauri.conf.json` (CSP + `freezePrototype`), `desktop/capabilities/{default,hub-passkey,passkey-prompt}.json`, `desktop/src/{updater,hub_window,app,control_socket,install}.rs`, `desktop/ui/passkey-bridge.js`, and `desktop/tests/passkey_interop.rs`: `SHA256SUMS` exact named-asset verification *before* pure-Rust POSIX/PAX tar validation (rejecting leading `/`, `..`, symlinks, hardlinks, FIFOs, devices, PAX `linkpath`, `._*`, duplicates, non-allowlisted paths), `0700` same-FS staging + `symlink_metadata` audit + atomic swap with rollback; strict origin/path IPC isolation (`"hub"` requires exact paired origin and blocks `/a/*`, `/s/*`, `/board/preview/*`; mutating `this-machine`/updater commands restricted to `"main"` or `"hub"` on `/_desktop/this-machine`, plus `install_linux_passkey_helper` on `/settings` via `__MIXTAPE_NATIVE_PASSKEY__` and WebAuthn `passkey_*` IPC on non-artifact paired Hub pages; ordinary non-artifact paired Hub pages get only read-only `__MIXTAPE_DESKTOP__.getUpdateStatus()`); single-instance Unix `control.sock` enforces UID-owned `0700` dir, `0600` socket, symlink/non-socket/other-UID refusal, 512 B / 2 s limits (`open`/`pair` only), and `release()`/`rebind()` around relaunch |
| A compromised MCP package run on the hub | Rust: `crates/mixtape-gateway/src/sandbox.rs` tests (`only_narrow_unhidden_paths_are_read`: `~`, `/`, `~/.ssh`, credential and agent stores, `~/.bash_history`, the state folder, a parent of it or a link into it, sockets, `/run`, `/dev`, `/proc`, `/sys` are never shown; `a_home_behind_a_link_is_walled_off_the_same`; `only_a_bubblewrap_root_alone_can_change_is_used`), `crates/mixtape-gateway/tests/suite/sandbox.rs` `a_home_behind_a_link_hides_the_keystore_the_same`, `crates/mixtape-gateway/tests/suite/hub_run.rs` (`each_start_gets_its_own_work_folder`, `a_changed_command_starts_with_an_empty_home`); `hub-sandbox.spec.mjs`: a hub server reads none of the keystore, its identity, `hub.toml`, the repos or `~/.ssh`, sees only its own folder of the state, and still answers a tool call with its key; `hub-sandbox-refused.spec.mjs`: without bubblewrap none starts; Rust: `crates/mixtape-gateway/tests/suite/sandbox.rs` (its `/tmp` and work folder are its own, the network works, a daemon dies with its server); `crates/mixtape-hub/tests/suite/service_unit.rs`: the hub's systemd unit keeps its hardening and none of the settings that would stop bubblewrap (any mount-namespace setting makes bwrap look not root's) |

## How to get to it (owner's view)
- Send: any save, sent by background sync once the passkey was checked; while sync is
  paused, Settings → Updates → **Send update** (one passkey tap).
- Pair: Machines → **Add a machine** shows `curl … | sh -s -- <code>` (or `mxtp pair …` when `dist/` has no builds) in **Terminal or headless server**; the journeys run `mxtp pair <hub> <code>` with that code.
- CLI token: Settings → CLI tokens → name → **Create token**; revoke with **Revoke** → **Confirm revoke**.
- Unpair: Machines → **Unpair** on a client row.
- Problems: the front page's **To review**; hooks show **Script missing**.

## Journeys
- `e2e/journeys/security/gateway.spec.mjs` (MCP part 2; desktop only): a machine's gateway token reaches only the servers its `machines` list allows and only their `tools`, and each key goes only to its own server (with positive controls); an unsent edit to mcp.toml is never served (a repointed address gets no request, so no key; a new server isn't reachable); the use log holds no arguments or results, and no key is in any file, git history or page; no token, a made-up one or an mxtp token is refused at the gateway, and a gateway token can't fetch updates.
- `e2e/journeys/security/mcp.spec.mjs` (MCP slice 1; desktop only, nothing depends on the width): a key typed into the MCP form reaches no file, commit or log; a key held by a server set up by hand stays in that one file after Send and an mxtp run; a server written into mcp.toml outside Mixtape is shown on "Check before sending" before it can be signed, with a right-to-left override shown as `\u{202E}`; a server pushed while the check page is open is not sent, and waits for its own look.
- `e2e/journeys/security/hub-sandbox.spec.mjs` (desktop; screenshots at 1280 and 390, light and dark): a compromised hub-run MCP server, set up through the real hub with its key and sent in a signed update, tries to read the keystore identity, its own key's age file, `hub.toml`, the knowledge, skills and projects folders and `~/.ssh` and reads none; of the state folder it sees only `mcp-servers`; its tool call through the gateway still works and its key arrived; the check page flags it, by a red "!", with "Runs on the hub. Can use the network, read what Mixtape shows, and reach other services on this machine." (also the title of its "Hub" mark on the MCP page); a fake `bwrap` first on the hub's PATH is never run; the child's environment holds none of the hub's (its config path, `STATE_DIRECTORY`, a token) and a PATH of only folders it can see; the MCP page shows no warning.
- `e2e/journeys/security/hub-sandbox-refused.spec.mjs` (desktop; screenshots at 1280 and 390, light and dark): a hub whose `MIXTAPE_HUB_BWRAP` points to a nonexistent path (`Isolation::detect` never consults `PATH`) logs that hub-run servers won't start, never starts one (not even its folder), and the MCP page marks it with a red "!" titled "Not started: this hub can't isolate servers (install bubblewrap)"; also the short Outside Mixtape notes.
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

## Evidence
- Screenshots per step in `target/verify/<run>/results/journeys-security-*/NN-*.png`: Send
  from Settings, the one-time pairing command, the CLI token shown once and revoked, the
  Machines page listing each machine's refusal reason, To review listing skipped links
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
  accepted (real tailscaled, as root) is never made; `crates/mixtape-web/tests/suite/peer.rs`
  has the same limit.
- **SSH target check and the target after `--`**: there is no real SSH host to attack; the
  fake `ssh` runs whatever it is given.
- **`Secret<T>` (no Debug/Display/Serialize, zeroed on drop)**: a type-level rule (with compile/source guard tests in `crates/mixtape-keystore/tests/secret.rs`); the
  secrets journey only sees what reaches a file or log, not values held in memory.
- **Atomic writes in mxtp**: nothing injects a crash mid-write, so a non-atomic write
  would still pass every journey.
- **mxtp's own tree-hash comparison**: git's object check refuses a tampered tree
  first, so removing mxtp's comparison fails no journey.
- **Supply chain (cargo-deny, locked deps, pinned actions, signed binaries)**: outside
  what an end-to-end run can exercise.
- **Content scanner patterns**: the journeys check that flags show and never block; each
  pattern, and what must not be flagged, is covered by the table tests in
  `crates/mixtape-core/src/scan.rs` (and secrets by `crates/mixtape-core/tests/suite/script_secrets.rs`),
  not end to end.

## Gaps
- mxtp's own tree-hash comparison is not reached: an object stored under the pinned id
  is refused earlier by git's object hash check. Reaching it needs a SHA-1 collision.
- Install builds and Desktop in-app updates aren't signed with a separate detached key yet (debt register): `SHA256SUMS` arrives over HTTPS from GitHub Releases (or `MIXTAPE_RELEASE_URL` / hub script) alongside the binary, so tests cover tampered downloads and archives, not a compromised release host.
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
