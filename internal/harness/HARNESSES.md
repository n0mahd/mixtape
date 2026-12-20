# Harness facts

What `src/lib.rs` (`LAYOUTS`) and the formats in `src/hooks/` rely on, and where each
fact comes from. Home paths are relative to `$HOME`.

- `verified`: checked on an installed copy of the harness (its own config files, the
  strings and embedded docs in its binary, or behaviour seen in a session).
- `docs`: taken from the harness's documentation only.

Checked 2026-11-27 against Claude Code 2.1.332, Codex CLI 0.172.0, Antigravity CLI
1.5.18, Muse Code 1.4.25 (decision 0021) and Grok Build 1.0.92 (decision 0022). Amp needs a
sign-in to run, so its rows are `docs`. Checked 2026-11-28 (decision 00XX) against OpenCode
2.4.2 and Pi 1.7.0, which correct and verify the rows that were `docs`, and against Gemini CLI 0.71.1,
Copilot CLI 1.0.117 and the `cursor-agent` CLI 2026.11.22-e9042b2, each run with a
throwaway home and no network (or read from its bundled JavaScript). Kiro's agent engine
arrives only after a sign-in, so its rows are `docs` (kiro.dev), with the few facts its
3.7.0 binary shows. The Cursor and Kiro editors were not installed; their rows are `docs`.

| Harness | Skills | Instruction file | Hooks |
|---|---|---|---|
| Claude Code | `.claude/skills` · verified | `.claude/CLAUDE.md`, with `@<path>` imports · verified | `.claude/settings.json` key `hooks` · verified |
| Claude Desktop | none: consumes skills, memory, and instructions via the `mixtape` MCP server | none (served via MCP `initialize` `instructions` & `mixtape://instructions/global`) | none |
| Codex | `.agents/skills`, `.codex/skills` · verified | `.codex/AGENTS.md` · verified | `.codex/hooks.json` · verified (file); format and events · docs |
| OpenCode | `.config/opencode/skills`, `.claude/skills`, `.agents/skills` (also `.config/opencode/skill`, `.opencode/skills`, `.opencode/skill`, which Mixtape doesn't use) · verified | `.config/opencode/AGENTS.md`, else `.claude/CLAUDE.md` · verified | none in a config file: JS/TS plugins in `.config/opencode/plugins/` · docs |
| Pi | `.pi/agent/skills`, `.agents/skills` · verified | `.pi/agent/AGENTS.md` · verified (bundled docs) | none in a config file: TypeScript extensions in `.pi/agent/extensions/` · docs |
| Antigravity | `.gemini/config/skills`, `.gemini/antigravity-cli/skills` · verified (first), T3 driver (second) | `.gemini/config/AGENTS.md` (and T3 isolated `.t3/userdata/providers/antigravity/<64-hex>/config/AGENTS.md`) · verified | `.gemini/config/hooks.json` (and T3 isolated `.t3/userdata/providers/antigravity/<64-hex>/config/hooks.json`) · verified |
| Amp | `.config/agents/skills`, `.agents/skills`, `.config/amp/skills`, `.claude/skills` · docs | `.config/amp/AGENTS.md` and `.config/AGENTS.md` · docs | none in a config file: TypeScript plugins in `.config/amp/plugins/` · docs |
| Muse | `.config/muse/skills`, `.agents/skills`, `.claude/skills`, `.codex/skills` · verified | `.config/muse/AGENTS.md` · verified | `.config/muse/settings.json` key `hooks`, Claude Code's shape · verified |
| Grok Build | `.grok/skills`, `.agents/skills`, `.claude/skills`, `.cursor/skills` · verified | `.grok/AGENTS.md` (also `.grok/Agents.md`, `.grok/CLAUDE.md`, `.grok/rules/*.md`, `.claude/CLAUDE.md`, `.claude/rules/*.md`) · verified | `.grok/hooks`, a folder of `*.json` files in Claude Code's shape; also runs `.claude/settings.json` hooks · verified |
| Cursor | `.cursor/skills`, `.claude/skills`, `.codex/skills`, `.grok/skills`, `.agents/skills` · verified (CLI); the editor reads the middle three only with Third-Party Imports on · docs | none: User Rules live in the editor's settings, not a file · docs; the CLI has no home file · verified | `.cursor/hooks.json` · verified (CLI); not written by Mixtape (below) |
| Gemini CLI | `.gemini/skills`, `.agents/skills` · verified | `.gemini/GEMINI.md` (the name `context.fileName` sets; `GEMINI.md` by default) · verified | `.gemini/settings.json` key `hooks` · verified |
| Copilot CLI | `.copilot/skills`, `.agents/skills` · verified | `.copilot/copilot-instructions.md` (also `.copilot/instructions/*.instructions.md`) · verified (its help) | `.copilot/hooks`, a folder of `*.json` files; also `hooks` in `.copilot/settings.json` · verified (its help) |
| Kiro | `.kiro/skills` · docs; no other folder's name is in the 3.7.0 binary · verified | `.kiro/steering/AGENTS.md`, beside every `*.md` steering file there · docs | `.kiro/hooks/*.json` · docs; not written by Mixtape (below) |
| T3 Code | none: runs the harnesses above and reads their files (Mixtape syncs `.t3/userdata/settings.json` `mcpServers`, `.t3/userdata/themes/*.json`, and optional `.t3/userdata/keybindings.json`) | none | none |
| Herdr | none: a terminal workspace that runs other harnesses | none | none of its own; `herdr integration install` adds status hooks to other harnesses · verified |

Notes behind the table:

- OpenCode 2.4.2, with a throwaway home: `opencode serve` listed probe skills from the
  folders above (a linked skill folder included) and none from `.config/agents/skills`;
  its `debug config` run watched the same folders. The instruction rule is the binary's
  `opencode.config.instruction`: the first of `<config>/AGENTS.md` and
  `~/.claude/CLAUDE.md` that is a file.
- Pi 1.7.0, with a throwaway home and `pi --mode rpc` (`get_commands`): home skills load
  from `.pi/agent/skills` and `.agents/skills` (linked folders too), not `.claude/skills`
  or `.config/agents/skills`. Before this check Mixtape listed only the first, so it linked
  every skill into both folders on a machine with Codex, and Pi saw each one twice. A
  project's `.pi/skills` and `.agents/skills` load only once the project is trusted.
- Gemini CLI shares `~/.gemini` with Antigravity (`~/.gemini/config`,
  `~/.gemini/antigravity-cli`), so Mixtape takes Gemini CLI as set up when
  `~/.gemini/tmp` exists, which every Gemini CLI run makes and Antigravity doesn't.
  Antigravity's marker is `~/.gemini/config`, where all its standalone files live (verified on
  1.5.18); before, a login with only Gemini CLI counted as having Antigravity too. When T3 Code
  launches Antigravity with `--gemini-dir ~/.t3/userdata/providers/antigravity/<sha256(instanceId)>`,
  T3 symlinks `config/skills` and `config/mcp_config.json` from `~/.gemini/config/` but never links
  `config/hooks.json` or `config/AGENTS.md`, and deletes root `<hash>/AGENTS.md` when
  `~/.gemini/AGENTS.md` is absent. Mixtape detects Antigravity from either `~/.gemini/config` or
  valid symlink-free `.t3/userdata/providers/antigravity/<64-hex>/config/` profiles (up to 32) and
  reconciles `<hash>/config/hooks.json` (`0600` on creation), `<hash>/config/AGENTS.md`, and any
  existing regular `<hash>/config/mcp_config.json` (skipping symlinks already pointing to
  `~/.gemini/config/`), while never touching `<hash>/AGENTS.md`, `<hash>/config/skills`, or any
  private T3 profile state (`antigravity-acp/`, `usage-home/`, `t3-runtime-modes.json`,
  `config/config.json`, `config/projects/`). A project's skills load only in a trusted folder
  (`~/.gemini/trustedFolders.json`). Gemini expands `@<path>` imports in `GEMINI.md`.
  Two things a person should know (geminicli.com/docs): `context.fileName` renames the home
  file too, so with `["AGENTS.md"]` set Gemini never reads Mixtape's `GEMINI.md` link; and its
  memory tool saves personal memories into `~/.gemini/GEMINI.md`, which through Mixtape's link
  edits the local copy of the global file (mxtp puts the copy back on its next run, so
  such a memory is lost) or replaces the link with a file of its own (then reported as the
  owner's). A change to `skills.disabled` takes effect at Gemini's next start.
- Copilot CLI keeps its files in `$COPILOT_HOME` (default `~/.copilot`; Mixtape uses the
  default). It reads a project's `.claude/skills`, `.claude/agents`, `.claude/commands`
  and `CLAUDE.md` but none of Claude Code's home files.
- Cursor: the CLI reads Claude Code's, Codex's and Grok Build's folders always; the
  editor only with Settings → Agents → Third-Party Imports, which is on by default
  (cursor.com/docs/reference/third-party-hooks). `.grok/skills` is in the CLI's bundle,
  not in the docs. With Cursor's Sync Skills on, it moves what is in `~/.cursor/skills`
  into its synced storage, so Mixtape's links there would leave the machine; Mixtape links into
  that folder only when no other agent's links already reach Cursor (with Claude Code,
  Codex or Grok Build set up, it gets none). It loads a skill reached
  through two folders once (by real path), and goes by its folder name. With
  `XDG_CONFIG_HOME` set, the CLI keeps its config there instead of `~/.cursor`, so a
  login with only the CLI may have no `~/.cursor`.
