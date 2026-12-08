# MCP gateway and keystore

Agents reach MCP servers that need a key through the hub: they send their machine's
gateway token, the hub adds the key from its keystore and forwards (remote servers) or
bridges to a stdio command it runs itself (hub servers). Servers come only from the latest
signed update's `mcp.toml`.

## Routes
- /gateway/{server}, routed for any method: POST for messages, GET and DELETE passed through for remote servers, `/gateway/mixtape` for the built-in Core Mixtape MCP server, and `/gateway/all` for the unified lazy meta-endpoint (the map test reads only get/post routes)
- `POST /api/gateway/token`
- `POST /machines/{id}/gateway/revoke`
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

## Sub-features
- **Tokens**: mixtaped asks `POST /api/gateway/token` with its client token and gets an
  `atg_…` token (rotated on each call, stored as a hash), when pairing and whenever the
  token files are missing. A revoked client gets 403 until it is paired again. Unpairing or
  removing the machine drops its token.
- **Self-healing**: each `GET /api/release` answer says what the hub holds for the
  client's token (`X-Mixtape-Gateway`: `sha256:<hex>`, `revoked` or `none`); mixtaped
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
- **Use log**: Settings → MCP gateway use, the newest 50 of the last 500 uses (machine,
  server, tool, verdict).
- **Revoke**: Machines, per client, "Revoke gateway", behind a fresh passkey tap.
- **Secrets on the MCP page**: Secrets section, Add secret (name + write-only field) and per key Set/Replace and Remove, each behind a fresh passkey tap (`set_key`, `drop_key:<name>`). The answer is a redirect; the page never holds a key, not even as a value attribute.
- **Import (with its key)**: Outside Mixtape, a server whose Pi, Antigravity or Codex config holds one key gets "Import (with its key)"; the confirmation page names each step (store the key, add to mcp.toml, remove the entry from the agent's file, keep a copy without the key) and a fresh tap (`bring_in_key`) does them. The agent's file must hold the bytes the page was made from, checked before anything moves and again before it is rewritten. Claude Code's `~/.claude.json` is never edited.
- **Built-in Mixtape MCP server (`/gateway/mixtape`)**: Streamable HTTP JSON-RPC endpoint authenticated strictly by each machine's `atg_…` gateway token, reserving the server name `"mixtape"`. Exposes read tools (`mixtape_status`, `list_skills`, `read_skill`, `list_hooks`, `read_hook`, `list_instructions`, `read_instruction`, `list_memory`, `read_memory`, `list_mcp_servers`, `list_machines`, `list_review_items`), write/propose tools (`upsert_skill`, `delete_skill`, `set_skill_placement`, `upsert_instruction`, `upsert_memory`, `set_skill_agents`, `add_skill_from_github`, `bring_in`), and `request_secret_link` (creates a 30-minute single-use `/mcp/connect/{id}` URL so agents never ask users to paste secrets into chat). Inputs are validated (secrets refused; for an agent, text the content scanner flags refused and no file written executable; no `upsert_hook`: hooks are the owner's, decision 0109), committed atomically via `mixtape-web::change` with `Mixtape-Change: mcp`, logged without arguments/results, and never sign or store a release without a passkey tap. `mixtaped` auto-wires `"mixtape"` into Claude Code, OpenCode, and Pi when a paired machine has a gateway token.
- **Unified lazy meta-endpoint (`/gateway/all`) & stdio proxy (`mxtp mcp-proxy`)**: reserves `"all"` alongside `"mixtape"`, exposing `search`, `describe`, `call`, and `resume` across every gateway server permitted to the calling machine (decision 0114). Setting `gateway_mode = "unified"` in `mcp.toml` (decision 0120) wires only `"mixtape"` + `"mixtape-gateway"` into Claude Code, OpenCode, Pi (native HTTP + token file) and Codex / Antigravity (via stdio `mxtp mcp-proxy`).
- **Passkey-backed human tool approvals (`/mcp/approve/{id}`)**: `approve_tools` globs and `approve_destructive = true` pause matching calls in memory (15-min TTL, single-use, machine-bound `apr_…`), returning the approval URL; after the owner approves in the hub UI, the agent resumes once via `resume` or `_mixtape_approval_id`.
- **Hub-managed OAuth2 & browser connect links (`/mcp/{name}/oauth/*`, `/mcp/connect/{id}`)**: remote servers with `auth = "oauth2"` run RFC 9728/8414 discovery, RFC 7591 dynamic client registration, PKCE S256, keystore token storage, and automatic refresh. `/mcp/connect/{id}` and `/mcp/approve/{id}` are excluded from HTTP compression.
- **Tools Explorer, probes & Try tool (`/mcp/{name}/tools`, `/probe`, `/try`)**: passive `tools/list` cache plus explicit `initialize` + `tools/list` reachability/credential probes, effect badges (`Reads only`, `Makes changes`, `Can delete`), and an owner-only Try tool form.
- **Response secret-masking & Activity log (`/mcp/activity`, `/api/admin/mcp/activity`)**: `MaskSet` scrubs raw, base64, and URL-encoded keystore/OAuth secrets from upstream headers, JSON-RPC answers/errors, and bodies up to 1 MiB; every call records a `call_…` reference, verdict, duration, and status, filterable in the UI and via `mxtp mcp activity`.
- **CLI**: `mxtp hub keystore list|set|remove|export|restore`, `mxtp mcp-proxy [server|all]`, `mxtp mcp activity`.

