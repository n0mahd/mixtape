# MCP servers

## Routes
- `GET /mcp`
- `GET /mcp/new`
- `GET /mcp/{name}/edit`
- `POST /mcp/save`
- `POST /mcp/{name}/remove`
- `POST /mcp/bring-in`
- `POST /mcp/bring-in/remote`

## Sub-features
- **Top bar, endpoint, approvals & filter**: live client-side filter (`#mcp-filter` + Clear button across Secrets, In Mixtape, and Outside Mixtape), **Activity log** link (`/mcp/activity`), **Shared hub endpoint** banner (`/gateway/all` + Copy + collapsible **Advanced / CLI** showing `mxtp mcp-proxy all`), conditional **Pending tool approvals** section (`#approvals` linking **Review** → `/mcp/approve/{id}`), and `mcp.toml` parse problems above the sections. `#keys` (Secrets) does not fold; `#in-mixtape` and `#outside-mixtape` fold from their headers.
- **In Mixtape (`#in-mixtape`)**: every valid Local (`stdio`), Remote (`http`), and Hub-run (`hub`) server in `<knowledge>/mcp.toml`, with what it runs or calls (each part quoted, control and direction-changing characters escaped, secret names listed under `<dt>Secrets</dt>` without ever leaking values; `{secret:…}` syntax and Bearer/named-header auth modes appear on `/mcp/new` and `/mcp/{name}/edit`), `<dt>Health</dt>` status badge + cached tool count (`(N cached)`), tool allowlists and human approval rules (`approve_tools` / `approve_destructive`), machine scoping (conditional `"Limit to specific machines"` hint link on unscoped skipped Local servers → `/mcp/{name}/edit#machines`), the paths it needs (`requires`), which agents get it (including `Claude Desktop` via `mxtp mcp-stdio` and `T3`), gateway drawer actions **Tools & Try** (`/mcp/{name}/tools`), **Test** probe (`POST /mcp/{name}/probe`), and **Connect OAuth** (`POST /mcp/{name}/oauth/start`), plus a machines × agents grid from each machine's last report (`on`, `skipped: needs a missing file` / legend `Skipped`, `also set up by hand`, `not for this agent`, `not for this machine`, `not there yet` / `Pending sync`, `not set up here`, `no report yet`). A server set up by hand too or missing a secret/bubblewrap gets the red circled `!`.
- **Refused before saving or sending**: a value the agent would fill in (`${…}`, bare `$NAME` except exact `$HOME` or leading `$HOME/` on Local servers and Hub `args`/plain `env` — Hub `command` still rejects `$HOME/`, `{env:…}`, `{file:…}`), `!`-prefixed env values, `..` path parts (Local), `LOADER_ENV` (Hub), and any Local or Hub server whose command, arguments, or env values name a file in the knowledge repo (`~/Knowledge` or matching remote), `public_skills`, or `~/.local/share/mixtape/sources` (any case, through links); mxtp refuses the same.
- **Add / edit / rename / remove** (signed in; **Add a server** in the In Mixtape header, **Edit** and **Remove** in a row, Remove asking first): supports Local, Remote (None / API key or Bearer / OAuth 2.0), and Hub-run (bubblewrap-sandboxed + network toggle) servers, optional tool allowlists/approvals, Agents segmented control (`Every agent` / `Only` / `All except`), and the **Machines** fieldset (`#machines`: `All machines` / `Only selected machines` + paired checkboxes + `Additional machine names`); commits `mcp.toml` and ships via background sync while Live (no pre-0108 check page interruption unless sync is paused). A stale page (`mcp.toml` changed since it opened) and a raw key/token pasted directly into a plain field are refused in place (directing the owner to store keys in the hub's **Secrets** keystore with `{secret:NAME}`); the refused value is never echoed back.
- **Secrets (`#keys`, non-folding)**: signed-in owners manage keystore secrets directly on `/mcp` (**Add secret**, per-key **Set/Replace** and **Remove** behind passkey confirmation; see `gateway.md`).
- **Outside Mixtape (`#outside-mixtape`, T-108b universal parity)**:
  - Hub-local agent configs (14 `OUTSIDE_FILES` across `~/.claude.json`, `Claude Desktop`, Codex, OpenCode `.jsonc`/`.json`, Pi, Antigravity `~/.gemini/config/mcp_config.json`, Cursor, Gemini CLI, Copilot CLI, Amp, Muse, Grok Build, T3) are scanned on every request and shown **only when signed in**; paired remote machines' secret-free `mcp_outside` summaries are shown even when signed out with calm machine pills and **Sign in to import**.
  - **T3 Code isolated Antigravity profiles (T-113)**: `mxtp` reconciles existing regular `~/.t3/userdata/providers/antigravity/<64-hex>/config/mcp_config.json` files (skipping symlinks to `~/.gemini/config/mcp_config.json`, leaving absent files alone for T3 to symlink, and reporting link conflicts on foreign symlinks) and deduplicates `managed_mcp` across standalone + T3 profiles for `/mcp` grids (`crates/mixtape-client/src/plan/mcp.rs`, `report.rs`). By design, per-profile `<hash>/config/mcp_config.json` is not included in the 14 `OUTSIDE_FILES` outside-MCP scan.
  - Keyless local & remote servers (`stdio` and `http`/`sse` URLs) get 1-click **Import** (`/mcp/bring-in` and `/mcp/bring-in/remote`; remote keyless `stdio` defaults to a checked **`Only on <machine>`** checkbox) and **Leave it outside** (`/import/keep` with machine-scoped `mcp:<machine>:<agent>:<config>#<name>` or local `mcp:<agent>:<file>#<name>`).
  - Hub-local keyed servers offer **Import** (`aria-label="Import <name> with its key"`) via `/mcp/bring-in/key` (moving the secret straight into the hub keystore; Pi/Antigravity/Codex remove the old entry with a redacted backup, while read-only configs such as `~/.claude.json` and `opencode.jsonc` stay untouched with manual cleanup guidance). Non-movable local keyed entries (Codex env-var auth, T3 OS-keychain secrets, redacted/truncated `…` URLs) fall back to guided **Import config & add key** (`/mcp/new?...`).
  - Remote keyed servers show key/header names only (never values): clean remote URLs get 1-click **Import config & add key** (`POST /mcp/bring-in/remote` → `#key-<name>`); remote keyed `stdio` and redacted/truncated `…` URLs link to prefilled `/mcp/new?...` (direct POSTs of truncated URLs are refused).
  - "Also in Mixtape" marks a name already in `mcp.toml`.
- **Remote MCP multiplexing on `/mcp`**: browser `GET`/`HEAD` requests to `/mcp` render this Hub UI page, while non-`GET`/`HEAD` methods (`POST`/`DELETE`), any request with an `Authorization` header, or `Accept` containing `application/json` / `text/event-stream` without `text/html` dispatch to Optional Remote MCP over OAuth 2.1 (see `gateway.md`).

## How to get to it (user POV)
- Rail **MCP** (on phones, inside the collapsible left drawer). Signed in: `#mcp-filter`, **Activity log**, **Shared hub endpoint** banner, **Pending tool approvals**, **Secrets**, **Add a server**, or open a row for **Tools & Try** / **Test** / **Connect OAuth** / **Edit** / **Remove**, or open an Outside Mixtape row for **Import** (`aria-label="Import <name> with its key"` for local keyed) / **Import config & add key** / **Leave it outside**. On `/mcp/new` and `/mcp/{name}/edit`, use the Agents segmented control (`Every agent` / `Only` / `All except`) and `#machines` (`All machines` / `Only selected machines`).
- Terminal: `mxtp mcp list|import [name|--all] [--machine M] [--without-secrets] [--dry-run] [--json]|remove|activity|secrets` (backed by `/api/admin/mcp*`, with `import` calling `/api/admin/mcp/outside` and `/api/admin/mcp/import`), `mxtp mcp propose` (runs locally against `client.toml`), `mxtp mcp-proxy [server|all]`, `mxtp mcp-stdio [--server <name>]`, and `mxtp hub keystore list|set|remove|export|restore`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`.agents/skills/verify/bin/control-mixtape launch --run-id mcp-check`) and `.agents/skills/verify/bin/control-mixtape doctor --run-id mcp-check` passed.

