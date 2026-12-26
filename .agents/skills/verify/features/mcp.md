# MCP servers

## Routes
- `GET /mcp` (multiplexed: HTML Hub UI vs Remote MCP OAuth 2.1 JSON-RPC)
- `GET /mcp/activity`
- `GET /mcp/new`
- `GET /mcp/{name}/edit`
- `POST /mcp/save`
- `POST /mcp/{name}/remove`
- `POST /mcp/keys`
- `POST /mcp/keys/{name}/remove`
- `POST /mcp/bring-in`
- `POST /mcp/bring-in/remote`
- `GET /mcp/bring-in/key`
- `POST /mcp/bring-in/key`
- `GET /mcp/approve/{id}`
- `POST /mcp/approve/{id}`
- `GET /mcp/connect/{id}`
- `POST /mcp/connect/{id}`
- `GET /mcp/{name}/tools`
- `POST /mcp/{name}/probe`
- `POST /mcp/{name}/try`
- `POST /mcp/{name}/oauth/start`
- `GET /mcp/{name}/oauth/callback`
- `GET /api/admin/mcp`
- `GET /api/admin/mcp/outside`
- `POST /api/admin/mcp/import`
- `GET /api/admin/mcp/activity`
- `GET /api/admin/mcp/secrets`
- `PUT /api/admin/mcp/secrets/{name}`
- `DELETE /api/admin/mcp/secrets/{name}`
- `PUT /api/admin/mcp/{name}`
- `DELETE /api/admin/mcp/{name}`