- Kiro: the IDE and `kiro-cli` share `~/.kiro` (`KIRO_HOME` moves it). Whether it follows
  a linked skill folder or steering file isn't documented; skills in an untrusted
  workspace don't load.

## Slash commands and subagents

What `LAYOUTS` (`command_dirs`, `agent_dirs`) and `src/commands.rs` rely on. Checked
2026-11-28 against Claude Code 2.1.332, Codex CLI 0.172.0, OpenCode 2.4.2, Pi 1.7.0,
Antigravity CLI 1.5.19, Amp 0.0.1795867242, Muse Code 1.4.25 and Grok Build 1.0.92, each
with a throwaway home holding probe files (real files and links) unless the row says
otherwise. Home folders, in the harness's own order.

| Harness | Slash commands | Subagents |
|---|---|---|
| Claude Code | `.claude/commands`, one `<name>.md`: frontmatter `description`, `argument-hint`, `allowed-tools`, `model`, `disable-model-invocation`; the body takes `$ARGUMENTS`, `$ARGUMENTS[N]`, `$N`, and runs each `` !`command` `` before the prompt when `allowed-tools` lets it · verified (binary strings and embedded docs) | `.claude/agents`, one `<name>.md`: frontmatter `name`, `description`, `tools`, `model`, `permissionMode`, `hooks`, …; the body is the prompt · verified (binary strings); docs (code.claude.com/docs/en/sub-agents) |
| Codex | none: custom prompts (`~/.codex/prompts`) have no loader in 0.167.0 to 0.172.0; skills replaced them · verified (binaries) | `.codex/agents`, one `<name>.toml` with `name`, `description` and `developer_instructions` (each required, non-empty); a linked file loads, a `.md` there doesn't · verified (`codex debug prompt-input` lists the roles in its spawn tool) |
| OpenCode | `.config/opencode/commands` (also `command/`, nested folders): frontmatter `description`, `agent`, `model`, `subtask`; the body is the template, with `$ARGUMENTS`, `$N` and `` !`command` `` (its output is put in) · verified (binary: the scan pattern, which follows links, and the field schema); not seen listed, as 2.4.2's API listed no commands in a throwaway home | `.config/opencode/agents` (also `agent/`), one `<name>.md`: frontmatter `description`, `mode: subagent`; the body is the prompt. A linked file loads; a Claude-format file with `tools: Read, Grep` or `model: sonnet` is dropped without a word · verified (`opencode debug agents`) |
| Pi | `.pi/agent/prompts`, direct `<name>.md` children: frontmatter `description`, `argument-hint`; `$N`, `$@`/`$ARGUMENTS`, `${1:-default}`. A linked file loads and Claude's other keys are ignored · verified (`get_commands` over `pi --mode rpc`; docs shipped with 1.7.0) | none of its own: only an example extension reads `.pi/agent/agents` · verified (shipped docs) |
| Antigravity | none: workflows (`.gemini/config/global_workflows/*.md`) are deprecated and migrated to skills · verified (docs embedded in the binary) | not written: custom agents are an `agent.md` per folder (a project's `.agents/agents/<name>/agent.md`, or `agents/<name>.md` in a plugin) with `name`, `description`, `subagent`, `mainAgent` and `tools` in its own tool names; the home folder couldn't be confirmed (`agy agents` needs a sign-in) · verified (binary strings), home unconfirmed |
| Amp | none: commands come only from TypeScript plugins (`registerCommand`) · verified (binary) | none: custom agents come only from plugins · verified (binary) |
| Muse | not written: custom commands appear inside plugin bundles (`commands/<name>.md`); no home folder for them in 1.4.25 · verified (binary), home unconfirmed | not written: agent definitions must be reviewed before they are active, and no home folder was found · unconfirmed |
| Grok Build | `.grok/commands`, `.agents/commands`, `.claude/commands`, `.cursor/commands`, in Claude Code's format (listed as user-invocable skills); links load; `.grok/prompts` and `.codex/prompts` aren't read · verified (`grok inspect --json`) | `.grok/agents`, `.claude/agents`, in Claude Code's format; links load; `.agents/agents` and `.cursor/agents` aren't read · verified (`grok inspect --json`) |
| Cursor | not written yet; `~/.cursor/commands/*.md` and repo `.cursor/commands/*.md`, read by editor and CLI; also `.claude/commands` · docs (cursor.com/docs) / verified (CLI) | not written yet; `~/.cursor/agents/<name>.md` and repo `.cursor/agents/<name>.md` (YAML frontmatter + prompt); also `~/.claude/agents/`, `.claude/agents/` and `.grok/agents/`; `cursor-agent` CLI reads no home ones · docs (cursor.com/docs/subagents) / verified (CLI) |
| Gemini CLI | not written yet; `~/.gemini/commands/*.toml` and repo `.gemini/commands/*.toml` (`description`, `prompt` with `{{args}}` and `!{...}`) · docs (geminicli.com/docs) | not written yet; `~/.gemini/agents/<name>.md` and repo `.gemini/agents/<name>.md` (YAML frontmatter + system prompt) · docs (geminicli.com/docs) |
| Copilot CLI | not written yet; repo `.claude/commands/*.md` only · docs / verified (`copilot help config`) | not written yet; `~/.copilot/agents/<name>.md` (or `.agent.md`) and repo `.github/agents/` (also reads repo `.claude/agents/`) · docs (docs.github.com/en/copilot) / verified (`copilot help config`) |
| Kiro | none separate: `/` menu aggregates skills, steering files and agents · docs (kiro.dev/docs) | not written yet; `~/.kiro/agents/` and repo `.kiro/agents/` (`*.json` or `*.md` custom agent definitions) · docs (kiro.dev/docs) |
| T3 Code, Herdr, Claude Desktop | none: hosts / MCP-only desktop app | none: hosts / MCP-only desktop app |

What Mixtape does with these (decisions 0078 and 0079):

- A command or subagent is kept once, in Claude Code's format, at
  `<knowledge>/commands/<name>.md` and `<knowledge>/agents/<name>.md`. Where a harness reads
  that format (Claude Code, Grok Build, and Pi for commands), mxtp links the store file.
  Otherwise `mixtape_harness::commands` renders the harness's own file, mxtp writes it to
  its own folder (`~/.local/share/mixtape/sources/rendered/`) and links that, so every entry
  Mixtape makes in a harness folder is a link into its own folders, as for skills. An own
  file that holds the exact bytes of Mixtape's copy becomes the link; one that differs stays
  and is reported.
- The hub saves a subagent definition only when its frontmatter parses, its `name` equals the
  file's name and it has a `description` (`mixtape_fs::subagents::check`). Other keys
  (`tools`, `model`, `color`, `hooks`, …) are kept as written and shown.
- Rendering keeps only what carries over exactly. OpenCode gets `description` and the
  body; Codex gets `name`, `description` and the body as `developer_instructions`. A
  subagent whose `tools` limit it isn't rendered for OpenCode or Codex (their tool names
  differ, and dropping the limit would give it every tool); `model` is dropped (each
  harness names models its own way). What isn't rendered is reported.
