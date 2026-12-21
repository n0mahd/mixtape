# Security

What Mixtape protects, how, and where its protection stops. Mixtape is self-hosted: you
run the hub, so some of its safety is yours to provide (see "What you provide"). Decisions
0108 (background sync), 0109 (this hardening), 0110 (cookie sync) and 0111 (Artifacts) in
`documents/decisions.md` say why.

## Your keys and tokens

- **MCP keys live only in the hub's keystore.** Each key is its own [age](https://age-encryption.org)
  file, encrypted to the hub's hybrid post-quantum `ML-KEM-768 + X25519` identity
  (`keystore/identity.txt`, mode 0600, in a 0700 folder; legacy X25519 files decrypt
  transparently and upgrade crash-safely). In memory, secrets live in `[]byte` buffers
  (never immutable Go `string` values), are masked in formatting/JSON, and are wiped with
  `defer clear(buf)` + `runtime.KeepAlive`. Exposure sites stay tightly audited across
  `internal/keystore/`, `internal/gateway/`, `internal/store/bring_key.go`,
  `internal/hub/`, `internal/hubapi/`, and `internal/cookies/`.
- **Backups are encrypted.** `mixtape-hub keystore export <file>` writes one age file, to a
  passphrase (scrypt) or to an age recipient you hold elsewhere. Restoring needs that.
- **No key goes in git.** One detector (`internal/core/secret/`) checks every value
  and every file Mixtape is asked to commit: `mcp.toml`, hooks and their scripts, skills
  and their files, instruction files, memory notes and subagents, whether they come from
  the hub's pages, the `mxtp` CLI, the built-in MCP server or a machine's proposal. A
  line that looks like a key is refused, named by its line number, never repeated. It knows
  the shapes of the common providers' keys (GitHub, GitLab, Slack, AWS, Google, OpenAI,
  Anthropic, Stripe, Hugging Face, npm, Tailscale, SendGrid, Groq, xAI, Replicate, PyPI,
  DigitalOcean, Linear, Notion, Supabase, Shopify and age identities) as well as
  key-named assignments, bearer headers, passwords in URLs and private key blocks.
  It errs toward "secret"; a false alarm costs a rename.
- **Machines hold no keys.** A paired machine has only revocable tokens of its own: its
  client token and its gateway token (`atg_…`), each revocable on the Machines page. Its
  agents reach MCP servers through the hub's gateway, which adds the key on the hub.
- **CLI tokens stay out of your shell history.** `mxtp login <hub>` asks for the token
  without echoing it (or reads it from stdin). `mxtp auth <hub> <token>` still works
  but is deprecated: the token lands in history and the process list.

## Signing in and what your passkey signs

- **Passkeys only.** Signing in, adding or removing a passkey and making a CLI token
  each need a passkey tap with the user present and verified (WebAuthn UP and UV). Sessions last 24 hours; their ids are stored hashed. Any real passkey tap — signing in, confirming a sensitive action, sending a signed update, or enabling/resuming background sync — unlocks sensitive actions across your browser and Mixtape Desktop for a configurable verification window (**Settings → Passkeys**: `Always ask`, `1 hour`, `8 hours`, `24 hours` default, or `7 days`). Shortening the window or clicking **Lock now** clears or clamps verification immediately (invalidating pending grants and desktop confirm hand-offs), while lengthening requires passkey confirmation and signing a new Mixtape Desktop session into the hub always requires a fresh browser tap.
- **What machines trust is signed.** A machine applies an update only if your passkey
  signed it, or background sync's key signed it under a delegation your passkey signed
  (decision 0108). That key can carry content and config, but never a new list of your
  passkeys or a new `mxtp` build: those always wait for your own tap. **Pause sync**
  in Settings ends the delegation at once, and machines refuse updates it signed after.
- **A cloned passkey is refused.** A passkey's signature counter must go up between taps
  (or stay 0, as synced passkeys send); one that goes backwards is what a cloned
  authenticator shows, and the hub won't turn background sync on with it.

## The hub on the network

- **Only you reach it.** The hub listens on a Unix socket readable by its own user, behind
  `tailscale serve`. It believes the `Tailscale-User-Login` header only on a connection
  the kernel says comes from tailscaled (`SO_PEERCRED`), and only for your login.
- **TLS** to outside services uses Go's standard `crypto/tls` with post-quantum key
  exchange (`X25519MLKEM768`).
- **The pages are locked down**: a strict Content Security Policy (no inline script or
  style), `Strict-Transport-Security`, `Cross-Origin-Resource-Policy` and
  `Cross-Origin-Opener-Policy: same-origin`, no framing, `no-store` caching for pages,
  and a CSRF token on every change. Compression never puts a secret beside text another
  site could make the page reflect (BREACH): the CSRF token is masked afresh in every
  answer, only same-origin requests get compressed answers, and secrets' pages are never
  compressed.
