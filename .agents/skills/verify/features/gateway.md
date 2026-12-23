# MCP gateway and keystore

Agents reach MCP servers that need a key through the hub: they send their machine's
gateway token, the hub adds the key from its keystore and forwards (remote servers) or
bridges to a stdio command it runs itself (hub servers). Servers come only from the latest
signed update's `mcp.toml`.

## Routes
- `ANY /gateway/{server}` (POST for JSON-RPC messages, GET/DELETE passed through for remote servers)
- `ANY /gateway/mixtape` (built-in Core Mixtape MCP server)
- `ANY /gateway/all` (unified lazy meta-endpoint)
- `ANY /mcp` (multiplexed: Streamable HTTP OAuth 2.1 Remote MCP when Bearer/JSON/SSE, Hub MCP UI for browser HTML GET)
- `POST /api/gateway/token`
- `POST /machines/{id}/gateway/revoke`
- `GET /api/admin/mcp/secrets`
- `PUT /api/admin/mcp/secrets/{name}`
- `DELETE /api/admin/mcp/secrets/{name}`
- `GET /mcp/bring-in/key`
- `POST /mcp/bring-in/key`
- `POST /mcp/keys`
- `POST /mcp/keys/{name}/remove`
- `GET /api/admin/mcp/activity`
- `GET /mcp/activity`
- `GET /mcp/approve/{id}`
- `POST /mcp/approve/{id}`
- `GET /mcp/connect/{id}`
- `POST /mcp/connect/{id}`
- `GET /mcp/{name}/oauth/callback`
- `POST /mcp/{name}/oauth/start`
- `GET /mcp/{name}/tools`
- `POST /mcp/{name}/probe`
- `POST /mcp/{name}/try`
- `GET /.well-known/oauth-protected-resource`
- `GET /.well-known/oauth-protected-resource/mcp`
- `GET /.well-known/oauth-authorization-server`
- `POST /oauth/register`
- `GET /oauth/authorize`
- `POST /oauth/authorize`
- `POST /oauth/token`
- `POST /settings/connected-apps/{id}/revoke`

## Sub-features
- **Tokens**: mxtp asks `POST /api/gateway/token` with its client token and gets an
  `atg_…` token (rotated on each call, stored as a hash), when pairing and whenever the
  token files are missing. A revoked client gets 403 until it is paired again. Unpairing or
  removing the machine drops its token.
- **Self-healing**: each `GET /api/release` answer says what the hub holds for the
  client's token (`X-Mixtape-Gateway`: `sha256:<hex>`, `revoked` or `none`); mxtp
  fetches a fresh token when the hash of its own doesn't match or the hub has none, and on
  `revoked` fetches nothing and reports it (Machines shows the problem).
- **Methods**: POST is checked in full and forwarded as read; GET and DELETE pass only without a body; anything else gets 405. With a `tools` list only the handshake, discovery, ping, notifications and allowed tools pass (others get -32601).
- **Scope and allowlist**: `machines` limits who may use a server (403), `tools` filters
  `tools/list` and refuses `tools/call` with JSON-RPC -32602; `Mcp-Method`/`Mcp-Name`
  headers must agree with the body.
- **Keys**: `Authorization: Bearer <key>` or a named header; never in a response, the log,
  a page or a file other than the keystore's age files. Redirects are not followed.