## How to get to it (user POV)
- Left side banner → **MCP** (gateway servers, secrets, **Tools** explorer, **Activity** log).
- Left side banner → **Machines** → a paired client's **Gateway** line (**Revoke gateway**).
- Terminal: `mxtp hub keystore list`, `mxtp mcp activity`, `mxtp mcp-proxy all`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`control-mixtape launch --run-id gw-check`) and `control-mixtape doctor --run-id gw-check` passed.

- **Inspect MCP page and Activity log.** Run `control-mixtape browser --run-id gw-check goto /mcp`, `control-mixtape browser --run-id gw-check screenshot --path gateway/mcp.png --viewport desktop`, then `control-mixtape browser --run-id gw-check goto /mcp/activity` and `control-mixtape browser --run-id gw-check snapshot --aria --path gateway/activity.aria.txt`. Both render `200` with zero console errors.
- **Check keystore via CLI.** Run `control-mixtape hub-cli --run-id gw-check -- keystore list`. Exits `0` without printing any secret value.
- **Pair a machine and verify gateway token issuance.** Run `control-mixtape pair --run-id gw-check laptop` and `control-mixtape mxtp --run-id gw-check laptop -- status`. Machine applies the signed update and reports `Last applied update: 1`.

## Journeys
`e2e/journeys/distribute/gateway.spec.mjs`: a key set with the CLI, a remote server sent in an update, an agent calling it with its gateway token, the use log in Settings and revoking with a tap, at 1280, 390 and 320 wide · mixtaped replaces a token the hub no longer holds on its next run, and after a revoke fetches none and reports it.
`e2e/journeys/security/hub-sandbox.spec.mjs` and `hub-sandbox-refused.spec.mjs`: a real
hub-run server walled off, and a hub that can't wall one off.
Rust: `crates/mixtape-gateway/tests/` (remote.rs, hub_run.rs, sandbox.rs, sdk.rs against rmcp at both
protocol versions, executor_features.rs, expose_sites.rs), `crates/mixtape-web/src/gateway.rs` tests (signed-only servers,
revocation, the log page), `crates/mixtape-web/tests/core_mcp.rs` (built-in Mixtape MCP auth,
tools, secret refusal, git commits, no-release invariant, audit log), `crates/mixtape-hub/tests/keystore_cli.rs`.

## Evidence
Screenshots of Machines with a gateway line and the revoke tap, and of Settings' use log.

## Gaps
- Browser E2E journeys for `/mcp/approve/{id}` passkey approval resume, `/mcp/{name}/tools` Try tool, and OAuth2 `/mcp/connect/{id}` currently rely on Rust integration tests (`crates/mixtape-gateway/tests/executor_features.rs` and `crates/mixtape-web/tests/core_mcp.rs`) rather than Playwright specs.

## Gotchas
- The gateway serves nothing until an update is signed after `mcp.toml` gains a hub or
  remote entry.
- A hub-run server sees no file the journey writes in the world (the world is inside the
  hub's home or config folder), so a stand-in server lives in `e2e/lib/` and is given
  relative paths to probe; an absolute path into the knowledge repo in its args or env
  makes the hub refuse to run it. It can write only in `<state>/mcp-servers/<name>/`, so
  markers go there.
- The journeys and the Rust tests need bubblewrap at `/usr/bin/bwrap` or `/bin/bwrap`,
  owned by root, with unprivileged user namespaces allowed (CI turns off Ubuntu's AppArmor
  restriction). The hub never takes `bwrap` from its PATH; a journey that needs a hub with
  none sets `MIXTAPE_HUB_BWRAP` to a path where there is none.
- A server's work folder is `work-<id>`, new each start; match it by prefix.