- **Memory stays bounded**: waiting passkey ceremonies and taps are capped, and a new CLI
  token waits in memory at most five minutes to be shown.
- **Static safety gates** enforced across the Go workspace (`scripts/check-go.sh`:
  `golangci-lint` with `gosec`/`depguard`/`exhaustive`/`gochecksumtype`, `nilaway`, and
  `go test -race`).

## MCP servers the hub runs

- **Walled off.** A `kind = "hub"` server runs in a bubblewrap sandbox: its own user, PID
  and IPC namespaces, no capabilities, `bwrap` started from a cleared environment (`HOME`,
  `PATH` and plain env vars passed via `--setenv`, loader overrides such as `LD_PRELOAD`
  refused, and only its own `{secret:…}` values inherited so they stay off the command
  line), and no sight of the hub's home, state, keystore, config or repos. Set
  `network = false` in `mcp.toml` to cut off network access completely (`--share-net`
  dropped) for local-only servers. Without a working bubblewrap no hub server runs.
- **Remote servers** reached by hostname must resolve only to public internet addresses:
  the gateway's `Outward` resolver refuses loopback, RFC1918/ULA, link-local/metadata and
  Tailscale CGNAT targets (blocking SSRF and DNS rebinding; explicit IPs written directly
  in `mcp.toml` are not DNS-resolved, and `http://` is permitted only for literal
  `127.0.0.1` / `[::1]`). Redirects are disabled so headers are never forwarded elsewhere.
- **Tool allowlists**: a server can be limited to the tools you list, and the gateway
  logs which machine called which tool and whether it was allowed, never the arguments.

## What an agent can change

Agents on your machines can use the built-in `mixtape` MCP server (`/gateway/mixtape`) with
their machine's gateway token. With background sync on, what they write reaches every
machine without you looking, so the server holds them to less than you:

- **No hooks.** A hook is a script every machine runs, so the MCP server has no
  `upsert_hook`; only you add hooks, on the Hooks page or with `mxtp hooks`.
- **No executable files.** Files an agent writes into a skill are never executable, even
  where the file it replaces was.
- **Nothing the scanner flags.** Skills, instruction files and memory notes an agent writes
  are refused when the content scanner flags them: instructions that override yours or
  hide things from you, sending keys or SSH files out, download-and-run, hidden
  characters or script markup. Skills it adds from GitHub must be strictly clean.
- **What remains.** An agent can still change the text your agents read: a carefully
  worded instruction the scanner doesn't recognise, or a skill whose plain-text script a
  later agent runs because the skill says to. Every change is a git commit with
  `Mixtape-Change: mcp` and the machine's name, listed in Settings → Updates and undoable.
  If that trade-off is wrong for you, pause background sync: agent writes then wait for
  your tap.

## Cookie sync (off by default)

Cookie sync (decision 0110) carries signed-in sessions from a workstation's browser (a
source) to agent machines' Chromium (a sink). It is the most sensitive thing Mixtape holds.

- **Two keys.** A machine captures or injects only when the owner gave it a role on the hub
  *and* its own `client.toml` agrees (`mxtp cookies enable`). Turning cookie sync on,
  switching to **Blocklist** mode, and **Revoke all** need a fresh passkey tap; turning it
  off, switching to Allowlist, and revoking one site never do, and a CLI token can only
  take away.
- **Never synced:** the hub's own host and its session cookie `__Host-mixtape`, whatever the
  policy says, enforced by both the hub and the client locally. A source drops a refused
  cookie before anything is sent.
- **Where values live.** Each kept site's cookies are one age file in
  `<state>/cookies/vault/`, encrypted to the keystore's identity and named by a hash. No
  value goes in git, a page, a drawer, the CLI's JSON, a log or `keystore export`. The sync
  answer (`/api/cookies/sync`) is never compressed (BREACH) or cached, and a sink injects
  only over DevTools on `127.0.0.1` after verifying the listening socket is owned by the
  same OS user.
- **What it costs.** Whoever takes over the hub holds live sessions for every kept site.
  Revoke removes a cookie from Mixtape and from your agent machines' browsers, but the
  session stays valid at the site until you sign out there; do that after a suspected
  compromise. Request and TLS buffers hold values briefly without zeroing; only Mixtape's
  own `[]byte` buffers are wiped.

## Artifacts (off by default)

Artifacts (decision 0111) are static pages an agent or you publish to the hub. A page is
treated as hostile:

- **No hub powers.** The hub's preview (`/a/…`) serves it with
  `Content-Security-Policy: sandbox` *without* `allow-same-origin`, so its script runs in an
  opaque origin: it can't read the hub's cookies or storage or call the hub as you. A
  fetch-metadata gate refuses subresource loads without a short-lived HMAC preview grant
  (`/a/~<grant>/<site>/…`, blocking `<script src="/a/…">` from hub pages) and refuses
  external web origins. Hub and share answers force `Cache-Control: private, no-store` and
  forbid off-site redirects.
- **A separate public listener** (`artifact_bind`) holds none of the hub's routes (404 on
  every one) and never reads or sets a cookie. Wildcard domains serve public artifacts only,
  never shared ones, and `--v<n>` URLs serve only versions promoted live while public (never
  unpromoted agent previews or rolled-back versions). Custom-domain HTTPS probes go through
  the gateway's `Outward` SSRF resolver.
- **Share links** keep only a hash of their token. A password is stored as
  PBKDF2-HMAC-SHA256 with 600,000 rounds, five tries per link per 15 minutes, and unlocks a
  signed 12-hour path grant (`/s/<token>/~<grant>/`) instead of a cookie.
- **Agents publish to preview.** An agent's publish to a public or shared artifact never
  goes live; you promote it. On paired machines `mxtp artifacts` defaults to the machine
  token (owner actions require `--as-owner` from a terminal). Agents can't change who sees
  an artifact, share links, domains or the Artifacts switch, overwrite trashed slugs, or
  delete anything.
- **No secrets.** Every uploaded file up to 25 MiB is scanned for key-shaped lines and
  refuses the whole publish on match.
- **Never code.** Artifacts stay outside git and signed updates; machines' read-only mirror
  is never executable.

## Mixtape Desktop local-first browsing

Paired Mixtape Desktop opens read-only synced pages directly from local files inside the
disposable `mixtape-desktop-ui` WebView child (`desktop/internal/localui/`) without
weakening the Hub or machine-token boundaries:

- **Dual loopback listeners with 256-bit capability paths:** `localui` binds two separate
  ephemeral listeners on `127.0.0.1:0` — `LocalOrigin` for read-only Mixtape pages and
  `ArtifactOrigin` for mirrored artifact previews — each behind its own random 256-bit
  `/<64-hex>` capability base. Both listeners enforce exact `Host` header validation
  (`421 Misdirected Request`), allow `GET`/`HEAD` only (`405 Method Not Allowed`), and never
  read or set cookies.
- **Zero token exposure & read-only disk access:** `localui` parses `client.toml` with a
  byte-only allowlisted parser that skips `token` without ever copying it into a Go
  `string`, never reads `cli.toml` or gateway token files, and opens mirrored artifacts via
  `store.OpenArtifactMirrorReadOnly` so live `mxtp` sync staging directories are untouched.
- **Write-once origin registration & dual-nonce IPC isolation:** `mixtape-desktop-ui`
  registers its ephemeral `LocalOrigin` with the resident `mixtape-desktop` daemon once via
  write-once `register_local_origin` IPC. Hub and LocalUI scripts use separate 256-bit
  nonces (`BridgeNonce` vs `LocalBridgeNonce`): passkey ceremonies and Hub-only actions stay
  locked to `HubOrigin`, `LocalOrigin` receives only its scoped read-only/local bridge, and
  `ArtifactOrigin` receives zero Desktop IPC capabilities.
- **Sandboxed local artifact previews & `RESPONSE`-stage walls:** `ArtifactOrigin` serves
  mirrored artifacts with `Content-Security-Policy: sandbox` (without `allow-same-origin`).
  Both Linux (WebKitGTK) and macOS (`WKWebView`) enforce `RESPONSE`-stage main-frame
  navigation walls so `ArtifactOrigin` URLs can render only inside subframes and can never
  become the top-level document.

## What you provide

- **The hub machine.** Whoever controls the hub's user controls Mixtape: they can read
  `keystore/identity.txt` (every MCP key, and with cookie sync on every kept session) and
  `delegation.json` (background sync's key, which signs updates your machines accept). Run the hub as its own OS user, on a machine
  with full-disk encryption, and keep its state folder (0700) off shared disks and
  unencrypted backups.
- **Servers you let run.** A hub-run server with network access has its own key in its
  environment and can send it anywhere; the sandbox stops it reading anything else. Give
  each server its own key with the least access its provider allows.
- **CLI tokens on machines you trust.** A CLI token can change everything a page can
  (hooks included) except passkeys and turning sync back on. An agent with a shell on a
  machine where `mxtp login` saved a token can use it. Keep tokens only on your own
  workstations and revoke ones you no longer use in Settings → CLI tokens.
- **Your passkeys.** Enrol at least two, and remove a lost one in Settings at once.