- **Inspect MCP list, Add form, and Activity log.** Run `.agents/skills/verify/bin/control-mixtape browser --run-id mcp-check goto /mcp`, `snapshot --aria --path mcp/list.aria.txt`, `screenshot --path mcp/list-desktop-light.png --viewport desktop --theme light`, `--path mcp/list-desktop-dark.png --viewport desktop --theme dark`, and `--path mcp/list-phone-light.png --viewport phone --theme light` (`horizontalOverflow: false`, `errors: []`). Then visit `/mcp/new` (fill with `--role textbox --name "Name" --exact` and `--role textbox --name "Command" --exact`) and `/mcp/activity` and verify Local/Remote/Hub kind controls, `#machines`, Secrets section, and Activity log load `200` with zero console errors.

## Journeys
- `e2e/journeys/catalog/mcp.spec.mjs` (desktop; screenshots at 1280 and 390 in light and dark, and 320 in light): adding an MCP server syncs via background sync to `/mcp?sent` (decision 0108, no check page); servers outside Mixtape: one brought in, one with a key left on its machine, and a paired laptop grid check.
- `e2e/journeys/catalog/mcp-outside-import.spec.mjs` (desktop & phone): T-108b remote `mcp_outside` discovery, signed-out remote visibility & machine pills, 1-click Cursor URL / remote URL / remote stdio `Only on <machine>` import, guided remote keyed URL → `#key-<name>`, hub-local `~/.claude.json` keyed import without editing `~/.claude.json`, and machine-scoped **Leave it outside**.
- Rust suites: `crates/mixtape-web/src/mcp.rs` (`mcp::tests`), `crates/mixtape-web/src/mcp_bring_key.rs` (`mcp_bring_key::tests`), `crates/mixtape-web/src/mcp_keys.rs` (`mcp_keys::tests`), `crates/mixtape-web/src/admin_api.rs` (`mcp_outside_and_import_*`), `crates/mixtape-client/tests/suite/t3_antigravity.rs` (T-113 Antigravity T3 profile MCP reconciliation), and `crates/mixtape-web/src/distribute/tests/`.

## Evidence
Screenshots at 1280 and 390 in light and dark, and 320 in light: the list with a grid, the add/edit form, Outside Mixtape (local & remote rows, keyed & keyless), and the refusal message. Side effects: a commit of `mcp.toml` in Knowledge per change.

## Gaps
- `mcp.spec.mjs` runs on the desktop project only (setting widths and schemes internally), while `mcp-outside-import.spec.mjs` runs on both desktop and phone projects.
- The visual baselines for `/mcp` (`screens.spec.mjs`) need re-recording after the restyle.

## Gotchas
- The page reads outside servers on every request (not cached with the store), so a change
  in an agent's own config shows at once.
- On `/mcp/new`, `getByLabel("Name")` matches 5 inputs (`#mcp-name`, `#mcp-key-custom`, `#mcp-header`, `#mcp-oauth-token-key`, `#mcp-machines-extra`); use `--role textbox --name "Name" --exact` when driving with `control-mixtape`.
- Known UI copy nuance: in per-server mode, `mcp.html` currently renders the `Agents` fallback text as `"Claude Code, OpenCode, Pi"` (omitting `Claude Desktop`, which `GATEWAY_AGENTS` includes in the grid).