## Sub-features
- **Top bar, endpoint, approvals & filter**: live client-side filter (`#mcp-filter` + Clear button across Secrets, In Mixtape, and Outside Mixtape), **Activity log** link (`/mcp/activity`, including `Duration` column backed by `DurationMs`; MCP `server/discover` probes return JSON-RPC `-32601` cleanly without logging Denied spam), **Shared hub endpoint** banner (`/gateway/all` + Copy + collapsible **Advanced / CLI** showing `mxtp mcp-proxy all`), conditional **Pending tool approvals** section (`#approvals` linking **Review** → `/mcp/approve/{id}`), and `mcp.toml` parse problems above the sections. `#keys` (Secrets) does not fold; `#in-mixtape` and `#outside-mixtape` fold from their headers.
- **In Mixtape (`#in-mixtape`)**: every valid Local (`stdio`), Remote (`http`), and Hub-run (`hub`) server in `<knowledge>/mcp.toml`, with what it runs or calls (command + args joined on `/mcp`; pre-send review quotes/escapes control and bidi chars via `internal/store/review_mcp.go`; secret references `{secret:…}` shown cleanly and never leaked), OAuth2 / Bearer / named-header auth configuration, tool allowlists and human approval rules (`approve_tools` / `approve_destructive`), machine scoping (conditional `"Limit to specific machines"` hint link on unscoped skipped Local servers → `/mcp/{name}/edit#machines`), the paths it needs (`requires`), which agents get it (including `Claude Desktop` via `mxtp mcp-stdio` and `T3`), gateway drawer actions **Tools & Try** (`/mcp/{name}/tools`), **Test** probe (`POST /mcp/{name}/probe`), and **Connect OAuth** (`POST /mcp/{name}/oauth/start`), plus a machines × agents grid from each machine's last report (`on`, `skipped`, `also set up by hand`, `not for this agent`, `not for this machine`, `not there yet` / `Pending sync`, `not set up here`, `no report yet`). A server set up by hand too or missing a secret/bubblewrap gets the red circled `!`.
- **Refused on save / client plan**: values the agent would fill in (`${…}`, `{env:…}`, `{file:…}`) are refused; client-side `planMCP` (`internal/client/plan.go`) refuses any Local or Hub server whose command, arguments, or env values name a file in the knowledge repo, `public_skills`, or `~/.local/share/mixtape/sources` (any case, through links).
- **Add / edit / rename / remove** (signed in; **Add a server** in the In Mixtape header, **Edit** and single inline **Remove** via `confirm_send_remove` with **Cancel** and focus restore in a row): supports Local, Remote (None / API key or Bearer / OAuth 2.0), and Hub-run (bubblewrap-sandboxed + network toggle) servers, optional tool allowlists/approvals, Agents segmented control (`Every agent` / `Only` / `All except`), and the **Machines** fieldset (`#machines`: `All machines` / `Only selected machines` + paired checkboxes + `Additional machine names`); commits `mcp.toml` and ships via background sync while Live (no pre-0108 check page interruption unless sync is paused). A stale page (`mcp.toml` changed since it opened) and a raw key/token pasted directly into a plain field are refused in place (directing the owner to store keys in the hub's **Secrets** keystore with `{secret:NAME}`); the refused value is never echoed back.
- **Secrets (`#keys`, non-folding)**: signed-in owners manage keystore secrets directly on `/mcp` (**Add secret**, per-key **Set/Replace** and inline `confirm_cancel` **Remove** behind passkey confirmation; see `gateway.md`).
- **Outside Mixtape (`#outside-mixtape`, T-108b universal parity)**:
  - Hub-local agent configs (13 `OutsideFiles` across `~/.claude.json`, `Claude Desktop`, Codex, OpenCode `.jsonc`/`.json`, Pi, Antigravity, Cursor, Copilot CLI, Amp, Muse, Grok Build, T3) are scanned on every request and shown **only when signed in**; paired remote machines' secret-free `mcp_outside` summaries are shown even when signed out with calm machine pills and **Sign in to import**.
  - Keyless local & remote servers (`stdio` and `http`/`sse` URLs) get 1-click **Import** (`/mcp/bring-in` and `/mcp/bring-in/remote`; remote keyless `stdio` defaults to a checked **`Only on <machine>`** checkbox) and **Leave it outside** (`/import/keep` with machine-scoped `mcp:<machine>:<agent>:<config>#<name>` or local `mcp:<agent>:<file>#<name>`).
  - Hub-local keyed servers offer **Import** (`aria-label="Import <name> with its key"`) linking to `GET /mcp/bring-in/key` (review page) → `POST /mcp/bring-in/key` with passkey grant `bring_in_key` (moving the secret straight into the hub keystore; Pi/Antigravity/Codex remove the old entry with a redacted backup, while read-only configs such as `~/.claude.json` and `opencode.jsonc` stay untouched with manual cleanup guidance). Non-movable local keyed entries (Codex env-var auth, T3 OS-keychain secrets, redacted/truncated `…` URLs) fall back to guided **Import config & add key** (`/mcp/new?...`).
  - Remote keyed servers show key/header names only (never values): clean remote URLs get 1-click **Import config & add key** (`POST /mcp/bring-in/remote` → `#key-<name>`); remote keyed `stdio` and redacted/truncated `…` URLs link to prefilled `/mcp/new?...` (skipping prefill of `…` URLs).
  - "Also in Mixtape" marks a name already in `mcp.toml`.
- **Cookie-blind browser MCP (`mxtp cookies browser-mcp`)**: pure-Go zero-JS-execution MCP server over stdio or HTTP (`--listen`, `--auth-token-file`, `--cdp-port`, `--state-file`, `--hub-host`) exposing 8 tools (`browser_navigate`, `browser_snapshot`, `browser_click`, `browser_fill`, `browser_press_key`, `browser_scroll`, `browser_screenshot`, `browser_status`) over UID-checked loopback CDP with zero `Runtime.*`/`Network.*`/`Storage.*`/`Debugger.*` (see `cookies.md`).
- **Remote MCP multiplexing on `/mcp`**: browser `GET /mcp` renders this Hub UI page, while Streamable HTTP MCP probes (Bearer auth or JSON/SSE `Accept`) on `/mcp` dispatch to Optional Remote MCP over OAuth 2.1 (see `gateway.md`).

## How to get to it (user POV)
- Rail **MCP** (on phones, inside the collapsible left drawer). Signed in: `#mcp-filter`, **Activity log**, **Shared hub endpoint** banner, **Pending tool approvals**, **Secrets**, **Add a server**, or open a row for **Tools & Try** / **Test** / **Connect OAuth** / **Edit** / **Remove**, or open an Outside Mixtape row for **Import** (`aria-label="Import <name> with its key"` for local keyed) / **Import config & add key** / **Leave it outside**. On `/mcp/new` and `/mcp/{name}/edit`, use the Agents segmented control (`Every agent` / `Only` / `All except`) and `#machines` (`All machines` / `Only selected machines`).
- Terminal: `mxtp mcp list|import [--all] [--machine M] [--without-secrets] [--dry-run] [--json]|propose|remove|activity|secrets` (backed by `/api/admin/mcp/outside` & `/api/admin/mcp/import`, see `mxtp.md`), `mxtp hub keystore list|set|remove|export|restore`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`control-mixtape launch --run-id mcp-check`) and `control-mixtape doctor --run-id mcp-check` passed.