- **Hub servers**: started only from the signed update, walled off in bubblewrap (own
  folder under `<state>/mcp-servers/`, nothing else of the hub's files), restarted with
  backoff and when their key is set, replaced or removed on the MCP page, stopped with
  everything they started when the update drops them; a missing key keeps one waiting. A
  hub without a working bubblewrap starts none, and the MCP page marks each "Not started".
- **Use log**: Settings (`#gateway-log`) shows a compact Gateway use summary linking to `/mcp/activity` (which lists the newest activity entries in 25-row pages with **Show more**, a pending-approval badge, **Clear filters**, an **Auto-refresh** switch, and filters for `q` text / exact `call_…`, `server`, `machine`, and `verdict`; duration is displayed as a column).
- **Revoke**: Machines, per client, `.gateway-row` **Revoke** behind passkey confirmation.
- **Secrets on the MCP page**: Secrets section, Add secret (name + write-only field) and per key Set/Replace and Remove, each behind passkey confirmation (`set_key`, `drop_key:<name>`). The answer is a redirect; the page never holds a key, not even as a value attribute.
- **Import (with its key)**: Outside Mixtape, keyed hub-local servers get **Import** (`aria-label="Import <name> with its key"`) via `/mcp/bring-in/key`; the confirmation page names each step and passkey confirmation (`bring_in_key`) moves the secret into the hub keystore and adds the server to `mcp.toml` after checking the agent file's exact SHA-256. Pi, Antigravity, and Codex remove the old entry and keep a redacted backup; read-only agent configs (Claude Code `~/.claude.json`, OpenCode, Cursor, etc.) stay untouched with manual cleanup guidance.
- **Built-in Mixtape MCP server (`/gateway/mixtape` and `/mcp`)**: Streamable HTTP JSON-RPC endpoint authenticated by each machine's `atg_…` gateway token (on `/gateway/mixtape`) or an OAuth 2.1 access token (on `/mcp`), reserving the server name `"mixtape"`. Exposes **46 total tools (28 read-only, 18 write)** defined in `internal/hubapi/core_mcp_schema.go` and `internal/hubapi/core_mcp_board.go` (verified by `TestCoreMCPAll46ToolsRegisteredAndScoped`):
  - **30 always-on base tools**: read tools (`mixtape_status`, `list_skills`, `read_skill`, `list_hooks`, `read_hook`, `list_instructions`, `read_instruction`, `list_memory`, `read_memory`, `list_mcp_servers`, `list_machines`, `list_review_items`, `list_proposals`, `list_agent_workspaces`, `read_agent_workspace`, `list_discovered_agents`, `preview_agent_migration`, `list_routines`, `read_routine`) and write/propose tools (`upsert_skill`, `delete_skill`, `set_skill_placement`, `upsert_instruction`, `upsert_memory`, `set_skill_agents`, `add_skill_from_github`, `bring_in`, `propose_hook`, `propose_edit`, `request_secret_link`).
  - **5 always-on Live Work Board tools**: `board_status`, `board_read_context`, `board_actions` (read-only), `board_reply`, `board_workflow_action` (write).
  - **4 Subagents tools** (exposed only while Subagents is enabled): `list_subagents`, `read_subagent`, `upsert_subagent`, `delete_subagent`.
  - **7 Artifacts tools** (exposed only while Artifacts is enabled): `list_artifacts`, `read_artifact`, `read_artifact_file`, `publish_artifact`, `promote_artifact`, `list_artifact_comments`, `reply_artifact_comment`.
  - `mixtape:read` OAuth tokens fail closed and hide all 18 write tools. Also serves enriched Chat Context (`internal/hubapi/core_mcp.go`): bounded `initialize` `instructions` (`<= 12 KiB`), `prompts/list` & `prompts/get`, and `resources/list` & `resources/read` (`mixtape://...`). Inputs are validated (secrets refused; for an agent, text the content scanner flags refused and no file written executable; hooks go through staged `propose_hook` / `bring_in` proposals for owner passkey review, decision 0109), committed atomically via `internal/hubapi/change.go` with `Mixtape-Change: mcp`, logged without arguments/results, and never sign or store a release without a passkey tap. In per-server mode, `mxtp` auto-wires `"mixtape"` into Claude Code, OpenCode, Pi (native HTTP + token file), and Claude Desktop (`mxtp mcp-stdio` in `claude_desktop_config.json`, tracked in `claude-desktop-mcp.json`).
- **MCP 2026-07-28 `server/discover` & audit `DurationMs` (#247)**: `server/discover` probes return JSON-RPC `-32601` (`"Use initialize."`) without logging `Denied` audit noise across `/gateway/mixtape`, `/mcp`, `/gateway/all`, and `/gateway/{server}`, while denied/auth-failed/unknown-method calls record non-nil `DurationMs` and `HTTPStatus`.
- **Cookie-blind browser MCP (`mxtp cookies browser-mcp`, T-147b)**: separate client-side 8-tool MCP server (`internal/cookies/browser_mcp.go`) for allowlisted headless/synced browser automation without exposing cookies or JS execution (see `cookies.md`).
- **Optional Remote MCP over OAuth 2.1 + PKCE (`S256`) (`internal/hubapi/mcp_oauth.go`)**: lets cloud/desktop chat apps (ChatGPT Desktop Work, Claude Desktop Enterprise) connect privately to `<hub>/mcp` over Cloudflare Tunnel or Mixtape Relay, gated by owner passkey consent (`GET`/`POST` `/oauth/authorize` with `FormActionOrigin` CSP and mandatory PKCE `S256`). Serves public RFC 9728 / RFC 8414 discovery (`GET` `/.well-known/oauth-protected-resource`, `GET` `/.well-known/oauth-protected-resource/mcp`, `GET` `/.well-known/oauth-authorization-server`), RFC 7591 dynamic client registration (`POST` `/oauth/register`), rotating token exchange (`POST` `/oauth/token`; only SHA-256 digests stored in `0600` `oauth-tokens.json`, refresh-token replay revokes the whole grant family), and 1-click revocation in **Settings → Connected apps** (`POST` `/settings/connected-apps/{id}/revoke`).
- **Unified lazy meta-endpoint (`/gateway/all`) & stdio bridges (`mxtp mcp-proxy`, `mxtp mcp-stdio`)**: reserves `"all"` alongside `"mixtape"`, exposing `search`, `describe`, `call` (single or concurrent batch up to 10), and `resume` across every gateway server permitted to the calling machine (decision 0114). Setting `gateway_mode = "unified"` in `mcp.toml` (decision 0120) wires `"mixtape"` + `"mixtape-gateway"` into Claude Code, OpenCode, Pi (native HTTP + token file), Claude Desktop (`mxtp mcp-stdio` / `mxtp mcp-stdio --server all`), and non-token-file harnesses including Codex, Antigravity, and T3 Code (via stdio `mxtp mcp-proxy mixtape` / `all`). In per-server mode, Claude Desktop bridges individual servers via `mxtp mcp-stdio --server <name>`.
- **Passkey-backed human tool approvals (`/mcp/approve/{id}`)**: `approve_tools` globs and `approve_destructive = true` pause matching calls in memory (15-min TTL, single-use, machine-bound `apr_…`), returning the approval URL; after the owner approves in the hub UI, the agent resumes once via the `resume` meta-tool on `/gateway/all`.
- **Hub-managed OAuth2 & browser connect links (`/mcp/{name}/oauth/*`, `/mcp/connect/{id}`)**: remote servers with `auth = "oauth2"` run RFC 9728/8414 discovery, RFC 7591 dynamic client registration, PKCE S256, keystore token storage, and automatic refresh. `/gateway/*`, Remote MCP `/mcp` responses (`MarkNoCompress`), `/api/gateway/token`, `/mcp/connect/{id}`, `/mcp/approve/{id}`, `/mcp/{name}/oauth/*`, and `/oauth/*` are excluded from HTTP compression (`internal/webauth/compress.go`).
- **Tools Explorer, probes & Try tool (`/mcp/{name}/tools`, `/probe`, `/try`)**: passive `tools/list` cache plus explicit `initialize` + `tools/list` reachability/credential probes, effect badges (`Reads only`, `Makes changes`, `Can delete`), and an owner-only Try tool form.
- **Response secret-masking & Activity log (`/mcp/activity`, `/api/admin/mcp/activity`)**: `MaskSet` scrubs raw, base64, and URL-encoded keystore/OAuth secrets from upstream headers, JSON-RPC answers/errors, and bodies up to 1 MiB; every call records a `call_…` reference, verdict, duration, and status, filterable in the UI and via `mxtp mcp activity`.
- **CLI**: `mxtp hub keystore list|set|remove|export|restore`, `mxtp mcp secrets list|set|remove`, `mxtp mcp-proxy [server|all]`, `mxtp mcp-stdio [--server <name>]`, `mxtp mcp activity`.

## How to get to it (user POV)
- Left side banner → **MCP** (Shared hub endpoint `/gateway/all` banner, `#approvals` Pending tool approvals, gateway servers, Secrets, **Tools & Try**, **Activity log**).
- Left side banner → **Machines** → a paired client's `.gateway-row` (**Revoke**).
- Left side banner → **Settings** → **Gateway use** (`#gateway-log`) and **Connected apps** (`#connected-apps`).
- Terminal: `mxtp hub keystore list`, `mxtp mcp activity`, `mxtp mcp-proxy all`, `mxtp mcp-stdio [--server <name>]`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`control-mixtape launch --run-id gw-check`) and `control-mixtape doctor --run-id gw-check` passed.

- **Inspect MCP page and Activity log.** Run `control-mixtape browser --run-id gw-check goto /mcp`, `control-mixtape browser --run-id gw-check screenshot --path gateway/mcp.png --viewport desktop`, then `control-mixtape browser --run-id gw-check goto /mcp/activity` and `control-mixtape browser --run-id gw-check snapshot --aria --path gateway/activity.aria.txt`. Both render `200` with zero console errors.
- **Check keystore via CLI.** Run `control-mixtape hub-cli --run-id gw-check -- keystore list`. Exits `0` without printing any secret value.
- **Pair a machine and verify gateway token issuance.** Run `control-mixtape pair --run-id gw-check laptop` and `control-mixtape mxtp --run-id gw-check laptop -- status`. Machine applies the signed update and reports `Last applied update: 1`.

## Journeys
- `e2e/journeys/distribute/gateway.spec.mjs`: a key set with the CLI, a remote server sent in an update, an agent calling it with its gateway token, the use log in Settings and revoking with a tap, at 1280, 390 and 320 wide · mxtp replaces a token the hub no longer holds on its next run, and after a revoke fetches none and reports it.
- `e2e/journeys/security/gateway.spec.mjs`: machine/tool scoping, signed-only enforcement, secret/argument non-leakage, token isolation, and `/mcp/activity` Clear filters + Auto-refresh switch.
- `e2e/journeys/security/hub-sandbox.spec.mjs` and `hub-sandbox-refused.spec.mjs`: a real hub-run server walled off, and a hub that can't wall one off.
- Go suites: `internal/gateway/` (`gateway_test.go`, `meta_test.go`, `oauth_test.go`, `sandbox_test.go`, `stdio_test.go`, `mask_test.go`), `internal/hubapi/` (`core_mcp_test.go`, `oauth_gateway_test.go`, `board_mcp_test.go`, `routines_test.go`), `internal/web/mcp_handlers_test.go`, `internal/hub/keystore_cmd_test.go`, and `internal/keystore/` (`keystore_test.go`, `vault_test.go`).

## Evidence
Screenshots of Machines with a gateway line and the revoke tap, and of Settings' use log.

## Gaps
- Browser E2E journeys for `/mcp/approve/{id}` passkey approval resume, `/mcp/{name}/tools` Try tool, OAuth2 `/mcp/connect/{id}`, and Remote MCP OAuth 2.1 `/oauth/authorize` + Settings → Connected apps currently rely on Go integration tests (`internal/gateway/gateway_test.go`, `internal/hubapi/core_mcp_test.go`, `internal/hubapi/oauth_gateway_test.go`, and `internal/web/mcp_handlers_test.go`) rather than Playwright specs.
- `/mcp/activity` does not yet populate `<select>` dropdown options for `Servers` and `Machines` in `handleMCPActivityPage` (query-string filtering `?server=`/`?machine=` works).

## Gotchas
- The gateway serves nothing until an update is signed after `mcp.toml` gains a hub or
  remote entry.
- A hub-run server sees no file the journey writes in the world (the world is inside the
  hub's home or config folder), so a stand-in server lives in `e2e/lib/` and is given
  relative paths to probe; an absolute path into the knowledge repo in its args or env
  makes the hub refuse to run it. It can write only in `<state>/mcp-servers/<name>/`, so
  markers go there.
- The journeys and Go sandbox tests need bubblewrap at `/usr/bin/bwrap` or `/bin/bwrap`,
  owned by root, with unprivileged user namespaces allowed (CI turns off Ubuntu's AppArmor
  restriction). The hub never takes `bwrap` from its PATH; a journey that needs a hub with
  none sets `MIXTAPE_HUB_BWRAP` to a path where there is none.
- A server's work folder is `work-<id>`, new each start; match it by prefix.