- Folders are picked by `mixtape_harness::placement::solve`, as for skills: Grok Build reads
  Claude Code's folders, so one link can reach both. No harness has a per-command or
  per-subagent off switch, so an agent that reads a wanted agent's only folder is
  reported as stuck on.

## MCP servers

What `src/mcp/` writes for the local (stdio) servers in `<knowledge>/mcp.toml` (decision
0055). Paths are relative to `$HOME`. Mixtape writes a harness's file only when the harness
is set up for the login.

| Harness | File | Shape | Mixtape's entries | Source |
|---|---|---|---|---|
| Claude Code | `.claude/skills/mixtape-mcp`, a plugin folder Mixtape owns: `.claude-plugin/plugin.json` and `.mcp.json` | `{"mcpServers": {"<name>": {"type": "stdio", "command", "args", "env"}}}` | the whole folder; `plugin.json` names it `mixtape-mcp` with Mixtape's description, version `"<n>.0.0"` | verified (`e2e/lib/mcp-probe.mjs`, Claude Code 2.1.332): `claude -p /context` lists the plugin `mixtape-mcp@skills-dir` at version 1.0.0, the server `plugin:mixtape-mcp:<server>` connected, and the tool `mcp__plugin_mixtape-mcp_<server>__<tool>` |
| Claude Desktop | `Library/Application Support/Claude/claude_desktop_config.json` (macOS) or `.config/Claude/claude_desktop_config.json` (Linux) | `{"mcpServers": {"<name>": {"command", "args", "env"}}}` (stdio only) | zero foreign keys in `claude_desktop_config.json`; tracked via `~/.local/state/mixtape-client/claude-desktop-mcp.json` (name → fingerprint) | docs (modelcontextprotocol.io/quickstart/user): Claude Desktop reads and rewrites `claude_desktop_config.json`, so Mixtape preserves all user-owned servers and unrelated top-level keys |
| Codex | `.codex/config.toml` | `[mcp_servers.<name>]` with `command`, `args`, and `[mcp_servers.<name>.env]` | header lines end `# mixtape:<name>`, and mxtp's record `~/.local/state/mixtape-client/codex-mcp.json` (name → what it wrote) | verified (`e2e/lib/mcp-probe.mjs`, Codex 0.172.0): `codex mcp list` lists the table; `codex mcp add` keeps its command, args and env but drops the `# mixtape:` comments and any unknown key, so the record is what keeps it Mixtape's, and mxtp puts the mark back |
| OpenCode | `.config/opencode/opencode.jsonc` (never `opencode.json`, which OpenCode rewrites) | `"mcp": {"<name>": {"type": "local", "command": [cmd, ...args], "environment", "enabled": true}}` | one line each, ending `// mixtape:<name>` | docs (opencode.ai/docs/mcp-servers); not run |
| Pi | `.pi/agent/mcp.json` | `{"mcpServers": {"<name>": {"command", "args", "env"}}}` | names listed under top-level `"mixtape:mcpServers"` | verified (`e2e/lib/mcp-probe.mjs`, Pi 1.7.0): `pi mcp list` lists the server with the extra key present, and `pi mcp add` keeps the key |
| Antigravity | `.gemini/config/mcp_config.json` (may exist as an empty file, read as `{}`) | `{"mcpServers": {"<name>": {"command", "args", "env"}}}` | names listed under top-level `"mixtape:mcpServers"` | verified (`e2e/lib/mcp-probe.mjs`, Antigravity CLI 1.5.19): `agy mcp list` lists the server with the extra key present, and `agy mcp add` keeps the key (reordering keys) |
| T3 Code | `.t3/userdata/settings.json` | `{"mcpServers": {"<name>": {"enabled": true, "transport": {"type": "stdio", "command", "args", "env": [{"name", "value", "sensitive": false}]}}}}` (T3 Code's `McpServerVariable` defaults optional `"sensitive"` to `false` and re-serializes it on save) | zero foreign keys in `settings.json`; tracked via `~/.local/state/mixtape-client/t3-mcp.json` (name → fingerprint) | verified: T3 Code validates and rewrites `settings.json` with its own schema; Mixtape preserves all unrelated top-level settings untouched |
| Amp | later: `amp.mcpServers` in `.config/amp/settings.json` | `{"<name>": {"command", "args", "env"}}` | not written yet | docs |
| Muse | later: `mcpServers` in `.config/muse/settings.json` | Claude Code's `mcpServers` shape | not written yet | verified (file) |
| Grok Build | later: `[mcp_servers.<name>]` in `.grok/config.toml` | Codex's shape | not written yet | verified (file) |

Hub and remote servers (`kind = "hub"` and `"remote"`) reach an agent as the hub's
gateway, `<hub>/gateway/<name>`, with this login's gateway token read from a file mxtp
keeps in `~/.local/state/mixtape-client/gateway/` (0600): never the token itself, never an
upstream key. Only agents that read a token from a file get them.

| Harness | Entry | Token from | Source |
|---|---|---|---|
| Claude Code | `{"type": "http", "url", "headersHelper": "cat '<…>/headers.json'"}` | `headers.json`, `{"Authorization": "Bearer <token>"}` | verified (`claude mcp list`, Claude Code in a throwaway HOME against a local server that logs headers): connected, `Authorization: Bearer <token>` sent |
| OpenCode | `{"type": "remote", "url", "headers": {"Authorization": "Bearer {file:<…>/token}"}, "enabled": true}` | `token` | verified the same way: the server saw `Authorization: Bearer <token>` |
| Pi | `{"url", "headers": {"Authorization": "!cat '<…>/auth'"}}` | `auth`, `Bearer <token>` | verified the same way (`pi mcp list`: connected, one tool) |
| Claude Desktop | stdio bridge (`mxtp mcp-stdio` for `mixtape`, `mxtp mcp-stdio --server <name>` per server or `--server all` in unified mode) | `mxtp mcp-stdio` reads the 0600 gateway token file directly; zero secrets written to `claude_desktop_config.json` | Claude Desktop speaks stdio MCP locally |
| Codex, Antigravity, T3 Code | stdio proxy in unified mode (`mxtp mcp-proxy <mixtape\|all>`) | they take a bearer token only from their environment or written inline; `mxtp mcp-proxy` reads the 0600 gateway token file itself | checked with `codex mcp add --help`, `agy mcp add --help`, and T3 Code's `settings.json` schema |

Notes behind the table:

- Claude Code keeps user MCP servers in `~/.claude.json`, which it rewrites constantly, so
  an outside edit there is lost. Mixtape never writes that file. It only reads its top-level
  `mcpServers`: a server of the same name set up there by hand is reported ("also set up
  by hand in Claude Code; remove it there to avoid duplicates"), since the plugin's copy
  has other tool names and both would run.
- The plugin folder sits in `.claude/skills` but holds no `SKILL.md`, so no harness that
  reads that folder takes it for a skill; mxtp's skill links and the hub's harness scan
  skip it by name. `plugin.json`'s `version` goes up by one whenever the server list
  changes. A folder of that name that isn't Mixtape's (another `plugin.json`, or other
  files) is reported and left alone.
- Every format keeps the owner's entries. One with the same name as a Mixtape server stays
  as it is, gets no Mixtape copy beside it, and is reported. OpenCode's `opencode.json` is
  also read for such names, since OpenCode merges it with the `.jsonc`.
- `~/` and `$HOME/` at the start of a command, an argument, an env value or a `requires`
  path become the login's home when mxtp writes the entry; nothing else is expanded.
- T3 Code user themes and keybindings (zero-fork): when `~/.t3` exists, mxtp installs
  the built-in dual-mode `Mixtape` theme (`mixtape.json`, dark default with flat `variants.light`
  and Tactile Studio CSS) as a regular file plus any valid `<knowledge>/t3/themes/<slug>.json`
  files into `.t3/userdata/themes/` (owner themes override built-ins of the same slug;
  unmodified legacy `mixtape-light.json` / `mixtape-dark.json` files are cleaned up automatically).
  When `<knowledge>/t3/keybindings.json`
  exists and is a valid JSON array of objects, mxtp links it into
  `.t3/userdata/keybindings.json` without clobbering a divergent local file; when absent,
  any local `keybindings.json` is never touched. Machine-local T3 state
  (`providerInstances`, auth/tokens, `state.sqlite`, `attachments/`, `worktrees/`, `deviceHosts`,
  and private per-profile state such as `providers/antigravity/<hash>/antigravity-acp/`,
  `usage-home/`, `t3-runtime-modes.json`, `config/config.json`, and root `<hash>/AGENTS.md`) is
  never synced; only `<hash>/config/{hooks.json,AGENTS.md}` and existing regular
  `<hash>/config/mcp_config.json` inside validated 64-hex Antigravity profiles are reconciled.

## Hook formats

| Harness | Shape | Mixtape's entries | Events (Mixtape → harness) |
|---|---|---|---|
| Claude Code | `hooks → Event → [{matcher, hooks: [{type, command, timeout}]}]` | handler `command` ends in the shell comment `# mixtape:<name>` | session-start → `SessionStart`, user-prompt → `UserPromptSubmit`, pre-tool-use → `PreToolUse`, post-tool-use → `PostToolUse`, stop → `Stop` |
| Codex | same as Claude Code | same as Claude Code | same names as Claude Code |
| Muse | same as Claude Code | same as Claude Code | same names as Claude Code |
| Grok Build | same as Claude Code, one or more files per folder; `type` may also be `http` with a `url` | `.grok/hooks/mixtape.json`, holding only hooks Claude Code's copy doesn't already bring (decision 0026) | Claude Code's names plus `SessionEnd`, `PostToolUseFailure`, `PermissionDenied`, `StopFailure`, `Notification`, `SubagentStart`/`Stop`, `PreCompact`/`PostCompact` |
| Antigravity | `{"<hook name>": {Event: [...]}}`; tool events use matcher groups, others list handlers directly | top-level key `mixtape:<name>` | session-start → `SessionStart`, user-prompt → `PreInvocation`, pre-tool-use → `PreToolUse`, post-tool-use → `PostToolUse`, stop → `Stop` |
| Gemini CLI | Claude Code's shape under `hooks` in `settings.json`, which allows comments; `timeout` in milliseconds | same marker as Claude Code; the file is edited in place, so the owner's comments stay | session-start → `SessionStart`, user-prompt → `BeforeAgent`, pre-tool-use → `BeforeTool`, post-tool-use → `AfterTool`, stop → `AfterAgent` |
| Copilot CLI | `{"version": 1, "hooks": {Event: [{type, command, matcher, timeoutSec}]}}`, one or more files per folder | `.copilot/hooks/mixtape.json`, Mixtape's own file, with Claude Code's marker | Claude Code's names, which Copilot accepts as aliases of its own (`preToolUse`, …) |
| Cursor, Kiro | see the notes | none: Mixtape writes no hooks for them yet | — |

Notes behind the table:

- Claude Code runs a `command` without `args` through `sh -c` ("shell form"), so a
  trailing `# …` is a comment. Its docs list the handler fields (`type`, `command`,
  `args`, `shell`, `timeout`, `if`, `statusMessage`, `once`, …) but don't say whether
  unknown keys are accepted, and an invalid entry is skipped with a Settings Warning,
  so Mixtape adds no extra keys. Source: code.claude.com/docs/en/hooks and /settings.
- Codex reads `$CODEX_HOME/hooks.json` (also `[hooks]` inline in `config.toml`; Mixtape
  uses the JSON file only). Hooks not from managed config must be trusted before they
  run; the trust record is a hash under `hooks.state` in `config.toml`, so a changed
  Mixtape hook needs the user to trust it again. Source: learn.chatgpt.com/docs/hooks
  (formerly developers.openai.com/codex/hooks) and the 0.172.0 binary.
- Antigravity runs `command` via `sh -c`, with timeout in seconds (default 30). Its
  hook stdin/stdout payloads are camelCase protojson, not Claude Code's, so a script
  written for one harness doesn't necessarily work in the other. Its tool names differ
  too (`run_command`, not `Bash`), so a Claude-style matcher won't match there.
  `PreInvocation` fires before each model invocation in a turn (`invocationNum` is `0`
  on the first model call of a turn and `1..N` after tool calls), so scripts should gate
  turn-level reminders on `invocationNum == 0`. Source: the docs embedded in the 1.5.18
  binary.
- Grok Build: every path above is from `grok inspect --json` on 1.0.92 with a throwaway
  home holding probe files (linked skill folders and a linked `AGENTS.md` included), plus
  the user guide it unpacks into `~/.grok/docs/` and docs.x.ai/build. It reads no
  `~/.grok/GROK.md`, `~/.codex/skills` or `~/.config/agents/skills`. Project skills,
  instructions and hooks load only once the folder is trusted (`~/.grok/trusted_folders.toml`).
  Hook `timeout` is in seconds, default 5; Claude tool names in a `matcher` are mapped to
  Grok's. Whether it expands Claude's `@<path>` imports was not established, as that needs
  a signed-in session; its docs don't mention them.

## Skill switches

What `src/switches/` writes so an agent that reads a skill's folder leaves the skill
alone (decision 0027). Paths are relative to `$HOME` (home) or the repo root (repo); where
two files are listed, they are in the agent's precedence order: the first that exists is
edited, and the first is created when neither does (`SwitchFile::create`). "T3" is
the owner's T3 Code (`apps/server/src/skills/*SkillSettings.ts`, branch
`feat/skills-instructions`), which checked these against the CLIs it names.

| Harness | File | Setting | Mixtape's entries | Source |
|---|---|---|---|---|
| Claude Code | home `.claude/settings.json`; repo `.claude/settings.local.json` | `"skillOverrides": {"<folder name>": "off"}` | names listed under top-level `"mixtape:skillOverrides"` | verified: `claude doctor` on 2.1.332 accepts the extra key, reads the repo's local file and rejects a value outside `on`, `name-only`, `user-invocable-only`, `off`; docs (skills, settings); T3 |
| Codex | home `.codex/config.toml`, for home and project skills alike | `[[skills.config]]` with `path = "<dir>/SKILL.md"` (or, home only, `name = "<name>"`) and `enabled = false` | header line ends `# mixtape:<name>` | verified: 0.172.0 app-server `skills/list` with a throwaway `CODEX_HOME` |
| OpenCode | home `.config/opencode/opencode.jsonc`, else `.config/opencode/opencode.json`; no repo file | `"permission": {"skill": {"<name>": "deny"}}` | entry line ends `// mixtape:<name>` | verified: `opencode debug config` on 2.4.2 with a throwaway home reads Mixtape's edited `.jsonc` golden file and a `.json` Mixtape created, comments and all, with the rules in file order, and leaves both files as they were; OpenCode source (`config/config.ts`, `config/paths.ts`, `config/parse.ts` at 4ac0d9c3d1); docs (opencode.ai/docs/skills); T3 checked opencode 1.18.31 |
| Pi | home `.pi/agent/settings.json`; no repo file | `"skills": ["-skills/<name>/SKILL.md"]` | names listed under top-level `"mixtape:skills"` | verified: `pi --mode rpc` (`get_commands`) on 1.7.0 with a throwaway home disables skills in both `~/.pi/agent/skills` and `~/.agents/skills` and accepts `"mixtape:skills"`; Pi source (`core/package-manager.ts`, `core/settings-manager.ts` at 43d3763991); docs (pi.dev/docs/latest/settings); T3 |
| Gemini CLI | home `.gemini/settings.json`; no repo file | `"skills": {"disabled": ["<name>"]}`, any letter case (`setDisabledSkills` lowercases) | names listed under top-level `"mixtape:skills"` | verified: `gemini skills list` on 0.71.1 with a throwaway home marks a listed name `[Disabled]` (by the `name` in its header, not its folder) and accepts the extra key; `gemini skills disable --scope user` and `enable` keep the key and the owner's comments |
| Copilot CLI | home `.copilot/settings.json`; no repo file | `"disabledSkills": ["<name>"]}`, any letter case | names listed under top-level `"mixtape:disabledSkills"` | verified: `copilot skill list` on 1.0.117 with a throwaway home marks a listed name `(disabled)` and reads a file with comments and trailing commas; `copilot skill disable` and `enable` keep the extra key but drop comments and sort the keys |
| Antigravity, Amp, Muse, Grok Build, Cursor, Kiro | none | no per-skill setting in their docs (T3 found the same for Antigravity and Grok); Cursor's bundle has none (its editor's skill toggles aren't in a file); Kiro's `permissions.yaml` has a `skill` capability whose matching isn't documented | reported as `stuck_on` | docs; T3; Cursor's bundle |

Every format marks Mixtape's entries in the file itself, so mxtp needs no record of its
own of what it switched off, and an owner's entry made before Mixtape wanted the same skill
off is never taken for Mixtape's. An entry of the owner's
for a skill, on or off, is left as it is and Mixtape adds none beside it.

Notes behind the table:

- Claude Code names a skill by its folder, not the `name` in its header (T3, checked on
  the CLI). Its settings files are strict JSON (docs: "a `//` comment or a trailing comma
  is a syntax error"), which is why Mixtape can't mark an entry with a comment and keeps a
  list instead. One unknown value makes Claude drop the whole `skillOverrides` map, so
  Mixtape refuses a file holding one. Not verified: that Claude Code keeps the extra key
  when it rewrites a settings file itself (the `/skills` menu writes
  `.claude/settings.local.json`); if it ever drops it, Mixtape's entries read as the
  owner's and stay off until removed by hand.
- Codex, checked on 0.172.0 with a throwaway home: a path entry and a name entry each
  switch the skill off; a `path` through a link to the skill's real folder works (Codex
  resolves it); its own `skills/config/write` keeps the `# mixtape:` header comments. The
  last entry naming a skill wins (T3). A project's `.codex/config.toml` is not read for
  skill rules in an untrusted project (T3), so a project's skills are switched off by
  their absolute path in the home file. A name entry would switch off every skill of that
  name, so Mixtape writes one only for a home skill whose path it wasn't given. Home and
  project switches share the file, so it is rendered once with every skill off there,
  each a `SwitchOff` carrying the `SKILL.md` path Codex loads: Mixtape's tables are told
  apart by exact path (or name), so two projects' `deploy`, or a global one and a
  project's, are switched separately. An owner's `path` entry covers only the skill at
  that exact path; an owner's `name` entry covers every skill of that name.
- OpenCode reads `opencode.json` and `opencode.jsonc` as JSONC (comments and trailing
  commas allowed), in the global folder `config.json`, `opencode.json`, then
  `opencode.jsonc`, merging `permission` objects; rules are evaluated last-match-wins
  (T3, from `permission/index.ts`), so Mixtape adds its entries at the end. OpenCode creates
  `opencode.jsonc` for a new global config, edits a `.jsonc` in place (keeping comments)
  but rewrites a global `.json` with `JSON.stringify` when it saves settings itself;
  that would drop Mixtape's `// mixtape:` marks, leaving its entries to read as the owner's.
  So Mixtape edits the `.jsonc` when both exist (it is merged last, so its rules win) and
  creates a `.jsonc` when neither does.
  It adds a `$schema` line to any config file lacking one, so a file Mixtape creates
  already has it, after a comment saying Mixtape made it. The rule key is the `name` in
  the skill's header, not its folder (T3). A repo's `opencode.json` is usually tracked
  and shared, so Mixtape writes no repo file.
- Gemini CLI and Copilot CLI both rewrite their `settings.json` when the owner switches a
  skill in their own UI. Gemini keeps comments but moves a comment on a list item to
  another item; Copilot drops them all. So Mixtape can't mark its list entries with a
  comment, and lists them under its own key, as for Pi. Mixtape edits the file in place
  (`src/jsonc.rs`), so the owner's comments survive Mixtape's own edits. Gemini's workspace
  `.gemini/settings.json` and Copilot's `.github/copilot/settings.json` are usually
  committed, so Mixtape has no repo switch for either.
- Pi applies the global `skills` list to skills found in `~/.pi/agent/skills` and
  `~/.agents/skills`, matching an exact `-`/`+` entry against the skill's `SKILL.md` or
  folder, relative to either base or absolute; `-` beats `+`. It reads the file with
  `JSON.parse` and, when saving, rewrites only the fields it changed, keeping other keys.
  `PI_CODING_AGENT_DIR` moves the folder (not handled by Mixtape). A repo's
  `.pi/settings.json` is usually committed, so Mixtape has no repo switch for Pi.

- Gemini CLI, checked on 0.71.1 with a throwaway home: `gemini hooks migrate --from-claude`
  wrote what it makes of Claude Code's hooks, which is the map above, `timeout` × 1000, and
  Claude tool names in a `matcher` replaced word by word from its `TOOL_NAME_MAPPING`
  (`Bash` → `run_shell_command`, `Edit` → `replace`, `Read` → `read_file`, `Write` →
  `write_file`, `Glob` → `glob`, `Grep` → `grep`, `LS` → `ls`). Mixtape applies the same
  table except the last two, which name no Gemini tool: the bundle's `GREP_TOOL_NAME` is
  `grep_search` and `LS_TOOL_NAME` is `list_directory`, so Mixtape maps to those. It
  runs a `command` with `bash -c` (`getShellConfiguration` in its bundle), so the trailing
  comment is safe. It doesn't read Claude Code's settings itself. `settings.json` is read
  with comments stripped but no trailing commas (a trailing comma is a startup error), and
  Gemini rewrites it with `comment-json`, keeping comments and unknown keys. Hooks are on
  unless `hooksConfig.enabled` is false; a project's hooks run only in a trusted folder.
- Copilot CLI, from `copilot help hooks` and `copilot help config` on 1.0.117 and
  docs.github.com/en/copilot/reference/hooks-configuration: hook files are any `*.json` in
  `~/.copilot/hooks/`, and Claude Code's event names are accepted as aliases. A command
  runs in `bash` on Linux and macOS, so the trailing comment is safe. `timeoutSec` is in
  seconds, default 30. It reads a repo's `.claude/settings.json` hooks but not
  `~/.claude/settings.json`, so the home copy doesn't run twice. Not run: hooks fire only
  in a signed-in session. A hook written for Claude Code is not guaranteed to behave the
  same there (debt, as for Antigravity's tool names): Claude's tool names in a matcher are
  documented only for `PreToolUse` (`postToolUse` matches `^(?:pattern)$` against Copilot's
  own names, such as `bash|edit`, so `Edit|Write` may never match); the payload under
  Claude's names is the "VS Code compatible" one, not Claude's exactly; a decision is read
  from a top-level `permissionDecision`; and a `UserPromptSubmit` command hook's output is
  dropped. Exit code 2 blocks in both. `mixtape:disabledSkills` shows as one entry under
  Problems in Copilot's `/settings`, as a key it doesn't know.
- Cursor: the CLI's bundle validates `{"version": 1, "hooks": {event: [{command, matcher,
  timeout}]}}` with its own event names (`sessionStart`, `beforeSubmitPrompt`,
  `preToolUse`, `postToolUse`, `stop`, …), and also runs the hooks in `~/.claude/settings.json`,
  dropping one only when its command string equals a Cursor hook's; its docs say the editor
  loads Claude Code's hooks as well, and that "all matching hooks from every source run".
  Mixtape writes none there, as for Grok Build at first (decision 0022): Cursor already runs
  the hooks Mixtape writes for Claude Code, a second copy would run twice, and the bundle can also run a command as `<command> <<'EOF'`,
  where Mixtape's trailing `# mixtape:` comment would comment out the input; which form the
  editor uses isn't known. Its comment stripping also cuts any `//` inside a string.