- **Inspect MCP list, Add form, and Activity log.** Run `control-mixtape browser --run-id mcp-check goto /mcp`, `control-mixtape browser --run-id mcp-check snapshot --aria --path mcp/list.aria.txt`, `control-mixtape browser --run-id mcp-check screenshot --path mcp/list-desktop.png --viewport desktop`, and `--path mcp/list-phone.png --viewport phone` (`horizontalOverflow: false`, `errors: []`). Then visit `/mcp/new` and `/mcp/activity` and verify Local/Remote/Hub kind controls, `#machines`, Secrets section, and Activity log load `200` with zero console errors.

## Journeys
- `e2e/journeys/catalog/mcp.spec.mjs` (desktop; screenshots at 1280 and 390 in light and dark, and 320 in light): adding an MCP server syncs via background sync to `/mcp?sent` (decision 0108, no check page); servers outside Mixtape: one brought in, one with a key left on its machine, and a paired laptop grid check.
- `e2e/journeys/catalog/mcp-outside-import.spec.mjs` (desktop & phone): T-108b remote `mcp_outside` discovery, signed-out remote visibility & machine pills, 1-click Cursor URL / remote URL / remote stdio `Only on <machine>` import, guided remote keyed URL → `#key-<name>`, hub-local `~/.claude.json` keyed import without editing `~/.claude.json`, and machine-scoped **Leave it outside**.
- `e2e/journeys/security/mcp.spec.mjs`: secret refusal, local-only key retention, `\u{202E}` escaping on Check before sending, and TOCTOU race.
- Go suites: `internal/web/mcp_handlers_test.go`, `internal/store/bring_key_test.go`, `internal/store/bring_key_review_test.go`, `internal/hubapi/admin_api_test.go`, `internal/hubapi/admin_parity_test.go`, `internal/hubapi/core_mcp_test.go`, `internal/gateway/gateway_test.go`, and `internal/client/cookies_cli_test.go` (cookie-blind browser MCP).

## Evidence
Screenshots at 1280 and 390 in light and dark, and 320 in light: the list with a grid, the add/edit form, Outside Mixtape (local & remote rows, keyed & keyless), and the refusal message. Side effects: a commit of `mcp.toml` in Knowledge per change.

## Gaps
- `mcp.spec.mjs` runs on the desktop project only (setting widths and schemes internally), while `mcp-outside-import.spec.mjs` runs on both desktop and phone projects.
- Known product bugs observed during audit (do not paper over): `mcp_connect.html` submits input `name="value"` while `handleMCPConnectSave` reads `form.Get("secret")`; and `mcp.html:213` still hardcodes `"Claude Code, OpenCode, Pi"` even though `gatewayAgents` includes `Claude Desktop`.

## Gotchas
- The page reads outside servers on every request (not cached with the store), so a change
  in an agent's own config shows at once.
