# Security

The threats in `documents/architecture.md`, the trust model, `documents/guide/security.md`
and the debt register's security notes, each driven against a real hub and a real mixtaped.
These journeys play attackers, so they use raw HTTP (`request`, `rawRequest`); each test
says which attacker it plays. They assert through public interfaces only (HTTP, the UI,
mixtaped, git remotes), never the hub's file layout: a compromised hub is played by
intercepting `GET /api/release` at the test proxy (`interceptRelease`), and expiry is
driven by a clock shim (`e2e/lib/clock-shim.c`, `restartHubWithClock`, `advanceClock`).
Only the secrets journey looks at files on disk, because leaked files are its subject. Tests marked `test.fail()` carry a `bug` annotation and are expected to fail
until the product changes.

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
- `GET /static/{*path}`
- `GET /sw.js` (the installable app's service worker: no fetch handler, caches nothing)

## Sub-features
Threat table rows and the tests that prove them (all under `e2e/journeys/security/`):

| Threat / promise | Proven by |
|---|---|
| Hub compromise: the hub can't sign | `updates.spec.mjs`: edited update bytes refused; update signed by a key the machine never enrolled refused (with a control signed by the owner's key, accepted); `send.spec.mjs`: a stolen session can't finish a send without the passkey, and an old owner assertion can't sign a new update. Background sync's delegation (`POST /delegation/start`, `POST /delegation/finish`, Pause via `POST /settings/sync/pause` or `POST /delegation/revoke`, `GET /delegation/status`; also signed by the sign-in tap) requires a passkey tap, ends everywhere with Pause's revocation epoch, and can never change the trusted passkeys or mixtaped builds on any client (`crates/mixtape-verify/tests/verify.rs`, `crates/mixtape-client/tests/full_delegation.rs`, `crates/mixtape-client/tests/delegation.rs`, `crates/mixtape-web/src/delegation.rs`) |
| Passkey enrolment | `enrolment.spec.mjs`: first run claimed once; enrol needs a session and its CSRF token once a passkey exists; setup link works once; `enrolment-clock.spec.mjs`: first-run window closes, setup link expires |
| Another tailnet device | `identity.spec.mjs` (no login, near-miss logins, socket 0600 in a 0700 folder); `stranger.spec.mjs` (login not allowed, forged header replaced by the proxy, no first-run enrolment); `sessions.spec.mjs`; `client-api.spec.mjs` |
| A taken-over hub reaching machines over SSH | The hub runs no SSH: `distribute/ssh.spec.mjs` (the old `/machines/pair/ssh` route answers 404, `mixtape-hub add-machine` gone, nothing reaches ssh); installs over SSH run only from the owner's computer with `mixtaped machines add` |
| Poisoned content (skills, memory, hooks) | `poisoned.spec.mjs` (sanitised rendering, CSP stops a beacon, editor shows text; the content scanner's flag in Home's To review, on the skills and memory rows and each page, and on the check before sending); `paths.spec.mjs` (escaping hook flagged on the hub and never installed by mixtaped) |
| Secret leaks | `secrets.spec.mjs`: passkey private key, session cookie, CSRF token and used pairing code appear in no file of the world; each token only in its own 0600 machine file; hub state 0600/0700 |
| Bad client writes | `updates.spec.mjs`: every refusal leaves the machine's files byte-identical; `paths.spec.mjs` |
| Replay of an old release | `updates.spec.mjs`: update 1 after update 2 refused (no rollbacks); update 1 relabelled as 3 refused |
| Tampering in transit, at the hub's tree endpoint or at GitHub | `updates.spec.mjs`: force-pushed main ignored (the hub serves the pinned tree; with its tree endpoint down, the remote's pinned commit is used); with the tree endpoint down, pinned commit pruned from the remote refused and another commit stored under the pinned id refused. A hub serving a wrong or unsafe tree is covered by `crates/mixtape-client/tests/run.rs` (`a_tree_the_hub_changed_is_refused`, `a_hub_tree_with_an_escaping_symlink_is_refused`) and `crates/mixtape-web/src/distribute.rs` (`the_hub_refuses_what_no_update_pins_and_wrong_auth`, `the_hub_refuses_unverified_releases_unsafe_trees_and_excess_concurrency`) |
| Strict CSP, CSRF tokens, SameSite=Strict cookies | `headers.spec.mjs`; `sessions.spec.mjs` |
| Live parts of a page (filters, polled lists, parts loaded later) | `live-swap.spec.mjs`: a hostile skill description stays text after a live filter and its drawer; a swapped fragment's `<script>` and inline handler never run; a cross-origin `data-poll`, `data-live` or `data-load` asks the other origin nothing; Back reloads; without script the filters are plain GETs |
| Signed-in pages kept in the browser by the installable app | `headers.spec.mjs`: `/sw.js` carries the headers, registers at scope `/`, serves no response itself (`fromServiceWorker()` false) and leaves CacheStorage empty after browsing signed in |
| Sessions last 12 hours; passkey ceremonies 5 minutes; an unsigned Send 10 minutes | `expiry.spec.mjs`: a session survives a hub restart at 11 h 50 and writes, then is refused (403, pages signed out) after 12 h and stays refused after another restart; a sign-in and an added passkey finished after 5 minutes are refused with a clear message, a Send signed after 10 minutes is refused and stores nothing; each has a just-inside-the-window control that works |
| Install script checks the download | `install.spec.mjs`: a tampered mixtaped download is refused: non-zero exit, nothing installed, no pairing, no units, the binary never runs, and the same pairing code still works with the genuine build; a hub with only another architecture's build says so and spends nothing |
| One-time pairing codes, 15 minutes | `pairing.spec.mjs`: single use, wrong codes, wrong hub address doesn't spend a code, expiry (with a 14-minute control) |
| Per-machine tokens, removable | `client-api.spec.mjs` (missing/malformed/unknown/cross-kind tokens refused; unpaired machine loses access); `secrets.spec.mjs` (revoked CLI token) |
| Socket open to others | `socket.spec.mjs`: the hub exits for folders 0755, 0770, 0701, 0707 |
| Another process on the hub machine | `socket.spec.mjs`: with the default `serve_uid` (root), the owner's login sent straight to the socket by a process of the hub's user is refused on pages, `/install`, the API and sign-in, and so is the proxy; the hub logs the refused user id; the same bytes get in when `serve_uid` is that user (control) |
| Links in the store (debt register) | `paths.spec.mjs`: links out of the repo and to hidden files skipped and flagged; a link to a plain file inside the repo followed |
| Path traversal | `paths.spec.mjs`: 25 encoded and plain traversals across every parameterised route read nothing; saves to traversal paths write nothing |
| A compromised MCP package run on the hub | Rust: `crates/mixtape-gateway/src/sandbox.rs` tests (`only_narrow_unhidden_paths_are_read`: `~`, `/`, `~/.ssh`, credential and agent stores, `~/.bash_history`, the state folder, a parent of it or a link into it, sockets, `/run`, `/dev`, `/proc`, `/sys` are never shown; `a_home_behind_a_link_is_walled_off_the_same`; `only_a_bubblewrap_root_alone_can_change_is_used`), `tests/sandbox.rs` `a_home_behind_a_link_hides_the_keystore_the_same`, `tests/hub_run.rs` (`each_start_gets_its_own_work_folder`, `a_changed_command_starts_with_an_empty_home`); `hub-sandbox.spec.mjs`: a hub server reads none of the keystore, its identity, `hub.toml`, the repos or `~/.ssh`, sees only its own folder of the state, and still answers a tool call with its key; `hub-sandbox-refused.spec.mjs`: without bubblewrap none starts; Rust: `crates/mixtape-gateway/tests/sandbox.rs` (its `/tmp` and work folder are its own, the network works, a daemon dies with its server); `crates/mixtape-hub/tests/service_unit.rs`: the hub's systemd unit keeps its hardening and none of the settings that would stop bubblewrap (any mount-namespace setting makes bwrap look not root's) |

