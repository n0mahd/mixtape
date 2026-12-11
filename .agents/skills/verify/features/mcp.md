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
- **In Mixtape**: every valid Local (`stdio`), Remote (`http`), and Hub-run (`hub`) server
  in `<knowledge>/mcp.toml`, with what it runs or calls (each part quoted, control and
  direction-changing characters escaped, secret references `{secret:…}` shown cleanly and
  never leaked), OAuth2 / Bearer / named-header auth configuration, tool allowlists and
  human approval rules (`approve_tools` / `approve_destructive`), machine scoping
  (`"Limit to specific machines"`, `#machines` grid), the paths it needs (`requires`),
  which agents get it (including `ClaudeDesktop` via `mxtp mcp-stdio` and `T3`), links to
  **Tools** (`/mcp/{name}/tools`) and **Activity** (`/mcp/activity`), and a grid of
  machines × agents from each machine's last report: on, skipped (a `requires` path is
  missing or it was refused), problem (also set up by hand there), not for this agent,
  not there yet, or no such agent. A server set up by hand too gets the red circled `!`
  (the words in its title). Problems in `mcp.toml` are listed above the sections. Both
  sections fold, like the other pages'.
- **Refused before saving or sending**: a value the agent would fill in (`${…}`, `{env:…}`,
  `{file:…}`), and a server whose command, arguments or env values name a file in the
  knowledge repo (any case, through links), with "A server can't run files from the knowledge
  repo yet."; mxtp refuses the same.
- **Add / edit / rename / remove** (signed in; **Add a server** in the In Mixtape header,
  **Edit** and **Remove** in a row, Remove asking first): supports Local, Remote (OAuth2 or
  Bearer/header secret), and Hub-run (bubblewrap-sandboxed) servers, optional tool
  allowlists/approvals, and `"Limit to specific machines"`; commits `mcp.toml` ("Add the
  MCP server x in Mixtape") through the save path and ships via background sync while Live
  (no pre-0108 check page interruption unless sync is paused). A stale page (`mcp.toml`
  changed since it opened) and a raw key/token pasted directly into a plain field are
  refused in place (directing the owner to store keys in the hub's **Secrets** keystore
  with `{secret:NAME}`); the refused value is never echoed back.
- **Secrets (live keystore section)**: signed-in owners manage keystore secrets directly on
  `/mcp` (**Add secret**, per-key **Set/Replace** and **Remove** behind fresh passkey
  confirmation; see `gateway.md`).
- **Outside Mixtape**: servers the agents on the hub's own machine have in their own configs
  (`~/.claude.json` user scope, read only; `ClaudeDesktop`, Codex, OpenCode `.jsonc` and
  `.json`, Pi, Antigravity, Cursor, Gemini CLI, Copilot CLI, Amp, Muse, Grok Build, T3),
  plus secret-free `mcp_outside` summaries reported by paired remote machines (with calm
  machine pills).
  - Keyless local & remote servers (both `stdio` and `http`/`sse` URLs) get 1-click **Import**
    (`/mcp/bring-in` and `/mcp/bring-in/remote`), **Sign in to import** when signed out, and
    **Leave it outside** (`/import/keep`).
  - Hub-local keyed servers (Pi, Antigravity, Codex, Claude Code, OpenCode, Cursor, Gemini CLI,
    etc.) offer **Import** via `/mcp/bring-in/key` (moving the secret straight into the hub
    keystore; Pi/Antigravity/Codex remove the old entry with a redacted backup, while read-only
    configs such as `~/.claude.json` and `opencode.jsonc` stay untouched with clear manual
    cleanup guidance).
  - Remote keyed servers show key/header names only (never values) and offer guided
    **Import config & add key** (1-click config import for remote URLs landing on `#key-<name>`,
    or prefilled `/mcp/new` for stdio/custom servers) alongside **Leave it outside**.
  - "Also in Mixtape" marks a name already in `mcp.toml`.
- **Remote MCP multiplexing on `/mcp`**: browser `GET /mcp` renders this Hub UI page, while
  Streamable HTTP MCP probes (Bearer auth or JSON/SSE `Accept`) on `/mcp` dispatch to
  Optional Remote MCP over OAuth 2.1 (see `gateway.md`).

## How to get to it (user POV)
- Rail **MCP** (on phones, inside the collapsible left drawer). Signed in: **Add a server**
  in the In Mixtape header, **Activity** log, **Secrets** section, or open a row for
  **Tools** / **Edit** / **Remove**, or open an Outside Mixtape row for **Import** /
  **Import (with its key)**. The form's agents choice is one segmented control (Every agent /
  Only / All except) over the agent checkboxes, plus `"Limit to specific machines"`.
- Terminal: `mxtp mcp list|import|propose|remove|activity|secrets`, `mxtp hub keystore list|set|remove`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`control-mixtape launch --run-id mcp-check`) and `control-mixtape doctor --run-id mcp-check` passed.

- **Inspect MCP list, Add form, and Activity log.** Run `control-mixtape browser --run-id mcp-check goto /mcp`, `control-mixtape browser --run-id mcp-check snapshot --aria --path mcp/list.aria.txt`, `control-mixtape browser --run-id mcp-check screenshot --path mcp/list-desktop.png --viewport desktop`, and `--path mcp/list-phone.png --viewport phone` (`horizontalOverflow: false`, `errors: []`). Then visit `/mcp/new` and `/mcp/activity` and verify Local/Remote/Hub kind controls, Secrets section, and Activity log load `200` with zero console errors.

## Journeys
`e2e/journeys/catalog/mcp.spec.mjs` (desktop; screenshots at 1280 and 390 in light and
dark, and 320 in light): the owner adds an MCP server, checks it and sends it; servers outside Mixtape: one brought in, one with a key left on its machine (then a paired laptop runs mxtp and the grid shows it). Also covered in Rust: `mixtape-web` `mcp::tests` (add, edit, rename,
remove, refusal without echo, stale page, CSRF, outside list and bring in, the grid) and
`distribute::tests` (`first_send_lists_every_mcp_server_without_its_keys`,
`a_changed_mcp_server_shows_its_diff`, `links_in_mcp_are_flagged`, …).

## Evidence
Screenshots at 1280 and 390 in light and dark, and 320 in light: the list with a grid, the add/edit form, Outside
Mixtape with a Bring-in row and a key-held row, the refusal message, and the check page with
an MCP server change. Side effects: a commit of `mcp.toml` in Knowledge per change.

## Gaps
- The journey runs at desktop only; it sets the widths and schemes itself.
- The visual baselines for `/mcp` (`screens.spec.mjs`) need re-recording after the restyle.

## Gotchas
- The page reads outside servers on every request (not cached with the store), so a change
  in an agent's own config shows at once.