- Kiro: `{"version": "v1", "hooks": [{name, trigger, matcher, action: {type: "command",
  command}, timeout}]}` in `~/.kiro/hooks/*.json`, any file name (kiro.dev/docs/hooks).
  Mixtape could keep its own `mixtape.json` there and mark its hooks by `name`, but global hooks
  are documented only for Kiro CLI V3, Kiro's tool ids differ (`execute_bash`,
  `read_file`), and which shell runs a command isn't documented, so Mixtape writes none yet.

## Who reads which instruction file

What `src/readers.rs` (`READERS`) holds: the files each agent reads in a project's top
folder and in the login's home, and how it picks when several exist. **All**: every file
that exists loads. **First**: only the first existing name loads, so a later name is
skipped while an earlier one exists. Mixtape joins the global `AGENTS.md` at the home file
named under "Global joins" (a link, or for Claude Code an `@<path>` import). Claude Code's
`@path` import is the only one that inlines another file. Most selection rules come from
the owner's T3 Code table (`AgentInstructionFiles.ts`, T3 Code PR 17515), which cites each
agent's docs and source; marked here as `T3 table` with that source.

| Agent | Project files (in order) | Home files | Global joins | Source |
|---|---|---|---|---|
| Claude Code | All: `CLAUDE.md`, `.claude/CLAUDE.md`, `CLAUDE.local.md`; `AGENTS.md` and `.claude/AGENTS.md` only as its AGENTS.md setting says | `.claude/CLAUDE.md` | import | code.claude.com/docs/en/memory (T3 table); the setting verified in the 2.1.332 binary (below) |
| Codex | First: `AGENTS.override.md`, `AGENTS.md` | First non-empty: `.codex/AGENTS.override.md`, `.codex/AGENTS.md` | link | learn.chatgpt.com/docs/agent-configuration/agents-md and codex `core/src/agents_md.rs` (T3 table) |
| OpenCode | First: `AGENTS.md`, then `CLAUDE.md` | `.config/opencode/AGENTS.md`; without it, `.claude/CLAUDE.md` (imports not followed) | link | opencode.ai/docs/rules and `session/instruction.ts` (T3 table); the 2.4.2 binary's `opencode.config.instruction` (verified) |
| Pi | First: `AGENTS.override.md`, `AGENTS.md`, `AGENTS.MD`, `CLAUDE.md`, `CLAUDE.MD` | the same five names in `.pi/agent/` | link | pi `docs/configuration.md` and `core/resource-loader.ts` (T3 table) |
| Antigravity | All: `AGENTS.md`, `GEMINI.md`, `.agents/AGENTS.md`, `.agents/GEMINI.md` | `.gemini/config/AGENTS.md` | link | antigravity.google/docs/rules (T3 table); home file verified (above) |
| Amp | First: `AGENTS.md`, `AGENT.md`, `CLAUDE.md` | All: `.config/amp/AGENTS.md`, `.config/AGENTS.md` | link | ampcode.com/docs (AGENTS.md) · docs |
| Muse | First: `AGENTS.md`, `CLAUDE.md` | `.config/muse/AGENTS.md` | link | Muse Code 1.4.25 (names verified; that it picks the first is from its layout, not checked) |
| Cursor | All: `AGENTS.md`, `CLAUDE.md`, `CLAUDE.local.md` (and `.cursor/rules/*.mdc`), in every folder from the project up | none: User Rules are in the editor's settings | none | the `cursor-agent` 2026.11.22 bundle (verified); cursor.com/docs/rules · docs |
| Gemini CLI | All: `GEMINI.md` (or the names in `context.fileName`), from the project up to its root, and below it | `.gemini/GEMINI.md` | link | its bundled `docs/reference/configuration.md` and `DEFAULT_CONTEXT_FILENAME` in 0.71.1 (verified) |
| Copilot CLI | All: `AGENTS.md`, `CLAUDE.md`, `.claude/CLAUDE.md`, `GEMINI.md`, `.github/copilot-instructions.md` (and `.claude/rules/`, `.github/instructions/`) | `.copilot/copilot-instructions.md` | link | `copilot help config` on 1.0.117 (verified) |
| Kiro | All: `AGENTS.md` (and `.kiro/steering/*.md`) | `.kiro/steering/AGENTS.md`, with every other `*.md` there | link | kiro.dev/docs/steering · docs |
| Grok Build | All, except files git ignores: `Agents.md`, `Claude.md`, `CLAUDE.md`, `CLAUDE.local.md`, `AGENT.md`, `AGENTS.md`, `.claude/CLAUDE.md`, `.claude/CLAUDE.local.md` | All: `.grok/AGENTS.md`, `.grok/Agents.md`, `.grok/CLAUDE.md`, and always `.claude/CLAUDE.md` | link | `grok inspect` on 1.0.92 (verified, above) and grok-build `xai-grok-config/src/compat.rs` (T3 table) |

