# MCP servers

## Routes
- `GET /mcp`
- `GET /mcp/new`
- `GET /mcp/{name}/edit`
- `POST /mcp/save`
- `POST /mcp/{name}/remove`
- `POST /mcp/bring-in`

## Sub-features
- **In Mixtape**: every valid server in `<knowledge>/mcp.toml`, with what it runs (each part
  quoted, control and direction-changing characters escaped, secret arguments shown as
  `••••`), its env (a value that looks like a key shown as `••••`), the
  paths it needs, which agents get it, and a grid of machines × agents from each machine's
  last report: on, skipped (a `requires` path is missing or it was refused), problem (also
  set up by hand there), not for this agent, not there yet, or no such agent. A server set
  up by hand too gets the red circled `!` (the words in its title). Problems in `mcp.toml`
  are listed above the sections. Both sections fold, like the other pages'.
- **Refused before saving or sending**: a value the agent would fill in (`${…}`, `{env:…}`,
  `{file:…}`), and a server whose command, arguments or env values name a file in the
  knowledge repo (any case, through links), with "A server can't run files from the knowledge
  repo yet."; mxtp refuses the same.
- **Add / edit / rename / remove** (signed in; **Add a server** in the In Mixtape header,
  **Edit** and **Remove** in a row, Remove asking first): one commit of `mcp.toml` ("Add the MCP server
  x in Mixtape"), through the save path; Save sends. A stale page (mcp.toml changed since it
  opened) and a value that looks like a key are refused in place, with "This looks like a
  key or token. Mixtape doesn't hold keys yet, so it can't go in mcp.toml." The value is never
  repeated.
- **Outside Mixtape**: servers the agents on the hub's own machine have in their own configs
  (`~/.claude.json` user scope, read only; Codex, OpenCode `.jsonc` and `.json`, Pi,
  Antigravity, Amp, Muse, Grok Build), without the ones Mixtape wrote. One that holds a key
  or token shows env names only and "Stays on this machine: it needs a key, and Mixtape does
  not hold keys yet"; a remote one stays too. Others get **Import**, which re-reads the
  server from the agent's file (never from the form), turns home paths into `~/…`, and
  adds it to `mcp.toml`. "Also in Mixtape" marks a name already there.
- The check before sending lists new or changed servers (see `send.md`).
- The Keys button is shown disabled: keys arrive with the gateway.

## How to get to it (owner's view)
Rail **MCP** (on phones, inside the collapsible left drawer). Signed in: **Add a server** in the In Mixtape
header, or open a row for **Edit** / **Remove** (then **Remove** in its confirm), or open an
Outside Mixtape row for **Import**. The form's agents choice is one segmented control
(Every agent / Only / All except) over the agent checkboxes.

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
- Outside Mixtape reads only the hub's own machine; other machines' servers need Local Mixtape.
- Hub and remote servers, the gateway and the keystore (phase IV).

## Gotchas
- The page reads outside servers on every request (not cached with the store), so a change
  in an agent's own config shows at once.