## How to get to it (owner's view)
- Send: any save, sent by background sync once the passkey was checked; while sync is
  paused, Settings → Updates → **Send update** (one passkey tap).
- Pair: Machines → **Pair** shows `curl … | sh -s -- <code>`; the journeys run
  `mixtaped pair <hub> <code>` with that code.
- CLI token: Settings → CLI tokens → name → **Create token**; revoke with the bin icon.
- Unpair: Machines → **Unpair** on a client row.
- Problems: the front page's **To Review**; hooks show **Script missing**.

## Journeys
- `e2e/journeys/security/gateway.spec.mjs` (MCP part 2; desktop only): a machine's gateway token reaches only the servers its `machines` list allows and only their `tools`, and each key goes only to its own server (with positive controls); an unsent edit to mcp.toml is never served (a repointed address gets no request, so no key; a new server isn't reachable); the use log holds no arguments or results, and no key is in any file, git history or page; no token, a made-up one or a mixtaped token is refused at the gateway, and a gateway token can't fetch updates.
- `e2e/journeys/security/mcp.spec.mjs` (MCP slice 1; desktop only, nothing depends on the width): a key typed into the MCP form reaches no file, commit or log; a key held by a server set up by hand stays in that one file after Send and a mixtaped run; a server written into mcp.toml outside Mixtape is shown on "Check before sending" before it can be signed, with a right-to-left override shown as `\u{202E}`; a server pushed while the check page is open is not sent, and waits for its own look.
- `e2e/journeys/security/hub-sandbox.spec.mjs` (desktop; screenshots at 1280 and 390, light and dark): a compromised hub-run MCP server, set up through the real hub with its key and sent in a signed update, tries to read the keystore identity, its own key's age file, `hub.toml`, the knowledge, skills and projects folders and `~/.ssh` and reads none; of the state folder it sees only `mcp-servers`; its tool call through the gateway still works and its key arrived; the check page flags it, by a red "!", with "Runs on the hub. Can use the network, read what Mixtape shows, and reach other services on this machine." (also the title of its "Hub" mark on the MCP page); a fake `bwrap` first on the hub's PATH is never run; the child's environment holds none of the hub's (its config path, `STATE_DIRECTORY`, a token) and a PATH of only folders it can see; the MCP page shows no warning.
- `e2e/journeys/security/hub-sandbox-refused.spec.mjs` (desktop; screenshots at 1280 and 390, light and dark): a hub whose PATH has no `bwrap` logs that hub-run servers won't start, never starts one (not even its folder), and the MCP page marks it with a red "!" titled "Not started: this hub can't isolate servers (install bubblewrap)"; also the short Outside Mixtape notes.
- `e2e/journeys/security/identity.spec.mjs`: no Tailscale login: every route is refused; a login that differs from an allowed one is refused; the socket is closed to other users.
- `e2e/journeys/security/stranger.spec.mjs`: a login not in allowed_logins is refused on every route; a browser can't forge the owner's login through the proxy.
- `e2e/journeys/security/sessions.spec.mjs`: cookies are HttpOnly, Secure, SameSite=Strict and host-only; every write is refused without a session, with a wrong CSRF token, or from another origin (15 routes × 8 attempts, plus a control); passkey ceremonies refuse another origin; a cross-site form in the owner's own browser can't write; the owner can find Sign out on every width; signing out ends the session: the old cookie replayed is refused.
- `e2e/journeys/security/live-swap.spec.mjs`: what the page's own live parts swap in never runs script or reaches another origin, and the filters work without script.
- `e2e/journeys/security/headers.spec.mjs`: every page, signed in and signed out, carries the headers and no inline script; pages render in the browser with no CSP violation; another site can't frame the hub.
- `e2e/journeys/security/paths.spec.mjs`: traversal in any route's path is refused and reads nothing; a save to a traversal path writes nothing; links to hidden files or out of the repo are not followed, and are flagged; a memory note that links to a hidden file is flagged like a skill; a hook whose run climbs out of its folder is flagged; a machine never installs the escaping hook or the linked-out skills.
- `e2e/journeys/security/poisoned.spec.mjs`: poisoned markdown renders inert; the editor shows the poison as text, not markup; the scanner flags script, injected instructions and secret-looking tokens (Home's To review, the row, the drawer or page expand, and no secret repeated); check before sending lists the flagged files and Send still works.
- `e2e/journeys/security/updates.spec.mjs`: the owner sends update 1 and a paired machine applies it; compromised hub: edited update bytes / key never enrolled / replay; the owner sends update 2 from an edit; compromised git host: force-pushed main, pinned commit gone, different commit under the pinned id; the owner sees each refusal on the Machines page.
- `e2e/journeys/security/enrolment.spec.mjs`: first run: the allowed login creates the first passkey; once a passkey exists, another device can't add one without a session; a signed-in owner adds a second passkey; its session's CSRF token is required; a setup link from the hub adds a passkey once.
- `e2e/journeys/security/enrolment-clock.spec.mjs`: the first-run window closes after 30 minutes; a setup link expires after 15 minutes; a fresh setup link still works after the window closed.
- `e2e/journeys/security/pairing.spec.mjs`: a pairing code works once; a wrong code gets nothing; a wrong hub address is refused without spending the code; a pairing code expires after 15 minutes.
- `e2e/journeys/security/send.spec.mjs`: closing the passkey prompt sends nothing; send needs the session, its CSRF token and the hub's origin; a stolen session without the passkey can't sign an update; the owner's passkey sends; its assertion can't be reused for another update.
- `e2e/journeys/security/secrets.spec.mjs`: full path (send, pair, run, CLI token); no secret is written where it shouldn't be; a CLI token revoked in Settings stops working.
- `e2e/journeys/security/client-api.spec.mjs`: missing, malformed and unknown tokens are refused on every API route; a token works only for its own API; pairing refuses a made-up code and a wrong hub address doesn't spend a real one; a machine the owner unpairs loses access at once.
- `e2e/journeys/security/socket.spec.mjs`: an open socket folder stops the hub from starting; a local process can't claim the owner's login on the socket.
- `e2e/journeys/security/expiry.spec.mjs`: a session survives a restart within 12 hours and is refused after; a sign-in finished after 5 minutes is refused, a fresh one works; a Send signed after 10 minutes is refused and stores nothing, Send again works; adding a passkey finished after 5 minutes is refused, a fresh attempt adds it.
- `e2e/journeys/security/install.spec.mjs`: a hub with a build for another architecture only says so, and spends nothing; the script refuses a tampered mixtaped download and leaves the machine and its code untouched.

## Evidence
- Screenshots per step in `target/verify/<run>/results/journeys-security-*/NN-*.png`: Send
  from Settings, the one-time pairing command, the CLI token shown once and revoked, the
  Machines page listing each machine's refusal reason, To Review listing skipped links
  and the escaping hook, the poisoned pages rendered inert, a stranger refused, the
  framed hub replaced by Chromium's error page.
- Side effects asserted: mixtaped's exit code and its "refused release N: …" line; a hash
  of every file in the machine's home before and after a refused run; the hub state
  folder and each repo's HEAD before and after 128 refused writes; files under the world
  root searched for each secret; file modes of the state folder and token files.
- Annotations: `mixtaped said` (substitution case), `mixtaped` (paths), `frame url`, and
  `bug` on expected failures.

## Paper only: green here doesn't mean covered

These protections are real, but no journey would fail if they were removed. Each line
says why, so a green run isn't read as proof of them.

- **Tailscale identity (`tailscale serve`)**: the test proxy stands in for Tailscale and
  always adds the identity, so removing Tailscale's own check fails nothing. The proxy
  runs as the same user as the test, so a connection from a different user id that is
  accepted (real tailscaled, as root) is never made; `crates/mixtape-web/tests/peer.rs`
  has the same limit.
- **SSH target check and the target after `--`**: there is no real SSH host to attack; the
  fake `ssh` runs whatever it is given.
- **`Secret<T>` (no Debug/Display/Serialize, zeroed on drop)**: a type-level rule; the
  secrets journey only sees what reaches a file or log, not values held in memory.
- **Atomic writes in mixtaped**: nothing injects a crash mid-write, so a non-atomic write
  would still pass every journey.
- **mixtaped's own tree-hash comparison**: git's object check refuses a tampered tree
  first, so removing mixtaped's comparison fails no journey.
- **Supply chain (cargo-deny, locked deps, pinned actions, signed binaries)**: outside
  what an end-to-end run can exercise.
- **Content scanner patterns**: the journeys check that flags show and never block; each
  pattern, and what must not be flagged, is covered by the table tests in
  `crates/mixtape-core/src/scan.rs` (and secrets by `crates/mixtape-core/tests/script_secrets.rs`),
  not end to end.

## Gaps
- mixtaped's own tree-hash comparison is not reached: an object stored under the pinned id
  is refused earlier by git's object hash check. Reaching it needs a SHA-1 collision.
- Install builds aren't signed yet (debt register): the checksum arrives in the script
  over the same connection as the binary, so the journey covers a swapped download, not a
  swapped script.
- Expiry is driven through sign-in, adding a passkey from Settings and Send; first-run and
  setup-link enrolment finish through the same ceremony timer but aren't expired
  separately.

## Gotchas
- mixtaped must run asynchronously: the proxy runs in the test's own event loop, so a
  synchronous mixtaped that talks to the hub deadlocks. These specs use `mixtaped(m, ...)`
  from `e2e/lib/security.mjs`.
- Before restarting a stopped hub, delete its stale socket, or the wait for the socket
  returns before the new hub listens.
- mixtaped writes nothing on a machine without a harness; `pairedMachine` creates
  `~/.claude` so a run has something to write.
- To make a pinned commit unreachable, amend it (rewrite history); a commit on top keeps
  it reachable and `git gc` won't prune it.
- A POST with a body that the login middleware refuses can come back as 502 from the test
  proxy (the hub answers before reading the body). Send such probes without a body.
- Playwright's `response.headers()` hides `set-cookie`; use `headerValue("set-cookie")`.
- `test.use` with worker options must be top-level, so the stranger world is its own file.
- One virtual authenticator can't enrol a second passkey for the same hub (WebAuthn's
  excludeCredentials); add a fresh authenticator, as the owner would use another device.
- The clock shim moves the wall clock and the monotonic clock. Run `mixtape-hub setup`
  through `hubCliWithClock` so the link is issued on the hub's clock.
- To expire a ceremony, hold the browser's finish request with `page.route` and move the
  hub's clock inside the handler (`lateFinish` in `expiry.spec.mjs`); `restartHubWithClock`
  resets the clock unless given `{ keepClock: true }`.
- The browser keeps an expired session's cookie (its Max-Age runs on the browser's real
  clock); the hub is what refuses it.
- `owner.goto("/settings#x")` while on `/settings` is a same-page jump with no reload, so
  the page shows stale content. Go to `/settings` instead.
- Creating a CLI token answers 200 with Settings showing it "(shown once)", not a redirect.
- Header values are trimmed by HTTP, so `"owner@github "` is the allowed login, not a
  near miss.