Claude Code's AGENTS.md setting: `pluginConfigs["cc-plugin-agents-md@builtin"].options.instructionFiles`
in `~/.claude/settings.json` (ignored in project settings), one of `claude-md-or-agents-md`
(the default: AGENTS.md only where a project has no CLAUDE.md, `.claude/CLAUDE.md` or
`CLAUDE.local.md`), `claude-md-and-agents-md` (beside them), `claude-md` (never) and
`managed-only`. Before 2.1.285 the plugin was `agents-md@builtin`; later versions read
either, so Mixtape keeps a legacy entry that has a value in step. Claude Code reads AGENTS.md
at all from 2.1.277. Source: the T3 table's `ClaudeInstructionSetting.ts` (citing
code.claude.com/docs/en/memory, "Choose which instruction files load"); the plugin name,
the `instructionFiles` option and the four values verified in the strings of the Claude
Code 2.1.332 binary, which describes it as "AGENTS.md as project instructions: by default
loaded where the project has no CLAUDE.md; by its instructionFiles option, loaded beside
CLAUDE.md, left out, or with the project instructions dropped". The `@builtin` suffix is
from the T3 table only.

Not checked: whether Amp reads both of its home files (mxtp links both, which would
load the global file twice), and whether Grok Build expands Claude's `@<path>` imports in
`~/.claude/CLAUDE.md` (the table assumes not, so Grok reaches Global only through a link).
