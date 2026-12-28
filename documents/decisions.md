# Decisions

## 0001 · 2026-11-26 · One project owns everything
Mixtape manages skills, instructions, memory and MCPs itself, MCP gateway included. No
Toolport or other tool alongside it; Toolport supplied ideas only. A forked T3 Code was
ruled out because custom builds broke stock updates. Obsidian alone was ruled out because
it edits only the local machine.

## 0002 · 2026-11-26 · Hub plus local copies
A hub holds the git store; each machine gets local copies so harnesses
keep working when the hub is down.

## 0003 · 2026-11-26 · Project skill edits commit to main
Edits to a project's skills are committed straight to that repo's `main`. Note: in repos
where `main` auto-deploys, an edit goes live at once.

## 0004 · 2026-11-26 · "Every login" means both
Every user account on every machine gets the setup (including service accounts that run agents),
and harness sign-ins are tracked too.

## 0005 · 2026-11-26 · Rust
Hub and client are Rust single binaries for x86_64 and aarch64. UI is server-rendered
(axum + askama + htmx) to keep one language.

## 0006 · 2026-11-26 · Design direction
Classic, maximalist, serif: Cinzel titles, EB Garamond body, IBM Plex Mono for paths and
status; limestone ground, ink, verdigris accent, gilt ornament, oxblood for problems;
Hermes Agent's structure (rules, spaced uppercase labels, numbered entries, grain),
not its colours. See `documents/design.md`.

## 0007 · 2026-11-27 · Hexagonal architecture; the user's passkey signs releases
A pure `mixtape-core` with ports, adapter crates, and two composition roots (`mixtape-hub`,
`mixtaped`). Releases are signed by the user's passkey, not by a key the hub holds, so a
compromised hub cannot push changes to machines. The hub can run on any machine;
clients learn its address at pairing. A local desktop app (Tauri) edits local files and
sends global edits to the hub as proposals. See `architecture.md`.

## 0008 · 2026-11-27 · Memory goes straight to git
Agents keep writing memory directly to git; the scanner flags but doesn't block. A
setting lets a user require a release for memory too.

## 0009 · 2026-11-27 · Local stdio MCP servers only from a signed release
A machine starts a local (stdio) MCP server only if it arrived in a release the user
signed. Hub-only was ruled out because servers that need local files, a browser or git
couldn't work.

## 0010 · 2026-11-27 · Hooks are in scope
Mixtape manages harness hooks alongside skills, instructions, memory and MCPs: one hook
definition, rendered into each harness's own hook config by its adapter, global or per
project. Hooks run commands on the machine, so like local MCP servers they reach a
machine only through a signed release, and the scanner flags every hook change.

## 0011 · 2026-11-27 · One `hook.toml` per hook
A hook is a folder (`hooks/<name>/` in the knowledge repo, `.agents/hooks/<name>/` in a
project) holding its script and a `hook.toml`: `description`, `event` (Mixtape's own names:
`session-start`, `user-prompt`, `pre-tool-use`, `post-tool-use`, `stop`), optional
`matcher`, `run` (a file in the folder, never a path out of it), optional `timeout` and
optional `harnesses`. Each harness adapter maps the event to the harness's own name and
skips harnesses that lack it. TOML because it's strict and already used for `mcp.toml`.

## 0012 · 2026-11-27 · Phase 1 access through `tailscale serve`
The hub listens only on a Unix socket (mode 0600 in a 0700 folder). `tailscale serve`
gives it HTTPS on the ts.net name and sets `Tailscale-User-Login`; the hub admits only
the logins in its config. Passkey sign-in, CSRF tokens and cookies arrive with editing in
phase 2, when there is something to protect beyond reading. Recorded as debt.

## 0013 · 2026-11-27 · The fifth harness is Antigravity
The Google harness Mixtape manages is Antigravity (`antigravity`), not the Gemini CLI. Its
folders come from T3 Code's Antigravity driver: skills in `~/.gemini/config/skills` and
`~/.gemini/antigravity-cli/skills`, instructions in `~/.gemini/config/AGENTS.md`, project
skills in `.gemini/skills`, `.agents/skills` and `.agent/skills`.

## 0014 · 2026-11-27 · Screens follow the T3 Skills information design
Skills, Instructions and Memory show one scope at a time ("Showing [Global or a project]
on [machine]"); a project scope lists the project's items first, then Global. Rows are one
line plus a truncated description. Agents appear as brand marks only when they have the
item, or as one gilt sparkles mark when every agent does; detail opens inline. Machines
list machines, each with a row per agent. Project memory is the agent's own per-repo notes
(Claude Code's `~/.claude/projects/<repo>/memory`), shown read-only.

## 0015 · 2026-11-27 · Flat engraved medallion logo (superseded by 0064)
Replaced the placeholder SVG armillary sphere with a flat 2D maximalist engraved medallion
inspired by a crouching verdigris statue holding a gilt armillary sphere inside a
Greek-key ring with acanthus and star corners. Master multi-size PNGs live in `assets/logo/`
(for desktop/Tauri packaging and launcher icons); `mixtape-web` embeds quantized web assets
at `crates/mixtape-web/static/logo.png` and `favicon.png`.

## 0016 · 2026-11-27 · Editing behind passkeys; commit, push optional
Skills, store memory notes and instruction files can be edited in the hub. The owner chose
passkeys before the first write (replacing 0012's Tailscale-only access for changes):
reading still needs only the owner's Tailscale login, while any change also needs a passkey
session (`__Host-` cookie, `SameSite=Strict`), its CSRF token and a same-origin request. The
first passkey is enrolled with a one-time setup code the hub writes to its own log.
Each save checks the file hasn't changed since it was opened and has no other uncommitted
changes, writes it atomically inside the repo (never through a link), and commits exactly
that file with hooks disabled; a failed commit restores the old text. Project repos must be
on `main` (0003). Saving commits only by default; a setting pushes after each save, except
the public skills repo, which is always pushed by hand after a privacy check. Agents' own
per-repo memory stays read-only because it isn't in git.

## 0017 · 2026-11-27 · Public site is static, on Cloudflare
The landing page (`site/`) is one static HTML page in the hub's design language, with no
script. It leads with the problem (each agent keeps its own copy of the setup, so copies
drift), then shows the fix. It is served by a Cloudflare Worker (assets
only; moved to `mixtapeai.dev` in decision 0065), so it never depends on a home machine. Deploy: `npx wrangler
deploy` from `site/` with Cloudflare credentials in the environment. Fonts, grain, key and
logo are copies of `mixtape-web`'s; change both together. The zone caches static files for
hours, so rename an asset rather than editing it in place.

## 0018 · 2026-11-27 · First passkey without a code
The log setup code from 0016 is gone. While a hub has no passkey, an allowed Tailscale login
can create the first one from the browser for 30 minutes after the hub starts
(`first_run_minutes`, 0 turns it off); finishing re-checks, so first run is claimed once.
Otherwise, and to recover lost passkeys, `mixtape-hub setup` on the hub prints a link and QR
code that work once for 15 minutes; the state folder keeps only the token's hash. Running
it needs the hub machine, which is the trust the owner already has. Each passkey records
how it was added. `deploy/install.sh` installs the hub and opens a setup link.

## 0019 · 2026-11-27 · Releases, pairing and the client API
A release is a JSON manifest: a number, the hub's origin, each store repo's git remote,
commit and tree, and the owner's passkey public keys. The hub serialises it once; the
owner's passkey signs SHA-256 of those exact bytes as an ordinary WebAuthn assertion whose
challenge is the digest (user verification required). The hub checks the signature with
the same verifier clients use (`mixtape-verify`) before storing it, and numbers are never
reused. Clients trust the keys they got at pairing, and a new key set only once a release
signed by an already-trusted key carries it. They fetch content from the git remotes,
which are untrusted storage: what counts is the pinned tree. Pairing: the signed-in owner
gets a one-time code (15 minutes) and runs `mixtaped pair <hub> <code>` on the machine; the
client gets its own token (stored on the hub only as a hash). Clients call `/api/release`
and `/api/report` with that token, behind the same Tailscale login check as the UI.

## 0020 · 2026-11-27 · How Mixtape writes harness files
`mixtape-harness` holds one pure function per format (current bytes + desired entries → new
bytes), golden-tested on synthetic configs, with a facts table (`HARNESSES.md`) marking
each path as verified on an installed harness or taken from docs. Hooks: Claude Code
(`settings.json`) and Codex (`hooks.json`) get one matcher group per Mixtape hook whose
command ends in a shell comment `# mixtape:<name>`, so Mixtape can find and update only its
own entries; Antigravity (`~/.gemini/config/hooks.json`) uses keys named `mixtape:<name>`.
OpenCode and Pi have hooks only as code plugins, so Mixtape doesn't write them. Mixtape never
writes Codex's hook trust record: approving a new hook stays the owner's step in Codex.
Skill links and instruction files only ever change links into roots Mixtape manages; a
user's own folder or file is reported as a conflict, never overwritten.

## 0021 · 2026-11-27 · Amp and Muse are harnesses; Herdr is a host
Mixtape adds Amp (`amp`), Muse Code (`muse`) and Herdr (`herdr`). Paths are relative to the
login's home; "repo" means inside a project.
- **Amp**, from its manual (ampcode.com/docs: Skills, AGENTS.md, Configuration, MCP,
  Plugins; Nov 2026) and the CLI's strings. Skills, in Amp's precedence order:
  `~/.config/agents/skills` (where `amp skill add --global` installs), `~/.agents/skills`,
  `~/.config/amp/skills`, `~/.claude/skills`; repo `.agents/skills` then `.claude/skills`.
  Instructions: both `~/.config/amp/AGENTS.md` and `~/.config/AGENTS.md`; in a repo
  `AGENTS.md`, else `AGENT.md` or `CLAUDE.md`. MCP: `amp.mcpServers` in
  `~/.config/amp/settings.json` (or `.jsonc`) and the repo's `.amp/settings.json`, which
  needs approval; a skill can also carry an `mcp.json`. Hooks: none Mixtape can render.
  Amp's event handlers are TypeScript plugins (`~/.config/amp/plugins/`, repo
  `.amp/plugins/`), which are code, not a command config. Memory: none local; personal and
  workspace skills live in Amp-hosted git repos outside Mixtape. Not checked against a live
  install, because every Amp command needs a sign-in.
- **Muse Code** (Meta), checked against Muse Code 1.4.25 itself with a throwaway home: what
  `muse skills list --json` found, which probe files reached a session, what
  `muse mcp add` wrote, and which hooks ran. Skills: `~/.config/muse/skills`,
  `~/.agents/skills`, `~/.claude/skills`, `~/.codex/skills`; repo `.agents/skills`,
  `.claude/skills`, `.codex/skills`. Instructions: `~/.config/muse/AGENTS.md`; in a repo
  `AGENTS.md`, else `CLAUDE.md`. MCP: `mcpServers` in `~/.config/muse/settings.json`
  (entries carry `type: stdio` or a URL) and the repo's `.mcp.json`. Hooks: `hooks` in
  that same settings.json, in Claude Code's shape and event names, so the existing reader
  covers them. Memory: `MEMORY.md` indexes in three scopes; project memory is
  `<repo>/.agents/memory/`. Where the two personal scopes are kept was not established. An
  untrusted repo's rules, skills and MCP servers are skipped until the user trusts it.
- **Herdr** is a terminal workspace that runs the other agents (`herdr --help`, its
  `config.toml`), so it is modelled like T3 Code: a marker (`~/.config/herdr`) and no files
  of its own. Its `herdr integration install <agent>` adds a status hook to other
  harnesses' configs, which Mixtape sees as hooks outside Mixtape.

Marks: Amp's and Muse's one-colour icons from the Agent Client Protocol registry; Herdr gets
a monogram like T3 Code. `Layout` has no MCP or memory fields yet; phase 4 adds MCP paths.

## 0022 · 2026-11-27 · Grok Build is a harness
Mixtape adds xAI's Grok Build (id `grok`, command `grok`). Its `--help`, docs.x.ai/build and
its ACP registry entry all call it Grok Build; "Grok Bot" is a different xAI product. Checked against Grok Build 1.0.92
with a throwaway home: what `grok inspect --json` found from probe files, with and without
folder trust, and what `grok mcp add` wrote. Paths are relative to the login's home.
- Skills: `~/.grok/skills`, `~/.agents/skills`, `~/.claude/skills`, `~/.cursor/skills`; in a
  repo the same four folders, walked up to the repo root. Linked skill folders load.
- Instructions: `~/.grok/AGENTS.md`, `Agents.md` and `CLAUDE.md`, every `*.md` in
  `~/.grok/rules/`, and Claude Code's `~/.claude/CLAUDE.md` and `~/.claude/rules/`. In each
  directory from the repo root down it loads every one of `AGENTS.md`, `Agents.md`,
  `AGENT.md`, `CLAUDE.md`, `Claude.md` and `CLAUDE.local.md`, not the first. Mixtape links
  `~/.grok/AGENTS.md`, which a link satisfies. Whether Grok expands the `@` import Mixtape
  puts in `CLAUDE.md` is unknown (that needs a signed-in session), so the global file may
  reach a session twice on a machine that also has Claude Code.
- Hooks: a folder, `~/.grok/hooks/*.json` (repo `.grok/hooks/`, trusted folders only), each
  file in Claude Code's shape, plus Claude Code's and Cursor's hook files. `Layout`'s
  `hook_config` may now name a folder; the reader reads its JSON files in name order. Mixtape
  doesn't write there: Grok already runs the hooks Mixtape puts in `~/.claude/settings.json`,
  and a second copy would run twice. A machine with Grok but no Claude Code, or a hook
  limited to `grok`, therefore gets no Mixtape hook yet.
- MCP: `[mcp_servers.<name>]` in `~/.grok/config.toml` (`command`/`args` or `url`, with
  `enabled = true`), which `grok mcp add` writes; `--scope project` writes the repo's
  `.grok/config.toml`. It also loads `~/.claude.json`, `.cursor/mcp.json` and a repo's
  `.mcp.json`. OAuth tokens sit in `~/.grok/mcp_credentials.json`.
- Memory: off by default; when on, Markdown topics under `~/.grok/memory-v2/` (`global/`
  and `workspaces/<project>-<hash>/`). Docs only.

Mark: the one-colour `grok-build.svg` from xAI's Agent Client Protocol registry entry.

## 0023 · 2026-11-27 · How mixtaped applies a release
`mixtaped` (crate `mixtape-client`) runs as each OS account, from a systemd user timer every
10 minutes (every minute since decision 0042), never as root. Each run: fetch
the latest signed release, check it against the
keys trusted at pairing (or carried by an applied release), refuse rollbacks and reused
numbers, fetch every pinned repo into `~/.local/share/mixtape/sources/` and check each tree
before checking any out, then plan and apply: skill links in one folder per harness (a
harness that already reads a linked folder gets nothing more, so no skill appears twice),
the global `AGENTS.md` linked or, for Claude Code, imported once in `CLAUDE.md` (an older
import pointing into a managed root is replaced, not duplicated), and Mixtape's hooks in
each harness's own hook file. Only entries in roots Mixtape manages are changed; `adopt`
roots in `client.toml` let it take over links made by earlier scripts. New keys and the
release number are saved only after everything applied. With the hub unreachable nothing
changes, so harnesses keep working from the local copies. On a machine running mixtaped,
`~/Knowledge/bin/sync` must stop calling `link-agents`, or both would manage the same links.

## 0024 · 2026-11-27 · Save sends; updates instead of releases in the UI
Non-technical owners never meet the word "release": the UI says "update", and there is no
Releases page (`/releases` redirects to Settings → Updates). With "Send changes to my
machines when I save" on (the default), Save on an edit page asks for the passkey once and
that tap both saves and sends: the page posts the form, then builds the update and has the
passkey sign it. Without the setting, or without JavaScript, Save only saves; a "Send"
button (on the saved page, in Settings and on Home when changes are waiting) runs the same
flow. Underneath nothing weakens: the update is the signed release of 0019, a WebAuthn
assertion over SHA-256 of the manifest bytes, checked with `mixtape-verify` before it is
stored; numbering, storage and the client API are unchanged. An update pins only what
mixtaped uses, Knowledge and public skills, each at its upstream's commit (what a machine can
fetch); project repos are out of the manifest, and a source with no upstream is left out
with a plain reason. Push rules: sending pushes Knowledge first when it has unpushed
commits; Mixtape never pushes public skills (they reach machines after the owner pushes them
by hand, 0016); the "Also push project repos after saving" setting applies only to project
repos. If nothing changed since the latest update, sending asks for no tap.

## 0025 · 2026-11-27 · Installing mixtaped over SSH from the hub (hub side superseded by "Remove SSH from the hub")
The owner can pair a machine without sitting at it: on the Machines page ("Or install it
from here over SSH", an address such as `you@laptop`) or with `mixtape-hub add-machine
you@laptop`. The hub issues a fresh pairing code and runs the hub account's own `ssh`:
`ssh -o BatchMode=yes -o ConnectTimeout=10 -o StrictHostKeyChecking=accept-new --
<target> "curl -fsSL <hub>/install | sh -s -- <code>"`, the same command the page shows
for running by hand, with stdin closed, a 3-minute limit and the output kept (the end of
it, with the code masked). Signing in uses whatever that account already has: Tailscale
SSH on the target (`sudo tailscale set --ssh`) or a key the owner added. Mixtape holds no
SSH keys of its own. The address is checked strictly (`user@host` or `host`, letters,
digits, `.`, `-`, `_`; no leading `-`) and passed as one argument after `--`, never
through a local shell. `accept-new` trusts a machine's host key the first time: the
connection runs over Tailscale's WireGuard, already authenticated to the tailnet, and a
key that later changes is still refused. Trade-off: the hub's web process can now start
SSH sessions as its user, so anyone holding a passkey session can run the installer on
any machine that account can reach; it needs the passkey session and CSRF token like
every other change. `mixtape-hub pair-code` prints the command for copying by hand.

The hub's systemd unit drops `PrivateTmp`, `ProtectSystem` and `ProtectKernelTunables`.
In a user service they imply a user namespace in which root's files appear owned by
`nobody`, and `ssh` then refuses the drop-ins in `/etc/ssh/ssh_config.d/` ("Bad owner or
permissions"), which most distributions include. Hiding that folder with a mount instead
would stop the hub starting where it doesn't exist. Little is lost: the hub runs as its
own user, who can't write `/usr`, `/etc` or `/proc/sys`, and home must stay writable.
The seccomp filter, `NoNewPrivileges`, `MemoryDenyWriteExecute` and the address-family
limit stay.

## 0026 · 2026-11-27 · Mixtape writes Grok Build's hooks to its own file
mixtaped keeps Mixtape's Grok Build hooks in `~/.grok/hooks/mixtape.json`, a file it owns beside
the owner's files in that folder, in Claude Code's shape (Grok reads every `*.json` there).
Grok also runs the hooks in `~/.claude/settings.json`, so when Claude Code is set up for the
login the file holds only hooks Claude's copy doesn't carry (those limited to `grok`), and
otherwise every hook meant for Grok. When Claude Code appears later the duplicates leave
`mixtape.json`, and the file is removed once it holds nothing. Replaces 0022's "Mixtape writes
no hooks for Grok".

## 0027 · 2026-11-27 · Where each skill goes, and bringing things into Mixtape
Mixtape reaches parity with the owner's T3 Code Skills page (skills series parts 1–3),
adapted to the hub and many machines. See `documents/skills.md`.
- **Placements** live in the knowledge repo as `mixtape/placements.toml`, listing only
  exceptions: agents a skill is off for, and `only-projects` for a global skill used in some
  projects only. In git so they reach every machine in the signed update; not inside skill
  folders, so `npx skills` updates and the public repo stay untouched.
- **Folders per skill** come from one pure solver (`mixtape_harness::placement::solve`): a
  folder no unwanted agent reads, else switch the unwanted reader off by its own setting
  (`mixtape_harness::switches`: Claude Code, Codex, OpenCode, Pi), else report that the agent
  can't be excluded. With nothing off it gives the links mixtaped made before.
- **Projects reach machines**: an update names each project and its remote, unpinned;
  mixtaped finds the project's checkouts under `project_roots` and makes repo-local links
  (kept out of git by `.git/info/exclude`) and switches there.
- **Import moves** (owner's answer): the hub copies the item into the store and commits; on
  each machine mixtaped swaps a real folder or file for Mixtape's link only when it is an exact
  copy of what Mixtape holds, and reports anything else. Tool-installed, built-in and plugin
  skills are listed but never imported.
- **Memory links** (owner's answer): Claude Code's per-repo memory folders become links into
  `<knowledge>/memory/projects/<project>/` after their notes are imported, so new notes go
  straight to git (0008).
- **One way to change several files**: `mixtape-web::change` (session, CSRF, git lock, `main`
  for projects, clean paths, one commit per repo, restore on failure) over
  `mixtape_fs::library` (bounded, link-refusing folder writes) and `Repo::commit_paths`.
- **Not now**: importing items seen only on other machines (they need Local Mixtape or a
  reviewed upload) and MCP tools that let agents change skills (writes need the passkey).
- **After review** (Gemini 4 Neon, of the foundation): the solver picks the best set of
  folders (fewest agents left seeing a skill they shouldn't, then fewest switched off),
  keeping the old links whenever they are already best; an "exact copy" excludes any
  folder holding a link, a `.git` or a special file, and compares execute bits; Codex
  switches project skills off from its home `config.toml` (keyed by path), and OpenCode's
  repo `opencode.json` is never written (it is usually tracked); bulk delete and move are
  one change; public skills are committed and never pushed (0016), not refused.
- **Switch identity** (Gemini review of the integrated branch): a switch target is a
  skill's name plus the `SKILL.md` path its agent loads (`switches::SwitchOff`), not a name,
  because Codex's one home file holds every project's switches; Codex tells Mixtape's tables
  apart by that exact path. `render_switches` lost its unused `mixtape_before` and
  `skill_dir` arguments. OpenCode's `opencode.jsonc` is edited before `opencode.json`,
  matching OpenCode's own precedence.
- **Bringing things in, details** (import work): Claude Code's notes are copied byte for
  byte (mixtaped's memory link compares bytes); host and project are recorded beside them in
  `memory/projects/<project>/index.md` and the folder name, never added to the notes. An
  imported hook's `hook.toml` gains `replaces` (the hand-made command), and the Claude Code
  and Codex formats drop the identical hand-made handler where they write the hook. Hooks
  for Grok Build and Muse, commands that look like they hold a secret, links into tools'
  folders and built-in or plugin skills are not imported. See `documents/skills.md`.

## 0028 · 2026-11-27 · mixtaped links Claude Code's subagents
mixtaped links each `<knowledge>/agents/<name>.md` in an update's pinned knowledge copy into
`~/.claude/agents/<name>.md` when Claude Code is set up for the login (`~/.claude` exists).
Only regular top-level `*.md` files whose name is lowercase-with-hyphens count; hidden
files are skipped, links and other names are reported. The links follow the skill-link
rules of 0020 and 0023: only links into roots Mixtape manages are created, repointed or
removed (so a link into an `adopt` root is taken over and one for a subagent no longer in
the update is pruned), and an own file or a link elsewhere is reported, never replaced.
Other harnesses get no subagents until their formats are checked (`HARNESSES.md`). Reports
carry `agents_from_mixtape` per harness (absent from older clients, read as 0). The update
manifest needs no change: it already pins the whole knowledge tree. This replaces the
subagent part of `link-agents`, which must stop linking `~/.claude/agents` on machines
running mixtaped.

## 0029 · 2026-11-27 · Instruction files: who reads what, Use Global instead
Mixtape matches the owner's T3 Code instructions work (skills series part 3). One table in
`mixtape_harness::readers` says which project and home files each agent reads and how it
picks among them; the Instructions page applies it to the hub's machine. "Use Global
instead" appends an agent's own text to Global; mixtaped replaces that agent's file with the
link or import only when every non-blank line is already in Global, re-checked at apply
time, so nothing is lost (0027's exact-copy rule for files). Text moved between files is
appended under an HTML comment `<!-- mixtape: from <where> -->` (invisible when rendered,
says where it came from) and skipped when the target already holds every line. Claude
Code's AGENTS.md option (`pluginConfigs["cc-plugin-agents-md@builtin"].options.instructionFiles`)
is the owner's choice in `mixtape/placements.toml [instructions]`, written by mixtaped only
when set. A new `CLAUDE.local.md` is kept out of git through Mixtape's `.git/info/exclude`
block, the only write Mixtape makes inside `.git`.

## 0030 · 2026-11-27 · Checking skills from GitHub for updates
The hub compares skills installed with the `skills` CLI (`npx skills`) against their GitHub
source only when the owner presses **Check for updates**, never on a timer. It reads
GitHub's public trees and blobs API without signing in, using `reqwest` with rustls (mixtaped
already depends on it), with timeouts, size caps, redirects only to the API's own origin (scheme, host and port), and every file
checked against its git SHA; archive paths are sanitised and links refused. Keeping the
owner's edits is a three-way line merge with `diffy` (MIT/Apache, no default
dependencies); clashing files are the owner's choice. The CLI's lock is updated only when
it sits in a repo Mixtape commits; a global lock outside every repo is left alone, so an
edited global skill shows as updatable again (the preview says so). One lock reader,
`mixtape_fs::lock`, serves updates and the skill library.
## 0031 · 2026-11-27 · Managing machines from a workstation CLI and the Machines page
An always-on hub often cannot SSH into every machine the owner can reach from their daily
workstation, and the static `machines` list in `hub.toml` couldn't be edited without editing
config on the hub.
- **Tracked machines store**: the hub keeps editable machine names in `<state>/machines.json`
  (mode 0600, seeded once from `hub.toml`'s `machines` list). On `/machines`, signed-out
  visitors see a sign-in prompt instead of a bare page; signed-in owners can track new names,
  generate machine-tailored pairing commands with a copy button, install over hub SSH, and
  remove any non-hub machine (which also unpairs its clients). The top machine picker now
  reflects paired status from `clients.json` instead of hardcoding `(not paired)`, and the
  install script starts `mixtaped.service --no-block` right after enabling the timer so new
  machines report immediately.
- **Passkey-issued CLI tokens**: Settings → CLI tokens (behind a passkey session and CSRF)
  and `mixtape-hub token <name>` mint revocable bearer tokens stored only as SHA-256 hashes in
  `<state>/cli-tokens.json` (mode 0600), separated from `mixtaped`'s sync tokens so an ordinary
  paired login cannot add or remove other machines. Admin routes (`/api/admin/machines`,
  `/api/admin/machines/{target}`, `/api/admin/pair-code`) require both `Tailscale-User-Login`
  and a valid CLI token.
- **Workstation CLI in `mixtaped`**: `mixtaped auth <hub> <token>` stores the token in
  `~/.config/mixtape/cli.toml` (mode 0600); `mixtaped machines [list]`, `mixtaped machines add
  <you@host>`, `mixtaped machines track <name>`, `mixtaped machines remove <name-or-id>`, and
  `mixtaped pair-code` manage machines remotely. `mixtaped machines add` requests a fresh
  one-time pairing code from the hub and runs the workstation's own interactive `ssh`
  (inheriting stdio so its SSH keys, agent, and prompts work natively).
- **Banner alignment**: `<main>` wraps its children in `.page-inner` (`max-width: 1180px;
  margin-inline: auto`) and `.marginalia`, `.flash`, `.empty`, and `.frontispiece` use
  `margin-block` instead of `margin` shorthands so banners align cleanly with the masthead on
  wide screens.

## 0044 · 2026-11-27 · mixtaped on each machine: projects, memory links, update format
- **Update format stays 1.** `Manifest::projects` (name and remote) is added last and left
  out when empty, so a manifest without projects keeps its exact signed bytes, and older
  clients, whose manifest type doesn't refuse unknown fields, ignore it and simply link no
  project. A format bump would have made every older client refuse every update.
- **Project remotes go out without credentials** (`release::without_credentials`), and
  machines match checkouts by `release::remote_key`, read from `.git/config` and
  `.git/index` directly, so mixtaped starts no git process in the owner's repos.
- **Memory links point into the owner's own knowledge checkout** (`memory_store`, else an
  adopted folder inside one, verified by its `origin`), never Mixtape's local copy, which
  every pass resets to the signed commit and would delete new notes from. Without such a
  checkout no memory folder is linked and the pass says why.
- **In a checkout Mixtape removes only links its exclude block lists**, and never writes a
  path git tracks; the block is add-only (shared with the hub).
- **One reader for `mixtape/placements.toml` on machines**: skills and `[instructions]` come
  from one `read_placements`; only a missing file means defaults, and any other fault is
  one problem that changes no skill link, switch or Claude Code setting.
- **Codex's switches for home and project skills are rendered once per pass**; Codex's
  format holds one Mixtape switch per skill name, so a second same-named skill off is
  reported. `mixtape_before` isn't kept: every format marks its entries in the file.
## 0032 · 2026-11-27 · The hub is an installable web app
The hub page links a web app manifest (`/static/manifest.webmanifest`: name Mixtape,
`start_url` and `scope` `/`, standalone, 192 and 512 px icons made from
`assets/logo/mixtape-icon-1024.png`), and the CSP allows `manifest-src 'self'` (under
`default-src 'none'` a browser would otherwise refuse the manifest). A browser's own
"Install Mixtape" then makes the launcher entry, with the Mixtape name, icon and a window class
that matches it, on any desktop. Hand-made launchers (Omarchy's web app installer) still
pick up the icon through `apple-touch-icon`, but they guess the window class from the
browser, so the guide recommends the browser's install. A test checks the manifest is linked,
allowed and that each icon it lists is served at the stated size.

## 0033 · 2026-11-27 · mixtaped on macOS
mixtaped runs on macOS with the same code: the harness folders it writes are the same paths
there, and its hostname comes from `hostname -s` (lowercased, to match the tailnet name)
when `/proc` and `/etc/hostname` are missing. The hub serves builds named
`mixtaped-<os>-<arch>` (`linux` or `macos`, `x86_64` or `aarch64`) from `<state>/dist/`, and
one install script covers both: on Darwin it checks the download with `shasum -a 256` and
loads a launchd agent (`deploy/mixtaped.plist`, `~/Library/LaunchAgents/mixtaped.plist`) that
runs `mixtaped run` at load and every 600 s (60 s since decision 0042), in
the login's GUI domain, or its user domain
when nobody is logged in at the Mac. macOS builds are made on a Mac, because rustls'
platform verifier links Apple's Security framework; CI-signed builds stay the target.

## 0034 · 2026-11-27 · Passkey sessions survive hub restarts
Sessions were held only in memory, and the hub is redeployed often, so each restart asked
for the passkey again. They are now saved to `<state>/sessions.json` (mode 0600), keyed by
the SHA-256 of the cookie token so the file can't be replayed as a cookie, with wall-clock
expiry. The 12-hour lifetime, cookie flags and CSRF are unchanged.

## 0035 · 2026-11-27 · Scannable skill rows without descriptions
Amends 0014 for the Skills page. Showing a truncated first line of description under every
skill row caused reader fatigue when scanning a list. Collapsed skill rows now show only
the name, any short flag (`Also global`, `Not in …`, `Broken link`), agent marks, and the
chevron; the full description (or source path for skills outside Mixtape) sits inside the
inline drawer when expanded, and search still matches descriptions. Reading and attention
are treated as currency across the UI (`documents/design.md`).

## 0036 · 2026-11-27 · The Machines page polls its list; installs start a first run
The machine ledgers live in one partial (`machines_list.html`) that the page renders and
`GET /machines/list` serves alone; the page polls it every 10 seconds, and at once when
the tab comes back into view, so a newly paired machine appears without a reload. Polling,
not server-sent events: one fragment endpoint, no open connections, and a machine reports
at most every few seconds anyway. `mixtape.js` skips polls while the tab is hidden (the htmx
config forbids eval, so no `hx-trigger` filter), leaves the list alone when the response is
unchanged (focus and selection survive) and reopens rows that were open, by `data-key`.
The pairing command and the SSH form sit outside the list and are never replaced. The
running head's totals ("2 machines · 1 reporting") refresh only on reload.
The install script ends with `systemctl --user start --no-block mixtaped.service` so the
machine's first report reaches the hub within seconds rather than at the next timer tick.
Through systemd rather than running `mixtaped run` directly: the run gets the same sandbox
as every later one, its output goes to the journal, systemd never runs it twice at once,
and `--no-block` keeps the install (and an install over SSH) from waiting for it.

## 0045 · 2026-11-27 · No "missing" flags before an update reaches this machine
Before anything was sent, every skill row said "Not in Codex and Pi" or "No agent has it"
and Instructions said "Not read by …": a flag on every row, which is no flag. Agents get
skills and Global through links mixtaped makes, so until it has applied an update a missing
link means "not sent yet", which Home's "Nothing has been sent to your machines yet" line
already says. Now these flags, their Needs attention reasons and Home's "Claude can't use N
of X's skills" appear only when the hub's machine has applied everything the owner saved
(`distribute::delivered`: an update exists, a client on the machine named like the hub
reported applying the latest one, and no saved change waits to be sent). After that a
skill row flags only agents the owner wants to have it (`Placement::wants`) that lack it;
an agent switched off, or a skill used only in some projects, isn't flagged in the home
folders. The hub can't tell "not applied yet" from "applied, then changed by hand" while a
newer update is pending; it shows nothing then, as before the first send.

## 0046 · 2026-11-27 · One count for "outside Mixtape"
Home counted importable outside skills (exact copies included), the Skills page's offer
counted "things" (outside skills without exact copies, plus project items), the Outside
Mixtape header counted every outside row (tools' and broken links too) and the Tidy page
counted what could be brought in or compared: four numbers for one idea. Now one rule,
`import::actionable` (can be brought in or compared), drives the Outside Mixtape section on
the Skills and Tidy pages; tools' and broken links and copies Mixtape already has go under the
folded **Built in and others**. Home and the Skills page show the same sentence
(`tidy::offer`): "N skills on this machine aren't in Mixtape", and, when the projects have
something to tidy, "; M project skills could be tidier".

## 0047 · 2026-11-28 · mixtaped keeps a copy of what it replaces
mixtaped may replace a file or folder whose content is all in Mixtape without being the same
bytes: a machine's own `AGENTS.md` whose every line is in Global (but in another order,
with repeats or other line endings) becomes the link, Claude's `CLAUDE.md` becomes just
the import, a strict JSON settings file in its own layout is laid out again, a memory
folder whose notes differ only in an execute bit becomes the link. Before any of these,
mixtaped copies the original to `~/.local/state/mixtape-client/replaced/<UTC date>/<path in
the home>` (`abs/<path>` for a path outside it), in a private folder (0700). The copy is
written first, atomically, never through a link and within the `mixtape_fs::library` limits;
if it can't be made, the original stays and the pass reports it. An earlier copy with
other content is never overwritten: the new one gets `.1`, `.2` … The plan decides which
actions keep a copy (`keep` on the action, so `mixtaped run --dry-run` says so) and apply
copies (`mixtape-client::keep`); the report sent to the hub lists each copy (`Report::kept`,
absent in older clients' reports), and mixtaped prints it. Nothing is kept when the result
holds the original byte for byte: an exact skill copy adopted as a link, the import added
to a `CLAUDE.md` whose lines stay as written, a rewrite of a JSON file already in Mixtape's
layout, TOML and JSONC edits made in place, links. Restoring is copying the file back.
Copies are not pruned; the owner deletes them.
## 0040 · 2026-11-28 · The owner sees hook changes before signing
An update pins whole commits of Knowledge and public skills, so it can carry changes the
owner never made in Mixtape: an agent writing to the knowledge repo, or a sync from another
machine. Hooks run by themselves on every machine, so before the passkey tap the owner
sees each hook the update adds or changes: its name, when it runs in plain words ("Before
a tool runs · Bash"), and its script in full when new or as a diff when changed. A first
update lists every hook. A removed hook needs no look. The same page lists a change to
the passkeys machines trust ("This update adds the passkey 'Phone'"); the first update
lists every passkey as "trusted by your machines" without asking for more, because a
machine already trusts the keys it got when it paired. A hook whose script isn't marked
executable in git is flagged on the page, and mixtaped reports it as a problem instead of
installing it.

What runs must be what the page shows, so a hook may not reach outside its folder: mixtaped
skips a hook whose folder, script or any other file in it is a link, and one whose
`hooks` folder is a link, and reports why ("its script is a link, so machines will skip
this hook"); the page flags every link (git mode 120000) in a hook folder the same way.
Hooks a skill (`SKILL.md`) or subagent (`agents/*.md`) declares in its frontmatter run
while it's in use. A subagent's new or changed `hooks` block is listed with the other
hooks ("Hooks in the subagent reviewer"). A skill with a `hooks` block at either pinned
commit can run anything in its folder, so any change in that folder is listed ("Hooks in
the skill pdf", "While the skill is in use") with the folder's diff and its link flags; a
skill without one is only counted.

The page shows what will be signed: when it is built, the hub builds the update right
then, keeps its exact manifest bytes server-side under a random id tied to the session
(`distribute::Pending`), and reads the hooks from the commits those bytes pin, never from
HEAD. `/send/start` with that id hands out the digest of those bytes, only after the page
was served; `/send/finish` signs and stores those same bytes and never rebuilds. Updates
without such changes keep the single tap, with one line beside it naming what is signed
in things the owner can check ("Update 4 · 1 note changed", "Update 5 · AGENTS.md and 2
skills changed"). Without JavaScript, Send posts a form that opens the page; the
tap itself still needs JavaScript.

Other things agents act on (memory notes, skills, instruction files, subagent files) are
counted, not confirmed: "3 notes and 1 skill changed outside Mixtape", with the names behind
an expand, on the page and in the notice after sending. "Outside Mixtape" leaves out commits
whose message ends "in Mixtape", which is how Mixtape's own editor names its commits; when
that can't be told cheaply it says "changed since the last update". The classifier
(`mixtape-web::review`) sorts paths into "runs by itself" and "agents act on it", so MCP
server entries can join the first group in phase 4.

## 0037 · 2026-11-27 · A first run that doesn't assume the owner's machine
`deploy/install.sh` is the path a newcomer takes, so it now checks its needs (Linux,
cargo, git, a signed-in Tailscale, systemd user services) before the long build and
names what's missing in one sentence; reads the login from `tailscale whois` rather than
`python3`; lists what it will create, asking once only when run from a terminal; and
shows Tailscale's own output and the hub's journal instead of hiding failures. It never
changes an existing `hub.toml` or knowledge repo. When there is no `~/Knowledge` it
makes a starter repo on `main` (`AGENTS.md`, `skills/`, `memory/`, `hooks/`, `agents/`)
and says the one step left, adding a remote and `git push -u`, since updates pin the
upstream commit. `public_skills` and `projects_dir` are written only when those folders
exist. The unit is copied, not linked into the clone. It also builds mixtaped for the
hub's own CPU into `<state>/dist/`, static (musl) when that target is installed, else
native with a warning that it suits only similar systems; other CPUs stay a manual
cross-build. `deploy/test-install.sh` runs the script in throwaway homes with stand-in
system tools, so it can be checked without touching the machine.

## 0038 · 2026-11-28 · Passkey-confirmed actions, enrolment authority and sessions tied to keys
Changes that decide who can act on the hub now ask for more than a session.
- **A fresh tap for sensitive actions.** Once a passkey exists, adding another, removing
  one and creating a CLI token each take a tap from an enrolled passkey first. The page
  runs the sign-in ceremony against `/auth/confirm/start` and `/auth/confirm/finish`; the
  hub answers a grant bound to that one action (`enrol`, `create_token` or
  `remove_key:<id>`) and to the session that asked, usable once within 2 minutes. The
  action's request carries the grant beside its CSRF token.
- **Told about new keys.** A key added after the first is announced once, at the next
  sign-in with a different key: "A passkey was added: <name>, <when>". The new key's own
  sign-ins don't use the notice up.
- **Enrolment keeps its authority.** An enrolment records what let it start: the
  first-run window, a setup link, or a signed-in session with a grant. Finishing checks
  that same thing again: first run only while no passkey exists and the window is open; a
  setup link only if it is still unused (finishing uses it up); a session only if the
  request carries that same live session.
- **Sessions name their passkey.** Each session records the credential that opened it.
  Removing a key ends its sessions. Settings → Passkeys has "Sign out everywhere", which
  ends every session, this one included, so each browser signs in again; both apply to
  `sessions.json`. Sessions saved before this change carry no key and are dropped once
  when the hub starts.
- **Only keys that can sign.** Enrolment asks authenticators for ES256 only and checks the
  new key: one clients can't verify (RSA, for one) is refused with "Add a passkey that can
  sign (ES256 or Ed25519)" instead of failing later at Send.
- **One-time pages.** A new CLI token is shown on the single Settings view after the
  form's redirect, kept in memory for that session only, never in a URL; a reload shows
  it no more. Each token's last use is recorded at most once a minute.
- **Return paths.** After sign-in the hub returns only to a local path made of plain URL
  characters that still begins with a single `/` once percent-escapes are decoded.

## 0039 · 2026-11-28 · Short pairing codes with a hub-wide limit
Pairing codes are typed by hand, so they are now 10 Crockford base32 characters (50
random bits), shown as `K7QF-9XMR2D`. Redeeming ignores case, hyphens and spaces and reads
O as 0 and I or L as 1; the state folder keeps only the SHA-256 of that normal form. The
hub takes at most five wrong codes in a rolling minute; after that every redeem is refused,
right code or not, with "Too many wrong codes. Wait a minute and try again." (HTTP 429)
until the minute has passed. Twenty wrong codes since the last code was issued void every
outstanding code. The limit applies to any input, whatever its length. Issuing, checking
and using a code (and a setup link) happen under one lock: a mutex inside the hub and an
exclusive lock on `<file>.lock` in the state folder, since `mixtape-hub` commands write the
same files. Setup links keep their 64-character form and have no rate limit: they are
made on the hub itself and can't be guessed. The install script joins its arguments, so a
code pasted with a space still works.

## 0041 · 2026-11-28 · The install script runs the first pass in the foreground
The served install script now runs `mixtaped run --summary` itself, after pairing and before
it starts the timer (or the launchd agent), so the person sees what happened in two or
three lines: what was linked for which agents, and that nothing of theirs was deleted, or
which older links were replaced. This replaces 0036's `systemctl --user start --no-block
mixtaped.service`: that first run was invisible and gave no summary. The cost is that the
first run is outside the unit's sandbox settings; it is the same binary and user, and every
later run is under systemd again. The summary comes from the actions the pass carried out,
not a second count. The script checks for systemd user services (`systemctl --user
show-environment`; `launchctl print` on macOS) before it downloads or pairs, so WSL or a
container stops with one sentence and no paired machine that never reports. It no longer
passes `--adopt "$HOME/Knowledge" "$HOME/Skills"`, which came from the owner's old setup;
`mixtaped pair --adopt` stays. Downloads use `curl -w '%{http_code}'` and print the hub's
message on a refusal. With no builds in `<state>/dist/` the Machines page, the CLI's
pair-code and `mixtape-hub pair-code` issue no code and say how to add a build, and
`/install` answers with a script that says the same and exits 1, served with status 200
because the documented `curl -fsSL` would otherwise show only "error: 400".

## 0042 · 2026-11-28 · mixtaped runs every minute because an idle run writes nothing
A run with nothing new now writes nothing on the machine, so `deploy/mixtaped.timer`
(`OnCalendar=*:*:00`, still `OnBootSec=2min` and `Persistent=true`) and the launchd
agent (`StartInterval` 60) run mixtaped every minute instead of every 10, and the UI,
install script and guide say "within a minute".

- **Copies left alone.** `Repo::checkout_detached` first runs one
  `git --no-optional-locks status --porcelain=v2 --branch --untracked-files=all
  --ignored=matching`. If HEAD is detached at the pinned commit and it lists nothing
  (no change, staged file, untracked or ignored file), the checkout and `clean -ffdx` are
  skipped; any drift still gets both. The status takes no lock and doesn't refresh the
  index, so it writes nothing. The tree check before it is unchanged. `clone_or_open`
  sets `origin`'s URL only when it differs, because `git remote set-url` rewrites
  `.git/config` every time. An empty folder left in a copy is no longer removed on an
  idle run (status can't see it); it holds no files, so no harness sees anything.
- **Hub writes.** `clients.json` is rewritten at once when a report says something new
  (anything but its `at`), and otherwise at most once a minute per client, for both the
  report POST and `GET /api/release`. The newer `last_seen` stays in memory in between;
  a hub restart can lose up to a minute of it, which is fine. CLI tokens already did the
  same (decision 0038).
- **Machines page.** A machine that is behind, or has applied no update while one exists,
  reads "Applies at the next check, within a minute" when it was seen in the last five
  minutes, else "Applies when this machine next checks in".

Measured on a laptop (real `mixtaped` and `mixtape-hub` release builds, real git, a temp HOME
with every XDG variable inside it, the hub on a throwaway socket behind a local HTTPS
proxy that adds the Tailscale login header; knowledge repo of 30 skills, an `AGENTS.md`,
a hook, a subagent and 40 memory notes, plus a public repo of 5 skills; Claude Code,
Codex, OpenCode and Pi present; 15 no-change runs each):

| | Before | After |
|---|---|---|
| Wall time, median (min–max) | 66 ms (65–69) | 65 ms (62–73) |
| Hub requests | GET release, POST report | the same |
| git processes | 12 (incl. 2 `checkout --force`, 2 `clean -ffdxq`, 2 `remote set-url`) | 10 (2 `status`, 2 `config --get`, no writes) |
| Files written on the machine | `.git/index`, `.git/config` (and their folder) in both copies | none |
| Hub `clients.json` rewrites | 2 per run | at most 1 a minute |

Time barely moved: on a small copy one `git status` costs about what a checkout does.
What changed is that an idle run is now read-only on the machine, and a minute's worth
of runs costs the hub one small file write. Each run still logs a line ("Update N is
applied.") to the journal, or to `~/Library/Logs/mixtaped.log` on a Mac, which grows by
about 30 KB a day there.

## 0043 · 2026-11-27 · End-to-end verification skill
Mixtape is verified by running it, not by unit tests alone. The project skill
`.agents/skills/verify` (inspired by pstack's verification skills) starts throwaway worlds:
seeded repos with local bare remotes, a real `mixtape-hub` with a sandboxed `HOME`, a proxy
standing in for `tailscale serve`, Chromium with a CDP virtual passkey, and real `mixtaped`
on fake client homes. Playwright journeys in `e2e/` drive every feature at desktop and phone
width and leave screenshots, video and traces in `target/verify/<run>/`. The feature map
(`.agents/skills/verify/features/`) defines coverage, and `mixtape-web`'s `feature_map` test
fails when a route isn't in it. Update acceptance gets a bounded model check
(`mixtape-client/tests/model.rs`) instead of a separate formal tool, because the rules are
small and the real `release::check` can be explored exhaustively. Real harness binaries are
checked only through offline commands, never with the owner's logins copied into a sandbox.
Node is a dev-only dependency for `e2e/` and is never part of the hub or mixtaped.

## 0049 · 2026-11-28 · cargo-deny in CI
CI runs cargo-deny on every push with `deny.toml`. Advisories and yanked crates fail the
run. Two "unmaintained" notices are ignored, each with its reason in `deny.toml`:
`unsafe-libyaml` (under `serde_yaml_ng`, see the debt register) and `basic-toml` (read by
askama's derive at build time). Licences: only those the tree needs (MIT, Apache-2.0,
BSD-3-Clause, ISC, MPL-2.0, Unicode-3.0, Zlib); MPL-2.0 is file-level copyleft and comes
in only through webauthn-rs and cssparser, used unmodified, so Mixtape stays MIT. Sources:
crates.io only, no git dependencies. A second version of a crate fails the run unless
`deny.toml` lists it with its reason; the six listed today are pinned by webauthn-rs,
cap-std or proc-macro crates. Only Linux and macOS targets are checked, the platforms
Mixtape runs on. Shared dependencies are declared once in `[workspace.dependencies]`, which
also unified `sha2` on 0.11.

## 0051 · 2026-11-28 · Mixtape's local copies are read-only, and nothing is reset or overwritten before it is kept
Agents reach skills, subagents and global instructions through links into mixtaped's own
copies under `~/.local/share/mixtape/sources`, which every pass brings back to the signed
commit. mixtaped now treats whatever is changed there as the owner's:

- **Read-only copies.** After each checkout every file in a copy's working tree loses its
  write bits (`.git` is left alone, links aren't followed), so an edit made through a link
  fails when it is made. `mixtape_git::Repo::checkout_detached` gives the owner's write bit
  back only for its own checkout and takes it away right after; on an idle run it only
  clears a bit a file regained, so an idle run still writes nothing (0042). Folders stay
  writable: `rm -rf` of a copy keeps working, and a file added through a link is kept as
  below. The status before a checkout now lists ignored files one by one
  (`--ignored=traditional`).
- **Keep before reset.** `checkout_detached` hands the caller every path that differs from
  HEAD (changed, staged, untracked or ignored) before anything is discarded, and resets
  only if the caller says it kept them. mixtaped keeps each through the Keeper (0047) under
  `replaced/<date>/`, names them in the run's output and summary, and lists them in the
  report (`Report::kept` this run, `Report::kept_edits` while the copies are there, newest
  first, at most 50); the Machines row says so in one line. Anything a copy can't carry (a
  link, a file over the library limits) stops the reset, and for knowledge or public
  skills the whole update, with the path named.
- **Config files.** A `WriteFile` or `RemoveFile` carries the bytes it was planned from, and
  applying re-checks them as `WriteInstruction` already did; a file saved since is left as
  it is, the run says so and the next run plans again.
- **Said before it happens.** `describe()` and the summary name each line an instruction
  file loses, a hand-made hook removed because a Mixtape hook `replaces` it, and a
  whole-file re-format, and a copy is kept for each. Whether an adopted folder keeps a copy
  is decided by the plan; applying refuses a swap that would need a copy the plan didn't
  show. An existing Codex `config.toml` or OpenCode `opencode.jsonc` is now kept before it
  is edited in place (0047 kept none), since an edit in place still rewrites the owner's file.
- **Imports.** In `~/.claude/CLAUDE.md` only an import of the store's `AGENTS.md` (or the
  `AGENTS.md` at the top of a managed folder, an older Mixtape path) is Mixtape's; the owner's
  other imports of files in an adopted folder stay.
- **First run preview.** `mixtaped run --dry-run` fetches and checks out a knowledge or public
  skills copy that isn't on the machine yet (no agent reads it before a real run links
  it), so it shows the whole first plan. The install script prints that plan after
  pairing and, when a person is at a terminal (`[ -t 0 ]`, or a usable `/dev/tty` under
  `curl | sh`), asks once before the first pass; "no" leaves mixtaped paired with its timer
  or agent not started and says how to start it. Without a terminal (SSH, a program) it
  applies as before.
- **Smaller rules.** A folder moved aside for a swap is never left aside: when something
  else is at its path by then, it is kept and removed, and what a stopped run left
  (`.<name>.mixtape-<pid>-<n>`) is reported in the folders a pass looks at. `memory_store`
  inside Mixtape's copies is refused. A `.git/info/exclude` that isn't UTF-8 is left alone.
  The owner's comment lines above a `[[skills.config]]` table Mixtape removes stay, above
  whatever followed it.

## 0050 · 2026-11-28 · Prebuilt release binaries and download-first hub install
Requiring a Rust toolchain and a multi-minute compile to try Mixtape adds friction for new
hubs and leaves `dist/` with only the hub's own architecture until the owner cross-builds
the rest by hand.

- **Release workflow (`.github/workflows/release.yml`).** On `v*` tags and
  `workflow_dispatch`, GitHub Actions builds `--locked` static musl binaries for Linux
  x86_64 and aarch64 (`mixtape-hub-linux-<arch>`, `mixtaped-linux-<arch>`) on native
  `ubuntu-24.04` and `ubuntu-24.04-arm` runners, and macOS x86_64 and aarch64 `mixtaped`
  binaries (`mixtaped-macos-<arch>`) on `macos-15` (so Apple's Security framework links
  natively). A packaging job checks that the Linux binaries are statically linked, packs
  `mixtape-deploy.tar.gz` (`deploy/install.sh`, `deploy/mixtape-hub.service`,
  `deploy/hub.example.toml`), writes `SHA256SUMS`, and uploads a workflow artifact. On `v*`
  tags a separate job records GitHub build-provenance attestations
  (`actions/attest-build-provenance`, tag-only) and creates a **draft** GitHub release
  (marking `-rc`, `-beta` and `-alpha` tags as pre-releases so they never become `latest`)
  so a person reviews and publishes it. Every action is pinned by full commit SHA.
- **Bootstrap (`deploy/get.sh`) and installer (`deploy/install.sh`).** People without a
  clone run `deploy/get.sh` (POSIX `sh`, body wrapped in `main` called on the last line),
  which resolves `/releases/latest` once to a pinned `/releases/download/<tag>` URL, checks
  `mixtape-deploy.tar.gz` against `SHA256SUMS`, connects stdin to `/dev/tty` when a terminal
  is available so the `Continue?` prompt still runs under `curl | sh`, and passes the
  resolved URL to `deploy/install.sh --download`. From a clone (`Cargo.toml` present),
  `deploy/install.sh` builds from source by default so a checkout ahead of the latest
  release never downgrades the hub or writes unknown `hub.toml` keys; it downloads
  automatically only when the checkout sits on the exact tag of the latest release, or
  when `--download` is passed. All downloads enforce HTTPS (`--proto '=https' --tlsv1.2`)
  and check `SHA256SUMS` before anything is installed.
- **Verification boundary.** `SHA256SUMS` arrives over the same HTTPS connection from the
  same release as the binaries, so it only catches a corrupted or mismatched file; the
  trust root is the repository's release (whoever can publish one) and `deploy/get.sh` on
  `main`. Tagged release files carry GitHub build-provenance attestations verifiable with
  `gh attestation verify <file> -R n0mahd/mixtape --signer-workflow n0mahd/mixtape/.github/workflows/release.yml --source-ref refs/tags/<tag>`,
  which the installers do not run automatically. A separate owner signing key verified by
  the installers remains planned debt.

## 0055 · 2026-11-28 · MCP slice 1: local servers via mcp.toml; Claude via a Mixtape-owned skills-directory plugin; hand-made duplicates are reported, not removed; no keys
- **Source**: the owner lists MCP servers once in `<knowledge>/mcp.toml` (`version = 1`,
  `[servers.<slug>]`). Slice 1 accepts only `kind = "local"` (stdio); `hub` and `remote`
  are reported as arriving with the gateway. Each
  server is checked on its own (strict fields), so a bad one is reported and skipped while
  the rest apply; what Mixtape wrote for a now-broken server stays as it was, and a file that
  can't be read at all leaves every MCP entry alone. Optional `requires` paths skip a
  server on machines that lack them; `harnesses = { only | except = [...] }` uses the same
  harness ids as `hook.toml`. `~/` and `$HOME/` at the start of a value are expanded to
  the login's home when mixtaped writes it, nothing else.
- **Delivery** (decision 0009): the pinned knowledge tree already carries the file in the
  signed update, so the manifest is unchanged. mixtaped writes only for harnesses present
  for the login, atomically, and reports `mcp_from_mixtape` per harness (absent from older
  clients, read as 0).
- **Formats** (`mixtape_harness::mcp`, `HARNESSES.md`): Codex `[mcp_servers.<name>]` tables
  marked `# mixtape:<name>`; OpenCode `mcp.<name>` lines in `opencode.jsonc` marked
  `// mixtape:<name>` (never the `.json`, which OpenCode rewrites); Pi and Antigravity
  `mcpServers` with Mixtape's names listed under `mixtape:mcpServers`. Amp, Muse and Grok Build
  come later.
- **Claude Code**: Mixtape never writes `~/.claude.json` (Claude rewrites it, so outside edits
  get lost). It owns a plugin folder in Claude's skills folder, `~/.claude/skills/mixtape-mcp/`
  (`.claude-plugin/plugin.json` naming it and saying it is Mixtape's, plus `.mcp.json`),
  which Claude Code loads in place; tools become `mcp__plugin_mixtape-mcp_<server>__<tool>`.
  Skill links and the hub's harness scan ignore that folder, and no skill may take its
  name. It is removed when no server is meant for Claude, only if it holds nothing but
  Mixtape's files.
- **Hand-made duplicates are reported, not removed**: a server of the same name the owner
  set up by hand (in `~/.claude.json`'s `mcpServers`, an unmarked Codex table, an unmarked
  OpenCode entry or `opencode.json`, an unlisted Pi or Antigravity entry) is never edited
  or removed. Claude Code gets Mixtape's copy anyway (its tool names differ) and a problem
  asks the owner to remove theirs; the other harnesses keep the owner's entry instead of
  Mixtape's.
- The `jsonc` editor moved from `switches` to the crate root so the OpenCode MCP format
  shares it with the skill switches.
- **No keys, anywhere**: Mixtape holds no keys until the keystore arrives with the gateway, so
  a server needing one stays on its machine. One detector,
  `mixtape_core::catalog::secret`, judges every value: known prefixes (`sk-`, `ghp_`,
  `github_pat_`, `xox…`, `AKIA`, `AIza`, `key-`, …), `Bearer`/`Basic`, a password in a URL,
  `{secret:…}`, a long random-looking string, an env value under a credential name
  (`*KEY*`, `*TOKEN*`, `*SECRET*`, `*PASS*`, `*AUTH*`, …) unless it is a path, and the value
  after a credential flag (`--api-key VALUE`, `--token=…`). It errs towards "secret". It
  runs (1) in `LocalServer::new`, so mixtaped and the hub's catalog skip such a server and
  report it by field name; (2) on the MCP page before saving and on Bring in, which refuse
  with "This looks like a key or token. Mixtape doesn't hold keys yet, so it can't go in
  mcp.toml."; (3) when the hub reads an agent's own config, where a key-held server keeps
  only its env names (its values never leave the parser) and reads "Stays on this machine:
  it needs a key, and Mixtape does not hold keys yet"; (4) on the check before sending, which
  shows such values as `••••`. Parser messages are scrubbed of every value of the server
  before they become a problem, since the toml crate can quote a value it choked on.
- **The page**: `/mcp` lists the servers with a machine × agent grid built from each
  machine's report (`mcp_servers`, `mcp_by_hand` per harness and `mcp_skipped`, all names
  only, absent from older clients) and edits `mcp.toml` in place (`toml_edit`, comments
  kept) as one commit through `mixtape-web::change`; Save sends. "Outside Mixtape" lists the
  servers the agents on the hub's own machine have (Claude Code's `~/.claude.json` user
  scope, Codex, OpenCode `.jsonc` and `.json`, Pi, Antigravity, Amp, Muse, Grok Build), and
  Bring in re-reads the server from the agent's file, never from the form, with home paths
  turned into `~/…`. The copy stays in the agent until the owner removes it.
- **The check before sending**: a new or changed server in `mcp.toml` runs by itself, so it
  needs the owner's look before the tap, like a hook (decision 0040): what it runs, its env
  and agents, or a diff. A removed one needs none. A linked `mcp.toml`, or a command that
  reaches the knowledge repo through a link (on the hub, or in mixtaped's copy), is flagged;
  mixtaped refuses both.
- **mixtaped's writes** (decision 0051's rules): each MCP write or removal carries the bytes it
  was planned from and is refused if the file changed since (the next run plans again); before
  Mixtape first edits an agent's existing MCP config (the file holds none of Mixtape's servers
  yet) it keeps a copy with mixtaped's other copies (`crate::keep`, under
  `~/.local/state/mixtape-client/replaced/<date>/`, never overwritten, listed in the report);
  a dry run names what each write adds and removes, an in-place edit, the copy, a removed
  file and the removed Claude plugin folder. The MCP file is one step of `edit_config`, so
  it shares one write with the skill switches in Codex's `config.toml` and OpenCode's
  `.jsonc`.
- **Checked on the real agents** (`e2e/lib/mcp-probe.mjs`, throwaway HOME): Claude Code
  2.1.332 loads the plugin at version 1.0.0; Pi 1.7.0 and Antigravity CLI 1.5.19 list
  servers with the extra `mixtape:mcpServers` key and keep it on their own writes. Codex
  0.172.0 drops the `# mixtape:` comments (and unknown keys) when it rewrites
  `[mcp_servers]`, so mixtaped also keeps a record of what it wrote
  (`~/.local/state/mixtape-client/codex-mcp.json`): a table matching it stays Mixtape's and gets
  its mark back; one the owner changed (any setting Mixtape doesn't write) is theirs.
- **Machines run what the owner was shown**: one limit, 256 KiB, for `mcp.toml` on the check
  page and on machines; a file the page can't read (too large, git fails) is listed as
  needing a look. mixtaped holds `mcp.toml`, each hook's files and each subagent to the bytes
  the pinned commit holds and refuses one that differs on disk, or any of them when the copy
  isn't a checkout at a commit; checkouts take no filter, line-ending, keyword or encoding
  conversion (the copy's `info/attributes` turns them off).
  `mcp.toml` and `hooks` are matched ignoring case, and a name differing only in case needs
  a look and is refused. A skill folder holding a plugin manifest, MCP servers or a hooks
  file (`.claude-plugin/`, `.mcp.json`, `hooks/hooks.json`, any case) is shown in full on
  the check page and not installed (`mixtape_harness::skills::starts_by_itself`, applied in
  `mixtape_fs::library::installable_folder`). A server may not run files that live in a
  checkout of the knowledge or public skills repo: a path is unpinned when any folder above
  it (links followed) is a git checkout, worktrees included, whose remote is one of those
  repos (the hub reads both remotes from its own checkouts; machines take them from the
  update's sources; `mixtape_fs::mcp::Unpinned`, with `mixtape_fs::gitconfig` reading `.git`
  without running git), whatever the folder is called. The folders known by name (the
  hub's checkout, a machine's copy, adopted folders, the owner's checkout, `~/Knowledge`)
  are a cheap first pass, ignoring case. A server may not use `..` in a path, and names its
  command as a PATH name or a full path. Every path-like piece of the command, each argument
  and each env value is checked (split on spaces, `=`, `:`, `;`, `,`, quotes and shell
  punctuation; a relative piece counts as inside the home, where agents start servers; a
  `%XX`-escaped one counts decoded too). Values an agent fills in when it starts a server
  (`$NAME`, `${…}`, `{env:…}`, `{file:…}`; Pi expands a bare `$NAME`) are refused, except a
  leading `$HOME/`, which mixtaped writes in itself, so what runs is what the owner was shown.
  Mixtape doesn't parse shells or inline code: a server whose command is a shell or
  interpreter given code inline (`sh -c`, `node -e`, `python -c`, `perl -e`, `deno eval`,
  or `env -C`) is marked on the check page with the problem mark and "Runs shell code:
  check it yourself" (or inline code, or a folder change), and is the owner's to judge.
  What this can't see: what shells and inline code do, relative paths outside the home,
  file URLs escaped other than `%XX`, where a command named on the PATH resolves, and what
  a program loads by itself once it runs.
- **Keys stay out of git and pages**: the detector splits each value on URL and header
  punctuation, judges headers, URL parameters and `name=value` by the name, and knows JWTs,
  base64, hex, PEM private keys and the values after credential flags (`-k`, `-p`, `-u`,
  `Bearer`, or written onto them: `-kVALUE`, `--user=u:pw`); env and server names are
  checked too. Names are judged by whole words (`--keyboard-layout`, `GIT_AUTHOR_NAME` and
  `NODE_TLS_REJECT_UNAUTHORIZED` aren't credentials); `auth`, `session` and `cookie(s)`
  followed by a plain word (`--auth none`) set a mode. `-p` isn't a password for `npx`,
  `uvx`, `docker` and the like. Content digests (`@sha256:…`), commit ids and UUIDs on their
  own aren't keys. Comments in `mcp.toml` are checked too. Before Knowledge is pushed or an update
  sent, `mcp.toml` is checked in every commit the push would carry (all of them when the
  branch tracks nothing), and the send stops if any value looks like a key or the history
  can't be read; one in an earlier commit asks the owner to rewrite that commit. Format
  errors name a line and column, never the line's text. Refusals name the field, never the
  value. The Outside Mixtape list needs a passkey session.

## 0053 · 2026-11-29 · mixtaped updates a copy only after keeping every difference from what it last checked out
Decision 0051 kept what `git status` listed before resetting a copy in place. That missed
what only git held (a commit made inside the copy moves HEAD, so nothing differs from it; a
file staged and then deleted) and names that aren't UTF-8, and a write landing between the
status and the reset was lost. Now:

- **The last checked-out commit is the baseline.** Each checkout records its commit in the
  copy's `refs/mixtape/applied`; differences are taken against it, never HEAD (a copy made
  before this records its HEAD once). Every path whose content differs is a change: the
  working tree's files (untracked and ignored too), and a version staged or committed in the
  copy that the working tree lacks. Paths travel as bytes. A path git reports as gone holds
  nothing; any other that can't be read stops the update.
- **No reset in place.** The old tree is renamed aside in one step, so nothing can write to
  it through a link; its changes are kept; only then does a fresh tree get checked out from
  its `.git`, and the old tree is removed last. On any failure it goes back. A copy an
  interrupted run left aside is put back (or removed, when its `.git` had already moved and
  its changes were kept) at the next pass.
- **Read-only folders too.** Every file and folder of a copy loses its write bits, so a new
  file, a save by rename, a delete or a cache (`__pycache__`) fails where it is made;
  `chmod -R u+w` comes before removing a copy by hand.
- **One pass at a time.** A pass holds a lock (`<sources>/.lock`) while it changes copies and
  agents' files; a second pass meanwhile says so and changes nothing. A git lock older than
  five minutes in a copy is left by a crash and removed.
- **What is said.** A dry run lists what a real run would keep. A link or special file in a
  copy refuses the update with the command that removes it. Kept files are named even when a
  later copy refuses. The report's `kept` list is capped at 50, and `kept_edits` names only
  edits kept in the last seven days, so the Machines line clears a week after the last one.
- **The store.** Kept copies keep their execute bit and a name that isn't UTF-8 (each such
  byte as `%XX`). Days older than 90, then the oldest days while the store holds more than
  512 MB, are removed when the next copy is kept (never today's).
- **Install.** The script stops an earlier install's timer or launchd agent before pairing,
  and asks only when `/dev/tty` can be opened.
- Config writes keep their copy first, then re-check the planned-from bytes, then write.

## 0052 · 2026-11-28 · Subtle UI redesign (Stone & Instrument)
The earlier maximalist broadsheet motifs (Roman numerals, Greek key border, double rules,
inset-gold button borders, film grain, all-caps Cinzel and italic notices) created visual
fatigue in daily use. Mixtape now reserves its ornate brand character for the engraved medallion
logo and the Home wordmark, while the working UI uses a quiet, modern sans-serif design
system (`documents/design.md`): warm stone light mode, calm graphite dark mode with a
System / Light / Dark switcher, 8px rounded sheets, pill switches, solid primary and
bordered secondary buttons, unified segmented filters, icon-first conflict indicators, and
concise copy. Made by the owner in their own session on the live hub.

The same session changed behaviour: a skill switch toggles in place, turning a skill off
for every agent included (its confirm page is gone; the Skills page's bulk Turn off of
several skills still asks first); a memory note can be deleted, one from its page or several
from Select on the Memory list after a page listing exactly those; a hook can be deleted from
its drawer; Tidy up offers Keep in the project, Keep in Global or Keep both for a skill in
both. Each delete is one commit through `mixtape-web::change`, which now also puts back a removal
git had nothing to record; a note, a hook or a copy Tidy up drops that holds anything git
ignores is refused, since its deletion couldn't be undone; a hook delete takes only a hook
Mixtape lists; Tidy up refuses a choice that leaves a skill with no copy. Hooks already brought in are no longer offered under Outside Mixtape.

## 0054 · 2026-11-29 · Updating a copy keeps saves and hidden edits, and recovers from more failures
Decision 0053 checks out a fresh tree only after keeping the old one's differences. This
closes the rest of the ways an update could lose a save, keep a false edit, or leave a copy
missing:

- **Nothing cleaned after a fresh checkout.** The new tree is brand new, so `git clean` is
  gone; a save made through a link before the tree is sealed stays, and the next pass keeps it.
- **Nothing hidden.** The old index is set aside before the checkout (so no entry's
  assume-unchanged or skip-worktree flag and no sparse pattern carries over;
  `core.sparseCheckout` is off for it), and entries git was told to hide are compared with
  the base by their bytes. A copy with such entries is never taken as untouched.
- **Rollback is whole.** A failure after `git checkout` puts HEAD and the index back as they
  were before the tree goes back, and every `*.lock` in a copy's `.git` (refs too) older than
  five minutes is removed.
- **Recovery first, always.** Each pass takes the lock (waiting up to two seconds for a pass
  that is just letting go) and puts back any copy an interrupted update left aside before it
  fetches, so it happens while the hub is unreachable or its update is refused too. An old
  tree whose `.git` had already moved is no longer removed by recovery: something may have
  been saved into it, so it is reported for the owner.
- **Late saves.** The old tree is listed when it is moved aside and again after the fresh
  checkout; anything new or changed in it is kept before it is made writable and removed.
- **Older copies.** A copy with no `refs/mixtape/applied` (made by an older mixtaped) is compared
  with the commit its newest `git checkout` moved to, from HEAD's reflog, before HEAD itself,
  so a commit made in it isn't missed. mixtaped's `state.json` never recorded commits.
- **What counts as an edit.** The same bytes with only another mode are not an edit.
- **A copy partly removed by hand** (its folders are read-only, so `rm -rf` stops half way)
  refuses with the command that finishes removing it.
- **Retention by days kept, not the clock.** Kept copies stay for the newest 90 day folders,
  so a clock that jumps removes nothing; the size cap never removes older days to make room
  for a newest day that is over the cap by itself.
- **Install.** An earlier timer or launchd agent is stopped only once pairing succeeded, so a
  failed re-install leaves it running. A "no" on macOS writes the agent's plist outside
  `~/Library/LaunchAgents` and prints the command that moves it there.

## 0056 · 2026-11-29 · A failed or interrupted checkout of a copy is undone with nothing lost, and what is left is reported
Decision 0054 left three gaps: a failure after `git checkout` removed the new tree with
anything saved in it, a kill before the checkout left skills unreadable until the owner
stepped in, and an old tree left for the owner repeated its notice every minute without
reaching the hub. Now:

- **A failed checkout keeps its new tree's saves.** Before the new tree goes it is sealed,
  every file in it that differs from the commit being checked out (hashed in batches) is
  kept through the Keeper and named in the run's output, and it is listed again to keep
  anything that changed meanwhile; a tree still holding `.git` is never removed. If keeping
  fails, the new tree is moved aside under an `.mixtape-unkept-` name instead, and reported as
  holding something mixtaped couldn't keep.
- **An interrupted checkout is undone.** While a checkout is unfinished, the old index
  (`index.mixtape-old`) stays in `.git`, beside `mixtape-undo`, which records where HEAD and
  `refs/mixtape/applied` were and the name of the old tree being replaced. Finding them, the
  next pass, reachable hub or not, keeps anything saved in the new tree, puts HEAD, the
  recorded commit and the index back, moves `.git` into that very old tree (never another
  one left beside the copy), removes the new one and puts the old one back, so neither a
  missing skill nor the hub's change taken for an edit remains.
- **What is left is said once and reported.** An old tree left for the owner is printed the
  first time (a `<tree>.reported` marker beside it records that) and carried in the
  report's problems on every pass while it lasts, so the hub shows it, with a quoted
  `chmod -R u+w '<dir>' && rm -rf '<dir>'`.
- **Older copies.** A reflog entry counts as mixtaped's checkout only when its subject ends in
  `to <its own full id>`; without one, the baseline is the merge-base of HEAD and the commit
  about to be checked out, or that commit itself when they share no history (the hub's was
  rewritten), then HEAD.
- **A held lock reaches the hub.** Three runs in a row that find mixtaped's lock held say so in
  the report (a small counter beside `state.json`, written only by such runs and removed by
  the next run that takes the lock).
- **Install.** A "no" on macOS also removes an earlier install's `LaunchAgents` plist; a
  script stopped part way after pairing (Ctrl-C, a hang-up, a failing step) starts an
  earlier timer or agent again and says so, says plainly when that fails, and names a
  `LaunchAgents` plist that would start mixtaped at the next login.

## 0057 · 2026-11-28 · Keys for MCP servers live in an age keystore on the hub
MCP keys are kept by `mixtape-keystore`, one age file per key under `<state>/keystore/`
(folder 0700, files 0600), encrypted to the hub's own X25519 identity in
`<state>/keystore/identity.txt` (0600, made on first use with `create_new`, so the hub and
`mixtape-hub keystore` agree on one). `age` is pinned at `=0.12.1` with no optional features:
it is the reference Rust implementation of a small, audited format, the files can be read
with the `age` CLI in an emergency, and the same crate gives passphrase (scrypt) backups.
A key is read only into `Secret<T>`: no `Debug`, `Display`, `Serialize`, `Clone` or
`PartialEq`, zeroed on drop, reached only through `expose()`. Compile-fail doc tests and
a trait probe in `tests/secret.rs` keep it that way, and `mixtape-gateway/tests/expose_sites.rs`
lists every production call of `expose()`, so a new one is a reviewed change. Keys are set,
listed (names only) and removed with `mixtape-hub keystore`; reading a key from the terminal
never echoes it and never takes it as an argument, where the process list would show it.
`mixtape-hub keystore export <file>` writes every key into one age file encrypted to a
passphrase or an age recipient the owner gives (never to the hub's own identity, which
would make the backup useless off the hub), and `restore` puts them into another hub's
keystore. That is the offline backup "Moving the hub" asks for.
`age` 0.12.1, the newest release, is still built on the previous RustCrypto generation, so
`deny.toml` (decision 0049) skips duplicates under it with `skip-tree` and ignores
RUSTSEC-2026-0387 (crypto-bigint 0.5, reached only through age's P-256 recipient types,
which the keystore never uses). Both go when age moves on. Writing the age format by hand
on the newer crates was the alternative; a second implementation of a crypto format costs
more than a duplicate dependency tree.

## 0058 · 2026-11-28 · The MCP gateway forwards; it doesn't terminate MCP
`mixtape-gateway` is a transparent Streamable HTTP forwarder, written for Mixtape, not an MCP
endpoint built on the official Rust SDK. `rmcp` 3.12.0 (Apache-2.0, released 2026-11-26)
supports both 2025-11-25 and the stateless 2026-07-28, but it is a client and a server: a
proxy built on it would end each agent's session at the hub and open another upstream,
mapping every method, capability and notification by hand and negotiating versions twice,
and its API has changed with every weekly release. The gateway needs much less: it reads a
message's `method`, the tool name of a `tools/call`, and a `tools/list` result, and passes
everything else through, so it works with either protocol version without negotiating.
`rmcp` is pinned (`=3.12.0`) as a dev-dependency only, and `tests/sdk.rs` runs an rmcp client
through the gateway to an rmcp server at both versions, which is how the SEP-2243 headers
(`Mcp-Method`, `Mcp-Name`, `Mcp-Param-*`) were found to need forwarding.
- **Per request**: the `atg_…` gateway token (unknown or revoked: 401), the server in the
  latest signed update (404), the machine in its `machines` list (403); one JSON-RPC message
  per POST (batches are refused, so a call can't hide in one); `Mcp-Method` and, for a tool
  call, `Mcp-Name` must say what the body says (400), since servers may route on headers;
  `tools/call` of a tool outside `tools` gets JSON-RPC -32602 and never reaches the server;
  `tools/list` answers are filtered (JSON or SSE, bounded at 8 MB, an unreadable list is
  replaced by an error, never passed on).
- **Upstream**: only `content-type`, `accept`, the session, version and last-event headers
  and the SEP-2243 headers go up; the agent's own `Authorization`, cookies and Tailscale
  headers stay behind. The key goes in `Authorization: Bearer` or the named header, marked
  sensitive. Redirects are never followed (a 3xx is a 502), so the key reaches only the URL
  in the signed config; an upstream 401/403 becomes a 502 without its body. URLs are
  `https://`, or `http://` to the hub itself; a `{secret:…}` in a URL or in a hub command's
  `args` is refused.
- **Logging**: the use log (`<state>/gateway-log.jsonl`, 0600, the last 500) keeps time,
  machine, server, tool and verdict for each tool call and each refusal; Settings shows the
  newest 50. No body, argument, result, header or key is logged anywhere.
- **Where**: `/gateway/<server>` on the hub's router, the same Unix socket behind `tailscale
  serve`, not `/mcp/<server>`, which would share a prefix with the MCP page's own routes.

## 0059 · 2026-11-28 · Commands that need a key run on the hub
A stdio MCP server that needs a key (`kind = "hub"`) runs on the hub under the gateway,
option (a), not on each machine with the key fetched per session, option (b). With (a) the
key exists in one place, the hub, and reaches only that server's environment; with (b) every
machine that uses the server would hold the key in a process, in memory and in reach of
every other process of that user, and a lost laptop would mean rotating it. (a) costs a
server that needs files on the agent's own machine; such servers stay `kind = "local"` and
take no key (decision 0009).
- **Only from a signed update.** `mixtape_web::gateway::signed_servers` reads the newest
  stored release, checks its passkey signature again against the hub's enrolled keys and
  origin, takes the Knowledge commit it pins, checks that commit's tree against the signed
  tree hash and reads `mcp.toml` from that commit with `git cat-file`. Only that list
  reaches `Gateway::set_servers`, which is the only caller of `Supervisor::sync`, which
  alone starts children. The working copy, HEAD and unsent commits are never read, and a
  release that fails the check serves nothing. It runs when the hub starts and after each
  update is stored (`send_finish`). Tested in
  `the_hub_runs_a_command_only_from_the_signed_update`. Because the check uses the hub's
  current passkeys, removing the passkey that signed the latest update stops the gateway's
  servers until the next update is sent.
- **One child per server**, shared by every agent: the hub does the `initialize` handshake
  once (as 2025-11-25) and answers each agent's `initialize` from it, gives every request a
  fresh id and puts the agent's own back, refuses the child's own requests (sampling,
  roots) and drops its notifications. `server/discover` gets -32601, so a 2026-07-28 client
  falls back to `initialize`.
- **Environment**: cleared, then `HOME`, `PATH` and the entry's `env`, with each
  `{secret:<name>}` (a whole value only) read from the keystore at start. (Since "Hub-run
  servers run walled off", `HOME` is the server's own folder and the command runs in a
  sandbox.) A missing key keeps
  the server waiting, retried with the backoff. Its stderr is discarded, since a server's log
  may echo what it was sent.
- **Restart and stop**: restarted after 1 s, doubling to 60 s, reset after a minute up;
  killed (`kill_on_drop`) when an update drops or changes its entry.

## 0060 · 2026-11-28 · A gateway token per paired client
Each paired client (mixtaped on one machine and account) gets its own gateway token, `atg_`
and 64 hex characters, separate from its mixtaped token rather than derived from it: an agent
config holds the gateway token, and a separate token means a leaked agent config can't fetch
updates or send reports, and a leaked mixtaped token can't call tools. mixtaped gets it from
`POST /api/gateway/token` with its own token; each call replaces the last. Only a SHA-256 is
stored (`<state>/gateway-tokens.json`, 0600), with when it was issued and last used (at most
once a minute).
- **Scope** is the signed config's: a server's optional `machines` list names the machines
  that may use it, and `tools` the tools; with neither, every paired machine may use every
  tool. Keeping scope in `mcp.toml` means changing it takes a signed update, like the rest.
- **Revoking** is per client on the Machines page ("Revoke gateway"), behind a fresh passkey
  tap for the action `revoke_gateway:<client>` (decision 0038). It works at once, and the
  record stays marked revoked, so mixtaped can't simply ask again: the machine gets a token
  only once it is paired again (a new client). Unpairing a client or removing a machine drops
  its token; pairing again from the same machine and account replaces the client, so the old
  token goes too.

## 0061 · 2026-11-29 · MCP part 2: keyed servers reach agents through the gateway
Builds on MCP slice 1 (0055) and the gateway decisions above.
- **One parser.** `kind = "hub"` and `kind = "remote"` are `mixtape_core::catalog::mcp_gateway`'s
  `GatewayServer`, read by `mixtape_fs::mcp::parse_mcp` beside local servers; the gateway's
  own reader is gone. `{secret:<name>}` is valid only as a whole env value of a hub server,
  and a remote server names its key by `key = "<name>"`; local servers still refuse both.
  Every literal value still goes through the secret detector, and the push check counts a
  whole reference and a remote server's key name as names, not keys. Slice 1's refusals of
  `!`, `$NAME`, `${…}`, `{env:}` and `{file:}` in owner-written values stay.
- **Keys on the MCP page**: a Keys section lists every stored key and every key a server
  names, by name only, and sets, replaces or removes one behind a fresh tap (`set_key`,
  `drop_key:<name>`, decision 0038). The value comes in a write-only field, is taken out of
  the form into a `Secret` before anything else, and the answer is a redirect.
- **What agents get**: mixtaped asks the hub for its gateway token when it is missing and a
  gateway server is meant for its machine, and keeps it in three 0600 files. Claude Code's
  plugin gets `{"type": "http", "url", "headersHelper": "cat '<headers.json>'"}`, OpenCode
  `"Authorization": "Bearer {file:<token>}"`, Pi `"Authorization": "!cat '<auth>'"`; each was
  checked on the real agent against a local server that logged the header. These generated
  entries are the only place Mixtape writes a file reference or `!` command, and the check
  page names them ("Gateway address and token file"). Codex and Antigravity take a token
  only inline or from their environment, so they get none rather than a token in plain text.
  Without a token, gateway entries written before stay as they are.
- **The check before sending** shows a hub or remote server's URL or command, its key by
  name ("search from the hub's keystore, sent as Authorization: Bearer"), its tools and
  machines, and what agents get.
- **Bring in with its key**: a server in Pi's, Antigravity's or Codex's own file with one key
  (an env value or one header) becomes a hub or remote server in one confirmed step behind a
  tap (`bring_in_key`). The confirmation names each step: store the key, add the entry to
  `mcp.toml`, remove the entry from the agent's file, keep a copy. The form carries the
  SHA-256 of the file the page was made from; confirming refuses if the file differs, and
  checks it again just before the rewrite. The copy, in the hub's state folder, is the old
  file with every occurrence of the key replaced by a note, so the key is never written
  anywhere new. Claude Code's `~/.claude.json` is never edited, and `OpenCode`'s files keep
  comments Mixtape would lose, so those are refused with the reason.
- **Phone top bar**: at phone widths the System/Light/Dark switch moves from the top bar to
  Settings (a segmented control), and every top-bar target is at least 32px wide down to
  320px.

## 0062 · 2026-11-29 · What the gateway passes on, and what a hub-run server can reach
- **Methods**: POST carries messages and gets every check; the message forwarded is the
  one that was checked, written out again from what was parsed (a key given twice counts
  once, as read). GET (the server's own stream) and DELETE (the end of a session) pass
  only without a body. Any other method, or another spelling of one, gets 405 and a line
  in the use log.
- **A `tools` list bounds the whole server**: with one set, only `initialize`,
  `server/discover`, `ping`, `notifications/*`, replies to the server, `tools/list` and
  the listed tools' `tools/call` pass. Resources, prompts, completions and any other
  method are answered with JSON-RPC -32601. Without a `tools` list every method passes.
- **Upstream answers**: a failing answer (not 2xx) comes back as its status only.
- **Hub-run servers run on the hub, as the hub's user, with access to the hub's files**
  (replaced by "Hub-run servers run walled off": they no longer reach the hub's files):
  its state folder (keystore identity, sessions, tokens, updates) included. The check page
  says so for every `kind = "hub"` server: "The hub, with access to the hub's files". Only
  run servers you would trust with the hub. Each starts in an empty private folder, with a
  cleared environment holding only `HOME`, `PATH` and its own `env`. The hub runs no
  command that lives in or names a file in a checkout of the knowledge or public skills
  repo (by path, and where the command resolves on the PATH), checked when servers load
  and again just before each start; slice 1's refusals of values an agent or shell fills
  in apply to hub servers too, and the check page flags inline shell code for them.
- **Keys**: the keystore refuses a key name that itself looks like a key, from the page
  and the CLI; a remote server's `header` goes through the secret detector; the push check
  counts only a remote server's own `key` and `header` as names.
- **Gateway tokens**: a token file that can't be read refuses every token and issues none.
- **Reloads** of the signed servers run one at a time, and servers from an older update
  never replace a newer one's.

## 0063 · 2026-11-29 · A hook brought into Mixtape carries its script
Bring in used to write a `run.sh` that only repeated the hand-made command, such as
`python3 ~/.claude/hooks/no-worktrees-in-projects.py`. The script it named stayed in the
hub's home, so on every other machine the installed hook ran a missing file; `python3`
exits 2 there, which Claude Code reads as a refusal for a "before a tool runs" hook, so every
matching tool call on that machine was blocked. Now:

- **Bring in carries the script.** The command is read as `sh` reads it
  (`mixtape_core::catalog::hook_command`: quotes, `~/`, `$HOME`, `NAME=value` and `env`
  prefixes, `exec`, `command`, `nohup`, `nice`, `timeout`, interpreters with the options
  it knows (and their values), `uv run`, `deno run`, `bun run`, redirects to `/dev/null`
  and `2>&1`), cut into simple commands at `|`, `&&`, `;` and the like, so every script
  the line runs is found. Programs under `/usr`, `/bin`, `/sbin` and `/opt` come with the
  system and aren't carried; an interpreter anywhere else (a venv) counts as a local path.
  When the line runs one file in the home, that file is copied into the hook's folder with
  its execute bit, and `run.sh` calls the copy as `"$(dirname "$0")/<file>"`
  (`mixtape_fs::hook_carry`). It must be a regular file (not a link), text, at most 256 KB,
  not in a place for keys (`.ssh`, `.gnupg`, `.aws`, `.kube`, `.docker`, `.config/gh`,
  `.env*`, `.netrc`, `.git-credentials`, `.pgpass`, `id_rsa`-like files, `*.pem`,
  `*.key`), hold no secret (the refusal names the line, "line N looks like a secret",
  never its text), and not use a code file beside it (named as a whole word, or
  by stem on an import line; short, generic and backup names are ignored), since that
  file wouldn't come along. A redirect's target (`>> ~/hook.log`, `< in.json`) is a path
  the line names, never a program or a script: mixtaped doesn't ask a file the line writes
  to exist (the shell creates it, though under `dash` its folder must be there), and does
  ask for one it reads. Bring in still keeps a hook naming such a path on the hub's
  machine, as for any other path on its line. A here-document (`<<EOF`) is unclear by
  its own reason.
- **One secret detector for scripts (settled).** Whole scripts are checked by
  `mixtape_core::catalog::secret::secret_in_script`, built for code in any language and kept
  to a corpus test of real shapes (`crates/mixtape-core/tests/script_secrets.rs`): a key's
  own shape anywhere, comments included (known prefixes with a random-looking rest, AWS
  key ids, JWTs, PEM and PGP private key blocks (the whole header line and a base64
  body, not a regex or marker naming it), Slack and Discord webhooks and any URL
  with a token after `webhook`, Telegram bot tokens); outside comments also a password in
  a URL, a credential after `Bearer`, `Basic` or `Authorization: token`, `curl -u`,
  `mysql -p`, `sshpass -p`, a header in a string, `auth=("u", "…")`, and a literal
  assigned to a key name in any form (quoted, typed, shell-style, YAML, JSON, split by `+`
  or across lines, or as a fallback default). It leaves alone expansions and references,
  placeholders, format templates, values in parentheses, a string that is only part of
  an expression (`"Bearer " + token`) or sits inside a call other than an environment
  lookup, environment variable names, paths, URLs, regular expressions, digests,
  plain words, numbers, and hex or UUIDs under hash-, id- or session-named keys (under any
  other key name they count), and names that only describe a key (`KEY_PATH`, `TOKEN_URL`,
  `token_re`, `cache_key`, `input_tokens`, `PASSWORD_DISPLAY`, `password-store`). It reuses the MCP detector's helpers (`jwt`, `uuid`,
  `path_shaped`, the token prefixes) rather than repeating them. A refusal names the line,
  the key's own `BEGIN` line for a key block. A hook's one-line command keeps
  `mask_secrets`, which also masks what the pages show; the two answer different
  questions (hide a value in a line, find a key in a file), and the command check is
  unchanged.
- **Anything that can't be carried stays on this machine.** A missing file, a folder, a
  link, a path outside the home, local paths among the arguments, or a line the reader
  isn't sure of (other variables, globs, `$(...)`, joined commands, relative paths,
  unknown options) never gets a guess: Bring in adds `machines = ["<hub's machine name>"]`
  to `hook.toml`. `machines` is a new optional field, compared ignoring case with the name
  each machine was paired under (`mixtaped pair --machine`, by default its host name). The
  hub's machine is the paired machine named like the hub's `hub_name`; when none is, Bring
  in and the repair refuse to add a limit (the row says to pair this machine under that
  name first) rather than write one that holds no machine. Home and the Hooks page flag a
  limit naming no paired machine, and an empty list, which mixtaped refuses to read. A
  mixtaped from before this field reads the manifest as invalid and skips the hook, which
  fails safe.
- **mixtaped checks what a wrapper runs.** A hook limited to other machines is left out
  silently. Every file a one-line `run.sh` runs outside its folder must be on the machine
  (a file for an interpreter, runnable when called directly), and a copy it calls in its
  own folder must be there. A hook meant for every machine is also skipped when another
  path its line names is missing, or when its line names paths Mixtape can't read for sure
  (refusing rather than guessing; a `machines` limit is the owner's way to keep such a hook
  on chosen machines). The line "hook <name> skipped here: …" is in the report's problems
  every pass and in the output the first time only (the lines said are kept beside
  `state.json`). MCP servers' `requires` use the same check
  (`mixtape-client::fsx::missing_here`), asking only that the path exists, as before.
- **Check before sending names outside paths.** The hook rule there lists, with the red
  "!", every local path outside the hook's folder named by its wrapper's command (or by
  each command line of a shell script), and says when a hook runs only on some machines.
- **A one-time repair.** Home's To Review offers **Bring its script in** for a Global hook
  whose one-line `run.sh` still names something in the home (system files such as
  `/usr/share/...` or `/etc/hostname` raise nothing): one change copies the file in and
  rewrites the command line (and adds the machine limit when the line names other paths).
  When the file can't be brought in from the hub's machine it offers **This machine only**
  instead, or says to pair this machine under the hub's name first when a limit is
  needed and no paired machine has that name. A healthy limit is the owner's choice and
  isn't listed; one naming no paired machine is ("<name> runs only on X, but no machine
  is paired as X"), as is an empty list. `mixtaped status` and `--dry-run` show every hook
  skipped on the machine.

- **Where a carried script goes before the tap.** Opening Check before sending pushes the
  knowledge repo to its git remote, carried scripts included; machines get nothing until
  the passkey tap. If the owner runs their own sync job on the hub's knowledge repo, it can
  push Mixtape's commits before they've been checked.
- **The owner confirms.** The secret check on carried scripts is a best-effort guard for
  common key shapes; Check before sending marks each carried script ("Carries <file>. Read
  it for keys before sending.") and is where the owner confirms.

What this can't see: paths a script opens while it runs, files a carried script imports or
sources beside itself, and a script that differs between machines (the hub's copy wins).


## 0064 · 2026-11-30 · The product is called Mixtape, with an 80s cassette brand
The product is called Mixtape, replacing the Stone & Instrument look (decisions 0006
and 0052) with an 80s cassette brand: a flat emblem in parallel outline strokes, an Alfa
Slab One wordmark, and five stripes, one for each thing Mixtape carries (skills,
instructions, memory, hooks, MCP servers), always in that order and colour. The retro look
stays in the logo, the Home banner and the landing page; the working app is quiet (Inter,
plain sheets, a dark rail). The spec is `documents/design.md`.

## 0065 · 2026-12-03 · The landing page moves to mixtapeai.dev
The owner bought `mixtapeai.dev` for Mixtape. The site's Worker is now `mixtape-site` and serves
both `mixtapeai.dev` and `www.mixtapeai.dev` as Workers custom domains; the page's canonical and
sharing URLs name the bare domain. Everything else in decision 0017 stands. A deploy under the
new name creates a new Worker rather than renaming the previous one, so the old Worker keeps
serving the old domain until the owner deletes it once the new domain serves the page.

## 0066 · 2026-11-28 · Editing a skill's other files in the hub
A signed-in owner can edit any text file of a skill, and add, rename or delete one, not only
`SKILL.md`. The rules live in `mixtape_fs::skill_files` (no HTTP or git types); the handlers
in `mixtape-web::skill_files` are thin, and every change is one commit through
`mixtape-web::change`, so the git lock, `main` for projects, dirty-path refusal, byte restore
on failure and the `Mixtape-Change` trailer are the same as for every other change.
`SKILL.md` keeps its own editor (`edit.rs`), so the two-pipeline debt stays where it was
and this feature doesn't add to the older one.
- **Paths.** Only inside the skill's own folder: plain names joined by `/`, no `..`, no
  absolute path, no NUL or `\`, and no hidden name. Hidden names are refused outright
  (which covers `.git`) because the catalog never lists them, so a file Mixtape made there
  could not be opened again. Every component, the skill's folder included, is checked for
  a link before anything is read or written; nothing goes through or onto one.
- **Text only, 256 KiB.** UTF-8 without NUL, at most `MAX_FILE_BYTES` (256 KiB, the same
  limit the read-only viewer already had). Text is normalised as the SKILL.md editor does
  (LF line ends, one final newline).
- **Execute bits.** A save keeps the file's bit (the temporary file is made `0755` before
  it replaces the old one), a rename moves the same file, and a new file is never
  executable: making something runnable stays a deliberate act outside the browser.
  The catalog now records each skill file's bit (`Skill::executables`), so the "has
  scripts" note follows real executables as well as names.
- **Installable stays installable.** A skill `library::installable_folder` accepted before
  the change must still pass after it; otherwise the change is refused and put back. A
  skill already flagged can still have its files edited.
- **SKILL.md** is never renamed or deleted here.
- **Pages.** The file page's pencil opens the editor and its aside offers Rename… and
  Delete…; the skill page offers Add a file…. Every one of these sub-pages has the
  masthead's back button to the page it came from (editor → file, confirmation → file or
  skill, file → skill). They use the Mixtape sheets and tokens already in `mixtape.css`; the
  only new rules are the `.file-form` textarea and the rename's from-line.
- **Confirmation.** Add and rename ask for the path, then show a confirmation; delete shows
  one. The confirmation states where it commits and, for a store skill whose `SKILL.md`
  declares hooks, that the change will be shown on the check before sending. That check is
  not a new rule: `review::skill_change` already shows any change in such a skill's folder.
  Scripts in a skill without hooks are counted, as before, since an agent chooses to run
  them.

## 0067 · 2026-11-29 · Hub-run servers run walled off
A `kind = "hub"` server ran as the hub's user with the hub's files in reach: the keystore
and its identity, sessions, machine and gateway tokens, updates, the hub's config and every
repo. One compromised MCP package would have owned the hub. Now each runs in a bubblewrap
sandbox with the least it needs, or doesn't run (`mixtape_gateway::sandbox`).

| A hub-run server | |
|---|---|
| Sees, read-only | the system folders (`/usr`, `/etc`, `/opt`, `/bin`, `/sbin`, `/lib*`), the target of `/etc/resolv.conf` when it leads into `/run`, and what its command needs: the executable as found on the hub's PATH and where its links lead, each one's install tree, a script's `#!` interpreter and its tree, and each existing path its arguments name |
| Has, writable | `<state>/mcp-servers/<name>/home` (its `HOME`, kept between starts unless its command or arguments change), `<state>/mcp-servers/<name>/work-<id>` (where it starts, one per start) and its own `/tmp` |
| Environment | `HOME` (its own folder), the entries of the hub's `PATH` it can see, its `env` with its own keys, and `PWD`; nothing else of the hub's (not `MIXTAPE_HUB_CONFIG`, `STATE_DIRECTORY`, `XDG_*` or any token) |
| Network | the hub's own: the internet, and also this machine's loopback services, the LAN and the tailnet, including the hub's own pages, which it can read (see "What remains") |
| Never sees on disk | the hub's home (an empty tmpfs, as named and as its links resolve: SSH keys, browser profiles, other agents' keys), the hub's state folder (keystore, identity, sessions, tokens, updates) but for its own folder, the hub's config folder and `hub.toml`, the knowledge and public skills checkouts, the projects folder and each project repo, other servers' folders, `/run` (the hub's socket, the user's D-Bus and systemd) and other processes |
| Can't | gain privileges (no capabilities, `no_new_privs`), make further user namespaces, reach the terminal (own session), or outlive its server |

The command, ending with what the server runs:
```
bwrap --unshare-all --share-net --unshare-user --disable-userns --die-with-parent
      --new-session --cap-drop ALL
      --ro-bind /usr /usr --ro-bind /etc /etc …   (a link such as /bin -> usr/bin made with --symlink)
      [--ro-bind <resolv.conf target> <same>]
      --proc /proc --dev /dev --tmpfs /tmp --tmpfs <hub's home> [--tmpfs <its resolved path>]
      --ro-bind <each read, links resolved> <as named> …
      --tmpfs <hidden folder> | --ro-bind /dev/null <hidden file>   (a hidden path inside a system folder)
      --bind <own home> <same> --bind <work> <same> --chdir <work>
      -- <resolved command> <args…>
```
- **One place judges every path** (`Rules` in `mixtape_gateway::sandbox`). It takes the home
  and every hidden, credential and runtime path once, as given and with links resolved, and
  every check compares against all of those forms, so a home, `~/.local` or a state folder
  reached through a link is walled off the same
  (`a_home_behind_a_link_hides_the_keystore_the_same`).
- **What may be shown** is judged as named and with its links resolved, and must pass both:
  only a plain file or a folder, never a socket, device or pipe (a read-only mount doesn't
  stop connecting to a socket); never a runtime place (`/run`, `/var/run`, `/dev`, `/proc`,
  `/sys`, `/tmp/.X11-unix`, the hub's `XDG_RUNTIME_DIR`); never a file directly in the home
  (`~/.bash_history`);
  never the root, the hub's home or a folder holding it; a folder at least two levels down
  (in the home, or from the root), so `~/.local` and `~/.cargo` never are while
  `~/.local/bin` and `…/mise/installs/node/22` are; and never a hidden path, a credential
  place in the home (`~/.ssh`, `~/.gnupg`, `~/.aws`, `~/.config/gh`, `~/.config/op`,
  `~/.cloudflared`, `~/.netrc`, `~/.npmrc`, browser profiles, agents' own folders and auth
  stores such as `~/.t3`, `~/.local/share/opencode` and `~/.local/share/amp`, …), a path
  inside one or a folder holding one.
  What fails is not shown at all, never shown with parts covered: an argument naming `~`,
  `~/.ssh`, the state folder, a parent of it or a link into it is simply absent inside.
- **The install tree** of an executable is `<prefix>` for `<prefix>/bin/<exe>` (a node, python
  or uv install), else its own folder, else only the file, whichever is first showable. A
  command that lives in a project repo or another hidden place has nothing shown, so it
  can't start.
- **`/etc` is read whole.** On the hub it was checked on, nothing in it the hub's user can
  read is a credential: SSH host keys and network secrets are root's alone, and stay
  unreadable inside the user namespace.
- **The cache** is the server's own `HOME`, under the hub's state folder, not the owner's
  `~/.npm` or `~/.cache`: those hold every other tool's downloads (a server could plant code
  another tool then runs) and `~/.npmrc` can hold a registry token. Kept between starts, so
  `npx -y` and `uvx` download once, not on every restart, and per server, so one can't poison
  another's. It is emptied when the server's command or arguments change, so nothing an
  earlier version left there (a cache, an `.npmrc`) carries over into a pinned one; a
  restart for a key or a crash keeps it. It goes when its entry leaves the signed update. Checked with real
  `npx -y @modelcontextprotocol/server-everything` and `uvx mcp-server-time` servers.
- **Keys** reach the server as before, in its environment, which bubblewrap passes on as its
  own: `--setenv` would put a key in bwrap's command line, which every process can read.
- **Lifetime**: bwrap is the hub's child; stopping a server kills it, and with
  `--die-with-parent` and its own PID namespace every process inside dies too, a daemon in
  its own process group included. The same happens if the hub itself dies. Each start has a
  work folder of its own, removed when that child stops, and a replacing start waits for the
  task it replaces to end, so one start's cleanup never touches another's folder; a
  removed server's folder goes only once it has stopped and no server of its name runs. Replacing or removing a key on the MCP page starts the
  servers that use it again at once (a key set with `mixtape-hub keystore set` while the hub
  runs is used from the next start).
- **The hub starts the exact path it checked**: the command as found in an absolute folder of
  the hub's PATH, so the repo check and the start agree.
- **Found once, at start, and logged.** `mixtape-hub` looks for bubblewrap in `/usr/bin/bwrap`
  and `/bin/bwrap` (or `MIXTAPE_HUB_BWRAP`, for one installed elsewhere), never on its PATH,
  which may list folders the hub's user can write; and uses it only if it and every folder
  above it are root's and writable by no one else. It then runs it once with the same
  namespaces. Without one that works, it starts no hub-run server: each
  answers "Not started: this hub can't isolate servers (install bubblewrap)", and the MCP page
  shows that as a red "!" on each hub server.
- **No systemd-run fallback.** A transient user service can enforce most of the same walls
  (`ProtectHome=tmpfs`, `PrivateTmp`, `InaccessiblePaths`, `BindReadOnlyPaths`,
  `NoNewPrivileges` all worked here), but its environment is a unit property that
  `systemctl --user show` prints, so the key would be readable by every process of the user;
  systemd expands `$` in its arguments; and the child is the user manager's, not the hub's,
  so stopping it needs another call and a crashed hub leaves it running. bubblewrap is one
  small package in every distribution (Flatpak depends on it).
- **No opt-out.** A switch to run unwalled would bring back the state this decision ends, for
  the cost of installing one package.
- **The hub's service unit** (`deploy/mixtape-hub.service`) allows `@mount`, which bubblewrap
  needs inside its user namespace (without it the unit's filter killed bwrap with SIGSYS),
  and drops `MemoryDenyWriteExecute`, which children inherit and under which node's JIT
  aborts, so no `npx` server could have run.
- **What remains: the network is the hub's own.** Probed from inside a sandbox: the hub's
  socket, the user's D-Bus and systemd's private socket (all under `/run/user`) are out of
  sight, and on that hub the session bus listens on a path, not an abstract socket. But
  every TCP service on the machine's loopback is reachable, as are the LAN and the tailnet,
  the hub's own `tailscale serve` ports included. Confirmed: `tailscale whois` on the hub's
  own tailnet address returns the owner, so a request from the hub machine through
  `tailscale serve` carries the owner's login, and a walled server can read the hub's pages
  (`/memory`, `/skills`, `/instructions`, `/hooks`, `/mcp`, `/machines`), though not change
  anything, which needs a passkey. Neither pasta nor slirp4netns was installed, so a private
  network namespace with outbound-only internet wasn't possible without a new dependency;
  Landlock can only allow TCP ports, not addresses, and applying it needs a launcher
  because the workspace forbids `unsafe`. So every place a hub server is shown says it in
  one line: "Runs on the hub. Can use the network, read what Mixtape shows, and reach other services on this machine." (the check before sending, by a red "!", and the "Hub" mark on the MCP
  page); the security guide names the specifics; the debt register holds the fix. There is no seccomp filter beyond the hub unit's. A
  command found as a mise or asdf shim doesn't see the installs the shim leads to (mise then
  tries to download the tool again, into the server's own folder): name the install's own
  path. Paths the server should write (a filesystem server's folder) are
  read-only.

## 0068 · 2026-12-03 · Knowledge pushes only after the passkey tap
Previously `mixtape-web::distribute::prepare` (called by `/send/start`) pushed Knowledge to
its git remote before building the update manifest and before showing Check before sending
(decision 0063 noted the gap for carried hook scripts). That meant an edit or carried script
could reach the git remote before the owner reviewed it or tapped their passkey.

Now `/send/start` is read-only with respect to remote git: `mixtape-web::release::build` pins
Knowledge at its local `HEAD` (commit and tree hash) when its branch has a configured
upstream and unpushed commits, and otherwise at its upstream; public skills stay pinned at
their upstream as before. Only in `/send/finish`, strictly after `mixtape_verify::verify`
accepts the owner's passkey signature and before the signed update is saved, does the hub
push Knowledge:

- **Exact pinned commit only.** `mixtape_git::Repo::push_commit` pushes `<pinned>:<merge>`
  (skipping the push when `is_pushed` sees the upstream already holds that commit, e.g.
  when a later commit was pushed in between). A commit made locally between `/send/start`
  and `/send/finish` stays unpushed and unreviewed until the next send.
- **Fail closed.** Under the hub's git lock, the hub checks that the release number is
  still unused, re-checks `mcp.toml` across `@{upstream}..<pinned>` for keys, and pushes.
  If the push fails for any reason, no signed update is stored and the error is returned so
  the owner can fix the remote and send again.

## 0069 · 2026-11-28 · A checked update is a type
`mixtape_verify::verify_release` is the only way to make a `VerifiedRelease`, and it always
checks the passkey signature over SHA-256 of the exact manifest bytes first; only then
does it parse them and check the label against the manifest's number, so nothing unsigned
is read as a manifest. An empty origin or relying party verifies nothing, and mixtaped
refuses a malformed hub address before anything else. Its fields are private. The hub's
release store takes only a `VerifiedRelease`. mixtaped may apply again the update it
already applied without checking its signature again (the key that signed it may since
have been rotated away), so its apply path (`sources::sync`, `sources::existing` and
`pass::apply_release`) takes an `ApplicableRelease`: a `VerifiedRelease`, or what
`mixtape_verify::already_applied` returns for those exact bytes, matched by the number and
digest mixtaped stored after verifying them. The store doesn't take that type. Code that
skips the check doesn't compile; `compile_fail` doctests in `mixtape-verify`,
`mixtape-client` and `mixtape-web` keep that true. The numbering rules (`Manifest::check`)
stay in the core and run after. A `VerifiedRelease` proves the check ran, not which keys
it ran against: the caller still passes the trusted keys.
Owner keys have one type, `mixtape_core::release::OwnerKey`, with the algorithm kept as text
so a key of an unknown kind is ignored instead of refusing the update; `mixtape-verify`
uses it directly, so the two converters that copied it into a second type are gone, and
so is `mixtape_verify::Assertion` (the core's `Signature` is the same thing).

## 0070 · 2026-11-28 · The login header counts only on tailscaled's connections
Reading trusted `Tailscale-User-Login` (0012), and any process running as the hub's user
could open the socket and send that header itself. Planned for this was `mixtape-tailscale`
with Tailscale WhoIs. Checked against Tailscale 1.104 (source of `ipn/ipnlocal/serve.go`
and `ipn/localapi/localapi.go`, the identity-headers docs at
https://tailscale.com/s/serve-headers, and a real daemon, read-only):
- For every proxy backend, `unix:` included, `tailscale serve` deletes any `Tailscale-User-*`,
  `Tailscale-Headers-Info` and `Tailscale-Funnel-Request` header the client sent. It then
  runs WhoIs on the real connection itself and sets `Tailscale-User-Login`,
  `-User-Name` and `-User-Profile-Pic`, plus `Tailscale-Headers-Info`. Tagged devices
  and Funnel requests get no login. It also sets `X-Forwarded-For` (the peer's tailnet
  address, no port), `X-Forwarded-Host` and `X-Forwarded-Proto`, and `Host: localhost`.
- Over a Unix socket the backend gets no peer address except that header.
- Any local user can call the LocalAPI WhoIs: the socket is mode 0666 and reads need no
  operator rights. WhoIs answers for any tailnet address it is given, and every local
  user can list those addresses with `tailscale status`.
- So WhoIs can't bind a request to a peer here. A forger would send an allowed device's
  address in `X-Forwarded-For`, and WhoIs would confirm it. tailscaled has already run
  WhoIs on the real connection, so a second call adds nothing.
- `tailscale serve` can't add a custom header, and a `unix:` target takes no path. Its
  config is readable by every local user through the LocalAPI, so a secret placed there
  would be no secret.

What does tell tailscaled apart is the kernel. A Unix socket reports the user id of the
process that connected (`SO_PEERCRED`), and a process can't fake it. tailscaled runs as
root, the hub as its own user. `mixtape-tailscale` therefore reads the peer's user id for
every connection (`Peer`, axum connect info) and believes the login only when that id is
`serve_uid` (hub config, default 0). Other connections get a 403 that says to come
through `tailscale serve`, and the hub logs the refused id. No WhoIs, no secret, nothing
for the installer to set up.

What it doesn't stop: root, and a process of the hub's user that edits `hub.toml` or the
hub binary and restarts the hub, or writes to the repos directly. The account still has
to be the owner's alone. Where tailscaled runs as the hub's own user (userspace mode),
`serve_uid` must be that id and the check can't tell them apart; the hub warns at start.
`serve_uid` can only be 0 or the hub's own user id, because the 0700 folder and 0600
socket admit only those two; the hub refuses any other value at start.
The e2e proxy runs as the test's user, so worlds set `serve_uid` to it. The security
journey shows the default refusing a forged login sent straight to the socket.

What it doesn't stop either: any process on the hub machine, another local user's
included, opening the hub's own Tailscale address. That connection really comes through
`tailscale serve`, which attaches the hub machine's own login, and the installer puts that
login in `allowed_logins`; so the process can read the hub and, in the first-run window
(decision 0018), enrol the first passkey. Writes after that still need a passkey. Two real
mitigations, documented and printed by the installer when it writes the config: a hub
machine only the owner uses, or a Tailscale tag or separate login for the hub machine that
isn't in `allowed_logins`. A request carrying more than one login header, or a
`Tailscale-Funnel-Request` header, has no login.

## 0071 · 2026-12-03 · The hub's commits say Mixtape
The hub's commit subjects end "in Mixtape" (or "into Mixtape" for Bring in) so the knowledge
repo's history uses the product's name, alongside the `Mixtape-Change: hub` trailer. Review's
"changed outside Mixtape" count (decision 0040) still leaves out older trailer-less commits
by subject (`review::hub_subject`).

## 0072 · 2026-12-03 · Complete codebase and runtime rename to Mixtape
All crates (`crates/mixtape-*`), binaries (`mixtape-hub`, `mixtaped`), systemd and launchd
units (`mixtape-hub.service`, `mixtaped.service`, `mixtaped.timer`, `mixtaped.plist` with
label `dev.mixtapeai.mixtaped`), config/state/share/socket paths (`~/.config/mixtape`,
`~/.local/state/mixtape-hub`, `~/.local/state/mixtape-client`, `~/.local/share/mixtape`,
`mixtape/hub.sock`), repository/git markers (`mixtape.toml`, `mixtape/placements.toml`,
`refs/mixtape/applied`, `Mixtape-Change`, `mixtape-undo`, `index.mixtape-old`), harness
markers (`mixtape-mcp`, `# mixtape:`, `mixtape:` JSON keys), web assets and session/CSRF
identifiers (`/static/mixtape.css`, `/static/mixtape.js`, `__Host-mixtape`, `mixtape-csrf`,
`X-Mixtape-CSRF`), deploy/CI workflows, E2E suite (`mixtape-verify`), and documentation now
use Mixtape consistently throughout with zero legacy brand references remaining.

## 0073 · 2026-12-03 · Guided first-run on Home
A new hub's owner had no thread to follow: Home said "Nothing has been sent", Tidy up
offered outside skills, and nothing mentioned the passkey or pairing a machine. Home now
shows **Get started**, a four-step checklist in one sheet under the banner: add your
passkey, bring in what's here, add a machine, send your first update. The first step left
with an action has the one solid button; done steps are ticked and muted. Once all four
are done the sheet is gone and Home is the banner, the tiles and To review.

Every step is read from what the hub holds (`mixtape-web::home`: passkeys, the catalog and
the outside scan, paired clients, the release store), not from a "done" marker, so it can't
drift from the truth. Passkeys and sent updates stay, so in practice it comes back only if
every machine is removed, showing that one step. This replaces the parked `first-run`
branch's marker file and its separate Needs a look page: Mixtape's To review on Home stays
the one list of what waits, and Get started takes over its rows only where they would say
the same thing twice (the first Send, and bringing in while Mixtape holds nothing).

To review also lists outside notes and the owner's own outside hooks not yet decided on,
each one row leading to that page's Outside Mixtape (tool-owned hooks don't count). Home's
tiles are now five, one per stripe, adding MCP servers. The fix that a hook already brought
in stops showing as outside (`mixtape-fs::outside`, `already_in_mixtape`) was already on
`main`.

## 0074 · 2026-12-03 · Machines fetch pinned trees from the hub
Machines fetched each update's files from the git remote the update named, so every
machine needed credentials for a private repo and the owner needed a remote at all. Now
the hub serves them, and the remote is optional: a backup off the hub's machine and still
the way memory written by agents on other machines comes back (decision 0008).

- **The endpoint.** `GET /api/source/{key}/{commit}`, strictly authenticated with the
  machine's token (`Clients::authenticate`, never unauthenticated, never accepting gateway
  or CLI admin tokens), behind the hub's Tailscale peer-UID login middleware. `key` is
  `knowledge` or `public-skills` and `commit` a full lowercase object id (`mixtape_git::check_oid`).
  The hub answers only when a stored `VerifiedRelease` (signature verified against the hub's
  enrolled owner keys for this hub's origin) pins that commit for that source, and only with
  that update's tree: 200 with `application/x-git-packed-objects`, a git pack of the tree
  and everything in it. Anything unpinned or unverified is 404, wrong/missing auth is 401,
  a tree failing safety checks is 422, and excess concurrency returns 503. The hub logs the
  source, commit, machine and OS user, never content.
- **Why a pack, not a tar.** `git pack-objects --stdout --revs` fed the tree id sends the
  tree, its subtrees and blobs, and no commit, so no history, no message and no other
  tree is in it. Modes (`100644`, `100755`, `120000`) and link targets are part of the tree
  objects, and git checks every object's hash as it reads the pack, so the tree hash
  mixtaped compares is exactly git's own; `git archive` would apply `export-ignore`,
  `export-subst` and line-ending attributes and lose that. The pack streams from git
  through a four-chunk channel of 64 KiB, bounded by `MAX_CONCURRENT_PACKS` (4) and
  `MAX_PACK_BYTES` (256 MiB), so hub memory and process count stay bounded.
- **Tree safety checks.** Both the hub (before packing) and mixtaped (in an isolated staging
  repo before moving the pack into the live copy) run `mixtape_git::Repo::validate_tree`:
  enforcing file-count (20,000) and uncompressed total-byte (256 MiB) caps, allowing only
  regular files (`100644`), executables (`100755`) and symlinks (`120000`) (rejecting
  gitlinks/submodules `160000` and special/unknown modes), rejecting absolute, `..`, `.` and
  `.git` path components, and rejecting symlinks (including chained symlinks) whose targets
  escape the tree or point into `.git`.
- **mixtaped.** For each source it first looks at the copy: the pinned commit already there
  (from a remote) with the right tree, or HEAD at the pinned tree, means nothing is
  downloaded, and 0042's pristine check still decides whether anything is written. Else it
  asks the hub (never following redirects), unpacks the pack with
  `git index-pack --stdin --strict --max-input-size=...` inside an isolated staging repo
  beside the copy, verifies the complete signed `TreeHash` and `validate_tree`, and ONLY
  THEN moves the verified `.pack`/`.idx` into the live copy's `.git/objects/pack/`. A bad
  or unsafe pack never touches the live copy. A copy that came from the hub has no commit
  of the owner's, so mixtaped checks out a fixed parentless commit of the tree (author
  `Mixtape <mixtape@invalid>`, time 0), keeping mixtaped's existing keep-before-update
  (`refs/mixtape/applied`) and read-only copy invariants intact. When the hub fails and the
  update names a remote, mixtaped falls back to fetching the pinned commit from it, checks
  its tree, and the copy gains that remote. With no remote, the update is refused for
  knowledge and public skills.
- **Sending.** A store repo without a remote is pinned at HEAD, its manifest entry leaves
  `remote` out (read as `None`), and `finish_send` skips git push (still checking `mcp.toml`
  for keys). A repo with a remote keeps push-after-tap (pinning HEAD when ahead of upstream
  for Knowledge and pushing that exact commit after the tap, or upstream otherwise) and
  keeps the "isn't pushed to its remote yet" refusal. Manifests with a remote are
  byte-for-byte the old shape, so mixtaped builds already out there read them.
- **Trust.** The hub joins GitHub as untrusted storage: what arrives must have the signed
  tree hash and pass strict unpacking and tree validation. What a machine token can now
  read that it couldn't: the files of every tree a stored `VerifiedRelease` pins, for
  knowledge and public skills, never a commit, history, unverified release or anything
  unpinned.

## 0075 · 2026-12-03 · Built-in Mixtape MCP server
The hub exposes a built-in Streamable HTTP JSON-RPC MCP server at `/gateway/mixtape`
(`crates/mixtape-web/src/core_mcp/`) so the owner and their AI agents on any paired machine
can read and propose changes to Mixtape directly from chat.

- **Auth and reserved name.** Requests authenticate strictly with each paired machine's
  `atg_…` gateway token (`Authorization: Bearer <token>`, verified against
  `GatewayTokens::authenticate`); client tokens, CLI tokens, cookies and unauthenticated
  requests are refused with 401. The server name `"mixtape"` is reserved in
  `mixtape-core::catalog::mcp::BUILTIN_SERVER` so `mcp.toml` entries cannot collide with it.
  Every `tools/call` is recorded in `<state>/gateway-log.jsonl` (machine, server `"mixtape"`,
  tool name, verdict — never tool arguments or results).
- **Passkey trust model preserved.** Read tools (`mixtape_status`, `list_skills`,
  `read_skill`, `list_hooks`, `read_hook`, `list_instructions`, `read_instruction`,
  `list_memory`, `read_memory`, `list_mcp_servers`, `list_machines`) inspect the store and
  paired clients. Write tools (`upsert_skill`, `delete_skill`, `set_skill_placement`,
  `upsert_hook`, `upsert_instruction`, `upsert_memory`) validate slugs, safe cap-std paths,
  size caps and secret detection across all written text (`mixtape_core::catalog::secret::secret_line`),
  commit atomically via `mixtape-web::change::commit_mcp` with `Mixtape-Change: mcp` and
  `Mixtape-Machine: <machine>` trailers without pushing, invalidate the hub cache, and return the
  hub review URL so the owner taps their passkey once to review and send the update to machines.
  `commits_between` counts only `Mixtape-Change: hub` as owner browser edits, so MCP commits
  always surface in Check before sending before the tap. Public skills are refused on both upsert
  and delete; `read_hook` skips hidden `.`-prefixed files. No `VerifiedRelease`
  is ever signed or stored by an MCP call.
- **Auto-wiring in `mixtaped`.** When a paired machine has its gateway token files on disk
  (also fetched at `mixtaped pair` time when reachable), `mixtaped` automatically includes
  `"mixtape"` (`<hub>/gateway/mixtape` with the token file reference) in Claude Code, OpenCode
  and Pi configs alongside any gateway servers from `mcp.toml`.

## 0076 · 2026-12-03 · Support for Cursor, Gemini CLI, Copilot CLI and Kiro
Mixtape adds Cursor (`cursor`: the editor's agent and `cursor-agent`), Google's Gemini CLI
(`gemini`), GitHub Copilot CLI (`copilot`) and Kiro (`kiro`: the IDE and `kiro-cli`). Each
was checked on a real copy where one could run without a sign-in: Gemini CLI 0.71.1 and
Copilot CLI 1.0.117 installed into a throwaway folder and run with a throwaway home and no
network, and `cursor-agent` 2026.11.22's bundled JavaScript. Kiro's agent engine arrives
only after a sign-in, so it comes from kiro.dev. Facts and sources are in
`crates/mixtape-harness/HARNESSES.md`; paths are relative to the login's home.
- **Gemini CLI**: skills `~/.gemini/skills` and `~/.agents/skills`; instructions
  `~/.gemini/GEMINI.md` (it reads `GEMINI.md`, not `AGENTS.md`, by default), which Mixtape
  links to the global file. Skill switch: the name in `skills.disabled` of
  `~/.gemini/settings.json`. Hooks: Claude Code's shape under `hooks` in the same file, with
  Gemini's event names, Gemini's tool names in a matcher (from its own `hooks migrate`
  table, corrected for `Grep` and `LS`) and milliseconds. The file allows comments, so Mixtape
  edits it in place. Its marker is `~/.gemini/tmp`, because Antigravity shares `~/.gemini`;
  Antigravity's marker moves from `~/.gemini` to `~/.gemini/config`, where all its files
  are, so a login with only Gemini CLI no longer counts as having Antigravity.
- **Copilot CLI**: skills `~/.copilot/skills` and `~/.agents/skills`; instructions
  `~/.copilot/copilot-instructions.md`. Skill switch: `disabledSkills` in
  `~/.copilot/settings.json`. Hooks: `~/.copilot/hooks/mixtape.json`, a file of Mixtape's own
  beside the owner's, under Claude Code's event names, which Copilot accepts with Claude's
  payload fields and tool names.
- **Cursor**: skills from `~/.cursor/skills` and from Claude Code's, Codex's, Grok Build's
  and the shared folder (the editor reads the other agents' folders only with Third-Party
  Imports on). No home instruction file: User Rules live in the editor's settings. No skill
  switch. No hooks written: the CLI already runs the hooks Mixtape writes for Claude Code
  (as Grok Build did, decision 0022), and Cursor can run a command in a form where Mixtape's
  trailing `# mixtape:` mark would comment out the hook's input.
- **Kiro**: skills `~/.kiro/skills` only; instructions `~/.kiro/steering/AGENTS.md`. No
  skill switch. No hooks written: which shell runs a Kiro hook, and whether its file may
  hold comments, isn't documented.

Gemini CLI and Copilot CLI both rewrite their settings when the owner switches a skill in
their own UI, and neither keeps a comment on a list item. So Mixtape records the names it
switched off under its own top-level key (`mixtape:skills`, `mixtape:disabledSkills`), as for
Pi; both agents keep that key. The JSONC editor `mixtape_harness::jsonc` now edits array
items as well as object members, and serves Gemini's hooks and both switches.

Two existing rows were `docs` and are now verified: OpenCode 2.4.2's skill folders and
instruction rule were as recorded. Pi 1.7.0 also loads `~/.agents/skills`. Before this,
on a machine with Codex, Mixtape linked every skill into both of Pi's folders and Pi saw each
twice. Pi now gets no links of its own when Codex's folder already reaches it.

Subagents and slash commands for these agents are left to the branches doing that for
every agent; HARNESSES.md notes the folders seen. Marks: Cursor's, Gemini's and Copilot's
from Simple Icons (CC0), Kiro's from Lobe Icons (MIT), each in one colour.

## 0077 · 2026-12-03 · Content scanner flags risky text without blocking
Mixtape scans what it carries to agents for six kinds of risk: secret-looking values,
instructions aimed at the agent (override its rules, keep things from the owner, send keys
or SSH files out), hidden characters (zero-width and bidirectional controls, tag
characters), script or HTML in markdown, and commands that download and run code; a file
it can't check is the sixth. The checks are pure functions in `mixtape_core::scan`, each a
short explicit list with its own table test; few false flags matter more than coverage,
because a page of flags teaches the owner to skip them. Code blocks and inline code are
exempt from the HTML check only.

Secrets are not judged by the scanner itself: it asks `mixtape_core::catalog::secret`
(`secret_lines`, every line `secret_line` would find), so the hub has one key detector for
`mcp.toml`, carried hook scripts and the scanner alike. Porting the scanner taught that
detector to skip filler such as `ghp_xxxx…`. Its prose limits are in the strategy's debt
register.

A flag is shown, never enforced: saving and sending go ahead. It sits where the owner
already looks, in the design's problem language (the red circle-exclamation and
`--problem`): the icon and a few words on the item's row (skills, instructions, memory,
hooks), the lines (where, what, why; never the secret itself) behind an expand in the
skill drawer, the hook drawer and at the top of each page's margin; a row in Home's To
review; and a Flagged section on the check before sending (decision 0040), which now also
opens when an update carries a new or changed file the scanner flags, read from the pinned
commits. Clean items show nothing. The catalog read computes flags once per snapshot, so
pages don't rescan. A skill's other text files are scanned as well, within a per-skill
budget. Every check is linear in the text and a scan reads at most 1 MiB; a larger file,
or one past a read budget (per skill on the lists, per update on the check page), is
flagged "Not scanned: too large" and so still opens the check page; it is never treated as
clean. Files that aren't UTF-8 text are skipped. Not covered yet: agents' own files outside
Mixtape.

## 0078 · 2026-12-03 · Slash commands and cross-agent subagents
Mixtape keeps slash commands and subagents once, for every agent that has them, as it does
skills (strategy: "other harnesses' subagents and slash commands"). Formats and where each
fact comes from are in `crates/mixtape-harness/HARNESSES.md` ("Slash commands and
subagents"); every row was checked on an installed copy with a throwaway home.
- **Store layout.** `<knowledge>/commands/<name>.md` and `<knowledge>/agents/<name>.md`
  (0028's folder), flat, the file's stem being the name, in Claude Code's format
  (frontmatter plus prompt). It is the richest of the formats, two other agents read it
  as it is (Grok Build both, Pi commands), and owners already have files in it, so a
  Bring-in from Claude Code is a plain copy. No second, Mixtape-only format.
- **Who has what.** Commands: Claude Code, OpenCode, Pi, Grok Build. Subagents: Claude
  Code, Codex, OpenCode, Grok Build. None: Amp (plugins only), Antigravity (workflows are
  deprecated for skills; its home folder for custom agents couldn't be confirmed), Muse
  (plugin bundles and reviewed definitions only; no home folder found), Codex commands
  (custom prompts are gone since before 0.167), Pi subagents (only an example extension).
  Nothing is written where the format or folder isn't confirmed.
- **Rendering** (`mixtape_harness::commands`): a folder in Claude Code's format gets a link
  to the store file. OpenCode gets `description` (and `mode: subagent`) plus the prompt;
  Codex gets `name`, `description` and the prompt as `developer_instructions`. A key whose
  loss would change what a command or subagent does (`tools`, `permissionMode`, `hooks`,
  `context`, `agent`, …) means it isn't written for that agent, and the pass says so:
  dropping a subagent's `tools` would hand it every tool. `model` and `color` are dropped
  (each agent names models its own way); a command's `allowed-tools` and
  `disable-model-invocation` too, since OpenCode asks by its own permissions and never
  lets the model run a command.
- **Everything Mixtape makes in an agent's folder is a link.** mixtaped writes rendered files
  into its own folder, `~/.local/share/mixtape/sources/rendered/<format>/<commands|agents>/`,
  read-only (0444), and links them, so the skill-link rules apply unchanged: only links
  into managed roots are created, repointed or pruned; an own file is reported and left,
  unless it is the same bytes as what Mixtape would link there, when it becomes the link
  (nothing is lost, so nothing is kept). Every agent with a format here was seen loading a
  linked file. A rendered file that is writable when mixtaped replaces or removes it was
  edited (an editor's save makes a new file), so it is kept first under
  `~/.local/state/mixtape-client/replaced/` (decision "mixtaped keeps a copy of what it
  replaces").
- **Placements.** `[command.<name>]` and `[agent.<name>]` in `mixtape/placements.toml`, with
  only `off` (home folders only; no `only-projects`). Folders come from the skills' solver
  (`placement::solve` over `Reach::Commands` and `Reach::Agents`). No agent can switch one
  command or subagent off, so an agent that reads a wanted agent's only folder (Grok Build
  reads Claude Code's) is reported as stuck on. An invalid placements file changes no
  command or subagent link, as for skills.
- **Installable rule and pinned bytes.** A store file must pass
  `mixtape_fs::library::installable_text` (a regular file or a link inside its folder,
  UTF-8, at most 256 KiB), match the exact bytes pinned by the signed update commit
  (`Committed::check`), and parse.
- **Bring in.** `mixtape_fs::outside::scan` lists own and linked command and subagent files
  (`command:` and `agent:` keys in `[keep]`), with what Bring into Mixtape would store:
  OpenCode's and Codex's files are turned back into the store's format only when nothing
  but their description and prompt is set. The hub's pages for commands, subagents and
  their per-agent switches follow separately.
- **Runs by itself.** `Definition::runs_by_itself` names what lets one act without the
  owner: a command's `` !`…` `` lines and `allowed-tools`, a subagent without a `tools`
  list or with a shell tool, a `permissionMode` that stops it asking. The check before
  sending (0040) is to list those when its page is updated; until then such changes are
  counted with the other things agents act on.

## 0079 · 2026-12-03 · Hooks and subagents edited in the hub
The hub creates and edits Global hooks and Claude Code's subagents the way it does skills:
each change is one Knowledge commit through `mixtape-web::change` (passkey session and
CSRF, the git lock, clean paths, bytes put back on failure, the `Mixtape-Change` trailer),
and with Save sends on, an update in the same tap. The logic lives in functions that take
no axum or `AppState` types (`mixtape-web::hook_ops`, `mixtape-web::subagent_ops`, with the
file rules in `mixtape-fs::hook_files` and `mixtape-fs::subagents`); the pages
(`hook_pages`, `subagent_pages`) only check the session, call them and render.

- **Hooks.** New hook (the Hooks page's toolbar) and Edit hook (a Global hook's drawer)
  write the manifest from fields: description, event, matcher for the tool events only
  (hidden, and dropped, for the others), timeout 1–3600 s, Every agent or Only the
  harnesses Mixtape writes hooks for. The result must read back as `HookManifest`. The
  script must start with `#!`, is at most 64 KB, has no NUL and is saved executable. The
  secret check is the script detector Bring in uses (`secret::secret_line`), over the
  script and `hook.toml`; a refusal names the line, never repeats it. An edit keeps the
  script's file name and the manifest's `replaces` and `machines` (shown, never typed), so
  the form can't move a hook's script, drop what it replaces or widen where it runs. A hook
  whose folder holds a link isn't opened for editing, since machines skip it (0040).
  **Preview** shows the `hook.toml` that would be written and the checks' results and saves
  nothing; it posts the plain way (`data-no-send`), outside the save-and-send tap. A new or
  edited hook needs no extra step for the check before sending: `review` reads hooks from
  the commits the update pins, so it lists it with its script or diff. Project hooks are
  edited in their repo; their rows have no Edit button.
- **Subagents.** A sub-page of Skills (`/subagents`, reached from the Skills toolbar),
  not a sixth rail item: the rail stays the five stripes of `documents/design.md`, and
  subagents are Claude Code's, carried like skills. `<knowledge>/agents/<name>.md` is saved
  only when its frontmatter parses, its `name` is the file's name and it has a description
  (256 KB, UTF-8); `new` is refused as a name (it is the New page's address). mixtaped stays
  more lenient (any slug-named regular `*.md`, 0028), so a file made outside Mixtape still
  links; the hub lists it with its problem. Bring in works like skills' (0027): a
  byte-for-byte copy committed to Knowledge, an identical file skipped, a different one
  compared before the owner takes this machine's copy, and Leave outside recorded in
  `[keep]` as `subagent:~/.claude/agents/<file>` (`KeepKind::Subagent`). Only regular files
  in an agent's folder are offered; links there are Mixtape's or left alone by mixtaped. The
  scan takes each layout's `agent_dir`, so another harness's subagents join by adding its
  folder there once its format is checked.
- **mixtaped.** An own file at a wanted subagent's name that holds exactly the bytes of
  Mixtape's copy becomes the link (`FileToLink` without a copy, as an exact skill folder is
  adopted), so after Bring in the original goes and Claude Code reads Mixtape's copy. The
  bytes are checked again when applied, and a file that differs in any byte stays and is
  reported as before, so nothing is lost and there is nothing to keep under `replaced/`.

## 0080 · 2026-12-03 · Local Mixtape is mixtaped ui
Local Mixtape (`documents/local-mixtape.md`) is a page mixtaped serves for its own login,
opened in the system browser, not a Tauri app (decision 0007 named Tauri). The system
browser does the passkey tap well and WebKitGTK doesn't; every machine already has
mixtaped, and the release workflow already builds it for every platform, so there is
nothing new to install beyond a launcher entry. It reuses the hub's stylesheet, scripts
and marks, built in from `crates/mixtape-web/`.
- **Reach**: `127.0.0.1` only, a per-start secret as the first part of every path (no
  cookies, because browsers share loopback cookies across ports), the browser opened
  through a 0600 redirect file so the secret stays out of the process list, `Host`,
  `Origin` and CSRF checks on every change, no CORS, reuse only under a held lock.
- **Proposals**: the machine's existing token can send a proposal (a thing to bring in, or
  an edit made here) to `POST /api/proposals`, and read the update the owner's session is
  about to sign (`GET /api/pending`); it can't build or sign one. The hub keeps it in its
  state folder, out of git, until the owner approves it on Home with a passkey session;
  approving is an ordinary change, and sending it still needs the tap. The token gains no
  way to change the store.
- **Shared commit and review core**: `mixtape_fs::change` (preserving `Mixtape-Change: mcp`
  and `commit_mcp`) and `mixtape_fs::review` (preserving MCP review and content-scanner
  flags) are shared between the hub and Local Mixtape, and secret detection reuses
  `mixtape_core::catalog::secret`.
- **Overrides** live only on the machine (`~/.config/mixtape/overrides.toml`) and only
  turn things off.
- **Signing view**: Local Mixtape previews an update from pinned trees fetched from the
  hub (or from the source's optional git remote without naming it a remote on any copy)
  and verified against their tree hashes, opens the hub's page only for the tap, then
  checks the stored update is the one it showed. That is detection on this machine; a hub
  that is taken over can still misuse any tap (one misused tap can rotate the trusted keys
  for good), and the design doc says so. Prevention (a second signature machines require,
  or CTAP2 signing) is the owner's call.

## 0081 · 2026-12-03 · Timed 24-hour passkey delegation for routine background sync
Routine edits (skills, instructions, memory notes, restrictive-only skill placements,
read-only subagents and plain slash commands) made in the hub UI — and clean, unedited,
unflagged upstream skill auto-updates — can auto-release in the background for up to 24
hours after a single owner passkey tap, while every security-sensitive change — and every
agent-written change via `/gateway/mixtape` (`Mixtape-Change: mcp`) or outside git commit —
continues to require a direct passkey tap, enforced cryptographically on every client
machine (`mixtaped`).
- **Wire format (`mixtape-core`)**: `Delegation` (`#[serde(deny_unknown_fields)]`: `format`,
  `hub`, `delegate_public_key`, `issued_at`, `expires_at`, `scope: "routine-only"`),
  `SignedDelegation` (owner WebAuthn assertion over domain-separated
  `SHA-256(b"mixtape-delegation-v1\0" || bytes)`), and `DelegatedSignature` (Ed25519
  signature over `SHA-256(manifest_bytes)`). `SignedRelease` keeps owner-signed JSON
  byte-identical (`signature: Option<Signature>`, `delegated: Option<DelegatedSignature>`).
  `Manifest::delegations_not_before` (optional Unix seconds, omitted when `None`) carries a
  monotonic client-side revocation epoch from owner-signed releases.
- **Cryptographic verification (`mixtape-verify`)**: `verify_delegation_at` checks the owner
  passkey signature over `delegation_challenge(&bytes)` before parsing `Delegation`, bounds
  TTL to `MAX_DELEGATION_TTL` (24h) with 5-minute `issued_at` skew, rejects expiry
  (`now >= expires_at`), and rejects delegations issued before `delegations_not_before`
  (`VerifyError::DelegationRevoked`). `verify_release_at` rejects ambiguous/missing
  signatures, refuses delegated first releases (`last_applied.is_none()`), refuses key
  rotation (`manifest.owner_keys != keys`), verifies the Ed25519 signature strictly
  (`verify_strict`), checks `manifest.created <= delegation.expires_at`, and labels the
  result `TrustLevel::Delegated { expires_at }`. `already_applied` preserves the real
  `TrustLevel`. The hub's tree server (`mixtape-web::trees`) uses `verify_stored_release`
  so an already-applied delegated release remains servable for drift repair after 24h while
  still verifying the full cryptographic signature chain and TTL bounds.
- **Client-side scope enforcement (`mixtape-client::scope` & `mixtape-fs::review`)**:
  `mixtaped` never trusts the hub's claim that a delegated update is routine. Before
  checking out any copy or touching any harness, it verifies `owner_keys`, `last_projects`,
  frozen full `Source` identities (minus `commit`/`tree`, failing closed if `last_sources`
  is empty on an upgraded client), and diffs each fetched verified tree against
  `refs/mixtape/applied^{tree}` using a strict allow-list (`routine_diff_reasons`):
  whole-tree case-collision detection, reserved top-level spelling checks, no top-level
  dot-paths (except `.agents/skills/<slug>/...` in project repos), strict per-source routine
  paths, mode `100644` only, NUL-free UTF-8 `<= 1 MiB`, no shebangs, no
  executable/script/code/binary extensions, no paths referenced by existing hooks, strict
  frontmatter key allow-lists for `SKILL.md`/`commands/*.md`/`agents/*.md` with raw YAML
  anchor/alias/merge-key/tag refusal and fail-closed parsing (plus inline `` !`…` ``
  rejection and a strict read-only `tools` allow-list on agents), strict
  `mixtape/placements.toml` policy (no deletion, no `claude-reads-agents-md` or `[keep]` or
  `only-projects` changes, `off` may only grow, `[updates]`/`auto-update` switches allowed),
  strict `skills-lock.json` policy in projects (only updating `computedHash` on already-tracked
  skills, never adding or redirecting a source repo), and zero `mixtape_core::scan` flags.
  Any violation causes total refusal with zero side effects.
- **Hub store, commit-origin gate, revocation, and routes (`mixtape-web::delegation`)**:
  `<state>/delegation.json` (written atomically via `create_new` unique temp files mode
  `0600`, OS CSPRNG seed via `getrandom`, `Zeroizing` in memory for both raw and base64
  secret keys, never logged or exposed in HTTP responses or `Debug`). Immediate hub-side
  revocation (`POST /delegation/revoke` or removing a passkey) deletes
  `<state>/delegation.json`, zeroizes the key, and persists a monotonic `revoked_before`
  cutoff in `<state>/delegation-revoked.json` (failing the revoke request if persistence
  fails); the next owner-tap update embeds `delegations_not_before` so every paired machine
  cryptographically rejects earlier delegations even if the hub key was previously stolen.
  `GET /delegation/status` requires an authenticated passkey session (`401 Unauthorized`
  otherwise). `distribute::auto_release_reasons` walks `commits_between` on every changed
  source and refuses auto-release unless every commit carries `Mixtape-Change: hub` or
  `Mixtape-Change: auto-update` (preventing `Mixtape-Change: mcp` or outside git commits
  from riding along on a later UI save or unlock).
- **Clock trust and residual risk**: Delegation expiry rests on each client machine's local
  wall clock (`now`); a machine whose clock is set far behind cannot detect expiry until an
  owner-signed revocation epoch arrives. Plain text edits to instructions, memory notes, or
  skill markdown remain within routine scope and are gated by the content scanner (whose
  pattern-based limits are documented in the debt register).

## 0082 · 2026-12-03 · Updatable skills: Update all, auto-update, and Add from GitHub
Skills tracked from GitHub gain batch updates (**Update all**), an opt-in background
**Auto-update** loop, and **Add from GitHub** discovery and installation, while keeping full
compatibility with `skills` CLI v1.7.0 (`vercel-labs/skills`):
- **Auto-update settings live in git (`mixtape/placements.toml`), never in `.skill-lock.json`:**
  top-level `[updates] auto-update-all = true` (omitted when `false`) and per-skill
  `auto-update = true | false` on `[global.<name>]` / `[project.<p>.<name>]` (omitted when
  `None`, inheriting `auto-update-all`). Existing `placements.toml` files remain byte-identical
  when defaults are unchanged.
- **Lock compatibility and atomic global writes:** `mixtape_fs::lock::LockFile::with_record`
  and `upsert_record` create or update v3 global locks (2-space indent, no trailing newline)
  and v1 project locks (sorted by name, trailing newline). Project locks commit inside the
  project repo; the hub's global `.skill-lock.json` is written atomically after the commit
  via `write_global_lock` (creating a `0700` parent folder if needed and refusing symlinks on
  the immediate parent or target). Because `.skill-lock.json` lives outside git on the hub
  machine only, whether global source records should also move into `<knowledge>` is recorded
  in `documents/strategy.md`.
- **Update all (`/skills/updates/all`):** previews every tracked skill with an available
  update as `Clean`, `Merged`, `Conflict` (skipped), `Flagged` (content scanner flags or
  added/changed executable `0755` scripts — skipped for individual passkey review) or `Error`,
  then applies all pinned `Clean` and `Merged` skills in one atomic `mixtape_fs::change::run`
  (one commit per affected repo), re-checking every skill folder under the git lock before
  writing anything.
- **Auto-update timer (6h default in `mixtape-hub`):** off by default (zero GitHub calls
  when nothing is opted in), respects GitHub's rate-limit reset window and `MAX_REPOS` /
  `CONCURRENCY` limits. Strictly commits only unedited, clean, unflagged, non-executable
  updates with `"Auto-update skill <name> from <owner>/<repo>"` and trailer
  `Mixtape-Change: auto-update`, and triggers `distribute::try_auto_release` so clean updates
  auto-sync while a 24-hour delegation is active. Any skill with local edits, conflicts,
  content scanner flags, files over 1 MiB, auto-starting files, or executable (`0755`) files
  is never auto-applied and is recorded in memory for Home's **To review**.
- **Add from GitHub (`/skills/add-github`):** strictly validates `owner/repo` and
  `https://github.com/owner/repo[.git|/tree/<ref>]` inputs, never fetches GitHub on `GET`,
  discovers `SKILL.md` folders via `GitHub::list_tree` with SHA verification and pre-download
  size checks, refuses symlinks (`120000`), submodules (`160000`), unsafe slugs,
  auto-starting files, oversized folders and existing-name collisions, runs
  `mixtape_core::scan` before adding, pins each discovered folder's `tree_sha` into the
  install form (refusing if upstream changed since discovery), and installs selected skills
  into Global or a registered Project in one atomic commit plus v1.7.0 lock record.

## 0083 · 2026-12-04 · Send signs again after an update the delegation signed
A machine takes an update signed by background sync's delegation (decision 0081) only when
the change from the tree it last applied is routine. A machine that was off while the
owner signed a hook, MCP or key change, one paired since the last owner-signed update, or
one that comes back after the delegation expired refuses every delegated update after it,
correctly, and waits for one the owner's passkey signs. Two things kept it waiting:
- **Send answered "Your machines already have everything."** when the store matched the
  newest update, even though only the delegation had signed it, so the owner had no way to
  give the tap the machine asked for short of making another change.
  `distribute::build_pending` now counts "nothing new" only when the newest update carries
  the owner's signature; otherwise Send builds the next number with the same content for one
  tap (through Check before sending when it adds hooks, MCP servers or keys relative to the
  newest update, as always). Once the owner has signed the newest, Send says nothing is new
  again.
- **Machines said "Applies at the next check, within a minute"** for such a machine. A
  client whose last report refuses an update for want of the passkey (or because the
  delegation expired) now reads "Needs an update signed with your passkey: Send now in
  Settings" (`views::paired`).
The machine's refusal itself is unchanged: a delegated update can't vouch for an
owner-signed change the machine never saw. Driven end to end in
`e2e/journeys/day-in-the-life/multi-machine-day.spec.mjs`.

## 0084 · 2026-12-04 · Configurable background sync key lifetime
Decision 0081 fixed the delegation at 24 hours, so an owner who keeps background sync on
taps the passkey every day for edits that are routine by construction. The owner now picks
the lifetime: **24 hours** (still the default), **1 week**, **3 months**, **1 year** or
**Never expire**.
- **Signed, not configured on the hub.** `Delegation.expires_at` becomes `Option<u64>`
  (`#[serde(default, skip_serializing_if = "Option::is_none")]`). A bounded expiry
  serialises exactly as the plain integer did, so existing delegations keep their bytes;
  `None` leaves the field out and means no expiry. Either way it is inside the bytes the
  owner's passkey signs, so a hub can't extend or drop an expiry without a tap. Clients
  built before this read a never-expiring delegation as malformed and refuse it (fail
  closed): they need the new `mixtaped` before Never expire helps them.
- **Bounds (`mixtape-verify`).** `MAX_DELEGATION_TTL` becomes 366 days, for bounded
  expiries only. `verify_delegation_at` still checks the passkey over the domain-separated
  challenge before parsing, `deny_unknown_fields`, format, hub, `RoutineOnly`, the Ed25519
  key, 5-minute `issued_at` skew and the `delegations_not_before` revocation epoch for every
  delegation, never-expiring ones included; `exp > issued_at`, the 366-day bound, wall-clock
  expiry and `manifest.created <= exp` apply only when there is an `exp`.
  `TrustLevel::Delegated { expires_at: Option<u64> }`.
- **Hub.** `mixtape_core::release::DelegationLifetime` holds the five presets (`24h`,
  `1w`, `3m`, `1y`, `never`). The choice is `delegation_ttl` in `<state>/settings.json`
  (`#[serde(default)]`; an unknown value reads as a day). Settings → Background sync has a
  **Key lifetime** picker (`POST /settings/sync-lifetime`, session + CSRF, the five presets
  only). `POST /delegation/start` takes `{ "ttl": "<preset>" }` (which also becomes the
  setting, so picking and unlocking is one step), falls back to the setting, and still
  takes `ttl_secs` (1 s to 366 days) for scripts. `DelegationStatus` gains `never_expires`;
  the hub reads a stored delegation's times from its signed bytes, not the plain copies.
- **Ending one.** A never-expiring delegation ends only by revocation: **Lock now** (or
  removing a passkey) stops the hub signing at once and records a cutoff, and the next
  owner-signed update carries `delegations_not_before` so every machine refuses it. Until
  that tap, a machine would still accept a routine update signed with the old key, so the
  key's protection is the hub's: a hub that has been taken over keeps a never-expiring key
  until the owner's next honest owner-signed update, where a bounded key would have run
  out. The routine-only scope each machine enforces (decision 0081) is unchanged, so what
  such a key can send stays routine. The pages say plainly that Lock now plus the next
  passkey-signed update is what retires it.
- **Pages.** The Unlock button names the lifetime ("Unlock for 1 week", "Unlock until
  locked"); an unlocked never-expiring delegation reads "Background sync unlocked · no
  expiry" with no countdown, and the countdown shows days for long lifetimes.

## 0085 · 2026-12-04 · Machine identity on pairing
Machines made from one image or installer share a hostname (`ubuntu`, `debian`,
`raspberrypi`, a Mac moved with Migration Assistant) and often an account name, and pairing
replaced any client with the same machine and account. The second such machine silently
unpaired the first and dropped its gateway token. Now:
- **A client proves it is pairing again.** `mixtaped pair`, when `client.toml` already names
  the same hub, sends its current client token as `replaces` on `POST /api/pair`. The hub
  removes the client holding that token, and only that one. The token, not the client id,
  is the proof: ids are shown on Machines and by `mixtaped machines`, so an id alone would
  let anyone with a pairing code evict any machine.
- **Nothing else is ever removed by pairing.** A machine and account that arrive under a
  name already paired for that account, with no matching `replaces`, are kept beside it as
  `<name>-2`, `<name>-3` (names compared ignoring ASCII case, as Machines groups them,
  within 64 characters). The hub returns the name it assigned (`PairResponse::machine`) and
  mixtaped saves it in `client.toml`, so per-machine MCP servers and hooks use the name the
  hub shows. A reinstalled machine whose `client.toml` was lost therefore appears as
  `<name>-2` and its old entry stays until the owner removes it: a stale row is visible
  and harmless, where a silent eviction was neither.
- **Pairing again keeps what was applied.** With the same hub, mixtaped keeps
  `last_applied`, `last_digest`, `last_sources`, `last_projects` and
  `delegations_not_before` and trusts the hub's owner keys as any pairing does, so a
  re-paired machine neither starts over nor accepts an update older than it had. It starts
  afresh when the hub's newest update (`PairResponse::latest_release`) is older than the
  one applied, as after the hub's state was reset, since nothing it serves could apply.
Driven end to end in `e2e/journeys/distribute/same-name.spec.mjs` and `catch-up.spec.mjs`.

## 0086 · 2026-12-04 · Bootstrap from the newest owner-signed update
A delegated update can't be a machine's first, nor vouch for owner-signed changes the
machine never saw (decisions 0081, 0083), so while background sync signed the newest update,
a newly paired machine, a re-paired one, or one off since before the newest owner-signed
update refused every update it was handed and waited for a tap. Now `GET /api/release`
takes `?applied=<n|none>` (mixtaped sends it; an older mixtaped that leaves it out gets the
newest, as before). When the newest update is delegated and the machine has nothing applied
or is behind the newest owner-signed one, the hub serves that owner-signed update
(`release::Store::for_machine`); once applied, the delegated ones are a routine change on
top. The answer carries the newest number in `X-Mixtape-Latest`, and `mixtaped run` makes a
second pass when its first applied an update older than that, so one run ends on the
newest. Nothing is trusted from the machine's word but which stored update to send: it
verifies the signature, number, scope and trees as always. The Send-again path of decision
0083 stays for a machine whose delegation expired.

## 0087 · 2026-12-04 · mixtaped replaces a gateway token the hub no longer holds
mixtaped fetched its gateway token only when the token files were missing, so after the hub
issued another one or lost its state, agents got 401 for good. `GET /api/release` now
tells the authenticated client what the hub holds for its gateway token in
`X-Mixtape-Gateway`: `sha256:<hex>` (the hash the hub already keeps, never the token),
`revoked` or `none`. mixtaped compares the hash of the token in its files: on a mismatch or
`none` it fetches a fresh one; on `revoked` it fetches nothing and reports the revocation, so
Machines says it. Revoking keeps its meaning (decision 0038's tap; the hub refuses a new
token until the machine is paired again), checked in
`e2e/journeys/distribute/gateway.spec.mjs`.

## 0088 · 2026-12-04 · Platform and day-to-day fixes from the audit
Seven gaps between what Mixtape promises and what a real machine does, each fixed where it
lives and covered by a test:
- **Folders outside the home under the service's sandbox.** `deploy/mixtaped.service` keeps
  `ProtectSystem=strict`; the install script now asks the new binary
  (`mixtaped sandbox-paths`) for one `ReadWritePaths=-<dir>` line per `project_roots` or
  `memory_store` folder outside the home (links followed) and appends only lines that are a
  single plain absolute path. mixtaped refuses to name a folder whose path systemd would
  misread (whitespace, control characters, quotes, `\`, `%`, `..`). `mixtaped status` says
  when the installed unit lacks a line a folder needs.
- **git before pairing.** The install script checks for `git` next to the user-service
  check, before downloading or pairing; on a Mac it also needs `xcode-select -p`, since
  `/usr/bin/git` without the Command Line Tools opens an install dialog every run.
- **Lingering that didn't take.** After `loginctl enable-linger` the script asks
  `loginctl show-user -p Linger`; a failed enable or an explicit `Linger=no` is said, and
  Done says mixtaped runs while you're logged in. No answer isn't taken as a no.
- **A clock that isn't synchronized.** A new delegated update is refused while the kernel
  reports the clock unsynchronized (`mixtape_client::clock`, `timedatectl`'s
  `NTPSynchronized`, the kernel's flag whichever daemon keeps time); owner-signed updates
  still apply. Unknown (macOS, no systemd) keeps the old behaviour; the check is lazy (only
  when a new delegated update arrives) and `MIXTAPE_SKIP_CLOCK_SYNC_CHECK` turns it off. We
  read the flag through `timedatectl` because `adjtimex` would need `unsafe`, which the
  workspace forbids. The refusal reads "refused update N: …" like every other refusal, so
  Machines shows that a passkey tap fixes it.
- **Held auto-updates survive a restart.** `AutoReviewItem`s are kept in
  `<state>/auto-review.json` (0600, written through the hub's one private-JSON writer,
  `delegation::write_private_json`) and read back at start.
- **Links inside a repo.** A skill whose `SKILL.md` (or another file) links to a plain file
  elsewhere in the same repo or checkout installs (`installable_folder` takes the repo
  root); links out of the repo, into a hidden path such as `.git`, or to a folder elsewhere
  are still refused as `(external symlink)`. The hub's catalog applies the same rule.
- **A standing problem printed once.** The minute timer prints problems only when the set
  changes (and "Problems cleared." once when they go); reports carry them every pass, and
  `--dry-run`, `--summary` and `status` print them all.

## 0089 · 2026-12-04 · Machines page shows only machine faults
The owner's rule: the errors and warnings on Machines show only problems the person has to
fix on that machine (it can't reach the hub, an update was refused or failed to apply, the
clock isn't synchronized, a file can't be written, the gateway token was revoked, a folder
of their own is in Mixtape's way, a link escapes the repository). Anything else there reads
as an error, so a red line on a machine's card means "this machine needs your attention".

- **One classifier.** `mixtape-web::views::classify_client_message` sorts each line a
  machine reports: `Fault` (the Machines card, in problem red), `NotesToBringIn(n)` (Claude
  Code notes in a project's memory folder that Mixtape doesn't hold yet) or `NotAFault`
  (a hook skipped where the script it wraps isn't, "hook <name> skipped here: …", which
  Home's hook repairs already offer to fix with **Bring its script in** or **This machine
  only**). `PairedClient.problems` holds only faults, so the card has no quiet variant any
  more.
- **Unknown lines are faults.** Only the known wordings are moved off the card; a line the
  classifier doesn't recognise still shows, since hiding a real fault is worse than a calm
  line in red. "Outside Mixtape" alone isn't the boundary: "uncommitted changes made outside
  Mixtape" and "is outside Mixtape's folders, so it wasn't linked" are faults.
- **Notes go to Home.** To review gets one row per paired machine whose reports hold notes
  to bring in ("2 notes on laptop aren't in Mixtape yet", "33 notes across 4 projects on
  box …"), with **Bring in** to `/memory#outside`. The hub's own machine is left out: its
  notes come from the hub's own look, now worded the same way ("3 notes on <hub> aren't in
  Mixtape yet", **Bring in**) and still left to Get started while its second step is open.
- **Outside skills are counts, not faults.** A harness row's "N outside" is in ink;
  "N broken" (a dead link in the agent's folder) stays in problem red once the machine has
  applied an update.
- **The external-symlink hint is accurate.** "Its symlink points outside the repository, so
  Mixtape won't follow it." It no longer tells the owner to replace a committed file.
- The report format is unchanged (`Report.problems` stays English sentences), so older
  mixtaped builds sort the same way. The admin API and the built-in MCP server still return
  every line as reported.
- Tests: `views::tests::machines_page_shows_only_machine_faults_never_imports_or_skipped_hooks`
  fails if any non-fault wording reaches a Machines card or a fault is dropped;
  `the_wording_the_classifier_reads_is_what_mixtaped_writes` fails if `mixtape-client`
  rewords a line the classifier reads; `e2e/journeys/day-in-the-life/hooks-and-machines-day.spec.mjs`
  drives both on real machines.

## 0090 · 2026-12-04 · Real machines under KVM, and CI on every platform Mixtape runs on
The journeys' machines were fake homes on the test machine, with `systemctl` and
`loginctl` shimmed, so the install script's systemd timer, lingering, a reboot, a stock
distribution's missing packages or AppArmor, and a machine's own clock were never run.
- **A VM level** (`e2e/vm/`, `npm run verify:vm`) boots stock Ubuntu 24.04, Debian 12 and
  Arch Linux cloud images under KVM, unprivileged, each on a copy-on-write overlay of a
  golden image baked once by `e2e/vm/bake.sh` into `~/.cache/mixtape-vm/` (never in the
  repo, nor its throwaway SSH key). The guests reach the world's hub at the browser's own
  `http://localhost:<port>` through an SSH reverse forward, so no TLS or CA is faked and
  dropping the forward takes a machine offline. It stays out of `npm run verify`: it needs
  KVM and about 4.5 GB, and its waits are real minute timers.
- **CI** checks x86_64 and arm64 Linux and Apple Silicon macOS (the Mac crates and
  `e2e/vm/macos-apfs.sh`, under bash 3.2 and APFS), and runs the desktop journeys in three
  shards on every push; a nightly workflow adds phone width, perf and the VM level.
  Runners skip the pixel and text baselines, which are recorded on the owner's machine.

## 0091 · 2026-12-04 · Client versions, typed problem reports, and honest machine contact state
The hub read meaning out of mixtaped's English sentences (decision 0089), didn't know which
mixtaped each machine ran, and called any machine quiet for five minutes "behind" with no
way to tell a laptop asleep from one that can't reach the hub. A never-expiring delegation
(decision 0084) also helps only machines whose mixtaped understands it.
- **Protocol and build.** `mixtape_core::distribution::PROTOCOL_VERSION` is 2: protocol 1
  (or none said) is every mixtaped from before never-expiring delegations and typed
  problems. Every mixtaped request carries `User-Agent: mixtaped/<version>` (as before)
  and `X-Mixtape-Protocol: 2`; each report also says `protocol_version` and
  `client_version`. The hub reads both on `/api/release` and `/api/report`, so even an
  older build's version is captured from its user agent, and keeps them on the client in
  `clients.json`. A machine that never said a protocol counts as protocol 1.
- **Shown calmly.** Each paired account on Machines has a muted line, "mixtaped 0.1.0",
  "mixtaped 0.0.9 (older)" or "mixtaped (older build)"; never red. When a paired machine
  is older than protocol 2, Settings (while Never expire is picked or in use) and Home
  (while the key in use, or the next unlock, never expires) name it in a calm note: it
  won't accept a never-expiring key, so routine updates wait there for the passkey until
  mixtaped is updated on it.
- **Typed problems.** Each report carries `problem_items` beside `problems` (kept as
  before, so older hubs and tools read the same lines): a `ProblemKind`
  (`hub-unreachable` with a `NetErrorKind` cause, `auth-revoked`, `delegation-refused`,
  `clock-untrusted`, `notes-to-bring-in`, `hook-skipped`, `skill-skipped`, `write-failed`,
  `other`) and the sentence. mixtaped gives each kind where the problem is found
  (`pass::Outcome::problem`, `Plan::typed`, `Desired::typed`); anything untyped is `other`,
  a fault. Unknown kinds from a newer client read as `other`, and an item this hub can't
  read is dropped rather than refusing the report. The hub routes by kind first
  (`views::reported_lines`), keeping decision 0089: notes go to Home's To review, a
  skipped hook goes nowhere, every other kind is red on Machines. Only a report with no
  `problem_items` (an older mixtaped) is read by its words, as before.
- **Quiet outages.** mixtaped classifies a request that got no answer as DNS, TLS,
  refused, timeout or other (`http::net_error_kind`) and words the problem the same every
  run for the same cause, so the timer prints it once (`problems-said.json`); the network
  library's own words are logged only when the problems change. The first failed run of an
  outage (or one whose cause changes) records `last_contact_error` (when it began, and why)
  in `state.json`; the next report that reaches the hub carries it once, after which it is
  cleared and `last_hub_ok_at` is written. An idle run still writes nothing (decision
  0042): `state.json` changes only when contact breaks or comes back.
- **Honest status.** A machine in touch within five minutes shows as before. One quiet for
  longer reads "asleep or offline for 3 h" in muted text, never red. One whose last report
  had only just got through after a run of failures, and then went quiet, reads "can't
  reach the hub (TLS) · last seen 3 h ago" in red: the hub learns of an outage only from
  the report after it, so that is the best evidence it has. A typed `delegation-refused` or
  `clock-untrusted` still points at Send now.
- **What this can't see.** An outage that never ends is never reported, so a machine that
  stopped reaching the hub for good reads as asleep unless its last report said otherwise.
  A machine whose clock is far off reports a skewed `last_contact_error.at`.
- Tests: `mixtape-core` `distribution::tests` (wire shape, older reports, unknown kinds),
  `mixtape-client` `http::tests` (real sockets: refused, timeout, TLS, DNS) and
  `tests/problems_said.rs` (`an_outage_is_said_once_per_cause_and_its_start_is_written_once`),
  `mixtape-web` `views::tests` (typed routing and legacy fallback, asleep vs failing,
  version lines), `clients::tests`, `delegation::tests::machines_too_old_for_a_never_expiring_key_are_named_calmly`
  and `distribute::tests::the_hub_keeps_which_mixtaped_each_machine_runs`.

## 0092 · 2026-12-04 · Hub proposals storage and cross-machine memory return
Claude Code's notes written on a machine other than the hub came back only through the
knowledge repo's remote, so every machine needed it and credentials for it. mixtaped
already queued proposals in its outbox, but the hub had nowhere to keep them.
- **The hub keeps proposals aside, out of git.** `POST /api/proposals` (machine token;
  body capped before it is parsed) checks each one with `proposal::check` and the one key
  detector and refuses a note holding a key without repeating it. It is idempotent by
  (machine, key): 201 the first time, 200 after. At most 20 open per machine and 200 on
  the hub (429 past that). `GET /api/proposals` gives a machine its own statuses. They live
  in `<state>/proposals.json` (0600, `create_new` + `sync_all` + rename; never written by
  a read-only hub, which answers 404).
- **A machine never commits and never sends.** Only the owner's **Bring in** (session,
  CSRF, same origin) commits, through the normal save-and-send: a clean note, skill or
  subagent may go out under routine delegation, while a hook or a file edit always needs
  a passkey tap (its commit carries `Mixtape-Change: proposal`, which delegation refuses).
  **Decline** commits nothing.
- **Decided proposals keep no content.** The files are dropped on Bring in or Decline;
  the record (machine, user, kind, name, times, state) stays so the machine isn't asked
  again, at most 100 per hub and 30 days. A machine's proposals go when it is unpaired.
- **mixtaped sends Claude Code's notes back.** After a run that reached the hub, each
  `.md` note in a project's memory folder that isn't Mixtape's link yet, that Mixtape
  doesn't hold byte for byte and that the owner didn't leave outside, is sent as a
  project note (`memory/projects/<project>/<file>`). Its key is 32 hex digits of
  sha256(project, file, bytes), so the same text goes once and an edited note afresh. The
  keys handled are kept in `~/.local/state/mixtape-client/memory-returned.json` (0600),
  written only when they change, so an idle run writes and sends nothing (decision 0042).
  Symlinks, hidden files, non-text, files over 1 MB and notes holding a key stay on the
  machine; a note holding a key is said once in the log, by line number only.
- **The owner sees them where they belong.** Home's To review has one line per machine
  ("2 notes from laptop wait to come in", **Review**) instead of the "aren't in Mixtape
  yet" line for that machine; Memory has **From your machines**, each note with a
  preview, its machine and where it was found; `/proposals` lists every kind.
- Tests: `proposals::tests`, `proposal_review::tests`,
  `crates/mixtape-client/tests/memory_return.rs` and
  `e2e/journeys/day-in-the-life/memory-return.spec.mjs`.

## 0093 · 2026-12-04 · Remove SSH from the hub
Supersedes the hub-side part of decision 0025. Mixtape's sync never used SSH (machines
pull from the hub over Tailscale HTTPS), yet the hub could start SSH sessions as its own
user: the "Install from the hub over SSH" form on the Machines page (`POST
/machines/pair/ssh`) and `mixtape-hub add-machine`. That invited giving the hub's account
SSH access to every machine, so a taken-over hub could run commands on all of them.
- **Removed:** `mixtape-web::remote`, the route and form, and `mixtape-hub add-machine`
  (it now only says where the command went). The hub runs no SSH and needs no SSH access
  to any machine.
- **Kept:** the one-line `curl <hub>/install | sh -s -- <code>`; **Other ways** on the
  Machines page now offers `ssh you@machine '<command>'` and `mixtaped machines add
  you@machine` to copy. `mixtaped machines add` (`mixtape-client::ssh`, decision 0031)
  is the only SSH installer: it runs from the owner's own computer with that computer's
  keys and a CLI token, and checks with the hub that a new client paired. The SSH target
  check and far-side command now have one home there (debt item 4).
- **The hub's unit stays without a file-system sandbox.** Decision 0025 dropped
  `PrivateTmp`, `ProtectSystem` and `ProtectKernelTunables` for ssh, but SSH was not the
  only reason. In a systemd user service, any setting that needs a mount namespace puts
  the hub in a user namespace that maps only its own user. Root's files then look owned
  by `nobody`, and the gateway's check that `/usr/bin/bwrap` is root's alone refuses it,
  so no hub-run MCP server starts. This was checked by running
  `crates/mixtape-gateway/tests/sandbox.rs` under `systemd-run --user` with the unit's
  settings: they pass as shipped and fail with only `PrivateTmp=yes` added. git over ssh
  remotes would also refuse `/etc/ssh/ssh_config.d/*`. `ProtectKernelTunables` and
  `ProtectKernelLogs` additionally stop bwrap mounting `/proc`, and `RestrictSUIDSGID` and
  `RestrictNamespaces` stop it outright. Added: `RestrictRealtime=yes` (seccomp only).
  `crates/mixtape-hub/tests/service_unit.rs` keeps the hardening and keeps those settings
  off.
- **Trade-off, not taken:** restoring the sandbox would need the gateway to trust a bwrap
  owned by the overflow user when root isn't mapped. That would also trust any other
  user's file there. The hub's user can't write `/usr` or `/etc` anyway, so little is lost
  (strategy's standing items).

## 0094 · 2026-12-04 · Instant sync wake over server-sent events
mixtaped ran only from its minute timer (decision 0042), so a Save reached a machine up to a
minute later. Now each machine can also hold one stream open to the hub and start a pass the
moment a newer update is stored, without the hub gaining any way to tell a machine what to do.
- **The hub says one number.** `GET /api/events` (machine token, the same constant-time check
  and calm `User-Agent` recording as `/api/release`; 401 otherwise) is a server-sent event
  stream. On connect it sends the newest update's number, then the number of each update
  stored, whether the passkey or background sync's delegation signed it, as `event: release`
  / `data: {"latest":N}`, built from an integer. Nothing else goes down it: no command,
  argument, address or update content. `GET /api/release` already gives the same token that
  number (`x-mixtape-latest`), so the stream adds no privilege.
- **Where the events come from.** `release::Store::save` tells `events::Wake` each update it
  stores, and `clients::Clients` tells it each client removed or replaced by pairing again,
  so every path that stores or unpairs is covered without the handlers knowing. An unpaired
  client's streams end at once; a keepalive comment every 25 seconds also re-checks the
  token. At most 4 streams per client and 64 in all (429 past that); the hub ends every
  stream when asked to stop, so its graceful shutdown isn't held open.
- **The machine starts a pass with a fixed command.** `mixtaped wake` (`mixtape-client::wake`)
  reads `client.toml` and `state.json` and writes nothing. When the number is higher than the
  update last applied there it runs `systemctl --user start --no-block mixtaped.service`,
  `launchctl kickstart` of mixtaped's agent, or (`--trigger=exec`) its own `run`, with no
  value from the network in any of them. The pass then fetches, verifies and applies as
  always. At most one pass every 5 seconds, so a hostile hub flooding numbers starts no more
  than that; the same update starts at most three (one may land while the timer's pass holds
  the lock), then the timer takes over. It parses only `release` events and the `latest`
  field, drops a line over 4 KiB, reconnects after 1, 2, 4… up to 60 seconds, and on 401 says
  once that the login isn't paired and tries again each minute.
- **The timer stays.** The installer writes and enables `mixtaped-wake.service` (hardened:
  the whole home read-only, `ProtectSystem=strict`, `NoNewPrivileges`, address families
  `AF_UNIX AF_INET AF_INET6`; the user bus is the `AF_UNIX` socket it needs) or
  `dev.mixtapeai.mixtaped-wake` on macOS beside `mixtaped.timer` / `mixtaped.plist`. If the
  listener can't start, the install still succeeds and says the timer carries on. A machine
  whose listener is down, blocked or old behaves exactly as before.
- **Not taken:** a push of the update itself (it would make the hub's stream something a
  machine must parse and trust), WebSockets (two-way, more surface), and a shorter timer
  (more idle requests for every machine, still not instant).
- Tests: `events::tests` (mixtape-web), `wake::tests` (mixtape-client), the installer's
  `install::tests`, and `e2e/journeys/distribute/wake.spec.mjs` (a Save reaches a listening
  machine within five seconds, by passkey and by delegation; unpairing ends the stream).

## 0095 · 2026-12-04 · Signed self-updating mixtaped
Machines upgrade their own client from the hub, and only to a build whose digest the
owner's passkey signed. Swapping the binary runs new code on every machine, so it is never
routine and never falls inside a background-sync delegation.
- **The update names the builds.** `Manifest::client_builds` maps a target
  (`linux-x86_64`, `linux-aarch64`, `macos-aarch64`, `macos-x86_64`) to the SHA-256 of a
  build (`ClientBuild`); `Manifest::check` refuses an unknown target or a malformed digest.
  Left out when empty, so updates without builds keep their bytes and older clients ignore
  it (no `FORMAT` bump).
- **Only a passkey tap changes them.** Send (and Send on save) hashes the
  `mixtaped-<target>` files in `<state>/dist/` into the update (`mixtape_web::release::client_builds`,
  re-hashed only when a file's size or time changes). Background sync carries the last
  update's builds forward and never reads `dist/`. mixtaped keeps the builds of the last
  owner-signed update it applied (`State::last_client_builds`) and `scope::check_manifest`
  refuses any delegated update whose builds differ ("changes mixtaped client builds
  (requires a passkey tap)"). A machine upgraded by hand from a build without the field
  waits for one owner-signed update before taking delegated ones, as with `last_sources`.
- **The owner sees every change first.** A build added, changed or removed against the last
  update makes Send open Check before sending, which lists it by target with the first 12
  hex digits of old and new (`mixtape_fs::review::BuildChange`). The first update names
  what machines were installed from and lists nothing. Home's To review and Settings say
  calmly when `dist/` holds builds the latest update doesn't name yet; a builds-only change
  is worth sending on its own.
- **On the machine** (`mixtape_client::self_update`, before the pass in `mixtaped run`):
  when the verified update is the owner's (or, for a delegated one, the builds the last
  owner-signed update named) and names a build for this target that isn't what
  `~/.local/bin/mixtaped` leads to, mixtaped downloads `<hub>/install/mixtaped-<target>`
  (64 MiB at most, no redirects) to a 0600 temp file, checks its SHA-256 before making it
  runnable, moves it to `~/.local/lib/mixtape/versions/<sha256-16>/mixtaped` and writes
  `.install-complete` last. The new build must answer `--version` within 5 seconds. The
  build it replaces is kept in its own version folder first (copied from a plain
  `~/.local/bin/mixtaped`), then `previous`, `current` and `~/.local/bin/mixtaped` (to
  `current`) are each replaced in one step and `update-state.json` says `pending`. The new
  build runs this pass (`mixtaped run --after-self-update`, which ends in success whenever
  the pass ran to the end, whatever it found); on success the state says `ok`, every build
  but `current` and `previous` is pruned and the old process exits without a report of its
  own. On failure `current` goes back at once, the broken folder goes, the state says
  `rolled_back` for that digest, and the old build runs the pass and reports the fault.
- **Not again, and nothing when there's nothing to do.** A `rolled_back` digest isn't
  tried again until an update names another; a download that didn't match is `refused`
  and tried again after an hour (the hub serves new builds before the owner signs them).
  Either stays a fault on Machines (`ProblemKind::Other`), said once in the log. When the
  installed build is the signed one, or the update names none for this machine, the pass
  writes nothing and asks the hub for nothing more (decision 0042). A
  `~/.local/bin/mixtaped` that leads anywhere but `versions/` (a package, a build folder)
  is never replaced.
- **Which binary is "installed".** What `~/.local/bin/mixtaped` resolves to, not
  `current_exe()`: the service runs that path, so on a machine set up by the install script
  they are the same, and a developer's own build run by hand still updates the install the
  timer uses. The systemd unit needs no change: `ProtectSystem=strict` leaves the home,
  so `~/.local/lib/mixtape` and `~/.local/bin`, writable.
- **What this doesn't cover.** The trust root is still the hub at pairing (the install
  script's build is checked only against the hub's own checksum), builds aren't signed with
  a separate key, and the hub can't tell a build's version (it never runs one).
- Tests: `client_builds_are_left_out_when_empty_and_checked_when_present`
  (`mixtape-core`), `crates/mixtape-client/tests/self_update.rs`,
  `a_change_to_mixtaped_builds_is_refused_under_delegation`
  (`crates/mixtape-client/tests/delegation.rs`), `a_changed_mixtaped_build_needs_a_look`
  (`mixtape-fs`), `a_new_mixtaped_build_is_named_shown_before_the_tap_and_signed` and
  `background_sync_never_sends_a_new_mixtaped_build` (`mixtape-web`), and
  `e2e/journeys/distribute/self-update.spec.mjs`.

## 0096 · 2026-12-04 · Optimistic background updates and live skill placement toggles
The owner flips a skill's agent switches and the page waited for a commit, a release and a
page load, and asked for the passkey even with background sync unlocked: turning a skill
back on was never routine (decision 0081). Now a change shows at once and saves in the
background, and under background sync a clean skill turns on and off without a tap.
- **Every switch changes the page at once** (`crates/mixtape-web/static/optimistic.js`,
  loaded from `base.html` for a signed-in owner, styled by `static/optimistic.css`). A form
  marked `data-optimistic` flips its `role="switch"` (and the form fields that say what
  the next click posts, `data-flip`) when clicked, then posts with
  `Accept: application/json` in the background. Posts queue per form action and go one at
  a time, so quick clicks never race and none is dropped; the hub's git lock orders the
  rest. A skill's switches (`data-optimistic-group`) keep its "every agent" switch true to
  the agent switches; "All on"/"All off" on Skills flip every row it covers. Once nothing
  is on its way, the parts of the page each form names (`data-refresh`) are read again
  from the hub and swapped in place, keeping open drawers and focus, so summaries, marks
  and "used in" badges agree with what was saved. `<html data-saving>` is set until then.
- **Settings save as they change**: Send on save, Push project repos, Key lifetime and
  Claude Code's AGENTS.md choice are `data-optimistic="autosave"` forms. Their Save buttons
  still post the plain way, after any background save before them is in.
- **What the owner sees**: a fixed status pill (it never moves the page) says Saving…,
  then Synced to your machines (background sync sent it) or Saved, and fades. When the hub
  answers that the change needs a passkey (sync locked, or a change that isn't routine),
  the page asks for one tap for everything saved; a closed prompt keeps the change saved
  and the pill offers Send. A refused change puts every queued change on that form back,
  in order, and shows the hub's reason beside the switch and in the pill. A change the hub
  answers with a page first (a confirmation, or "Use in…" moving the skill) goes there.
  Without JavaScript every form posts and reloads as before.
- **Answers**: `change::respond` (every switch, "Use in…", bulk on/off, auto-update) answers
  JSON `{ok, next, send, needs_passkey, sent, update?, message}` (`change::Done`);
  `POST /settings` and `POST /settings/sync-lifetime` answer `{ok, …}` too and a refusal
  `{error}`. The release under background sync still runs inside the request, under the
  git lock: one commit, one update, in click order, so nothing can interleave; the page no
  longer waits on it.
- **Live placements** (`mixtape_fs::review::turn_on`, used by the hub's routine check and by
  `mixtaped`'s own `scope::check_source_tree` alike): a delegated `placements.toml` change
  may turn a global skill on for an agent or change its `only-projects` when the last
  applied tree already held the skill and every file of it, in Knowledge's
  `skills/<name>/` and in the public skills repo's `<name>/` (they share
  `[global.<name>]`), would pass as a routine change by itself: mode `100644`, no code or
  executable extension, no shebang, strict frontmatter with no hooks, no file an agent
  starts by itself, nothing an existing hook names, zero scanner flags. A skill removed
  from every home turns nothing on. mixtaped reads the public repo's applied and fetched
  trees for this (`scope::public_trees`); where it can't (a dry run's first fetch), nothing
  global turns on under delegation. Still a tap, always: a skill new in this update, one
  with scripts, hooks or flags, a name no applied skill has, project skills, slash
  commands and subagents turned back on, `claude-reads-agents-md` (it changes what Claude
  reads in every project), `[keep]`, deleting `placements.toml`, hooks, MCP servers,
  passkeys, CLI tokens, `client_builds`, sources and projects, and anything an agent writes
  through Mixtape's MCP server.
- **What this costs**: a refused background save is reported after the page already showed
  it (then put back), and a switch shows on before a machine has it (the pill says when it
  is sent). The pill's words are general ("Synced", "Saved"), not the old page's flash.
- Tests: `a_clean_skill_already_applied_turns_back_on_and_changes_projects_under_delegation`,
  `a_skill_with_scripts_flags_or_hooks_stays_off_under_delegation` and
  `m2_placements_policy_enforces_restrictive_only_changes`
  (`crates/mixtape-client/tests/delegation.rs`),
  `live_sync_turns_a_clean_skill_back_on_but_not_one_with_a_script`
  (`crates/mixtape-web/src/delegation.rs`), and
  `e2e/journeys/day-in-the-life/optimistic-ui.spec.mjs`.

## 0097 · 2026-12-04 · Tactile Studio visual refresh, crisp labels, info popovers, and PWA install

- **Look: "Tactile Studio".** The working app keeps its quiet layout but gains texture in
  both themes, all in CSS gradients and shadows (no images, no `data:` URLs, no inline
  styles, so the CSP stays `style-src 'self'`):
  - a 3px five-stripe cassette trim fixed along the top edge of every page;
  - a 4px micro-dot grain on the ground (anodized `#0D0C10` in dark, warm paper `#F5F2EB`
    in light) under a faint overhead wash;
  - raised sheets with a 1px top bevel and soft depth, sheet headers a step lighter;
  - recessed wells (`--well`) for switch tracks, segmented controls, tabs and the mono
    count pills on sheet headers;
  - beveled keys: buttons have a lit top rim, a 2px bottom edge and a 1px press;
  - switches have a grip notch on the thumb and a 140 ms spring;
  - an open row wears its page's stripe as a 3px left bar (`main[data-stripe]`);
  - a Live / Locked LED (emerald / amber, always beside the word) in the rail footer and
    on Home's and Settings' sync rows.
  `prefers-reduced-motion: reduce` drops transitions and the press. Tokens are in
  `documents/design.md`.
- **Words.** Background sync is now **Sync mode**, with two states, **Live** and
  **Locked**: the buttons are **Go live** and **Lock** (the lifetime moved out of the
  button into the row's sentence), the setting is **Live duration**, and pages say
  `Live · no expiry`, `Live until 09:40 UTC` or `Locked`. Sections carry
  `data-sync="live"|"locked"`. The MCP page's Keys are **Secrets** (Add secret, No secrets
  yet; routes stay `/mcp/keys`), since what they hold is any sensitive env value named as
  `{secret:name}`. Every way of bringing something in (Bring in, Bring into Mixtape, Bring
  in with its key, Bring its script in) is one button, **Import** (and **Import all**),
  with the item named in its accessible name. Commit subjects keep their wording.
- **Settings declutter.** The two-column "synced automatically / always asks" wall and the
  sentences under each setting moved behind round **(i)** buttons beside the setting's
  name: Live sync, Live duration, Auto-update tracked skills, Send on save, Push project
  repos, Sign out everywhere, Create a CLI token, and Secrets on MCP. Each is a real
  `<button aria-expanded>` controlling a `role="tooltip"` popover (`mixtape.js`): one open
  at a time, closed by Escape or a click elsewhere, flipped leftwards near the right edge
  and docked to the bottom of the screen at phone widths so it never widens the page.
  The older `<details class="info">` tips stay where they are.
- **Installable.** `/static/manifest.webmanifest` (theme `#121114`, background `#0D0C10`,
  the existing 192 and 512 px icons) and a service worker served at `/sw.js` so its scope
  is the whole hub. The worker has no fetch handler and caches nothing: every request
  goes to the hub over the network, nothing signed-in lands in CacheStorage, and on
  activation it deletes any cache that exists. It loads under the existing CSP (workers
  fall back to `script-src 'self'`). An **Install app** button shows in the rail footer and
  on Settings only when the browser fires `beforeinstallprompt`; Settings' (i) explains
  Safari's File → Add to Dock and iOS's Add to Home Screen.
- **Who sees the LED.** Only a signed-in owner on a hub with a passkey that can sign
  (`Page::live`, set in `edit::decorate`), the same rule as Home's and Settings' sync rows,
  so a visitor can't tell whether the hub holds a live delegation.
- Tests: `home_and_settings_show_background_sync_to_the_owner_only` and the other
  delegation page tests in `crates/mixtape-web/src/delegation.rs`,
  `e2e/journeys/distribute/background-sync.spec.mjs` (opens Live sync's (i)),
  `e2e/journeys/a11y/` and the visual baselines.

## 0098 · 2026-12-04 · Full CLI parity and built-in mixtape agent skill
Everything the hub's pages change can now be changed from a terminal, and every paired
machine gives its agents a skill that says to change the owner's setup on the hub, not in
the local copies.
- **One set of operations, three front ends.** The pages, the built-in MCP server and the
  new CLI API (`/api/admin/*`, `crates/mixtape-web/src/admin_api.rs`) call the same
  operations: skill create/edit/delete, agents and projects, Add from GitHub, updates,
  Bring in, instructions and Claude Code's `AGENTS.md` choice, memory, hooks, MCP servers,
  proposals and settings. Each takes a `change::Actor` (`Owner` with session and CSRF,
  `Cli` with a `CliAuth` only `CliTokens::check` makes, `Agent` for MCP) instead of a
  header map, which picks the commit trailer: `Mixtape-Change: hub`, `cli` (plus
  `Mixtape-Cli-Token: <id>`, never the token) or `mcp`. No route duplicates a page's logic.
- **What a CLI token may do.** The token (made in Settings with a fresh tap, decision
  0038) commits, as a Save does, and the answer says what happened:
  `{committed, sent, update, needs_passkey, reasons, hub_url, message}`. With Live sync on
  and Send on save set, a routine change goes out as a delegated update, exactly like a
  Save (`check_commit_provenance` now trusts `cli` beside `hub` and `auto-update`); hooks,
  MCP servers, scripts and mixtaped builds stay outside routine scope, so they wait:
  "Saved to hub. Open <hub>/settings to send with your passkey." The token can lock Live
  sync (`POST /api/admin/sync/lock`). There is no route for it to unlock Live sync, enrol
  or remove a passkey, or sign an update; the delegation and passkey ceremonies still need
  the signed-in session. 401 without a live token, 403 on a read-only hub.
- **MCP keys are write-only from the terminal.** `GET /api/admin/mcp/secrets` lists names;
  `PUT …/{name}` takes the value into `Secret<T>` at once and answers with the name only;
  nothing reads a key back. `mixtaped mcp secrets set <name>` reads it from stdin or a
  prompt with echo off and refuses a value given as an argument. Unlike the MCP page, the
  CLI API doesn't ask for a per-action passkey grant (decision 0038) to set or remove a
  key: a CLI token already took a fresh tap to make, has no session to bind a grant to,
  and `mixtape-hub keystore` on the hub never asked for one either. The worst a stolen
  token can do here is replace or remove a key, never disclose one; each set and remove is
  logged with the key's name and the token's id.
- **The commands.** `mixtaped login <hub> [token]` (token from stdin or a hidden prompt
  when not given; `auth` stays), then `mixtaped skills list|show|add|edit|toggle|scope|
  import|updates|remove`, `instructions list|show|set|claude-mode`, `memory list|show|set|
  import|remove`, `hooks list|show|remove|import`, `mcp list|remove|secrets list|set|remove`,
  `proposals list|approve|decline`, `settings show|set` and `sync status|lock`, each with
  `--json` for the hub's answer (`crates/mixtape-client/src/cli/`). `skills add` takes a
  folder (its text files go up with `SKILL.md`; hidden, linked, binary and oversized files
  stay behind, said once) or `owner/repo` / a GitHub URL (Add from GitHub's checks). The
  existing commands are unchanged.
- **The built-in `mixtape` skill.** mixtaped carries
  `crates/mixtape-client/assets/mixtape-skill/SKILL.md` (`include_str!`). Each pass on a
  paired machine writes it to `~/.local/share/mixtape/builtin-skills/mixtape/SKILL.md`
  (0444, only when missing or different, so an idle pass still writes nothing, decision
  0042) and adds it to the plan as a Global skill, so it is linked wherever the owner's
  skills are and `placements.toml` or this machine's switches turn it off like any other.
  An owner's own skill named `mixtape` (Knowledge or public skills) wins and nothing is
  written. A dry run plans the link without writing. Its link is neither "from Mixtape" nor
  "outside" on the Machines page and is never offered under Bring in.
- **More for agents.** The built-in MCP server gains `set_skill_agents`,
  `add_skill_from_github` (the same checks as the page: every file against its git SHA,
  strictly clean skills only, nothing already there replaced) and `list_proposals`; its
  writes still commit with `Mixtape-Change: mcp` and are never sent without a tap.
- Tests: the four in `crates/mixtape-web/src/admin_api.rs` (refusals, round trips as `cli`
  commits, write-only keys, Live sync sending routine CLI saves but never hooks and never
  unlocked by a token), `crates/mixtape-web/tests/core_mcp.rs` (the new tools),
  `crates/mixtape-client/src/cli/mod.rs` (each command's call; a key never on the command
  line or in output), `crates/mixtape-client/src/builtin.rs`,
  `crates/mixtape-client/tests/builtin_skill.rs`, and
  `e2e/journeys/distribute/cli-parity.spec.mjs`.

## 0099 · 2026-12-05 · Tauri v2 desktop onboarding and tray app
Mixtape gets an optional desktop app: a tray icon and one small window that pair a machine
on first run and show how it syncs. It is a shell over the real mixtaped, not a second
client.
- **Where it lives.** `desktop/` at the repo root, its own Cargo workspace with its own
  lock file, not a crate in `crates/`. The root workspace (the hub, mixtaped, the static
  musl builds, `cargo test --workspace`, `cargo deny`) never pulls in GTK, WebKitGTK or
  AppIndicator. It depends on `mixtape-core` and `mixtape-harness` by path for the types it
  reads (`ContactError`, the agent markers in `layouts()`), so it keeps no copy of them.
  The architecture map test now checks paths under `desktop/` too.
- **No logic of its own.** Pairing, syncing, `status` and Local Mixtape run the real
  mixtaped with fixed argument lists and no shell; the pasted install command is only
  parsed into an `https` origin and a plain code, and anything else a shell would run is
  refused. What it shows comes from `client.toml`, `state.json` and `last-update.json`,
  read only. The machine token is read only to blank it out of mixtaped's output; the
  status the window gets has no field that could carry it (tested).
- **Passkeys stay in the system browser.** The hub, Local Mixtape (`mixtaped ui`) and the
  new hub's one-time passkey link (from `mixtape-hub setup`, opened from Rust; the window
  never sees it) all open in the system browser, because WebKitGTK handles passkeys
  badly (`documents/local-mixtape.md`). The window wraps none of the hub's pages.
- **A small surface.** The CSP allows only the window's own files and Tauri's IPC (no
  inline script or style, nothing remote). The capability grants the app's nine commands
  and listening for two events, nothing else: no shell, file system or opener permission
  for the page. `unsafe_code = "forbid"` holds.
- **Its own light words.** Synced, Syncing, Waiting, Attention, Not paired: this machine's
  state, never the hub's Live or Locked. Faults and notes are told apart as on Machines
  (decision 0089), by mixtaped's words for now, since `last-update.json` keeps problems as
  text (debt register).
- **Left out for now**: CI, `cargo deny` and release builds for it; a macOS bundle
  (`.icns`, `Info.plist`, signing and notarization) and hiding the Dock icon; start at
  login; one instance at a time; installing the background services from the window
  (pairing there runs `mixtaped pair` and a first pass; the install script still sets up
  the timer and wake listener, and the dashboard says when they're missing).
- Tests: `desktop/src/pairing.rs` (the command parser, injection and scheme refusals),
  `desktop/src/status.rs` (the token never serialized; LED, headline and tray labels;
  faults versus notes), `desktop/src/agents.rs`, `desktop/src/process.rs` (no shell, time
  limit, redaction), `desktop/src/setup.rs` and `desktop/src/services.rs`.

## 0100 · 2026-12-05 · Fast mixtaped idle passes and warm apply daemon
An idle pass (the update already applied, nothing changed) was most of mixtaped's cost: a
dozen and a half git runs to re-check copies that hadn't moved, three more per hook file,
re-reading big folders of the owner's own skills, a fresh TLS connection per request.
This makes idle passes cheap without trusting anything a pass didn't check, and adds an
opt-in long-lived `mixtaped daemon` so the expensive checks can be remembered between
passes. Nothing about what a pass verifies, keeps or writes changes.
- **One-shot passes (`mixtaped run`, the timer) get faster too.** Hooks, commands,
  subagents and `mcp.toml` are held to the pinned bytes by one `git ls-tree` of the
  commit's tree and git's own blob hash computed in mixtaped (`blob <length>\0<bytes>`,
  SHA-1 or SHA-256 by the repo's id length), instead of three git runs per file; the
  signed tree hash pins those blob ids, so it is the same byte-for-byte check (a tree with
  a name that isn't UTF-8 falls back to reading each blob). Copies that need fetching are
  fetched several at once (at most four) and still checked out one by one, only once all
  are in hand, so a refused source changes nothing. Requests to the hub's JSON API share
  one client and its connections; tree packs and builds keep their own no-redirect ones. A
  copy that already holds a checked-out tree tells the hub (`?have=<tree>`); a hub that
  ignores it sends the whole tree as before, and anything that can't be checked against
  the pinned tree on its own is asked for again whole. Claude Code's notes are looked for
  in the checkouts the pass already found. The clock's "synchronized" answer is asked for
  as soon as a new delegated update is heard, while it and its build are checked, and a
  "yes" is remembered for five minutes. The running build's SHA-256 is remembered in memory
  for as long as its file's device, inode, size and times stay the same. A delegated update
  this machine already applied (same digest, not newer) isn't scope-checked again: it was
  when it was applied.
- **`mixtaped daemon`, opted into.** One process runs a pass at once, every minute, and
  when poked; each pass is the ordinary one and plans afresh, so a link removed or a config
  edited by hand is put right on the next pass. It keeps in memory only (never a file, which
  could be forged, and an idle pass still writes nothing, decision 0042): each copy's stamp
  (device, inode, mode, size, modification and change time to the nanosecond of every file
  and folder, and of `.git`'s `HEAD`, index, `config`, `packed-refs`, `info/`, `refs/` and
  top-level entries), taken before and after a full git check and kept only when both
  agree, every file and folder is read-only and nothing is newer than two seconds (a change
  within one tick of the file system's clock could leave a stamp as it was). The next pass
  of the same applied update takes such a copy as checked, running no git for it, when its
  stamp is identical and `HEAD` and `refs/mixtape/applied`, read straight from `.git`
  (bounded, never through a link), still name that commit. Any difference at all (an edit,
  a chmod, a new, removed or linked file, a branch or `HEAD` change, an index change such
  as assume-unchanged, a newer update) is the full check again, keeping first whatever
  changed. Every ten minutes the full check runs whatever the stamps say. Outside skill
  folders' digests are remembered by a stamp of every entry, so a big folder is read once.
  Proposals the hub answers "not now" (a server error, 429) wait their own turn, 1, 5, 15,
  then 60 minutes, while the others go; waits clear when the hub comes back, and a manual
  `mixtaped run` tries everything. The clock's answer is refreshed in the background.
- **The socket carries nothing.** `$XDG_RUNTIME_DIR/mixtape/apply.sock` (else
  `~/.local/state/mixtape-client/run/apply.sock`), 0600 in a 0700 folder; a connection is a
  poke and is closed unread, and pokes start a pass at most every five seconds.
  `mixtaped wake` pokes it when the hub has a newer update and, when nothing listens there,
  starts a pass as before (`systemctl --user start`, `launchctl kickstart`, or `run`); it
  still writes nothing. A second daemon for the same login is refused.
- **Self-update hands off.** When a pass swaps in a new build (which runs that pass itself,
  `--after-self-update`, with rollback as before), or another run did, the daemon stops
  with 0 and the service manager (`Restart=always`, launchd `KeepAlive`) starts the new
  build.
- **Opt-in, not installed.** `deploy/mixtaped-daemon.service` (the `ProtectSystem=strict`
  sandbox of `mixtaped.service`, plus `RuntimeDirectory=mixtape` for the socket) and
  `deploy/mixtaped-daemon.plist` replace the minute timer for a login that chooses it; the
  install script, `mixtaped.service`, `mixtaped.timer` and `mixtaped-wake.service` are
  unchanged, so installs and the VM journeys behave as before. `mixtaped status` names a
  folder outside the home that either unit can't write to.
- **What this can't see.** The stamp trusts the kernel's change time: a file changed with
  the clock stepped back to the very same nanosecond, size and inode would look unchanged
  until the next full check (at most ten minutes). Blob ids are SHA-1 for SHA-1 repos, as
  git's own are; a forged file colliding with a pinned blob would need a chosen-prefix
  collision the owner signed. `?have=` saves nothing until the hub's staging can use a
  partial pack (mixtape-git's staging repo is isolated, so such a pack is refused and the
  whole tree fetched again).
- Tests: `crates/mixtape-client/tests/warm.rs` (an idle warm pass runs no git for its copies,
  checked with a logging `git` on PATH; a fallback for every kind of change above; newer
  updates and the ten-minute check; one-shot runs remember nothing),
  `crates/mixtape-client/src/warm.rs` (stamps, direct ref reads, outside digests),
  `crates/mixtape-client/src/desired.rs` (blob ids and the batched check),
  `crates/mixtape-client/src/daemon.rs` (0600 socket, a poke carries nothing, flood
  cooldown, ticks without a socket), `crates/mixtape-client/src/wake.rs` (poke, else the
  command), `crates/mixtape-client/src/outbox.rs` and `crates/mixtape-client/tests/bring.rs`
  (backoff against a stand-in hub), `crates/mixtape-client/src/clock.rs` and
  `crates/mixtape-client/src/self_update.rs`.

## 0101 · 2026-12-05 · Parallel content scanner, sliced snapshot cache, and non-blocking gateway I/O
The hub was slow where it did the same work again: every page read the whole store and
scanned every file, the Machines list (polled every 10 seconds) waited on that read, and
the gateway wrote to disk on the request path. Everything it could do before, it still
does, with the same answers.
- **Scanner fast paths.** `mixtape_core::scan` and `catalog::secret` skip a check only
  when a cheap test shows it can't fire: a byte scan for the characters an invisible
  check needs, one pass for a set of words (`secret/quick.rs`), the next line's
  normalisation reused, a name checked for a secret-like word before the full rule. Each
  skip is a necessary condition of its check. A test-only copy of the plain scanner
  (`scan/oracle.rs`, `secret/oracle.rs`) must give identical flags and secret lines on
  the repo's files and on generated text seeded with every trigger; breaking a gate makes
  those tests fail (checked by hand). `mixtape-core` stays pure.
- **Parallel catalog read.** `load_catalog` walks the store as before, then runs the
  scans on up to 8 threads (`std::thread::scope`, no new crate, no `unsafe`), keeping
  order and the scan budgets.
- **A memo for the hub only.** `mixtape_fs::read_cache` remembers scanner answers by
  SHA-256 of the bytes and the format, guarded by each file's stat (device, inode, size,
  mode, change and modify times, and a link's target and its stat); a file changed within
  2 seconds of being read is always read again, so a write in the same clock tick is
  never missed. Folder digests for "same skill elsewhere" and clash checks are kept the
  same way. Both are bounded.
- **Never for what is signed.** Nothing remembered feeds building an update, the check
  before sending, delegation scope or `check_mcp_keys_at`: those read pinned commits
  from git. `release::client_builds` now hashes every build afresh;
  `client_builds_shown`, keyed by the full stat with the same 2-second rule, serves only
  the page line that says new builds are ready.
- **Slices instead of one snapshot.** `mixtape-web/src/snapshot.rs` keeps the catalog,
  the projects, this machine's agent folders with its count of skills outside Mixtape,
  and the full snapshot as separate slices. Settings, Machines, its polled list, sign-in,
  the editor and the check pages read only the frame (projects, and the problem count of
  the last catalog read), so they never read the catalog, scan outside Mixtape or
  compare folders; the built-in MCP server reads only the catalog slice. Each slice is
  read at most once at a time, without a lock held during the read. A save bumps a
  generation number and waits for nothing: no slice from before it is served after it,
  and a read begun before it can't replace one begun after. Past its 3 seconds a slice of
  the current generation is served while it is read again behind; never after a save.
  Home's "changes waiting" and "delivered" are kept per generation, keyed too by the
  releases folder's stat and the repos' refs, and worked out afresh while any of those
  is racily new.
- **A watcher without a new crate.** `notify` isn't in the lock file and its licence
  isn't in `deny.toml`'s list, so instead a task takes a fingerprint of what the slices
  read (`lstat` only, `.git` by HEAD, index, refs and reflog) every 2 seconds and bumps
  the generation when it moves. Past 50,000 entries the 3-second expiry is the net.
- **Gateway I/O off the request path.** A stdio child's output is read through a
  bounded line reader that drops a line past 16 MB as it streams, so a hostile child
  can't make the hub hold it; at most 1,024 calls wait on one child (more are answered
  busy), and calls their caller gave up on are swept every 30 seconds. A gateway token's
  last use is stamped in memory and written behind the request; issue, revoke and unpair
  still save and sync before they return, and every write copies the list under one
  lock so a late stamp never undoes a revoke. The use log writes in the background:
  repeats of one refusal fold into one entry (`times`), past 1,000 waiting entries uses
  are counted and the next write says how many went unwritten, and what waits is written
  when the gateway goes. Arguments are never logged. Each posted body is parsed once
  (`rpc::Message::parsed` beside the exact `canonical` bytes), and the built-in server's
  tool list is built once. The keystore closes `identity.txt` to others when it opens,
  not on every read; the gateway reads a key on a blocking thread, and no decrypted key
  is kept.
- **CLI tokens.** `cli-tokens.json` is read again only when its stat moves (or is racily
  new), and every change takes a lock on `cli-tokens.lock` shared with `mixtape-hub` in
  another process and is made on the file as it is then, so tokens made at once are all
  kept and a revoke from either side holds from the very next request.
- **Measured** (release build, a 4.2 MB store built from the repo's own files): the
  scanner 445 ms → 125 ms and `secret_lines` 185 ms → 63 ms; `load_catalog` 508 ms →
  53 ms, and 14.5 ms warm with the memo. The benchmarks are ignored tests:
  `crates/mixtape-core/tests/scan_bench.rs` and `crates/mixtape-fs/tests/catalog_bench.rs`.
- Tests: the oracle tests in `crates/mixtape-core/src/scan.rs`;
  `crates/mixtape-fs/src/read_cache.rs`; `the_page_cache_reads_the_store_as_a_fresh_read_would`
  in `crates/mixtape-fs/tests/store.rs`; `the_page_cache_and_the_machines_count_agree_with_a_full_scan`
  in `crates/mixtape-fs/tests/outside.rs`; `crates/mixtape-web/src/snapshot.rs`;
  `crates/mixtape-web/src/tokens.rs`; `crates/mixtape-gateway/src/stdio.rs`,
  `crates/mixtape-gateway/src/tokens.rs`, `crates/mixtape-gateway/src/log.rs` and
  `a_line_past_the_limit_is_dropped_and_the_child_still_answers` in
  `crates/mixtape-gateway/tests/hub_run.rs`; `crates/mixtape-keystore/tests/keystore.rs`.

## 0102 · 2026-12-05 · Coalesced Live release worker, batched git reads, and cached delta tree packs
A Live sync save no longer waits for Knowledge's push, and the hub starts far fewer git
processes for it. A Live placement toggle went from 65 git processes to 15, an owner-signed
Send from 58 to 15; `crates/mixtape-web/src/fork_budget.rs` keeps them at or under 18
and 20 by counting a `git` shim's processes.
- **Background sync runs in a worker** (`crates/mixtape-web/src/distribute/worker.rs`). A
  routine save commits under the git lock as before, asks the worker for a round and
  answers once that round's checks have a verdict: signed (`sent`, with its number), or
  waiting for the passkey. The push runs after the answer. A save made while an earlier
  update is still pushing answers at once without a verdict (`Saved`) and goes out with the
  next round, so quick saves coalesce: five toggles during one push make two updates, not
  five. A plain form post, which leads to a new page, still waits for the whole round so
  that page shows the update stored. The CLI, the auto-update loop and turning Live sync on
  wait for the whole round too (`try_auto_release`).
- **The order of a round is the security argument.** (1) Under the git lock: take the time
  *after* the lock (a delegation that expired or was revoked while the round waited can
  never sign), note which requests the round covers, pin the exact commit `C`, check every
  commit since the last update for provenance and the whole range for routine scope (one
  `mcp` or outside commit, or a hook, MCP server, script or build anywhere, stops the whole
  batch for the owner's tap), then sign and verify the update in memory. (2) Outside the
  lock: push exactly `C` by id (`C:refs/heads/<branch>`, never `HEAD`). (3) Under the lock
  again, with a fresh time: the delegation must still be active and still verify the
  signature, and no other update may have been stored since step 1; only then is it saved,
  which wakes the machines. A failed push stores nothing and the change keeps waiting. A
  delegated update never reloads the MCP gateway (it can't change an MCP server); an agent's
  `mcp` commit is never pushed or sent without a tap, as before.
- **One read of each repo per update.** `Repo::remote_info` reads the branch, HEAD, its
  upstream, how far ahead and the remote's URL in two processes, once per repo per update,
  replacing about a dozen. `Repo::with_objects` attaches one `git cat-file --batch` session
  (`ObjectSession`: the same hardened command line and environment as every git process,
  `maintenance.auto=false` added to all of them, each answer bounded by a watchdog, stopped
  on drop) and caches for one update's tree listings and range log; the checks and the
  review read blobs, files at a commit and whole trees through it. The hub keeps each repo
  handle it opened (`Writer::repo`), `mixtape_fs::change::run_with` takes it, and one `git
  status` checks every path a change touches.
- **Delta tree packs.** `GET /api/source/{key}/{commit}` takes `?have=<tree>`: honoured only
  for a full object id that a stored, verified update pins as that same source's tree
  (anything else is ignored and the whole tree is sent), it sends a pack without what that
  tree holds (`Repo::pack_tree_since`). The machine token is checked on every request
  before anything else. A bounded cache (32 packs, 64 MiB, one entry at most 16 MiB) keeps
  verified packs and safety verdicts by source, tree, `have` and limits; machines fetching
  the same update together share the one pack the first request made. mixtaped doesn't ask
  for deltas yet: `Repo::import_verified_pack_onto` (the staging repo borrows the copy's
  objects through `objects/info/alternates`, then checks the complete signed tree and its
  limits as before) is ready for it.
- **Known edge.** A save that isn't routine, made while an earlier push is still running,
  answers `Saved` without asking for the tap; Home's Send line shows it waiting. A save the
  checks signed answers `sent` before its push lands; if the push then fails, nothing is
  stored and Home shows the change waiting. Both are in the debt register.
- Tests: `crates/mixtape-web/src/fork_budget.rs`; the round's order and coalescing in
  `crates/mixtape-web/src/distribute/worker.rs` (a slow remote answers in under 250 ms and
  lands after, a refused push stores nothing, quick saves go out together, an agent's
  commit holds the batch, a revocation while waiting for the lock can't sign) and
  `a_delegation_that_expires_while_a_round_waits_for_the_lock_cannot_sign` in
  `crates/mixtape-web/src/delegation.rs`; `a_machine_holding_an_earlier_tree_gets_only_whats_new`
  and `machines_fetching_together_share_one_pack_and_each_token_is_checked` in
  `crates/mixtape-web/src/distribute.rs`; `crates/mixtape-git/tests/objects.rs` (a handle
  with a session reads exactly what one without does, `remote_info`, one status for many
  paths, delta packs onto a copy).

## 0103 · 2026-12-05 · Immutable static assets, BREACH-gated compression, SVG sprites, lazy drawers, and POST fragment settles
The hub's pages were sent uncompressed, its built-in files revalidated on every page, each
agent mark was inlined once per row, every skill row on the Skills list carried its whole
drawer, and each round of quick switches ended with a second whole-page `GET`. This
decision makes the wire and the browser do far less without changing what any page shows
or does.
- **Built-in files are versioned by content** (`crates/mixtape-web/src/assets.rs`). Each
  file under `static/` is read once at start, hashed (8 hex of SHA-256) and, for text
  kinds, compressed once with Brotli (quality 11) and gzip (kept only when smaller).
  `/static/<version>/<name>` answers `Cache-Control: public, max-age=31536000, immutable`
  with `Vary: Accept-Encoding`; templates name files only through `assets::url()`.
  `mixtape.css`'s version covers the fonts it loads by relative URL, so they live under its
  version too. The plain `/static/<name>` and `/sw.js` still answer, with an `ETag` and
  `no-cache`, so an old tab or an installed app revalidates with a `304`.
- **One icon sprite.** The agent marks (`crates/mixtape-web/src/icons.rs`) are gathered
  into `<symbol>`s of a versioned `icons.svg`; rows draw them with `<use href>`. The symbol
  keeps the mark's own `viewBox` and the outer `<svg>` its size, so marks draw exactly as
  before. Local Mixtape still inlines its marks (it shares `icons.rs` through `#[path]`).
- **Compression, gated against BREACH** (`crates/mixtape-web/src/compress.rs`): Brotli or
  gzip at a quick level for HTML, JSON, text, SVG, CSS and JS of a known length of 1 KiB
  or more. Three walls: (1) the CSRF token is masked afresh in every answer
  (`base64url(pad || pad XOR token)` with a 32-byte random pad; `auth::csrf_matches`
  unmasks it and compares in constant time, and the raw token still works); (2) the gate
  strips `Accept-Encoding` unless `Sec-Fetch-Site` is `same-origin` or `none`, or the
  header is absent and no session cookie is sent (`cross-site` and `same-site` never get a
  compressed answer); (3) the gateway, `/api/events`, tree packs, the install script and
  builds, pairing, gateway tokens, the setup link, the token and pairing pages, and any
  answer marked `NoCompress` (a page showing a new token) are never compressed. Dynamic
  pages stay `no-store`. tower-http's `compression-br` and `compression-gzip` and the
  `brotli` and `flate2` crates pass `cargo deny` with no new exceptions.
- **A closed skill row waits for its drawer.** On the Skills list a closed row of a skill
  in Mixtape carries its summary, its row switch and a link to the skill's page; its
  drawer is `GET /skills/{home}/{name}/drawer` (the same scope and attention filter),
  fetched by `static/mixtape.js` when the row opens by click, Enter or Space, once. The
  row named by `?open=` and the rows the page script has open are drawn whole. Without
  JavaScript the link reaches every control on the skill's page.
- **A save's answer carries what it changed** (`crates/mixtape-web/src/fragments.rs`). The
  last save of a round sends `X-Mixtape-Page` (checked by `auth::safe_next`),
  `X-Mixtape-Fragments` (plain ids) and `X-Mixtape-Open` (rows with drawers drawn); the hub
  draws that page through the same handlers and session, with notices left for the next
  real page, and puts only those elements in `Done.fragments`. The script places them only
  if nothing touched them since the save left, and reads the page again for anything else
  (pages other than the Skills list, its updates and a skill's own page). "All on" indexes
  a section's switches in one pass (300 switches flip in well under a frame); switch thumbs
  move with `transform`; `beforeunload` is attached only while saves are in flight.
- **Known edges.** The hub still draws the whole page to cut the fragments out, so the
  saving is in bytes and browser work, not hub time. A closed row's description and paths
  are no longer in the page, so the browser's find-in-page doesn't reach them until the row
  is opened; the list's own filter still matches descriptions.
- Tests: `crates/mixtape-web/tests/wire.rs`, the tests in `assets.rs`, `compress.rs`,
  `fragments.rs` and `auth.rs`, `a_switchs_answer_carries_the_parts_of_the_page_it_changed`
  and `a_closed_row_waits_for_its_drawer_and_the_drawer_comes_alone` in
  `crates/mixtape-web/tests/placement.rs`, `e2e/journeys/security/headers.spec.mjs` and
  `e2e/journeys/day-in-the-life/optimistic-ui.spec.mjs`.

## 0104 · 2026-12-05 · Release profile, RSS limits, dependency diet, and gzip-only dynamic compression
The hub and mixtaped get smaller on disk and in memory, and mixtaped builds about a third
fewer crates, with no capability, security wall or earlier speedup given up.
- **Release profile** (root `Cargo.toml`): `lto = "fat"`, `codegen-units = 1`,
  `opt-level = "s"`, `strip = "symbols"`. The hot crates keep `opt-level = 3`, so nothing
  that was fast gets slower: `mixtape-core` (the scanner and catalog rules),
  `mixtape-verify`, the signature and hash crates (`p256`, `ecdsa`, `primeorder`,
  `elliptic-curve`, `crypto-bigint`, `sha2`, `sha1`, `ed25519-dalek`, `curve25519-dalek`),
  TLS (`rustls`, `aws-lc-rs` and `aws-lc-sys`, whose C code its build script compiles at
  that package's level), `serde_json`, and compression (`flate2`, `miniz_oxide`, `brotli`,
  `brotli-decompressor`). Release builds on x86_64 Linux (glibc), before → after:
  mixtape-hub 34,031,576 → 17,080,160 bytes (−50%), mixtaped 16,295,120 → 8,979,096
  (−45%). The benches, best of 5 over two runs each on the same machine, are no slower:
  `scan_bench` scan 127–130 ms → 122–125 ms and `secret_lines` 65–67 ms → 65–66 ms;
  `catalog_bench` `load_catalog` 34–36 ms → 33–35 ms and warm cache 11.7–11.9 ms →
  11.5–11.9 ms. A clean release build of both binaries takes about 3 minutes.
- **panic stays `unwind`.** `mixtape-fs::change` rolls a failed save back through
  `catch_unwind`, background sync answers a panicking check instead of dying
  (`distribute/worker.rs`), and axum keeps one request's panic to its own task;
  `panic = "abort"` would turn each into a dead hub. A release hub still has
  `.gcc_except_table`.
- **`aws-lc-rs` stays.** It gives rustls the `X25519MLKEM768` post-quantum key exchange;
  `ring` would be smaller but drop it.
- **No regex engine in the hub.** Logging filters with `tracing_subscriber::filter::Targets`
  instead of `EnvFilter`, and the `env-filter` feature is gone (`regex-automata`,
  `regex-syntax`, `aho-corasick`, `matchers` leave the lockfile). `RUST_LOG` still takes a
  level, per-crate levels or both (`info,mixtape_gateway=trace`); span and field
  directives, which nothing used, are no longer understood, and a value that doesn't
  parse falls back to `info` rather than stopping the hub.
- **mixtaped builds no `age`.** `mixtape-keystore`'s key files and backups moved to
  `src/store.rs` behind a default `store` feature (`age`, `mixtape-core`, `thiserror`);
  `Secret<T>` is always there. `mixtape-fs` needs only `Secret<T>` (bringing a key in) and
  takes the crate with `default-features = false`, so `cargo tree -i age -p
  mixtape-client` finds nothing and mixtaped's graph drops from 292 crates to 195 (age,
  scrypt, ML-KEM, the i18n stack and the previous RustCrypto generation). The hub, the
  gateway and the web crate take the default and are unchanged; it is the same `Secret`
  type everywhere, and `crates/mixtape-gateway/tests/expose_sites.rs` lists the same
  `expose()` calls, now in `store.rs`.
- **Dynamic answers are gzip only.** tower-http is built with `compression-gzip` alone;
  a per-answer Brotli encoder took more memory and time than its few percent saved on a
  page. All three BREACH walls are unchanged (masked CSRF, the `Sec-Fetch-Site` gate,
  `NoCompress` and the never list). Built-in files are still Brotli-compressed once at
  start (`assets.rs`), so the `brotli` crate stays a dependency until that moves to build
  time; that change also owns tuning its window to each file's size.
- **Hub memory.** Four tokio workers (`#[tokio::main(flavor = "multi_thread",
  worker_threads = 4)]`) instead of one per core; git, packs and the scanner run on the
  separate blocking pool, which this doesn't cap. The tree-pack cache keeps at most 16
  packs and 16 MiB (was 32 and 64 MiB), still enough for one pack of the largest kept size
  (16 MiB; a compile-time assert holds it). The hub's unit sets `MALLOC_ARENA_MAX=2`,
  glibc's `mmap_threshold` at 2 MiB and `trim_threshold` at 4 MiB, and `MemoryTHP=disable`
  (systemd 260 or later); none needs a mount namespace, so hub-run servers' bubblewrap is
  untouched, and the gateway clears the environment before starting one. The malloc
  variables tune glibc only: the static musl release hub ignores them.
- **Verify** keeps only its last two runs and drops an older run's `worlds/`, and reads
  the live hub's RSS and unit settings (`.agents/skills/verify/SKILL.md`).
- Tests: `rust_log_sets_levels_per_crate` in `crates/mixtape-hub/src/main.rs`,
  `the_hub_unit_keeps_its_memory_small` in `crates/mixtape-hub/tests/service_unit.rs`,
  `the_compressor_follows_the_gate` in `crates/mixtape-web/src/compress.rs`,
  `pages_are_compressed_only_for_the_hubs_own_pages` in
  `crates/mixtape-web/tests/wire.rs`, `e2e/journeys/security/headers.spec.mjs`, and
  `crates/mixtape-keystore/tests/` with and without the `store` feature.


## 0105 · 2026-12-05 · Top transport nav bar, tactile hardware keys, and slab page headers
The working hub UI retires the 168px dark left rail and the black Home hero banner in favour of
a full-width top transport navigation bar, unified beveled hardware keycap buttons, and
`Alfa Slab One` page masthead headers:
- **Top transport nav bar** (`crates/mixtape-web/templates/base.html`,
  `crates/mixtape-client/templates/ui/base.html`, `crates/mixtape-web/static/mixtape.css`):
  replaces the collapsible left sidebar with a sticky brushed faceplate bar (`#E8E6E0` light /
  `#19191E` dark) carrying the cassette mark, `MIXTAPE` slab wordmark, beveled section keys with
  glowing stripe lamps, a divider before Machines, the Live / Locked LED key, Settings / Sign out
  (or Sign in), and a recessed 3-way System / Light / Dark switch. Content gets the full viewport
  width, and the redundant "Install app" rail button is removed (Install stays in Settings).
- **Home opens straight into work** (`crates/mixtape-web/templates/overview.html`): the black
  brand banner repeated the wordmark and the five sections directly below it; removing it gives
  immediate vertical room to Get started, the five tiles, and To review (keeping a screen-reader
  `h1` landmark).
- **Unified tactile hardware buttons** (`mixtape.css`): `.button-plain`, `.tool`, `.mini`,
  `.edit-button`, `.icon-button`, and top transport keys share one beveled keycap treatment
  (vertical light-to-warm-grey or dark-anodized gradient, crisp top highlight, 2px bottom edge,
  and recessed pressed state); `.button-ink` and `.tool-primary` wear the matching dark/cream
  primary keycap variant.
- **Slab page headers** (`mixtape.css`): page masthead `h1` headings use `Alfa Slab One`
  (`24px`, uppercase, `0.03em` tracking) while prose markdown headings remain sentence-case Inter.
- **PWA Window Controls Overlay** (`crates/mixtape-web/static/manifest.webmanifest`, `mixtape.css`):
  adds `display_override: ["window-controls-overlay", "standalone"]`, light/dark `theme-color`
  meta tags, and WCO inset rules so installed desktop windows draw one unified top bar rather
  than stacking browser chrome above the app bar.


## 0106 · 2026-12-05 · Zero-htmx frontend, subsetted fonts, build-time compressed assets, and lean desktop bundle
The hub shipped a 51 KB framework for three behaviours (a live filter, a polled list and a
part loaded after the page), compressed its static files with Brotli at quality 11 on every
start, served fonts with weights and features no page draws, and the desktop app kept its
own copies of the hub's fonts, mark and icons and an opener plugin that pulled in a second
D-Bus stack. This decision removes all of that without changing what any page shows or does.
- **No htmx.** `static/htmx.min.js` and its `htmx-config` meta are gone. Three attributes
  replace the 24 `hx-*` ones, run by about a hundred lines in `static/mixtape.js`:
  `form[data-live="#results"]` (the Skills and Memory filters: 200 ms after typing in `q`,
  on any other field's change, or on submit, it GETs the form's address and swaps in that
  element, pushes the address, and Back reloads), `[data-poll="/machines/list"]` (every
  10 s and when the tab comes back, never while hidden, left alone when unchanged, open
  rows kept open) and `[data-load]` (Local Mixtape's Next update and On the hub). Every
  request is a GET whose `URL.origin` is the page's own, a newer one aborts the one before
  (`AbortController`), only a `text/html` answer is used, it is parsed in a `<template>` and
  its `<script>` elements are dropped before anything is inserted, and a redirect to
  another page (an expired sign-in) loads that page. Folds, bulk counts and drawers are
  settled after each swap as before. Without script every filter is the plain GET it
  always was.
- **Fonts cut to what is drawn**, each checked to render pixel for pixel as before
  (FreeType at every size and weight in use, and the desktop window against the old build):
  Inter's axis starts at 400 (keeping its top master, since clamping to 400–700 shifted
  weights 500–700 by rounding) and loses `frac`, `numr`, `dnom` and `pnum`; Alfa Slab One
  keeps uppercase `A–Z`, digits `0–9`, common punctuation, and the lowercase reference
  letters FreeType's auto-hinter measures a font by (`fijkdbh`, `xzroesc`, `pqgjy`) with
  its hinting (covering both the `MIXTAPE` wordmark and uppercase slab page masthead
  headers from decision 0105, 19,052 → 8,352 bytes); IBM Plex Mono loses only glyph names
  and fraction features. All fonts together: 97,108 → 68,556 bytes, and the site uses the
  same files (its 750 headline weight and tabular figures included).
  `font-feature-settings: "cv11", "ss01"` went: Inter's file has neither feature. The
  recipe is in `crates/mixtape-web/static/fonts/LICENSES.md`;
  `crates/mixtape-web/tests/wordmark.rs` checks the wordmarks stay `MIXTAPE`.
- **Static files are minified and compressed at build time.** `crates/mixtape-web/build.rs`
  minifies CSS (comments, needless whitespace, a block's last `;`) and JS (blank lines,
  whole-line `//` comments, indentation; line breaks kept, so semicolon insertion reads the
  same script) with `build/minify.rs`, then writes Brotli (quality 11) and gzip forms;
  `assets.rs` embeds only those, unpacking the gzip form once for the rare client that
  takes neither. Together with decision 0104's gzip-only dynamic compression, `brotli`
  leaves `[dependencies]` completely (staying only in `[build-dependencies]` and
  `[dev-dependencies]`), dropping the runtime Brotli encoder from `mixtape-hub` as well as
  its start-up work and memory. The icon sprite is drawn at start and gzipped only. Dead
  rules went from `mixtape.css` (`.chip-state`, `.chips.stacked`, `.place-badge`,
  `.place-step-form`, `.sync-note`). Local Mixtape embeds the same minified stylesheet and
  script (`crates/mixtape-client/build.rs`, sharing the minifier by `#[path]`) and no
  longer carries htmx, `emblem.svg` or `logo.png`: 251,728 → 147,219 bytes.
- **The desktop app carries no copies.** `desktop/tauri.conf.json` lists the window's own
  files and the hub's mark and fonts (Tauri serves a file list flat, so `app.css` loads
  `inter.woff2` beside itself); the tray and bundle icons are the hub's `favicon.png` and
  `icon-512.png`. Tauri is built with `default-features = false` and only `wry`,
  `compression`, `dbus` (needed: without it the window can't read the desktop's dark
  setting and opens light), `tray-icon`, `image-png`, `x11` and `common-controls-v6`.
  `tauri-plugin-opener` is gone (33 crates, among them `zbus` and `async-io`):
  `desktop/src/browser.rs` checks an address (`https://` with a plain host, or
  `http://127.0.0.1`, no userinfo, whitespace, quotes or control characters) and hands it
  as one argument to `xdg-open` or `open`, reaping the child on a thread. Release profile
  `opt-level = "z"`. Release binary on Linux x86_64: 5,351,064 → 3,914,496 bytes.
- **Known edges.** A new weight under 400, an off-by-default numeric feature, or a slab
  heading character outside uppercase ASCII/digits/common punctuation needs the fonts cut
  again. The Windows opener (`rundll32 url.dll,FileProtocolHandler`) is untested.
- Tests: `crates/mixtape-web/tests/minify.rs` (table cases, and the real files lose only
  comments and whitespace), `crates/mixtape-web/tests/wordmark.rs`, the tests in
  `crates/mixtape-web/src/assets.rs`, `crates/mixtape-web/tests/wire.rs`,
  `desktop/src/browser.rs`, `e2e/journeys/security/live-swap.spec.mjs` and
  `e2e/journeys/security/headers.spec.mjs`.


## 0107 · 2026-12-05 · Unified hook validation, data-driven MCP schema, single commit pipeline, and auth extractors
- **Context.** The built-in MCP server and the CLI (`upsert_hook`) checked hooks with their
  own copy of the editor's rules, and the copy had drifted: it accepted a matcher on an
  event without a tool, any non-host harness (OpenCode, which Mixtape writes no hooks for),
  and a carried script without a `#!` line or over the editor's 64 KB. The editor's save
  had its own commit pipeline (lock, branch, clean check, commit, put back) beside
  `mixtape_fs::change` (debt 3); handlers called the session and CSRF check, or the CLI
  token check, by hand dozens of times (debt 4); eight state files had their own
  temp-and-rename writer, several through a fixed `.json.tmp` name opened with
  `create(true)`, which follows a link and keeps an existing file's mode. The MCP tool
  list was 400 lines of `json!` macros, the largest Mixtape symbol in the hub's `.text`.
- **Decision.**
  - Hooks: `HookEvent` owns its id (`id()`, `FromStr`, `ALL`, `takes_matcher`); the
    MCP/CLI write builds the editor's `Fields` and goes through `hook_ops::checked`, so
    every front end refuses the same hooks with the same words. `checked` says whether a
    refusal was a secret, for the gateway's use log.
  - The MCP tool list is plain data, `core_mcp/tools.json`, parsed once; a test checks its
    names against `dispatch_tool`'s arms.
  - The editor's save locates the file, then runs through `change::commit_change`: the
    write (`edit::write_if_unchanged`) happens in the apply step, under the lock; a
    refusal re-renders the editor with the owner's text; the answer is
    `change::respond_settled`, which waits for background sync's round as the full-page
    editor did. Refusal wording is the pipeline's (it names the file and ends "nothing
    changed"), and the flash drops the unused `committed=1`.
  - `change::Owner<E>` is the session extractor: it reads the body `E` (a `Form`, `Json`,
    `Bytes` or a self-parsed form), takes the CSRF token from the form's `csrf` field or
    the `X-Mixtape-CSRF` header, and refuses before the handler runs (404 read-only, 403
    otherwise, `{error}` JSON for the page script). It carries the writer and the session
    id that ceremonies and built updates are bound to. `admin_api::Cli` does the same for
    CLI tokens, before the body is parsed. The per-action "Sign in again to …" wordings
    became the one "Your session ended. Sign in again; nothing changed."
  - `mixtape_fs::atomic` (moved from mixtaped's `fsx`) is the one whole-file writer: a
    fresh hidden temp name, `create_new`, the mode, `sync_all`, rename, temp removed on
    failure. The hub's state files, the gateway's tokens and log, and mixtaped's files use
    it.
  - mixtaped's warm stamps and its running-build hash memo use `read_cache::StatKey` and
    its `settled_at` (the 2-second racy window), with the time taken before the stamp is
    read, as the hub's page cache does.
  - Removed as unused: `Warm::forget_copies`, `skill_files::check_save`,
    `Repo::unpushed_touching`, `AppState::auto_update_review_items`; and duplicate
    `plural`, `now`, `bearer` and JSON-answer helpers.
- **Consequences.** The hook rules, the commit rules, the session check and file writing
  each have one home. A hook an agent could write before but the editor refuses is now
  refused for the agent too. `mixtape-keystore` and `mixtape-signer` still write their
  own files (they don't depend on `mixtape-fs`); the grant check of decision 0038 is still
  called by hand after `Owner`; the passkey ceremonies check their session by hand.
- Tests: the `core_mcp::write` and `core_mcp::schema` tests, `crates/mixtape-web/tests/core_mcp.rs`,
  the `edit::tests` saves, `mixtape-fs`'s `atomic` and `change` tests, `warm::tests` and
  `self_update::tests` in mixtaped.

## 0108 · 2026-12-05 · Seamless background sync after one passkey verification
- **Context.** Background sync (decisions 0081 and later) was a timed, routine-only
  delegation the owner had to "Go live" for, pick a duration for and re-unlock when it ran
  out, and anything outside routine scope (a hook, an MCP server, a script, a flagged file,
  a project, an agent's or an outside commit) still queued for a passkey tap on a "N
  changes · Send" row. The owner asked for sync that works like a phone's cloud sync: check
  the passkey once, and from then on every change goes through in the background, with no
  per-change verification, queue or batch Send.
- **Decision.**
  - Core: `DelegationScope::Full` (serialised `"full"`) beside `RoutineOnly`, and
    `DelegationLifetime::default()` is `Never`. `TrustLevel::Delegated` carries the scope.
  - Machines: `mixtape-verify` accepts both scopes with the same assertion checks; a full
    delegation may sign a machine's first update (`DelegatedFirstRelease` stays for
    routine-only). `mixtape-client::scope` lets a full delegation change everything except
    the trusted `owner_keys` and the `client_builds` (a first update may name none, or the
    ones the machine trusts); tree hashes, tree limits, read-only copies and the
    revocation epoch apply to every update as before. Routine-only keeps every strict check.
    A delegated update now also moves `last_projects`, `last_sources` and
    `delegations_not_before` forward.
  - Hub: the sign-in tap signs the delegation. While sync isn't on and isn't paused,
    `/auth/signin/start` hands out a fresh full, never-expiring delegation's challenge as
    the WebAuthn challenge; `/auth/signin/finish` checks it with `verify_delegation_at`,
    signs the browser in, stores `delegation.json` (`0600`) and sends what waits. After
    the first passkey is enrolled the page runs that tap at once, so first run is one
    enrolment and one check. **Pause sync** (`/settings/sync/pause`, `/delegation/revoke`,
    `/api/admin/sync/pause`) drops the key, advances `revoked_before` and remembers
    `paused` in `delegation-revoked.json`, so signing in elsewhere doesn't resume it;
    **Resume sync** is one tap on a fresh full delegation.
  - Worker: under the full scope there is no owner-update prerequisite and nothing is held
    for hooks, MCP servers, scripts, flagged files, projects, sources, CLI, `/gateway/mixtape`
    or outside commits. `client_builds` are carried forward; the round stops for the
    owner only when the passkey list changed or a new build waits. A stored update reloads
    the MCP gateway, and `gateway::signed_servers` takes `mcp.toml` from a latest update a
    full delegation signed once that delegation checks out against the hub's passkeys. A
    watcher (`worker::watch`, every 2 s) nudges a round when the store repos' refs move,
    deduped by fingerprint, and retries a failed push on a doubling pause (30 s to 15 min).
    Its fingerprint (`read_cache::commit_fingerprint`) reads only `HEAD`, its reflog,
    `packed-refs` and `refs/heads`, never the index or the remote-tracking refs, and has no
    racy-window guard: the hub's own status reads rewrite the index, so a fingerprint that
    waits for it to settle never settles while a page is open, and the sync's own push
    moves `refs/remotes`, which would ask for a round after every round. It notes the refs before the start-up round, so a commit landing between
    the two still counts as a move.
    Flagged or edited GitHub auto-updates still wait in To review.
  - UI: the transport bar's pill is a sync key (Synced, emerald; Syncing…, breathing
    amber; Paused, muted amber) leading to Settings' **Background sync** (`#sync`), with
    Pause and Resume / Turn on. Get started has three steps. The sync sheet, Home's
    "N changes · Send" row, Send on save, Send now, the Live duration picker and the
    Go live / Lock wording are gone; Settings offers an owner-signed **Send update** only
    while sync is paused or off, or a passkey list or build waits. A failed push shows a
    calm "Not synced yet" row that never asks for a passkey. The CLI drops
    `--send-on-save` and `--live-duration` and gains `mixtaped sync pause` (`lock` kept as
    its old name). Re-verification stays only on account and security boundaries: a new
    browser's sign-in, adding or removing a passkey, CLI tokens, keystore export.
- **Consequences.**
  - Trade-off, accepted by the owner: while sync is on, whatever commits to the store repos
    reaches every machine without the owner looking at it, hooks and scripts included, and
    an MCP server it adds runs on the hub's gateway at once. A prompt-injected agent with
    MCP write access can get code run on the owner's machines. What still bounds it: the
    passkey list and mixtaped builds stay owner-signed; Pause ends it everywhere; every
    update is listed in Settings → Updates; flagged GitHub updates wait; hub-run servers
    stay walled off. A key compromise of the hub is now worth more than before.
  - Debt: pairing doesn't record `last_client_builds`, so on a hub whose updates name
    builds a newly paired machine refuses background updates until the next owner-signed
    Send. A machine on a mixtaped from before 0108 reads `"scope":"full"` as unknown and
    refuses delegated updates until it is upgraded or the owner sends one. `for_machine`
    still bootstraps a machine from the latest owner-signed update when one exists.
    `DelegationScopeExceeded` is now unused. The template attribute `data-send-on-save`
    keeps its old name.
- Tests: `crates/mixtape-client/tests/full_delegation.rs`; `mixtape-verify`'s
  `a_full_delegation_signs_the_first_update_but_never_a_key_change`; in `mixtape-web`,
  `delegation::tests` (lifecycle and pause, Update 1, every page save, agent writes,
  outside commits with the gateway reload, builds and passkey-list boundaries, legacy
  routine-only strictness), `edit::tests::one_sign_in_tap_turns_background_sync_on_for_good`,
  `worker::tests::the_watcher_asks_on_new_commits_and_backs_off_after_a_failed_push` and
  `admin_api::tests::a_cli_token_syncs_saves_in_the_background_but_never_resumes_it`; the
  Playwright journeys under `e2e/journeys/distribute/background-sync.spec.mjs`.

## 0109 · 2026-12-06 · Security hardening: bwrap env isolation, /gateway/mixtape lockdown, SSRF guard, and secret-in-git parity
- **Context.** Decision 0108 made background sync carry every change without a tap, so a
  prompt-injected agent with the built-in MCP server's write tools could commit a hook (a
  `0755` script every paired machine runs) or an executable skill file and have it reach
  every machine: fleet-wide code execution from one poisoned page. A security review also
  found hub-run servers inheriting the hub's environment, remote MCP targets that could
  point at private addresses, Web UI editors that committed key-shaped lines the CLI and
  MCP refused, the Settings page teaching `mixtaped auth <hub> <token>` (the token in
  shell history and `/proc/<pid>/cmdline`), state files written through a fixed `.tmp`
  name, and no user-facing account of what Mixtape protects. Delivered in two tracks.
- **Decision.**
  - Track 1 (gateway): `bwrap` starts from `env_clear()` with `HOME`, `PATH` and plain env
    vars passed via `--setenv` and only the server's validated `{secret:…}` entries
    inherited (off `/proc/<pid>/cmdline`), while `loader_env()` refuses `LD_*`, `MALLOC_*`,
    `GCONV_PATH`, `GLIBC_TUNABLES`, `BASH_ENV`, `ENV`, `IFS`, `ZDOTDIR` and related linker
    overrides (`crates/mixtape-core/src/catalog/mcp_gateway.rs`,
    `crates/mixtape-gateway/src/stdio.rs`, `crates/mixtape-gateway/src/sandbox.rs`);
    `sandbox.rs` requires narrow folders for `$HOME` files in `args`, expands the
    `CREDENTIALS` denylist, and adds `network = false` opt-out in `mcp.toml` (keeping
    network on by default for existing servers). Remote MCP targets validate URLs strictly
    (`http://` allowed only for literal `127.0.0.1` / `[::1]`), resolve hostnames through
    `Outward` rejecting loopback, RFC1918/ULA, link-local/metadata, Tailscale CGNAT,
    multicast and unspecified IPs (SSRF and DNS rebinding; literal IPs written directly in
    `mcp.toml` bypass DNS), enforce a 5-minute read timeout, and tighten JSON-RPC method/id
    and header forwarding (`crates/mixtape-gateway/src/lib.rs`, `rpc.rs`). `without_key()`
    scrubs all secret values across JSON/TOML in `<state>/brought-in/` backups
    (`crates/mixtape-fs/src/bring_key.rs`, `crates/mixtape-web/src/mcp_bring_key.rs`), and
    `secret_delete` validates key names via `bad_key_name()` before removing or logging
    (`crates/mixtape-web/src/admin_api.rs`).
  - Track 2, `/gateway/mixtape`: `upsert_hook` is gone from the MCP surface
    (`crates/mixtape-web/src/core_mcp/tools.json`, `dispatch_tool` in
    `crates/mixtape-web/src/core_mcp/mod.rs`); `core_mcp::write::upsert_hook` stays for
    the owner's `mixtaped hooks`. For `Actor::Agent`, skill files are always written
    `0644` (an existing `+x` is dropped), and `upsert_skill`, `upsert_instruction` and
    `upsert_memory` refuse text with any content scanner flag (`agent_scan` in
    `crates/mixtape-web/src/core_mcp/write.rs`, reason `content flagged` in the use log).
    The owner's own saves are still only flagged, never refused.
  - Track 2, secrets: `PREFIXES` in `crates/mixtape-core/src/catalog/secret.rs` gains
    Tailscale (`tskey-`), age identities (`AGE-SECRET-KEY-1`, the keystore's own key),
    Stripe webhooks, SendGrid, Groq, xAI, Replicate, PyPI (`pypi-AgE`, every PyPI token's
    macaroon prefix, since plain `pypi-` starts package names), DigitalOcean, Linear,
    Notion, Supabase and Shopify. Every Web UI save of a skill, a skill's file, an
    instruction file, a memory note, a subagent or a new skill's or subagent's description
    refuses a key-shaped line through `change::no_secret`
    (`crates/mixtape-web/src/change.rs`), as hooks, `mcp.toml`, the CLI, MCP and proposals
    already did.
  - Track 2, CLI tokens: Settings and `mixtape-hub token` show `mixtaped login <hub>` and
    the token beside it; `mixtaped auth <hub> <token>` still works, marked deprecated.
    A created token waits in memory at most five minutes to be shown.
  - Track 2, defence in depth: the keystore's and the signer's state files are written
    through a unique `create_new` temp, `0600`, `sync_all`, rename and a folder sync, the
    temp removed on failure (`crates/mixtape-keystore/src/store.rs`,
    `crates/mixtape-signer/src/lib.rs`, `crates/mixtape-signer/src/setup.rs`); the signer
    narrows an existing state folder to `0700`. The hub sends
    `Strict-Transport-Security: max-age=31536000` and
    `Cross-Origin-Resource-Policy: same-origin`. The sign-in that signs a delegation and
    `/delegation/finish` record the passkey's signature counter and refuse one that didn't
    go up when both are above zero (`Signer::record_assertion_use`, called from
    `finish_ceremony` in `crates/mixtape-web/src/delegation.rs` before activation; Mixtape
    keeps its own `sign_count`, since webauthn-rs's is private). mixtaped validates a tree
    fetched from a git remote fallback with `validate_tree`, as it does a hub pack
    (`crates/mixtape-client/src/sources.rs`). Waiting passkey ceremonies and taps are
    capped at 64 each (`crates/mixtape-web/src/auth.rs`).
  - `documents/security.md`: the user-facing account of the above and of the trust
    boundaries Mixtape can't enforce.
- **Consequences.**
  - An agent can no longer get code run on every machine through `/gateway/mixtape` by a
    hook or an execute bit; it can still change text agents read (the scanner catches the
    known shapes, not every wording) and add plain-text scripts a skill tells agents to
    run. Pause sync remains the owner's switch for holding agent writes.
  - A skill, instruction or note that legitimately quotes an injection phrase (a security
    skill's examples) can't be updated by an agent; the owner edits it.
  - A file that already holds a key-shaped line can't be saved from its editor until the
    line is taken out, even when the edit is elsewhere.
  - No new crates; `mixtape-keystore` and `mixtape-signer` each keep a small local
    atomic write because they sit below `mixtape-fs` (debt: three copies of one rule).
  - A knowledge tree fetched from a git remote with a link leaving the repo or paths that
    collide in case is now refused whole, as a hub pack always was, instead of checked out
    with those files skipped one by one; the per-file rules still judge links inside the
    repo and project checkouts.
  - Residual: a CLI token saved on a machine lets anything with a shell there change
    hooks; `documents/security.md` says so.
- Tests: `crates/mixtape-web/tests/core_mcp.rs`, `core_mcp::write::tests`,
  `core_mcp::schema::tests`; `catalog::secret::tests::newer_key_prefixes_are_found_and_lookalike_words_are_not`;
  `edit::tests::a_secret_in_an_editor_save_is_refused_and_nothing_is_committed`,
  `edit::tests::a_cli_token_asks_for_a_tap_and_is_shown_on_one_page_view`,
  `subagent_ops::tests::a_secret_in_a_subagent_or_a_new_description_is_refused`;
  `delegation::tests::a_regressed_signature_counter_is_refused_as_a_cloned_passkey`;
  `auth::tests::waiting_taps_are_capped_and_the_oldest_goes_first`;
  `a_secret_in_a_skill_file_is_refused_when_edited_or_added` in
  `crates/mixtape-web/tests/skill_files.rs`;
  `an_update_with_a_link_out_of_the_repo_is_refused_whole` in
  `crates/mixtape-client/tests/installable.rs`; the header checks in
  `crates/mixtape-web/tests/http.rs` and `e2e/journeys/security/headers.spec.mjs`; the CLI
  token journeys in `e2e/journeys/access/access.spec.mjs` and
  `e2e/journeys/distribute/cli.spec.mjs`.

## 0110 · 2026-12-06 · Cookies: encrypted browser cookie sync with Keep/Revoke
- **Context.** The owner's agents drive browsers on several machines (a sink: an agent
  machine's Chromium) and keep having to sign in to sites the owner is already signed in
  to on a workstation (a source). The owner asked for those sessions to follow them,
  site by site, without a cookie's value ever landing in git, a page or a log, and with
  one click to stop it all.
- **Decision.**
  - Optional and off by default: Settings' **Cookies** switch. Turning it on, switching to
    **Blocklist** mode, and **Revoke all** each need a fresh passkey tap (grants
    `cookies_on`, `cookies_blocklist`, and `cookies_revoke_all`,
    `crates/mixtape-web/src/cookies/pages.rs`); turning it off, returning to Allowlist, and
    revoking one domain are protective and never ask for a tap, so stopping is always one
    click. Domains a source saw wait under To review until the owner picks **Keep**
    (passkey session) or leaves them; the CLI token can list, revoke and turn off, never
    keep, turn on or revoke all.
  - Two keys start capture on a machine: the owner's role for it on the hub (off, source,
    sink or both) and the machine's own consent (`[cookies] source` / `sink` in
    `client.toml`, set by `mixtaped cookies enable`). Either side alone does nothing.
  - Hard blocks, whatever the policy says: the hub's own host and its session cookie
    `__Host-mixtape` are never captured or injected (`crates/mixtape-core/src/cookies.rs`),
    enforced both by the hub and locally by the client (`crates/mixtape-client/src/cookies/mod.rs`)
    regardless of what the hub sends. A source filters with the hub's policy and the hard
    blocks before anything is serialized, so a refused cookie's value never leaves the machine.
  - Storage: each kept domain's cookies are sealed into one entry
    (`crates/mixtape-web/src/cookies/seal.rs`) and encrypted to the keystore's identity in
    `<state>/cookies/vault/<sha256[..32]>.age` through `Keystore::vault`
    (`crates/mixtape-keystore/src/vault.rs`); the file name is a hash, so it never says
    which site it holds. Metadata (names, flags, expiry, roles, tombstones) lives in
    `<state>/cookies/index.json`; a value never goes in git, a page, a drawer, the admin
    JSON, a log or `keystore export`. Values are `Secret`s end to end, and every new
    `.expose()` is listed in `crates/mixtape-gateway/tests/expose_sites.rs`.
  - Wire: `POST /api/cookies/sync` is a source's push and a sink's pull in one, with the
    machine's client token, a 4 MiB body cap, `no-store`, and never compressed
    (`compress::never` and `NoCompress`), since its answer holds session values beside
    request-controlled text (BREACH). `GET /api/cookies/policy` is cached by version.
  - No new crates. mixtaped reads browser stores with its own read-only SQLite + WAL reader
    (`crates/mixtape-client/src/cookies/sqlite.rs`: no write handle, no lock, no temp
    file), decrypts Chromium values with `aws-lc-rs` (already linked through rustls:
    AES-128-CBC, PBKDF2-SHA1, and from `meta.version` 24 the 32-byte SHA-256 host digest
    checked and stripped), and injects through Chrome DevTools on `127.0.0.1` only with its
    own RFC 6455 client (`ws.rs`, `cdp.rs`, `owner.rs`): before sending any cookie, it
    verifies the listening socket belongs to the current OS user (`/proc/net/tcp`/`tcp6` on
    Linux, `lsof` on macOS) and bounds every RPC call to a 10-second overall deadline. It
    uses `Storage.setCookies` on the browser target, and `Target.attachToTarget` +
    `Network.deleteCookies` to take one back (falling back to setting it expired). A sink
    remembers only keys (`cookies.json`, 0600), so it removes exactly what it put in and
    nothing the browser had of its own.
  - Revoke is honest: it removes the cookie from the vault and every sink's browser, and
    the page says the session "stays valid at <domain> until you sign out there".
  - The wake stream (`GET /api/events`) is unchanged: it carries only the newest update's
    number. Cookie changes ride mixtaped's own 30-second cookie tick
    (`crates/mixtape-client/src/cookies/mod.rs`) instead, so no session data or
    per-domain signal goes on a long-lived stream.
- **Consequences.**
  - A hub compromise now also yields live sessions for every kept domain, until the owner
    signs out at each site. The two-key consent, the hard blocks and Off/Revoke all bound
    it; `documents/security.md` says so.
  - Request and TLS buffers (axum's `Bytes`, the TLS stack's records) hold values briefly
    without zeroing; only Mixtape's own buffers are zeroed.
  - `mixtape-keystore` gains a third writer of age files (keys, export bundles, vault
    entries), sharing its local `write_private`.
  - Sinks are Chromium only (CDP); Firefox is a source only.
- Tests: `crates/mixtape-web/tests/cookies.rs` (values reach only a consenting sink,
  credentials per route, tap to turn on and off wipes everything, revoke reaches sinks and
  the CLI only takes away, the sync answer never compressed, oversized pushes refused
  without echo); `crates/mixtape-client/tests/cookies_sqlite.rs`, `cookies_chromium.rs`,
  `cookies_ws.rs`; `crates/mixtape-gateway/tests/expose_sites.rs`; the real-browser
  journey `e2e/journeys/cookies/cookies.spec.mjs`.

## 0111 · 2026-12-06 · Artifacts: self-hosted static sites outside git, origin-isolated serving, and narrower agent publish
- **Context.** Agents write HTML pages and reports and hand the owner a file path on a
  machine the owner may not be at. The owner asked for a place on the hub where an agent
  publishes a page, every version is kept, and the owner can preview it, share it with a
  link or a password, or serve it on a domain, without the pages going through git or the
  signed update, and without a page ever getting the hub's powers.
- **Decision.**
  - Core's first hexagonal port: `mixtape_core::artifacts::port::ArtifactStore`
    (`crates/mixtape-core/src/artifacts/port.rs`), implemented on disk by
    `mixtape_fs::artifacts::store::FsArtifactStore`. The pure half (slugs, file paths,
    manifests, the site config, routing, the DNS codec, MIME, `policy::may`) lives in
    `crates/mixtape-core/src/artifacts/`. Every changing call takes the `Publisher` and
    checks `policy::may` before it touches anything.
  - Data, not configuration: blobs and manifests live under `<state>/artifacts/`, never in
    git or a signed update. "Nothing is lost" holds by immutability: blobs are
    content-addressed (0444), each version `v/<n>.json` is written once with `create_new`,
    a deleted artifact sits in `trash/` for 30 days, and only orphan blobs are collected.
    Only the switch, `mixtape/artifacts.toml` (`enabled = true`), is in git. Every uploaded
    file up to 25 MiB (text directly, binary via printable-run scanning) is checked for
    key-shaped lines (`mixtape_core::catalog::secret`) and refused on match; slugs sitting
    in `trash/` refuse new publishes until restored or purged.
  - Hub preview at `/a/<slug>[--v<n>]/…` and `/a/~<grant>/<slug>[--v<n>]/…`, isolated by
    origin rather than trust: `Content-Security-Policy: sandbox allow-scripts allow-forms
    allow-popups allow-downloads; frame-ancestors 'self'`, never `allow-same-origin`, so an
    artifact's script runs in an opaque origin. Without a grant, only hub-initiated
    navigations (`Sec-Fetch-Dest: document|iframe`) pass and receive a 302 to a 12-hour
    HMAC-signed preview grant (`preview:` domain-separated from share grants), preventing
    hub pages from loading `/a/` scripts (`script-src 'self'`). Under a valid grant,
    subresources from opaque `Origin: null` are served with `CORP: cross-origin` and
    `ACAO: null` (no credentials) so multi-file CSS/JS/SVG/JSON artifacts work while
    external origins receive 403. Hub and share answers force `Cache-Control: private,
    no-store` and forbid off-site redirects. Answers carry `ArtifactResponse` so the hub's
    `security_headers` leaves them alone; the artifact's page carries `FramesSelf`, which
    adds only `frame-src 'self'` (`crates/mixtape-web/src/artifacts/gate.rs`).
  - A dedicated public listener (`artifact_bind`, and `artifact_public_url` for the share
    host, in `hub.toml`): its own `public_router` with none of the hub's routes (404 on
    every hub path), which never reads or sets a cookie. Exact custom domains serve
    public artifacts; wildcard domains (`<slug>[--v<n>].<base>`) serve Public only (never
    a merely shared one), and versioned `--v<n>` URLs + Caddy `ask` serve only versions in
    `public_versions` (made live while public; rolling back drops later versions immediately,
    so unpromoted agent previews never leak). Custom domains refuse the hub/share hosts and
    prove ownership with a TXT record asked over UDP with the core's DNS codec, an HTTPS
    probe through the gateway's `Outward` SSRF resolver, and Caddy's on-demand TLS `ask`.
  - Share links: a 32-byte token of which the store keeps only the SHA-256, optional
    expiry and password (PBKDF2-HMAC-SHA256, 600,000 rounds, 5 tries per link per 15
    minutes). Unlocking answers with a signed 12-hour path grant, `/s/<token>/~<grant>/`,
    not a cookie; changing the password or revoking the link voids it at once.
  - Narrower agent powers. A paired machine's token (the API) and its gateway token
    (`/gateway/mixtape`'s `publish_artifact` and friends) act as `Publisher::Agent`: it
    may publish, promote a private artifact nobody else sees, and read and answer
    comments. Its publish to a public artifact or one with a live share link always lands
    as `preview` for the owner to promote; it never changes visibility, share links or
    domains, deletes or restores, and has no tool that writes `mixtape/artifacts.toml`.
    `/api/admin/artifacts/*` takes the CLI token only.
  - On machines, while the signed update turns Artifacts on: the built-in
    `mixtape-artifacts` skill, and a non-blocking `PostToolUse` hook whose command is a
    fixed 0555 wrapper running this signed mixtaped as `mixtaped artifacts nudge`
    (`crates/mixtape-client/src/builtin_artifacts.rs`); it runs nothing it was sent and
    always exits 0. Because the switch is an ordinary setting, a delegated update (decision
    0108) that turns it on adds that hook to every machine without a fresh tap; the hook
    runs only the owner-signed binary.
  - Reserved slugs that would shadow a hub path or host label: `www`, `api`, `admin`,
    `mixtape`, `hub`, `static`, `s`, `a`, `well-known`, `domains`, `upload`, `index`,
    `blob`.
  - On a paired machine, `mixtaped artifacts …` defaults to the machine's own token
    (`Publisher::Agent`) so agents never inherit owner powers; passing `--as-owner` from an
    interactive terminal (or running on an unpaired CLI-only workstation) uses the saved
    CLI token (`Publisher::Cli`). The read-only mirror on each machine (`[artifacts]
    mirror = true`, `max_mb = 2048` in `client.toml`) keeps live and preview versions under
    `~/.local/share/mixtape/artifacts/`, blobs checked by SHA-256 and length, folders 0555,
    never executable (`crates/mixtape-fs/src/artifact_mirror.rs`).
  - No new crates: `.zip` import and export use `flate2` and `crc32fast`, already in the
    lock file, behind `mixtape-fs`'s `zip` feature, which only the hub builds and
    `mixtape-client` never does.
- **Consequences.**
  - Debt #1 moves: the core now defines a port. The rest of the write logic still takes
    HTTP types.
  - All hub previews share the hub's origin by URL; their separation from each other rests
    on the opaque-origin sandbox and the fetch-metadata gate, which lets through a client
    that sends no fetch metadata. Sibling artifacts under one wildcard base can set
    cookies for each other (cookie tossing); the public listener reads none, and the
    hub's `__Host-` session cookie can't be set from another host.
  - Artifacts are backed up with the hub's state folder, not with git.
- Tests: `crates/mixtape-web/tests/artifacts.rs` (off answers 404 and loses nothing, the
  sandboxed and gated preview, the hub's CSP unchanged, the public listener serves no hub
  route and no cookie, shared artifacts never on a wildcard, Caddy's ask, share links and
  password grants, a secret refuses the publish, zip round trip, promote, delete and
  restore); `crates/mixtape-web/tests/artifacts_api.rs`, `artifacts_cli.rs`;
  `crates/mixtape-fs/tests/artifact_mirror.rs`; `crates/mixtape-client/tests/artifacts_here.rs`;
  `gate::tests::no_surface_ever_allows_same_origin`.

## 0112 · 2026-12-05 · Public documentation site at docs.mixtapeai.dev
- **Context.** Mixtape's setup, background sync, MCP gateway, keystore, CLI, and built-in
  MCP server have grown well past the brief `README.md` and `documents/guide/` pages. Both
  people installing Mixtape and AI agents operating a user's hub need one clear, searchable,
  machine-readable documentation site that stays in step with the code.
- **Decision.**
  - Add `docs/` as a static documentation site served on `docs.mixtapeai.dev` by its own
    assets-only Cloudflare Worker (`mixtape-docs` in `docs/wrangler.jsonc`, matching
    decisions 0017 and 0065). Deploy: `cd docs && npx wrangler deploy`.
  - Author all documentation in plain Markdown with frontmatter under `docs/content/` and
    compile into `docs/public/` with `docs/build.mjs` (zero external dependencies: Node.js
    built-ins only). Shared fonts and marks are copied from `site/public/` during the build
    so brand assets have one source.
  - Design for both humans and AI agents: Tactile Studio HTML pages (`docs/assets/docs.css`,
    `docs/assets/docs.js`) with light/dark/system switch, instant client-side search
    (`search-index.json`), and one-click Copy Markdown; plus raw `/<slug>.md` files,
    `/llms.txt`, `/llms-full.txt`, `/sitemap.xml`, and `/robots.txt`.
  - Keep docs from drifting: `node docs/build.mjs --check` fails on broken internal links
    or anchors, missing MCP tools (compared against `crates/mixtape-web/src/core_mcp/tools.json`),
    missing CLI nouns (compared against `crates/mixtape-client/src/cli/mod.rs`), or a stale
    `docs/public/`. `.github/workflows/ci.yml` runs it on every push and PR, and `AGENTS.md`
    requires updating `docs/` in the same commit as user- or agent-facing changes.
- **Consequences.** Zero npm install or framework churn for docs; fast sub-second rebuilds;
  agents can fetch `https://docs.mixtapeai.dev/llms.txt` or any `.md` page directly; CI
  catches forgotten rebuilds and undocumented MCP tools or CLI command groups.

## 0113 · 2026-12-06 · iOS companion app and Safari Web Extension for cookie sync
- **Context.** Many sign-ins (passkeys, 1Password, Face ID, SMS 2FA, anti-bot flows) are
  easiest in real iOS Safari on the owner's iPhone. Putting a web sign-in inside an embedded
  browser loses native password managers and passkeys, whereas an iOS Safari Web Extension
  can read cookies (including `HttpOnly` cookies) for the active site after a real Safari
  sign-in and send them over Tailscale to the hub.
- **Decision.**
  - Extend cookie sync (`mixtape-core`, `mixtape-web`) with `BrowserFamily::Safari` /
    `Browser::Safari` (`safari`) and an optional `partial: bool` flag on `POST
    /api/cookies/sync`. When `partial: true`, the hub merges `seen` and `domains` for the
    pushed site without purging other domains previously pushed by the same source machine.
  - Add a standalone iOS project under `ios/` (outside the Rust workspace, like `desktop/`)
    containing the SwiftUI companion app (`ios/Mixtape/`), MV3 Safari Web Extension
    (`ios/MixtapeExtension/`), shared pure-Swift core (`ios/MixtapeShared/`), and unit tests
    (`ios/MixtapeTests/`).
  - Keep credentials strictly native: the paired hub origin and client token live only in
    a shared iOS Keychain Access Group (`kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly`).
    `popup.js` reads cookies for the active tab and sends them to `SafariWebExtensionHandler`
    via `browser.runtime.sendNativeMessage`; Swift fetches policy, filters cookies on-device
    (hard-blocking the hub's own host and `__Host-mixtape`), and posts over an ephemeral
    `URLSession` (`Cache-Control: no-store`, zero disk cache). Neither the token nor raw
    cookie values are ever returned to extension JavaScript or logged.
  - Local signing overrides (`DEVELOPMENT_TEAM`, custom bundle ID) live in gitignored
    `ios/Config/Local.xcconfig`; committed project files carry neutral defaults only.
- **Consequences.** Owners can sign in natively on iOS Safari and push kept sites to their
  hub with one tap without disturbing previously pushed sites; no personal developer IDs or
  bundle IDs enter git; verified via Swift unit tests (`MixtapeTests`), Rust hub tests
  (`partial_push_keeps_other_domains_from_same_source`), and iOS Simulator UI testing.

## 0114 · 2026-12-06 · MCP gateway v2: lazy meta-endpoint, passkey tool approvals, OAuth2, tools explorer, and response secret-masking
- **Context.** As owners connect more MCP servers through Mixtape's gateway, five practical
  gaps appear: loading every server's full tool schemas upfront bloats agent context;
  allow/deny lists lack a human-in-the-loop gate for destructive tools; modern remote MCP
  servers increasingly require OAuth2 rather than static API keys; owners cannot test
  credentials or tools from `/mcp`; and an upstream server echoing a secret in an error body
  could leak it back to an agent.
- **Decision.**
  - **Response secret-masking (`mixtape-gateway::mask`)** & **Rich Activity log (`log.rs`,
    `/mcp/activity`, `/api/admin/mcp/activity`)**: scrub injected keystore keys and OAuth
    tokens (raw, base64, URL-encoded) from upstream headers, JSON-RPC answers, and response
    bodies up to 1 MiB; attach unique `call_...` reference IDs, structured verdicts, and
    round-trip durations to every gateway call, with exact `call_...` lookup and filters.
  - **Tools Explorer & health probes (`catalog.rs`, `/mcp/{name}/tools`, `/probe`, `/try`)**:
    passively cache `tools/list` results and allow explicit `initialize` + `tools/list`
    health probes (never calling a tool), displaying MCP `readOnlyHint`/`destructiveHint`
    effect badges and an owner-only **Run tool** playground.
  - **Passkey-backed human tool approvals (`approval.rs`, `/mcp/approve/{id}`)**: add
    `approve_tools` and `approve_destructive` to `mcp.toml` gateway servers. Matching calls
    pause in memory (15-minute TTL, single-use, machine-bound), return `apr_...` and an
    approval URL on the hub, and execute once on `resume` after the owner approves with
    their passkey session.
  - **Unified lazy meta-endpoint (`/gateway/all`, `meta.rs`) & `mixtaped mcp-proxy`**:
    reserve `"all"` alongside `"mixtape"`, expose `search`, `describe`, `call`, and `resume`
    at `<hub>/gateway/all`, and ship a local stdio-to-Streamable-HTTP bridge (`mixtaped
    mcp-proxy [server|all]`) that reads this machine's private gateway token file directly.
  - **Hub-managed OAuth2 & browser connection links (`oauth.rs`, `/mcp/{name}/oauth/*`,
    `/mcp/connect/{id}`, `request_secret_link`)**: support `auth = "oauth2"` on remote
    servers with RFC 9728 / RFC 8414 discovery, PKCE S256, dynamic client registration,
    encrypted keystore token storage, and automatic refresh; plus single-use 30-minute
    browser links so agents never ask users to paste secrets into chat.
- **Consequences.** Zero new crates added to `Cargo.lock`; every new `Secret::expose()` site
  is explicitly audited in `crates/mixtape-gateway/tests/expose_sites.rs`; `/mcp/approve/`
  and `/mcp/connect/` are excluded from HTTP compression (`compress.rs`); verified end to
  end in `crates/mixtape-gateway/tests/executor_features.rs` and `crates/mixtape-web/tests/core_mcp.rs`.

## 0115 · 2026-12-06 · Left side banner navigation and shifted stripe colours

- **Context.** With Cookies and Artifacts added alongside Skills, Instructions, Memory, Hooks,
  MCP, Machines, Sync, Settings, Sign out, and the theme switch, the horizontal top transport
  bar (`0105`) became crowded on laptop viewports. At the same time, Cookies belongs alongside
  the other synced resources rather than hidden past the divider.
- **Decision.**
  - Convert the desktop navigation (`> 720px`) back into a sticky left side banner (`204px`,
    `184px` below `1000px`) keeping the Tactile Studio brushed faceplate, full-width beveled
    hardware keycaps, glowing stripe lamps, and bottom-pinned utility controls (Sync LED,
    Settings, Sign out, and full-width Appearance switch). Phone widths (`<= 720px`) keep
    the compact horizontal icon-first top bar.
  - Keep the five cassette colours in exact logo order (red, orange, amber, green, cyan) on
    the 3px top trim and map them across synced sections: **Skills** and **Instructions** share
    red (`#FF4436`), **Memory** shifts up to orange (`#FF8A1F`), **Hooks** shifts up to amber
    (`#FFB800`), **MCP** shifts up to green (`#3DBE7A`), and **Cookies** moves into the primary
    striped group right after MCP wearing cyan (`#3EC6E0`, including its Home tile and page
    accent). **Machines** and **Artifacts** remain unstriped after the horizontal divider,
    wearing monochrome icons.
- **Consequences.** Desktop nav keys never clip or hide labels; Home's `.tiles` shifts cleanly
  to a 3-column grid when 6+ tiles are visible; `documents/design.md`, `docs/assets/docs.css`,
  `crates/mixtape-web/tests/cookies.rs`, and `e2e/journeys/cookies/cookies.spec.mjs` updated
  in lockstep.

## 0116 · 2026-12-06 · Desktop companion consolidates on the Hub UI and adds local cookie consent

- **Context.** Launching a look-alike Local Mixtape (`127.0.0.1`) web UI beside the Hub web UI
  from the desktop companion created confusion over which UI manages hub-wide features like
  Cookies, while opting a machine into cookie sync (`mixtaped cookies enable --source|--sink`)
  still required a terminal command.
- **Decision.**
  - Remove the **Local Mixtape** button and tray item from `desktop/`, keeping the Hub web UI
    as the single browser interface (**Open Mixtape** in the companion and tray).
  - Surface local **Browser sign-ins** consent toggles (Source and Sink) and **Sync cookies now**
    directly in the desktop companion (`desktop/src/app.rs`, `desktop/src/status.rs`, `desktop/ui/`),
    delegating to `mixtaped cookies enable|disable` and `mixtaped cookies sync` while linking
    **Manage sites on hub** to `<hub>/cookies` via `open_hub_path`.
  - Split `CookiesFile` (kebab-case `client.toml`) from `CookiesConsent` (snake_case window JSON)
    and add a unit test verifying every `#[tauri::command]` in `generate_handler!` is registered
    in both `desktop/build.rs` and `desktop/capabilities/default.json`.
- **Consequences.** Users manage everything in one web UI (the Hub) from every device, while the
  desktop companion handles per-machine pairing, sync status, and local cookie opt-in without
  touching `client.toml` directly or weakening the machine-token security boundary.

## 0117 · 2026-12-05 · Machine faults in a few words; skill problems leave Machines

A Machines card printed each fault as the whole sentence mixtaped wrote, paths, hashes and
remedy included; two of them filled a card and nobody read them. One of the two wasn't a
machine fault at all: a global skill whose only project has its own skill of that name.

- **A few words, the sentence one click away.** Each fault on a card is one red line with
  the problem icon (`views::ClientNote::headline`); a `<details>` opens to the sentence
  mixtaped wrote. The words come from the problem's kind when that says enough, else from
  the sentence's first clause (cut at `, so `, `; `, `: ` or ` (`), with `/home/<user>/`
  and `/Users/<user>/` written `~/`. A sentence of 64 characters or fewer is shown whole,
  with nothing to open. An open fault stays open across the list's 10-second poll
  (`data-key`).
- **Machines shows only machine faults.** Red lines are about setting up, reaching and
  configuring that machine. A skill skipped for its contents and a global skill shadowed
  by a project's own copy are problems in the store, the same on every machine: they are
  not faults (`is_fault`), the card drops them, and the hub reports them itself from its
  catalog (`mixtape_fs::catalog`, `shadowed`) as a problem on the global skill's folder,
  so they show on Home's To review and in the Skills tab's Needs attention. Untyped
  `other` lines go through the word classifier too, so an older client's wording routes
  the same way.
- **New kinds.** mixtaped reports `skill-shadowed` (with the skill and project),
  `build-refused` and `build-rolled-back` (`self_update`). The two build kinds are faults.
  An older hub reads all three as `other`.
- **A refused build waits on Send, not on the machine.** While the hub's `dist` holds a
  mixtaped build the latest update doesn't name (`distribute::builds_waiting`), every
  machine refuses it until the owner's passkey signs one. A `build-refused` report then
  shows as the client's muted next step ("Gets the new mixtaped build with your next
  passkey-signed update"), not red. With no such build on the hub it stays a red fault.
- Tests: `a_fault_is_a_few_words_that_open_to_the_whole_sentence` (golden, from the
  owner's real reports) and `a_refused_build_waits_calmly_while_the_hub_holds_an_unsigned_one`
  in `crates/mixtape-web/src/views.rs`;
  `a_global_skill_its_only_project_shadows_shows_on_home_and_skills_not_machines` in
  `crates/mixtape-web/tests/library.rs`;
  `a_global_skill_only_for_a_project_with_its_own_copy_is_a_problem_on_the_skill` in
  `crates/mixtape-fs/tests/store.rs`;
  `a_projects_own_skill_shadows_a_global_one_and_the_report_says_so_by_kind` in
  `crates/mixtape-client/tests/projects.rs`; the kinds in
  `crates/mixtape-client/tests/self_update.rs`.

## 0118 · 2026-12-06 · Agents fold in what the hub finds
- **Context.** The owner asked whether an agent given `/mixtape` could act on "remove any
  duplicate MCPs, and fix references to files outside Mixtape". It couldn't: the built-in
  MCP server showed problems only as counts and sentences, had no tool for MCP servers,
  hooks, notes or subagents found outside Mixtape, and since decision 0109 wrote no hooks.
  Onboarding a machine meant the owner pressing every Bring in by hand. Asked whether
  code (MCP servers, hooks) folded in by an agent should wait for a tap, the owner chose
  that agents do everything, syncing at once like the rest.
- **Decision.**
  - `list_review_items` (`crates/mixtape-web/src/core_mcp/review.rs`) lists everything
    the hub flags, each with `fix`: `bring_in` (with an `id`), `on_machine` (what to do by
    hand on the machine named, such as taking a hand-made duplicate MCP entry out of an
    agent's own config, with Claude Code's `claude mcp remove`), `tool` (a store problem
    another write tool fixes) or `owner` (a hub link and why). It covers Home's problems
    and notices, outside skills, notes, hooks, subagents and MCP servers on the hub's
    machine, hooks whose `run.sh` calls a script outside Mixtape, duplicate MCP servers on
    the hub's machine (its files) and on others (their reports' `mcp_by_hand`), machines'
    faults and machines' proposals.
  - `bring_in` takes those ids (or `all: true`) and runs the owner's planners as
    `Actor::Agent`: `import::plan_bring_skills|notes|hooks`,
    `hook_repair::plan_bring_script` or `plan_this_machine`, `subagent_ops::plan_bring_in`,
    `mcp::outside_input` (split out of the page's Import, so both check a server the same
    way) and `proposal_review::approve_as`. One commit for the knowledge repo's files, one
    for `mcp.toml`, one per subagent and proposal. Copies of one server in several agents
    must agree, or the owner picks.
  - What stays the owner's: an agent names items only by id and the hub reads them again
    from its own scan, so nothing the agent sends is copied; an item with a key-shaped line
    or text the content scanner flags is left (`left` says why); a server whose config
    holds a key moves only through the owner's confirmed Import with its tap; a remote
    server without one stays by hand. Mixtape itself still never edits an entry it didn't
    write in a harness's config: the agent takes out duplicates by hand, on its machine.
  - The built-in `mixtape` skill gains "Fix what the hub flags": list, bring in, fix
    `on_machine` items, hand `owner` items over, list again.
- **Consequences.**
  - Trade-off, accepted by the owner: decision 0109's wall is lower. A prompt-injected
    agent that can write one machine's agent config (a hook in `~/.claude/settings.json`,
    an MCP server in `~/.claude.json`) on the hub's machine, and then call `bring_in`, gets
    that code onto every machine at the next sync. What still bounds it: only what sits on
    the hub's own machine comes in; scanner-flagged text and keys stay; every commit says
    `Mixtape-Change: mcp`; Pause sync holds it; Settings lists every update.
  - Outside items on machines other than the hub's are seen only through their reports
    and proposals; a skill or hook outside Mixtape there isn't listed until that machine
    proposes it.
  - Executable files come in with their execute bits (a hook's carried script, a skill's
    script), as the owner's Bring in does.
- Tests: `an_agent_lists_what_the_hub_flags_and_brings_in_what_it_can` and
  `an_agent_brings_in_hooks_and_the_scripts_they_run_from_outside` in
  `crates/mixtape-web/tests/core_mcp.rs`; the tool list in
  `initialize_ping_notifications_and_tools_list_follow_mcp_spec`; `node docs/build.mjs
  --check` for the reference page.

## 00XX · 2026-12-06 · The desktop app shows the hub itself and signs in through the browser
- **Context.** The desktop app (decisions 0099, 0116) was a small status window, and every
  real task meant leaving it for the browser. The owner wants the app to do everything the
  hub does. The obstacle is passkeys: WebKitGTK, the Linux webview a Tauri window uses, has
  no WebAuthn, so the hub's sign-in and its passkey taps can't run inside the app.
- **Decision.**
  - Once the machine is paired, the app's main window is the hub, loaded from its own
    address (`desktop/src/hub_window.rs`), as the iOS app's `HubWebView` already does.
    The page gets no Tauri commands: only the local "This machine" window (pairing,
    status, cookie consent) has a capability. The window stays on the hub's origin. A link
    anywhere else, or one that opens a new window, goes to the system browser after the
    same address checks as before (`browser.rs`). The tray gains "This machine".
  - The app's sign-in hands off to the browser (`crates/mixtape-web/src/app_signin.rs`).
    `POST /auth/app/start` returns a poll secret, a six-digit code and an approval link. The
    app shows the code and opens the link in the system browser. There the signed-in owner
    checks the code and approves with a fresh passkey tap, the confirm tap the hub already
    asks for before anything that changes who can act. `POST /auth/app/poll` then answers
    the app with its own session cookie. Hand-offs live in memory, last five minutes, are
    used once, and at most 16 wait at once.
  - The hub knows the app by `MixtapeDesktop/` in its user agent. There, `passkey.js` uses
    the hand-off for sign-in. For any other tap (Send update, confirm, a new passkey,
    resuming sync) it opens the same page in the browser. With background sync on, page
    saves need no tap, so most work stays in the app.
- **Consequences.**
  - The approval link alone gets nothing. Only the poll secret, which never leaves the
    app's page, receives the session. A phished approval still needs the owner's tap on a
    page that shows the code and says to approve only a code their app shows. As with any
    device-code flow, an owner who taps anyway signs in whoever started it. That person
    must already be on the tailnet as an allowed login to reach the hub at all.
  - The app's session is an ordinary one: 12 hours, tied to the approving passkey, and
    ended by removing that passkey or by Sign out everywhere.
  - This replaces 0099's "the window wraps none of the hub's pages". Passkeys still run
    only in the system browser.
- Tests: `the_desktop_app_signs_in_through_an_approving_browser` in
  `crates/mixtape-web/src/edit.rs`, the hand-off store's tests in `app_signin.rs`, and
  `desktop/src/hub_window.rs` (only the hub's own origin stays in the window).

## 0120 · 2026-12-07 · Unified gateway mode in `mcp.toml` (`gateway_mode = "unified"`)

- **Context.** Even with `/gateway/all` and `mixtaped mcp-proxy` live (`0114`), `mixtaped`
  still wired one separate entry per hub/remote server into Claude Code, OpenCode, and Pi,
  and left Codex and Antigravity without gateway access because they cannot read a token
  from a file.
- **Decision.**
  - Add an optional top-level `gateway_mode = "unified"` (default `"per-server"`) in
    `mcp.toml` (`mixtape-core::catalog::mcp::GatewayMode`, `mixtape-fs::mcp::parse_mcp`).
  - When `gateway_mode = "unified"`, `mixtaped` (`crates/mixtape-client/src/plan/mcp.rs`)
    collapses all allowed hub/remote servers into a single `mixtape-gateway` entry pointing
    to `<hub>/gateway/all` (alongside the built-in `mixtape` server) for token-file
    harnesses (Claude Code, OpenCode, Pi), and automatically wires `mixtaped mcp-proxy`
    stdio entries (`mixtape` and `mixtape-gateway`) for Codex and Antigravity whenever
    `~/.local/bin/mixtaped` is present — keeping gateway tokens strictly in 0600 files.
- **Consequences.** Backwards compatible (`"per-server"` remains the default); switching
  `mcp.toml` to `gateway_mode = "unified"` lets `mixtaped` automatically replace old
  per-server gateway entries with the single lazy `/gateway/all` gateway across every
  supported harness.

## 0121 · 2026-12-07 · Optional `requires` field on skills for machine-local CLIs

- **Context.** Adding a dedicated "CLIs" section to Mixtape would duplicate OS package
  managers and grow without bound, since agents can run any CLI on `PATH`. Skills already
  capture the agent-facing instructions for CLIs like `ardia` or `cua-driver`, and local
  MCP servers already use `requires` to skip cleanly on machines missing a binary.
- **Decision.**
  - Support optional `requires` (string or string list) in `SKILL.md` YAML frontmatter
    (`mixtape-core::catalog::skill::SkillFrontmatter` and `Skill.requires`, read in
    `mixtape-fs::catalog`).
  - In `mixtape-client` (`Desired::keep_what_runs_here`), verify each entry on the target
    machine: paths containing `/` expand `~/` or `$HOME/` and check existence; bare CLI
    names look for a runnable binary across `PATH` plus `~/.local/bin`,
    `/opt/homebrew/bin`, and `/usr/local/bin`. If any requirement is missing, skip linking
    the skill on that machine and report a non-fault `ProblemKind::SkillSkipped` line.
  - Surface `Needs` and muted per-machine `Skipped on` status on the **Skills** list and
    detail pages (`mixtape-web`) and expose `requires` in `list_skills` (`core_mcp`),
    keeping **Machines** free of non-fault notices (decisions 0089, 0117).
- **Consequences.** Skills that wrap machine-specific CLIs never clutter harnesses on
  machines lacking that binary, and Mixtape stays focused on agent config rather than
  managing OS packages.

## 0122 · 2026-12-07 · Single `mxtp` binary for client and hub

- **Context.** Shipping separate `mixtape-hub` and `mixtaped` binaries meant users had to
  learn two CLI names (`mixtaped` sounded like a Unix daemon rather than a daily CLI), pick
  between two downloads on Linux, and download a separate binary to move their hub to
  another Linux machine.
- **Decision.**
  - Add `crates/mixtape-cli` building `mxtp` as the single binary and source of truth. It
    compiles in `mixtape-client` on every supported OS and (on Linux only) `mixtape-hub`
    under `mxtp hub [serve|setup|pair-code|token|keystore]`.
  - Keep `mixtape-client` and `mixtape-hub` as separate library crates so `mixtape-client`
    stays free of hub/keystore/age dependencies (`cargo tree -i age -p mixtape-client`
    remains empty) while `mxtp` composes them.
  - No `mixtape-hub` or `mixtaped` symlinks or `argv[0]` shims: systemd units, `launchd`
    plists, `mcp-proxy` harness entries, artifact hook wrappers, `deploy/install.sh`,
    `/install`, `dist/mxtp-<os>-<arch>`, `self_update` (`~/.local/bin/mxtp`), and
    `desktop/` all invoke `mxtp` directly.
- **Consequences.** One download per platform (`mxtp-linux-x86_64`, `mxtp-linux-aarch64`,
  `mxtp-macos-aarch64`, `mxtp-macos-x86_64`), one CLI (`mxtp`), no compatibility symlinks
  or dual-name code paths, and effortless hub migration between Linux machines.

## 0123 · 2026-12-07 · Cookies: hub-controlled sinks and strict allowlist privacy

- **Context.** Two practical friction and privacy issues emerged under Decision 0110:
  1. Requiring a local `mxtp cookies enable --sink` command on every agent machine before
     it could receive cookies added setup friction even though sink injection never reads
     or modifies the user's main browser profile (it only targets Mixtape's own dedicated,
     UID-checked loopback CDP sink browser). By contrast, reading a machine's own browser
     cookies (`Source`) still touches personal sessions and must stay strictly two-key.
  2. Uploading every browser domain and cookie count in `seen` while in **Allowlist** mode
     exposed the owner's broader browsing history to hub state even when they explicitly
     chose manual allowlisting so only selected sites would ever be touched.
- **Decision.** Amend Decision 0110 with two invariants:
  - **Hub-controlled Sink, two-key Source.**
    - Reading cookies (`Source` / `Both`) continues to require **both** keys: the hub role
      AND local `[cookies] source = true` in `client.toml`.
    - Receiving cookies (`Sink` / `Both`) is controlled solely from the hub while Cookie
      Sync is enabled: `mixtape-web::cookies::store::{push, answer}` checks
      `enabled && role.sinks()` without gating on `req.consent.sink`; `mixtape-client`
      checks `/api/cookies/policy` (cached by version) on every tick/daemon loop and pulls
      or cleans up sink cookies whenever the hub role includes `Sink` (or previously
      injected cookies remain to remove). Existing `client.toml` files and
      `mxtp cookies enable|disable --sink` remain supported for compatibility and CDP port
      configuration.
  - **Strict Allowlist Privacy.**
    - Add pure rules `Policy::may_keep_any` and `Policy::may_observe` in
      `crates/mixtape-core/src/cookies.rs` (mirrored in `ios/MixtapeShared/CookieFilter.swift`).
    - In **Allowlist** mode (the default), a source client (`crates/mixtape-client/src/cookies/`)
      never uploads non-allowlisted domain names or cookie counts in `seen` or any other
      payload field. Non-allowlisted rows are skipped before decryption in
      `chromium::read_matching` and `firefox::read_matching`, and when the allowlist has no
      `Keep` rules (`!policy.may_keep_any()`), `prepare()` returns immediately without
      opening or decrypting any browser database.
    - Defense-in-depth on the hub (`crates/mixtape-web/src/cookies/store.rs`, `mod.rs`):
      in Allowlist mode, non-allowlisted domains in `seen` are dropped on `push` and never
      persisted, and any pre-existing non-allowlisted `seen` entries are pruned on
      `CookieHub::open`, sync, revoke, remove, revoke-all, and switching back to Allowlist.
    - **Blocklist** mode (explicitly opted into with a passkey tap) continues to work as
      designed.
- **Consequences.** Agent machines start receiving allowlisted cookies as soon as the owner
  assigns them the `Sink` role on the hub and launches a synced Chromium browser, without
  relaxing Source two-key consent; in Allowlist mode, zero non-allowlisted domains or counts
  ever leave a source device or linger in hub state. Verified by unit and integration tests
  in `mixtape-core`, `mixtape-client`, and `crates/mixtape-web/tests/cookies.rs`, and the
  `expose_sites` invariant in `crates/mixtape-gateway/tests/expose_sites.rs`.

## 00XX · 2026-12-08 · Opt-in Subagents, distinct spectral nav stripes, and scalable Activity & Memory views

- **Context.** Real-scale hub usage surfaced three UX issues:
  1. Showing **Subagents** unconditionally beside Skills gave three nav items the same red
     lamp (`#FF4436`), crowded the sidebar for owners who don't use custom subagents, and
     left a 7-tile orphan row on Home when Cookies was enabled.
  2. `/mcp/activity` reused `.mcp-grid` (40px centered matrix columns), crushing timestamps
     into multi-line stacks, rendering `Denied` and `Error` in the same teal pill as
     `Allowed`, and dumping 200 rows unpaginated.
  3. `/memory` dumped 150+ unpaginated rows in `In Mixtape`, burying `From your machines`
     proposals and `Outside Mixtape` notes thousands of pixels below the fold.
- **Decision.**
  - **Opt-in Subagents (`Settings::subagents`, default `false`).** Persisted in
    `<state>/settings.json` alongside `cookies`, toggled via `POST /settings/subagents`
    from **Settings → Subagents** (or `/api/admin/settings`). Off by default: hidden from
    the rail, mobile nav, and Home count tiles; visiting `/subagents` directly renders
    `subagents_off.html` with a one-click Turn on button. When enabled, Subagents sits
    immediately below **MCP** in the rail (`Skills`, `Instructions`, `Memory`, `Hooks`,
    `MCP`, `Subagents`, `Cookies`, divider, `Machines`, `Artifacts`) and right after MCP on
    Home. Direct detail/edit/API routes stay compatible so existing links and agent review
    tools never break.
  - **Distinct spectral nav stripes.** Keep the 3px top cassette trim and emblem strictly
    on the five brand cassette colours (`--brand-1..5`: `#FF4436`, `#FF8A1F`, `#FFB800`,
    `#3DBE7A`, `#3EC6E0`). Give every primary nav section its own unique stripe colour in
    spectral order: Skills `#FF4436`, Instructions `#FF8A1F`, Memory `#FFB800`, Hooks
    `#3DBE7A`, MCP `#3EC6E0`, Subagents `#7C6CF0` (indigo), and Cookies `#D85AA8`
    (magenta) — zero duplicate red lamps.
  - **Full-width `/mcp/activity` table, semantic verdict badges, and pagination.** Replace
    `.mcp-grid` on `/mcp/activity` with a dedicated full-width `.activity-table` (single-line
    `white-space: nowrap` timestamps on desktop, clean stacked cards with zero horizontal
    overflow at `<= 720px`), distinct semantic badges (`badge-ok` for Allowed/Approved,
    `badge-problem` in `--problem` red for Denied/Declined/Error, `badge-warn` in amber for
    Needs approval), and 25-row progressive pagination (`.rows-more`, bypassed while filters
    are active so search surfaces every matching entry across the full log).
  - **Paginated `/memory` and inbox-first proposals.** Render `From your machines` above
    `In Mixtape` whenever pending proposals exist (`> 0`), progressively paginate
    `In Mixtape` (first 15 rows, revealing 30 per click via `.rows-more`; live filtering
    searches all rows and shows every match) and paginate `Outside Mixtape` groups past 15
    rows.
- **Consequences.** Home stays a balanced 5-tile (or 3×2 with Cookies) grid by default;
  every nav lamp is visually distinct; gateway denials/errors stand out immediately in red;
  and pending machine proposals on `/memory` appear above the fold even with hundreds of
  notes.

## 00XX · 2026-12-08 · Standalone passkey-only hub mode and TCP listener

- **Context.** `mxtp` clients (`mixtape-client`, `desktop`, `ios`) already communicate with
  any `hub_url` over plain HTTPS and bearer tokens with zero Tailscale coupling. Only
  `mixtape-hub` and `mixtape-web`'s `Access` gate required a Tailscale tailnet (`UnixListener`
  + `SO_PEERCRED` + `Tailscale-User-Login` + non-empty `allowed_logins`). Running the hub on
  localhost, a LAN, behind Caddy/nginx, behind Cloudflare Tunnel, or behind a consumer relay
  requires a standalone mode that fails closed without Tailscale.
- **Decision.**
  - **Config (`crates/mixtape-hub/src/lib.rs`).** Add `auth = "tailscale" | "passkey"`
    (optional; defaults to `"tailscale"` for 100% backwards compatibility) and `bind` (TCP
    `IP:port`, usable alongside or instead of `socket` in passkey mode). When `auth = "passkey"`:
    - `allowed_logins` and `serve_uid` must be omitted/empty (refused at startup so operators
      never assume Tailscale headers are checked when they are ignored).
    - `public_url` is required and must be `https://...` (or `http://localhost:<port>` for
      local dev/testing; IP addresses are rejected with a clear hint because WebAuthn RP IDs
      require a domain name).
    - If neither `bind` nor `socket` is set, the hub defaults to loopback `127.0.0.1:7443`
      (never silently binding `0.0.0.0`) and warns clearly if a non-loopback `bind` is chosen.
    - When starting with 0 registered passkeys, `mxtp hub` automatically mints a single-use
      15-minute setup token via `mixtape_signer::setup::issue` and prints the clickable
      `<public_url>/setup/<token>` link. `mxtp hub setup` mints fresh links anytime.
  - **Fail-closed `Access::PasskeyOnly` (`crates/mixtape-web/src/lib.rs`, `edit.rs`).**
    - Completely ignores `Tailscale-User-Login` and `X-Forwarded-User` headers and `Peer` UIDs.
    - Fails closed on both reads and writes: unauthenticated browser `GET`/`HEAD` requests to
      hub pages redirect (`303 See Other`) to `/signin?next=<safe_path>` with zero catalog
      content; unauthenticated mutations return `401 Unauthorized`.
    - Only static assets (`/static/*`, `/sw.js`, `/favicon.ico`, `/manifest.webmanifest`),
      sign-in/setup/auth ceremonies (`/signin`, `/setup/*`, `/auth/*`), self-authenticated
      bearer/pairing routes (`/api/*`, `/gateway/*`), machine install endpoints (`/install`,
      `/install/*`), and HMAC-granted sandboxed artifact preview subresources (`/a/~*`) pass
      through the session gate; every API and gateway endpoint enforces its own constant-time
      hashed bearer token or rate-limited pairing code.
    - Anonymous first-run browser registration (`Authority::FirstRun`) is unconditionally
      disabled in `PasskeyOnly` mode so an exposed hub cannot be hijacked before the owner
      opens their one-time setup link.
    - Unauthenticated `/signin` and `/setup/{token}` pages in `PasskeyOnly` mode never read
      the store or leak hub name, nav flags, projects, machines, or problem counts, and omit
      Tailscale-specific copy.
- **Consequences.** Existing Tailscale hubs continue working unchanged with zero config
  migration. Non-Tailscale deployments can run `mxtp hub` behind any HTTPS reverse proxy,
  tunnel, or locally on loopback using WebAuthn passkeys and bearer tokens alone. Verified by
  unit and integration tests in `crates/mixtape-web/src/passkey_only_tests.rs` and
  `crates/mixtape-hub/src/lib.rs`.

## 00XX · 2026-12-08 · Zero-config hub init, stable-subdomain outbound tunnels, and mxtp relay

- **Context.** Step 1 made standalone `auth = "passkey"` mode work over TCP without Tailscale,
  but non-technical users still had to hand-write `hub.toml`, initialize a git knowledge repo
  manually, and configure port forwarding or a reverse proxy to reach their hub remotely.
  At the same time, WebAuthn passkeys are cryptographically bound to the hostname (`rp_id`)
  of `public_url`: ephemeral random-hostname quick tunnels (such as `*.trycloudflare.com`)
  change hostname on restart and permanently break registered passkeys.
- **Decision.**
  - **Zero-TOML hub setup (`mxtp hub init`, `crates/mixtape-hub/src/init.rs`).** Adds a
    single non-interactive command (`mxtp hub init --public-url <url>` or `--local`, with
    sensible defaults `--bind 127.0.0.1:7443`, `--knowledge ~/Knowledge`,
    `--config ~/.config/mixtape/hub.toml`, plus optional Cloudflare or Relay tunnel flags).
    If `--knowledge` does not exist yet, initializes a starter git repository on branch `main`
    (`AGENTS.md`, `skills/`, `memory/`, `hooks/`, `agents/` and an initial commit) via
    `mixtape_git::Repo::init_starter`. Validates the generated `hub.toml` through the exact
    same `validate_config` logic as `mxtp hub`, refuses to overwrite an existing config
    without `--force`, writes it atomically (`0600`), and prints the next step (`mxtp hub`,
    which automatically mints a one-time 15-minute passkey setup link).
  - **Stable-hostname WebAuthn invariant (`crates/mixtape-hub/src/lib.rs`, `tunnel_ws.rs`).**
    Rejects known ephemeral quick-tunnel hostnames (`*.trycloudflare.com`, `*.ngrok-free.app`,
    `*.ngrok-free.dev`, `*.ngrok.io`, `*.loca.lt`, `*.serveo.net`) in `validate_public_url`
    so users cannot accidentally bind passkeys to an ephemeral domain.
  - **Pluggable outbound `[tunnel]` adapters (`crates/mixtape-hub/src/tunnel.rs`).** Usable
    only with `auth = "passkey"` and a TCP `bind` listener. Plaintext tokens are refused in
    `hub.toml` (`deny_unknown_fields`); `token_file` permissions are strictly enforced as
    owner-only (`0600`, refusing group/world-readable files on Unix):
    - `provider = "cloudflare"`: supervises `cloudflared tunnel --no-autoupdate run`, passing
      the token exclusively via `TUNNEL_TOKEN` environment variable (never CLI argv), with
      exponential restart backoff and clean shutdown on hub exit.
    - `provider = "relay"`: maintains an authenticated outbound RFC 6455 WebSocket tunnel
      (using crates already in `Cargo.lock`: `tokio-rustls`, `rustls-platform-verifier`,
      `sha1`, `base64`, `reqwest`) to a Mixtape relay server and multiplexes forwarded
      HTTP/SSE requests (including `/api/events`) to the hub's local loopback listener with
      bounded concurrency, body size limits, and automatic reconnect backoff.
  - **Self-hostable reverse-tunnel relay (`mxtp relay`, `crates/mixtape-hub/src/relay.rs`).**
    Runs via `mxtp relay --bind 127.0.0.1:8443 --domain hub.example.com --tokens-file tokens.toml`
    behind TLS termination (Caddy, nginx, or Cloudflare). Authenticates hubs by constant-time
    SHA-256 token digest (`subtle::ConstantTimeEq`) bound 1:1 to a single allowed `<subdomain>`
    slug so one hub can never hijack another's subdomain (`401` on invalid token, `403` on
    wrong subdomain). Routes `Host: <subdomain>.<domain>` requests over the active outbound
    tunnel, enforces body and stream limits, and returns `503` cleanly when a hub is offline.
    The relay is zero-trust with respect to updates and secrets: it never inspects or modifies
    passkey sessions, cannot forge owner-signed or delegated updates verified by `mixtape-verify`,
    and never sees MCP keystore secrets.
- **Consequences.** Setting up a non-Tailscale hub takes one command (`mxtp hub init`) with
  zero hand-edited TOML and zero port forwarding, passkeys stay valid across restarts on
  stable hostnames, zero new third-party dependencies enter `Cargo.lock`, and `mxtp relay`
  provides both a self-hostable relay and the building block for a hosted consumer relay.
  Verified by unit and end-to-end integration tests in `crates/mixtape-hub/tests/init_and_relay.rs`
  and `crates/mixtape-cli/tests/hub_init_cli.rs`.

## 00XX · 2026-12-08 · Primary domain moves to mxtp.dev and docs.mxtp.dev

- **Context.** Mixtape moved to a single `mxtp` binary and shorter primary brand domain
  (`mxtp.dev` and `docs.mxtp.dev`), superseding `mixtapeai.dev` (decision 0065) and
  `docs.mixtapeai.dev` (decision 0112) while keeping old links working permanently.
- **Decision.**
  - Serve the public landing site at `https://mxtp.dev/` (`site/wrangler.jsonc`, `site/worker.js`)
    and the documentation site at `https://docs.mxtp.dev/` (`docs/wrangler.jsonc`,
    `docs/worker.js`, `docs/build.mjs`).
  - Configure both Cloudflare Workers with `assets.run_worker_first: true` so incoming requests
    to legacy `mixtapeai.dev` / `www.mixtapeai.dev` and `docs.mixtapeai.dev` custom domains
    execute the Worker first and return `301 Moved Permanently` redirects (preserving path and
    query string) to `mxtp.dev` and `docs.mxtp.dev` respectively before falling through to
    `ASSETS.fetch(request)`.
  - Update canonical URLs, `llms.txt` / `llms-full.txt`, `sitemap.xml`, `robots.txt`, README,
    living docs, and the built-in `mixtape` skill to point at `mxtp.dev` and `docs.mxtp.dev`,
    leaving historical decisions 0065 and 0112 intact.
- **Consequences.** All new canonical links and agent documentation endpoints use `mxtp.dev` /
  `docs.mxtp.dev`, while existing bookmarks, scripts, and older built-in skills pointing at
  `mixtapeai.dev` or `docs.mixtapeai.dev` transparently 301-redirect without breaking.

## 00XX · 2026-12-08 · Hybrid post-quantum cryptography (ML-KEM-768 + X25519 keystore and Ed25519 + ML-DSA-87 delegated signing)

- **Context.** Mixtape protects three long-lived security surfaces: TLS transport between
  clients and the hub, encrypted MCP secrets and synced cookies stored at rest on the hub,
  and cryptographically signed updates that `mixtaped` applies on every paired machine.
  "Harvest now, decrypt later" adversaries threaten classical key exchange and at-rest
  encryption first, and a cryptographically relevant quantum computer would later threaten
  classical signatures. Upgrading all three surfaces to hybrid classical + NIST post-quantum
  algorithms must preserve Mixtape's invariants: `mixtape-core` stays pure, `mixtape-client`
  stays free of `age` / `ml-kem`, `#![forbid(unsafe_code)]` and `cargo deny check` stay
  clean, and existing hubs and paired machines upgrade seamlessly without re-pairing or
  losing access to legacy files.
- **Decision.**
  - **Transport TLS (`X25519MLKEM768`).** Keep `rustls` backed by `aws-lc-rs` (never swapping
    for `ring`), which negotiates hybrid `X25519MLKEM768` post-quantum key exchange by
    default for hub-to-client, outbound tunnel, and gateway HTTPS connections.
  - **At-rest keystore & cookie vault (`ML-KEM-768 + X25519`, PR #20).** Upgrade
    `mixtape-keystore` to `age 0.13.0` (`age::pq`, `mlkem768x25519`). New hubs mint a hybrid
    `ML-KEM-768 + X25519` identity (`AGE-SECRET-KEY-PQ-1...`); existing classical X25519
    identities remain transparently readable and upgrade via a 3-phase crash-safe re-key
    guarded by a file lock, keeping `age` and `ml-kem` out of `mixtape-client` (`store`
    feature only).
  - **Delegated update signing (`Ed25519 + ML-DSA-87`).** Add `KeyAlg::Ed25519MlDsa87`
    (`"ed25519+ml-dsa-87"`) and optional `Delegation::delegate_alg` in
    `mixtape-core::release`, using the pure-Rust FIPS 204 `ml-dsa 0.1.2` crate
    (`default-features = false, features = ["alloc", "zeroize"]`) in `mixtape-verify` and
    `mixtape-web`:
    - Public keys concatenate `32-byte Ed25519 || 2592-byte ML-DSA-87` (`2624` bytes);
      signatures concatenate `64-byte Ed25519 || 4627-byte ML-DSA-87` (`4691` bytes) signed
      deterministically with explicit FIPS 204 domain context
      `ML_DSA_RELEASE_CONTEXT` (`b"mixtape-release-v1"`).
    - `mixtape-verify` fails closed: both the Ed25519 signature and the ML-DSA-87 signature
      must verify, algorithm mismatches and unknown/non-delegate algorithms (`es256`, etc.)
      are rejected, and `delegate_alg` sits inside the owner-signed `Delegation` bytes so a
      compromised hub cannot downgrade a hybrid delegation.
    - `DelegationStore` (`crates/mixtape-web/src/delegation.rs`) mints fresh OS-CSPRNG
      32-byte seeds for both Ed25519 and ML-DSA-87 (wrapped in `Zeroizing`, persisted mode
      `0600`, never logged or exposed in HTTP/Debug), exposes `post_quantum: bool` on
      `DelegationStatus`, and continues loading and signing legacy classical Ed25519
      `delegation.json` files without forcing an immediate re-tap.
    - Direct owner passkey taps remain WebAuthn ES256 / Ed25519 until FIDO2/WebAuthn
      standardizes post-quantum authenticators.
- **Consequences.** Transport, at-rest secrets/cookies, and background-synced updates are
  all protected by hybrid classical + post-quantum cryptography with zero `unsafe` code,
  zero new `deny.toml` exceptions, and 100% backward compatibility for legacy X25519
  keystores and legacy Ed25519 delegations. `mixtape-client` gains pure-Rust ML-DSA-87
  verification via `mixtape-verify` while remaining completely free of `age` and `ml-kem`.

## 00XX · 2026-12-08 · Zero-fork T3 Code MCP, themes, and keybindings sync

- **Context.** T3 Code is an agent host (`HarnessKind::T3`) that launches underlying agents
  and also maintains its own user-level configuration under `~/.t3/userdata/`: `settings.json`
  (holding `mcpServers` alongside machine-local `providerInstances`, `favorites`,
  `defaultTheme`, etc.), `themes/*.json`, and `keybindings.json`. Keeping Mixtape zero-fork
  means never patching T3 Code and never syncing sensitive or machine-local T3 state
  (`providerInstances`, auth/tokens, `state.sqlite`, `attachments/`, `providers/`,
  `worktrees/`, `deviceHosts`), while still letting paired machines with T3 Code receive
  consistent MCP servers, Tactile Studio `Mixtape Light` / `Mixtape Dark` themes, and
  optional shared themes and keybindings.
- **Decision.**
  - **T3 Code `mcpServers` without foreign keys.** Add `crates/mixtape-harness/src/mcp/t3.rs`
    rendering `mcpServers.<name>` in T3 Code's `{ enabled: true, transport: { type: "stdio",
    command, args, env: [{ name, value, sensitive: false }] } }` schema into
    `~/.t3/userdata/settings.json` while
    preserving every unrelated top-level key untouched. Because T3 Code validates and rewrites
    `settings.json` against its own schema, Mixtape writes zero foreign top-level keys (no
    `"mixtape:mcpServers"`), and instead tracks managed entry fingerprints in
    `~/.local/state/mixtape-client/t3-mcp.json` using the same `Known` mechanism as Codex.
    Already-configured entries semantically identical to Mixtape's desired entry (such as
    `mxtp mcp-proxy mixtape` / `mxtp mcp-proxy all`) are adopted without false conflicts;
    divergent entries are left alone and reported as `hand_made`. `HarnessKind::T3` stays
    `is_host() == true` for skill/instruction/hook placement, joins `MCP_AGENTS` on the hub
    MCP page, and joins `OUTSIDE_FILES` so hand-made T3 stdio servers are discovered cleanly.
  - **Built-in `Mixtape Light` & `Mixtape Dark` themes.** Embed static T3 Code theme assets
    in `crates/mixtape-client/assets/t3-themes/` derived from Mixtape's Tactile Studio
    palette (`crates/mixtape-web/static/mixtape.css`) with verified WCAG AA contrast on every
    foreground/background pair. On machines where `~/.t3` exists, `mixtape-client::builtin_t3`
    materializes them read-only (`0444`) in `~/.local/share/mixtape/builtin-t3-themes/` and
    links them into `~/.t3/userdata/themes/` unless overridden by `<knowledge>/t3/themes/`.
  - **Optional store-backed `t3/themes/<slug>.json` & `t3/keybindings.json`.** Validate both
    with pure helpers in `crates/mixtape-harness/src/t3.rs` (rejecting symlinks, invalid
    slugs, unpinned files, and malformed JSON as clear problems). When `t3/keybindings.json`
    is absent from Knowledge, local `~/.t3/userdata/keybindings.json` is never touched; when
    present, divergent local files are never clobbered. Machines without `~/.t3` receive zero
    `.t3` files or folders.
- **Consequences.** Paired machines with T3 Code get first-class MCP server sync (including
  unified `mxtp mcp-proxy` gateway access), built-in Mixtape Light/Dark themes, and optional
  shared themes/keybindings without patching T3 Code, without foreign keys in `settings.json`,
  and without ever touching machine-local T3 state.


## 00XX · 2026-12-08 · Zero-fork T3 Code Mixtape overlay (`mxtp t3-overlay`)

- **Context.** Users working in T3 Code want an in-app Mixtape status indicator and quick
  drawer for browsing and editing Skills, Instructions, and Memory (plus read-only views of
  Hooks and MCP servers) without maintaining a fork of T3 Code or patching Electron bundles.
  T3 Code Desktop provides a signed custom-frontend URL mechanism (**View → Use Custom
  Frontend…**) that authenticates a local frontend server with an ML-DSA-44 keypair over
  `GET /@t3code/desktop-frontend` and per-response `x-t3code-frontend-proof` signatures.
- **Decision.**
  - **Signed loopback reverse proxy (`crates/mixtape-client/src/t3_overlay/`).** Add
    `mxtp t3-overlay [--port 47391]` (and optional `[t3] overlay = true` auto-start in
    `mxtp daemon`). The server binds strictly to `127.0.0.1`, persists a 32-byte FIPS 204
    ML-DSA-44 seed (`Zeroizing`, mode `0600`) at
    `~/.local/state/mixtape-client/t3-overlay-key.bin` using workspace `ml-dsa` (zero new
    crates; `mixtape-client` remains free of `age` and `ml-kem`), exports exact RFC 9881
    SPKI DER (`id-ml-dsa-44`, OID `2.16.840.1.101.3.4.3.17`) and T3's 24-hex fingerprint,
    serves the 15-second SSE heartbeat at `/@t3code/desktop-frontend`, dynamically resolves
    stock T3 UI's loopback `origin` from `~/.t3/userdata/server-runtime.json` (reloading on
    mtime change or connect error, never logging other fields), injects one module tag
    (`<script type="module" src="/__mixtape__/overlay.js"></script>`) into `index.html`,
    and signs every proxied response with pure ML-DSA-44.
  - **Strict loopback JSON API (`/__mixtape__/api/*`).** Every request must carry a
    validated loopback `Host` (`127.0.0.1:<port>` or `localhost:<port>`), an allowlisted
    `Origin` (`t3code://app` or `http://127.0.0.1:<port>`, echoed verbatim in
    `Access-Control-Allow-Origin`, never `*`), and an ephemeral per-process 32-byte CSPRNG
    `Authorization: Bearer` token embedded only in memory inside `/__mixtape__/overlay.js`
    and verified in constant time. Reads and writes bridge to the hub's existing
    `/gateway/mixtape` MCP endpoint using the machine's `0600` gateway token — keeping the
    hub's CSP untouched, preserving content-scanner and secret refusals, git commits, and
    background sync, and keeping Hooks and MCP secrets passkey-only on the hub.
  - **Isolated Shadow-DOM UI (`crates/mixtape-client/assets/t3-overlay/overlay.js`).**
    Mounts inside a closed Shadow DOM on `document.body` (surviving React re-renders with
    zero CSS leakage), rendering a draggable Tactile Studio `[5-stripes] ● Synced` capsule
    pill and a 420–560 px slide-over drawer with spectral-stripe tabs, safe DOM-built
    Markdown preview, editing (`Cmd/Ctrl+S`), inline Skill deletion confirmation, and
    one-click Hub deep-links for Hooks and MCP.
- **Consequences.** T3 Code users gain an integrated, theme-adaptive Mixtape pill and
  drawer with zero T3 forks, zero new hub attack surface, and persistent post-quantum
  identity verified natively by T3 Desktop.


## 00XX · 2026-12-08 · Built-in Memory Dreaming (skill, policy, and background runner)

- **Context.** Shared agent memory accumulates stale notes, duplicates, relative dates,
  and subtle contradictions across machines and harnesses over time. Users want automated,
  low-friction memory consolidation ("dreaming") without maintaining bespoke cron jobs,
  without letting arbitrary shell commands enter git, and without hardcoding any personal
  hostnames or private-repo workflows into Mixtape.
- **Decision.**
  - **Signed policy & hub UI (`mixtape/dream.toml`).** Store Memory Dreaming policy in
    `mixtape/dream.toml` (`crates/mixtape-core/src/dream.rs`, `crates/mixtape-web/src/dream.rs`),
    enabled or edited on the hub's `/memory` page with passkey session verification (1-click
    disable). Policy chooses a cadence (`both` weekly-or-N-sessions default, `daily`,
    `weekly`, `sessions`, `manual`), Light vs. periodic Deep audit interval (default 30
    days), one assigned paired machine, and one allowlisted `DreamAgent` (`claude-code`,
    `codex`, `opencode`, `antigravity`, `gemini`, `pi`). Recent run reports live outside git in
    `<state_dir>/dream-runs.json` (`0600`, capped at 10, secret-masked).
  - **Generalized built-in `dream` skill (`crates/mixtape-client/src/builtin_dream.rs`).**
    While `mixtape/dream.toml` has `enabled = true`, `mxtp` materializes a generalized
    read-only `dream` skill (`crates/mixtape-client/assets/dream-skill/SKILL.md`, mode
    `0444`, zero content-scanner flags) covering Light/Deep modes, hub-first writes,
    owner/agent provenance gating, the 3-tier `memory/` layout, no-secrets/no-drift rules,
    and proposal-first instruction/skill upgrades. When disabled, `mxtp` removes the
    built-in copy cleanly; if the owner has their own `skills/dream` in Knowledge, the
    owner's skill always wins.
  - **Cross-harness session counter, strict allowlisted headless runner, and detached
    scheduler (`crates/mixtape-client/src/dream.rs`).** Count recent sessions via pure
    `symlink_metadata` mtime checks across Claude Code, Codex, Pi, Antigravity CLI, and
    Antigravity/T3 transcript locations (never reading contents, never following symlinks,
    depth `<= 5`, entries `<= 2_500` per root / `<= 12_500` total). Map each `DreamAgent` directly to a fixed binary and argument
    vector (`Command::new(bin).args(...)`, never `/bin/sh -c`), enforce non-overlapping
    execution with `dream.lock` (`0600`, symlink-refused) and 60-minute failure backoff
    with `dream-last-attempt` (`0600`, atomic), bound capture (`<= 64 KiB` per stream) and
    timeout (15 minutes default), mask secrets and truncate summaries (`<= 4000` bytes
    UTF-8 safe), and POST `DreamRunReport` to `/api/dream/report`. Provide `mxtp dream
    status`, `mxtp dream run [--light|--deep] [--agent <slug>] [--dry-run]`, and internal
    `mxtp dream maybe`, spawned detached after successful real sync passes when enabled on
    the matching machine.
- **Consequences.** Every Mixtape user gets one-toggle, cross-harness memory consolidation
  out of the box with zero arbitrary command execution, zero impact on idle or normal sync
  passes, full owner override for custom `dream` skills, and auditable run history on the
  hub.


## 00XX · 2026-12-09 · Native in-app passkeys in Mixtape Desktop

- **Context.** Mixtape Desktop renders the hub inside a system webview (`WebKitGTK` on Linux,
  `WKWebView` on macOS, `WebView2` on Windows), which previously forced every sign-in,
  sensitive-action confirmation, and update signature out to the system browser because
  `WebKitGTK` lacks WebAuthn and embedded webviews cannot share browser passkey extensions.
  With Mixtape Desktop now exposing a top-frame, exact-origin-guarded native WebAuthn bridge
  (`window.__MIXTAPE_NATIVE_PASSKEY__` plus patched `navigator.credentials.create`/`.get` and
  `window.PublicKeyCredential`) over scoped Tauri v2 IPC — backed by macOS Secure Enclave
  Touch ID, zero-root Argon2id + AES-256-GCM unlock PIN on Linux/Windows, or an optional
  Linux Polkit `pam_fprintd` helper — the hub's `passkey.js` needs to allow native taps
  in-app while preserving seamless fallback to browser/1Password passkeys whenever no local
  Desktop passkey is enrolled yet.
- **Decision.**
  - **Capability-gated in-app WebAuthn (`crates/mixtape-web/static/passkey.js`).** Gate
    `canTap()` on `!!window.PublicKeyCredential && (!inApp || hasNativePasskey())`, where
    `hasNativePasskey()` checks `window.__MIXTAPE_NATIVE_PASSKEY__.available`. Older Mixtape
    Desktop builds without the bridge keep the exact browser hand-off behavior unchanged, and
    no CSP changes are required because Desktop uses scoped Tauri IPC rather than loopback
    HTTP.
  - **Seamless fallback only on `err.mixtapeNoLocalPasskey === true`.** When native
    `navigator.credentials.get` rejects immediately without prompting because no local
    Desktop passkey matches (`err.mixtapeNoLocalPasskey === true`), sign-in (`signIn`) and
    sensitive-action confirmations (`form[data-confirm]` and `enrol`'s `data-confirm` gate)
    fall back transparently to the existing browser hand-off (`handOff` / `confirmHandOff`),
    letting an existing owner authorize enrolling Mixtape Desktop on first try. Direct
    signing flows (`send` and background-sync `unlockSync`) surface a clear inline message
    linking to **Add this app as a passkey** (`#passkeys` / `/settings#passkeys`) or
    **open in your browser**. Genuine user cancellations (`NotAllowedError` / `AbortError`
    without `mixtapeNoLocalPasskey`) never trigger browser fallback and always show the
    standard cancelled message.
  - **Calm Settings → Passkeys enrolment prompt (Desktop-only).** Inside Mixtape Desktop
    with native passkeys, `passkey.js` asynchronously queries
    `window.__MIXTAPE_NATIVE_PASSKEY__.status()` on `#passkeys` and renders either a quiet
    inline row offering **Add this app as a passkey** (prefilling `Mixtape Desktop` and
    starting enrolment) or a quiet readiness line naming the active backend (`Touch ID`,
    `Touch ID via Polkit`, or `encrypted unlock PIN`). Regular browser visitors see zero
    added DOM or visual clutter.
- **Consequences.** Mixtape Desktop owners can sign in, confirm sensitive actions, resume
  background sync, and sign updates natively inside the app without losing compatibility
  with browser passkey managers (such as 1Password) or older Desktop builds, and without
  weakening the hub's CSP or passkey security boundaries.



## 00XX · 2026-12-09 · Complete migration from `mixtaped` to `mxtp` and `dev.mixtapeai.*` to `dev.mxtp.*`

- **Context.** Decision 0122 unified client and hub commands into the single `mxtp` binary,
  and the canonical domain moved to `mxtp.dev` / `docs.mxtp.dev`, but systemd user units
  (`mixtaped.{service,timer}`, `mixtaped-wake.service`, `mixtaped-daemon.service`), macOS
  launchd plists (`dev.mixtapeai.mixtaped*`), the legacy `[[bin]] name = "mixtaped"` target
  in `crates/mixtape-client`, desktop/iOS reverse-DNS identifiers (`dev.mixtapeai.*`),
  client `User-Agent`, hub templates, user/agent docs, and E2E harnesses still carried
  `mixtaped` and `dev.mixtapeai.*`. Live paired Linux and macOS machines already run those
  legacy units, so migrating without clean teardown and fallback would leave duplicate
  timers/daemons or break wake triggers on self-updated machines.
- **Decision.**
  - **Drop the legacy `mixtaped` binary target.** Remove `[[bin]] name = "mixtaped"` and
    `crates/mixtape-client/src/main.rs`; `crates/mixtape-cli` (`mxtp`) is the sole binary
    for client, hub, and relay commands. Move binary-invoking client integration tests to
    `crates/mixtape-cli/tests/client_cli.rs` (`CARGO_BIN_EXE_mxtp`).
  - **Rename client service units and reverse-DNS identifiers.** Rename `deploy/mixtaped*`
    to `deploy/mxtp.service`, `deploy/mxtp.timer`, `deploy/mxtp-wake.service`,
    `deploy/mxtp-daemon.service`, `deploy/mxtp.plist` (`dev.mxtp.mxtp`),
    `deploy/mxtp-wake.plist` (`dev.mxtp.mxtp-wake`), and `deploy/mxtp-daemon.plist`
    (`dev.mxtp.mxtp-daemon`), logging to `~/Library/Logs/mxtp.log`. Rename Desktop Tauri
    identifier to `dev.mxtp.desktop` and iOS QR scanner queue to
    `dev.mxtp.app.qr-scanner`. Keep `deploy/mixtape-hub.service` unchanged so live hub
    restarts stay seamless.
  - **Upgrade-safe migration for live paired machines.**
    - `crates/mixtape-web/src/install.rs` stops, disables, and removes legacy
      `mixtaped.{service,timer}`, `mixtaped-wake.service`, `mixtaped-daemon.service`, and
      macOS `dev.mixtapeai.mixtaped*` agents and plists when installing `mxtp.*` /
      `dev.mxtp.mxtp*` (and restores the legacy timer/plist if interrupted mid-install).
    - `deploy/install.sh` removes stale `$state/dist/mixtaped-*` builds when placing
      `mxtp-*` builds.
    - `crates/mixtape-client/src/wake.rs` triggers `mxtp.service` / `dev.mxtp.mxtp` first
      and falls back to legacy `mixtaped.service` / `dev.mixtapeai.mixtaped` so machines
      that self-update before re-running `/install` keep instant wake.
    - `crates/mixtape-web/src/clients.rs` accepts both `User-Agent: mxtp/<ver>` and legacy
      `mixtaped/<ver>`; `desktop/src/services.rs` checks `mxtp.*` / `dev.mxtp.mxtp*` with
      read-only fallback to legacy units; Desktop and iOS pairing parsers accept both
      `mxtp pair` and legacy `mixtaped pair`.
  - **Update UI, docs, E2E, CI, and verification docs.** Switch hub templates, CLI help,
    error strings, `docs/content/`, `documents/`, `.github/workflows/ci.yml`, `e2e/`, and
    `.agents/skills/verify/` to `mxtp`, updating the four affected E2E text baselines.
- **Consequences.** `mxtp` and `dev.mxtp.*` are now consistent end-to-end across binaries,
  services, UI, docs, and tests, while existing paired Linux and macOS machines upgrade
  cleanly without duplicate timers, broken wake triggers, or hub downtime.

## 00XX · 2026-12-10 · Retire legacy pre-0108 RoutineOnly delegation verifier
- **Context.** Since decision 0108, background sync always mints a full-scope delegation
  (`DelegationScope::Full`), with explicit passkey verification preserved for sensitive
  boundaries (trusted `owner_keys`, `mxtp` `client_builds`, Pause/Resume revocation
  epochs, and owner Send updates). Keeping the pre-0108 `DelegationScope::RoutineOnly`
  tree-diff allow-list, turn-on judge, commit-provenance check, Settings upgrade banner,
  and dedicated test suite carried over 3,100 net lines of dead legacy verifier code across
  six crates.
- **Decision.**
  - **Retire `DelegationScope::RoutineOnly`.** Keep `DelegationScope::Full` (`"full"`) on
    the wire so all post-0108 delegations and signed releases remain byte-for-byte
    compatible. Remove `VerifyError::DelegationScopeExceeded` and
    `ReleaseRefused::DelegatedFirstRelease`; reject any legacy `"scope":"routine-only"`
    (or `"routine_only"`) payload cleanly in `mixtape-verify` with
    `VerifyError::DelegationInvalid("retired routine-only scope; resume background sync with your passkey")`.
  - **Remove the routine-only diff verifier and hub/client branches.** Delete
    `crates/mixtape-fs/src/review/turn_on.rs`, `mixtape_fs::review::routine_diff_reasons`
    and its private allow-list helpers (keeping the owner pre-send `review` module and
    `review::mcp` intact), `mixtape_git::Repo::commit_change_trailers` (and `--boundary`
    tracking in `range_log`), `mixtape_core::release::Source::same_identity`, the
    tree-diff checks in `mixtape-client::scope` and `sources`, and the hub's
    `auto_release_reasons`, `check_commit_provenance`, `has_owner_release`,
    `Reach::NeedsTap`, and `SyncView::routine_only` / Settings upgrade row.
  - **Upgrade-safe fallback.** On hub startup, `DelegationStore::open` discards any
    pre-0108 routine-only `delegation.json` cleanly so the next sign-in or Resume tap
    mints a fresh full-scope hybrid delegation; `gateway::signed_servers` falls back to
    the latest owner-signed update if the latest stored release carries a retired
    delegation; `mxtp` refuses any legacy routine-only update without touching local
    copies, harnesses, or state.
- **Consequences.** Removes the retired routine-only verification stack with zero
  regression to full-delegation background sync, passkey/build boundaries, Pause/Resume
  revocation epochs, clock-sync gating, or owner pre-send review.

## 00XX · 2026-12-10 · Local `mxtp mcp-stdio` bridge, Claude Desktop harness, and enriched MCP chat context
- **Context.** Chat-first desktop apps such as Claude Desktop speak local stdio MCP (`claude_desktop_config.json`) rather than reading Mixtape's symlinked skill/instruction folders, and should work against a paired local or tailnet Hub with zero public tunnel and zero secrets written to client config files.
- **Decision.**
  - **Local `mxtp mcp-stdio [--server <name>]` bridge.** Add `mxtp mcp-stdio` (defaulting to `mixtape`, strict `Slug` validation, 4 MiB max stdin line framing, 16 MiB response cap, `Mcp-Session-Id` forwarding, skipping stdout on `202 Accepted` / empty notification bodies, structured JSON-RPC `-32603` errors for requests with an `id` when unreachable, and zero token logging) sharing `crates/mixtape-client/src/mcp_proxy.rs` with `mxtp mcp-proxy`.
  - **First-class `HarnessKind::ClaudeDesktop` (`id = "claude-desktop"`).** OS-aware marker and config paths (`Library/Application Support/Claude/claude_desktop_config.json` on macOS, `.config/Claude/claude_desktop_config.json` on Linux) with zero skill/instruction/hook folders (`is_host() = true`). Reconciles `mcpServers` in pure `crates/mixtape-harness/src/mcp/claude_desktop.rs` with zero foreign keys, tracked via `~/.local/state/mixtape-client/claude-desktop-mcp.json`, wiring `mixtape` (`["mcp-stdio"]`), gateway servers (`["mcp-stdio", "--server", "<name>"]` or `--server all` in unified mode), and local stdio servers while preserving all user-owned servers and unrelated top-level keys.
  - **Enriched `/gateway/mixtape` chat context (`crates/mixtape-web/src/core_mcp/context.rs`).** Declare `tools`, `prompts`, and `resources` capabilities on `initialize`; return bounded (12 KiB max) secret-checked `instructions` combining Mixtape guidance, clean Global Instructions (`AGENTS.md`), and compact indexes of enabled global skills and memory notes; serve enabled global skills via `prompts/list` + `prompts/get` and `mixtape://instructions/global`, `mixtape://skills/<name>`, `mixtape://memory/<name>` via `resources/list` + `resources/read`, audit-logging method and verdict only.
- **Consequences.** A single paired Hub shares Skills, Memory, Global Instructions, and gateway MCP servers seamlessly across Claude Code, Claude Desktop, and other MCP clients with zero public tunnel and zero secrets in harness configs.

## 00XX · 2026-12-10 · Optional Remote MCP over OAuth 2.1 with passkey consent

- **Context.** Paired coding machines connect to the built-in Mixtape MCP server at
  `/gateway/mixtape` using per-machine gateway tokens synced by `mxtp`. Cloud and desktop
  chat apps (such as ChatGPT Desktop Work and Claude Desktop Enterprise) do not run `mxtp`
  and instead discover and connect to Remote MCP servers over HTTPS using OAuth 2.1 +
  PKCE (`S256`), RFC 9728 protected-resource metadata, RFC 8414 authorization-server
  metadata, and RFC 7591 dynamic client registration.
- **Decision.**
  - **Self-contained OAuth 2.1 server (`crates/mixtape-web/src/mcp_oauth.rs`).** Serve
    public discovery (`GET /.well-known/oauth-protected-resource`,
    `GET /.well-known/oauth-protected-resource/mcp`,
    `GET /.well-known/oauth-authorization-server`), bounded public-client DCR
    (`POST /oauth/register`, max 16 KiB body, max 64 clients persisted `0600` in
    `<state_dir>/oauth-clients.json`, strict `https` or exact loopback `http`
    `redirect_uri` validation without fragments/userinfo/whitespace), token exchange &
    rotation (`POST /oauth/token`, `Cache-Control: no-store`, `Pragma: no-cache`,
    never compressed), and Streamable HTTP Remote MCP (`ANY /mcp`, returning RFC 9728
    `401 WWW-Authenticate` when unauthenticated) without requiring Tailscale or session
    cookies.
  - **Passkey-gated consent (`GET`/`POST /oauth/authorize`).** Always requires a signed-in
    owner passkey session (redirecting cleanly via `auth::signin_href` in both
    `PasskeyOnly` and `Tailscale` modes) and CSRF + same-origin verification on `POST`.
    Never auto-redirects on invalid `client_id` or `redirect_uri`, mandates PKCE `S256`,
    permits only the validated redirect origin in `form-action`, and burns single-use
    60-second authorization codes atomically on the first exchange attempt.
  - **Hashed token storage, refresh rotation, and replay revocation.** Store only 256-bit
    SHA-256 digests (`auth::stored_key`) of opaque `mxtp_at_*` (1h) and `mxtp_rt_*` (30d)
    tokens in `<state_dir>/oauth-tokens.json` (mode `0600`). Rotate access and refresh
    tokens atomically on refresh; replaying any previously rotated refresh token
    immediately revokes the entire grant family.
  - **Shared `core_mcp` dispatcher with prompts, resources, and read-only scope.** Route
    `/mcp` directly into `core_mcp::handle_authenticated` with `prompts/*`, `resources/*`,
    scope-aware bounded `initialize` instructions, and explicit read-only tool allowlisting
    (`mixtape:read` hides write tools in `tools/list` and refuses them with `isError: true`
    and audit verdict `"read-only scope"`). Log calls to `gateway-log.jsonl` under
    `oauth:<sanitized-client-name>` with zero tokens, arguments, or content.
  - **Zero-terminal Settings → Connected apps UI.** Show the copyable `<hub>/mcp` URL,
    plain-English connector instructions, collapsible Advanced OAuth discovery URLs, and
    1-click CSRF + owner-protected revocation (`POST /settings/connected-apps/{id}/revoke`).
- **Consequences.** Owners can connect cloud chat apps to their private Mixtape Hub over
  Cloudflare Tunnel or Mixtape Relay with zero manual token handling, full passkey
  authority, strict least-privilege read-only option, and instant one-click revocation.

## 00XX · 2026-12-10 · Staged agent hook proposals (`propose_hook`)

- **Context.** Decision 0109 intentionally omits `upsert_hook` from `/gateway/mixtape` and
  `/mcp` because a hook is a shell script executed on every paired machine, so a
  prompt-injected agent must never gain direct live hook execution. However, asking users
  to manually copy-paste hook manifests and scripts into the Hub UI creates friction when
  agents help author or refine hooks.
- **Decision.**
  - **Non-executable staged storage outside git (`proposals.rs`, `proposal.rs`).** Add
    `propose_hook` as a write-only MCP tool (classified exclusively in `is_write_tool`,
    refused under read-only OAuth `mixtape:read`; `upsert_hook` stays absent). Validate all
    inputs through `hook_ops::checked`, `hook_files::manifest_text`, `check_script`, bounded
    helper-file checks, and hard secret refusal, then store staged proposals in
    `<state_dir>/proposals.json` (mode `0600`, out of git, never written to `hooks/<name>/`
    and never executable on disk until approved). Tag agent-staged proposals with distinct
    provenance (`agent_proposed` + `agent:` client prefix) exempt from `forget_unpaired` and
    capped at `proposal::MAX_OPEN_AGENT` (`20`) so remote OAuth `/mcp` and gateway callers
    are never silently pruned.
  - **Create & edit support with conflict safety.** When `hooks/<name>` already exists,
    capture `hook_files::Loaded::base` at staging time, preserve existing `replaces` and
    script filename, render a unified diff against the live hook in the review UI, and
    re-verify the base fingerprint under the git lock on approval.
  - **Strict no-self-approval / no-CLI-bypass & passkey confirmation gate.** Always mark
    `Kind::Hook` proposals as `fix: "owner"` in `list_review_items`, unconditionally refuse
    `Actor::Agent` and `Actor::Cli` inside `proposal_review::approve_with_mode`, and require
    a single-use passkey confirmation grant (`approve_proposal:<id>` in
    `edit::known_confirm_action`, honoring the owner's sensitive-action verification window)
    on `POST /proposals/{id}/approve`.
  - **Owner review UI (`/`, `/hooks#hook-proposals`, `/proposals`).** Surface pending hook
    proposals in **Home → To review**, a dedicated **Pending hook proposals** section on
    `/hooks`, and `/proposals` with full metadata, diffs, scripts, carried files, scanner
    warnings, and three crisp actions: **Approve & Enable**, **Approve Paused**
    (`enabled = false`), and **Reject**.
- **Consequences.** Agents can seamlessly propose new Global hooks and edits to existing
  hooks without copy-paste friction, while preserving Decision 0109's hard trust boundary:
  no agent or CLI token can activate a hook without explicit owner inspection and passkey
  confirmation.

## 00XX · 2026-12-10 · Uniform passkey gate for MCP hook `bring_in` and `/hooks/new` snippet import

- **Context.** While `propose_hook` and paired-machine `Kind::Hook` proposals require
  owner passkey confirmation before any hook file or execute bit enters git, MCP
  `bring_in` on hub-local `hook:*` and `hook-script:*` items still committed live
  executable hooks directly as `Actor::Agent`, leaving an inconsistent gap in Decision
  0109's boundary. Separately, owners pasting hook configs from Claude Code, Codex,
  Gemini CLI, Antigravity, or shell one-liners onto `/hooks/new` had to transcribe each
  field by hand.
- **Decision.**
  - **Stage hub-local hook `bring_in` as `Kind::Hook` proposals (`core_mcp/review.rs`, `hook_ops.rs`).**
    Route `bring_in` for `hook:*` and `hook-script:*` through `hook_ops::prepare_brought_hook_proposal`
    (`hook_ops::checked` + `hook_carry` + carried-file secret checks) and
    `Proposals::submit_agent` (mode `0600`, bounded, out of git, non-executable), returning
    `status: "pending_owner_review"` with `review_url` (`/hooks#hook-proposals`) and
    `staged_proposals` rather than committing live executable hooks as `Actor::Agent`.
    Owner passkey approval on `/proposals/{id}/approve` commits both the hook and any
    carried script with their execute bits.
  - **Manual "Import from JSON or command" on `/hooks/new` (`POST /hooks/new/import`).**
    Add a pure snippet parser (`hook_ops::parse_hook_snippet`, zero axum types) and a
    collapsible, zero-JS-compatible import panel on `/hooks/new` that parses Claude Code,
    Codex, Gemini CLI (JSONC + ms timeout conversion), Copilot CLI, Antigravity (including
    top-level snake_case events like `pre_run_command`), and raw shell commands/`#!`
    scripts, hard-refuses secrets without reflecting them, surfaces content-scanner
    warnings in an Imported banner, and lists multi-hook pastes with 1-click **Load into
    form** buttons.
- **Consequences.** Every agent-initiated hook path (`propose_hook`, paired-machine
  proposals, and MCP `bring_in` on `hook:*` / `hook-script:*`) now enforces the same
  non-executable staging and owner passkey confirmation gate, and owners can import pasted
  hook snippets in one step with full preview and secret protection.

## 00XX · 2026-12-11 · Bulk conflict overwrite in Update all skills

- **Context.** On Mixtape Hub's **Update all skills** (`/skills/updates/all`) page, skills
  whose local edits clashed with upstream updates were unconditionally disabled and forced
  the owner to open every skill's individual Review page one by one — even when the owner
  simply wanted to accept upstream across multiple clean conflicts. At the same time,
  `scan_update_incoming` previously skipped `Fate::Clash` files and `classify_batch` checked
  `has_clash` before `!incoming_scan.is_strictly_clean()`, meaning a conflicted skill whose
  clashing upstream file introduced a content-scanner flag, `0755` executable script,
  auto-starting file (`hooks/hooks.json`, `.mcp.json`), or >1 MiB unscanned file could be
  classified as `Conflict` rather than `Flagged`.
- **Decision.**
  - **Security always beats conflict (`updates/batch.rs`, `updates/plan.rs`).**
    `scan_update_incoming` now scans every `Fate::Clash` file with incoming upstream bytes
    (`f.theirs: Some(bytes)` + `f.theirs_executable`; upstream deletions carry no incoming
    bytes), and `classify_batch` checks `!incoming_scan.is_strictly_clean()` first so any
    flagged, oversized (>1 MiB), executable (`0755`), or auto-starting update is always
    classified `BatchClass::Flagged`, stays disabled in the UI, and is strictly refused
    (`409 Conflict`) on the server.
  - **Explicit opt-in bulk conflict overwrite (`updates/batch.rs`, `updates.rs`, `updates_all.html`, `mixtape.js`).**
    Clean-scanned `BatchClass::Conflict` rows render as enabled, unchecked checkboxes with
    their `l{i}`/`u{i}` pins and a hidden `o{i}` opt-in marker; `apply_all` allows a
    conflict only when `s{i}` matches `o{i}` or via the zero-JS-compatible 1-click
    `action=overwrite_conflicts` submit (shown when `applicable == 0 && conflicts > 0`),
    resolving each `Fate::Clash` to upstream (`theirs` + `theirs_executable`, or deletion
    when `theirs` is `None`), committing one atomic git commit per affected repo so
    overwritten local edits stay recoverable in git history (`git revert`), updating locks,
    and preserving `data-send-on-save` for Knowledge conflicts.
  - **CLI and Admin API parity (`admin_api.rs`, `cli/mod.rs`).**
    `POST /api/admin/skills/updates/check` adds `can_overwrite` and `class`;
    `POST /api/admin/skills/updates/apply` adds `overwrite_conflicts` (default `false`);
    `mxtp skills updates apply <name|--all> --overwrite-conflicts` exposes the same opt-in
    path from the terminal while never overwriting `Flagged` or `Error` skills.
  - **Background auto-update unchanged.** `run_auto_update_tick` / `process_auto_update_skill`
    continues to apply only strictly unedited, clean, unflagged, non-executable skills and
    never auto-overwrites conflicts.
- **Consequences.** Owners can overwrite clean local-edit conflicts selectively or in one
  click from **Update all skills** or via `mxtp skills updates apply --overwrite-conflicts`
  with full git-history recoverability, while scanner-flagged, executable, auto-starting,
  oversized, and errored updates remain strictly gated behind individual review.

## 00XX · 2026-12-11 · Per-machine skill controls and stale adopted-symlink pruning

- **Context.** Skills with frontmatter `requires` (such as `apple-release` requiring
  `xcodebuild`) were skipped automatically on machines lacking the tool, but owners had no
  way in the hub or CLI to exclude an ordinary skill on a specific machine or opt a machine
  into a `requires`-gated skill. Separately, when `adopt` included `~/Knowledge`, unused
  secondary skill folders (such as `~/.pi/agent/skills`) only pruned adopted symlinks whose
  skill name appeared in `placed_names`, leaving stale `~/.pi/agent/skills/<name> -> ~/Knowledge/skills/<name>`
  links behind whenever a skill was skipped via `requires` or excluded on that machine, and
  `/skills` still rendered stale agent marks and local `machine_differs` warnings on the hub
  machine.
- **Decision.**
  - **Pure `Placement` machine overrides (`crates/mixtape-core/src/catalog/placement.rs`).**
    Extend `Placement` (`kebab-case`, `deny_unknown_fields`) with `machines-off` and
    `machines-on` (`BTreeSet<String>`), `MachineMode` (`Auto`, `Off`, `On`), case-insensitive
    matching, strict mutual exclusivity, machine-name validation (`<= 128` bytes, no control
    chars or `/` / `\`), and `reset_machines()`, eliding defaults so existing
    `mixtape/placements.toml` files stay minimal.
  - **Client sync and stale adopted-symlink pruning (`crates/mixtape-client/src/desired.rs`,
    `crates/mixtape-client/src/plan.rs`, `crates/mixtape-client/src/project.rs`).**
    `Desired::keep_what_runs_here` excludes `MachineMode::Off` skills silently (no
    `SkillSkipped`), keeps `MachineMode::On` skills even when `requires` entries are missing
    (no `SkillSkipped`), and records excluded skill names so `unlink_unused_skill_dir` prunes
    stale links pointing into Mixtape's store, managed skill names, or `<adopt_root>/skills/`
    while leaving unrelated external or unmanaged links untouched.
  - **Smart Hybrid Hub UI, Admin API, and CLI (`crates/mixtape-web/src/views/skills.rs`,
    `crates/mixtape-web/src/skills_place.rs`, `crates/mixtape-web/src/admin_api.rs`,
    `crates/mixtape-client/src/cli/mod.rs`).**
    Add a collapsible **Machines** section on the skill detail sidebar (`POST /skills/{home}/{name}/machines`)
    that hides when `0` machines are paired or `1` machine is normal, collapses to a single
    quiet line (`Machines · All N`) when `2+` machines are normal, and auto-expands whenever
    any machine lacks a required tool or has a manual override, using a reversible 1-click
    state machine (`Auto` ON ↔ `Off`, `Auto` OFF ↔ `On`, plus 1-click reset), plain-English
    copy on `/skills` rows and drawers (no switches added to the main list), and full
    suppression of bogus local `machine_differs` / `row.flag` / stale agent marks when the
    hub machine does not receive the skill. Expose matching `GET`/`POST /api/admin/skills/{home}/{name}/machines`
    and `mxtp skills machines <name> [--project P] [--off M | --on M | --auto M | --reset] [--json]`.
- **Consequences.** Owners can control per-machine skill delivery from the Hub UI or terminal
  with zero clutter on normal skills, zero trap states, and clean pruning of stale adopted
  symlinks when a skill is skipped or turned off.

## 00XX · 2026-12-11 · Direct Hub import for remote & tool-owned outside hooks and Universal Import Parity

- **Context.** On `/hooks#outside`, a user-installed hook binary under `~/.local/bin/*` on a
  paired remote machine was misclassified by `place_of` as `Place::Tool(None)` (matching the
  catch-all `(Some(".local"), ..)` arm), causing the Hub to display a red `Added by a tool`
  flag with no **Import**, **Leave it outside**, or **Sign in to import** controls. More
  broadly, remote outside hooks on `/hooks#outside` had no direct UI import or dismissal
  controls when no proposal was already waiting, and tool-owned hooks (`HookOwner::Tool`)
  could not be explicitly imported by the owner.
- **Decision.**
  - **Recognize `~/.local/bin/*` as owner-installed (`mixtape-fs::outside::place_of`).**
    Match `(Some(".local"), Some("bin"), ..) => Place::Owner` before the `.local/*` fallback,
    while keeping `~/.local/share/<tool>`, `~/.local/lib`, and `~/.local/state` as
    `Place::Tool`.
  - **Separate advisory tool provenance from hard blocks (`outside.rs`, `distribution.rs`,
    `report.rs`).** Keep `OutsideHook::blocked()` conservative so automatic background return
    (`hook_return`) and bulk **Import all** never steal tool-managed hooks silently, while
    adding `OutsideHook::tool_owner()`, `hard_blocked()`, and `can_import_with_override()`.
    Extend `OutsideHookSummary` with backwards-compatible `timeout` and `tool_owner` fields
    (and treat legacy `blocked: "Added by <tool>"` reports from older clients as advisory
    provenance). Render tool-owned hooks with calm neutral `.badge.badge-muted` pills rather
    than red `--problem` flags.
  - **Passkey-confirmed direct Hub import & Leave it outside for remote hooks (`import.rs`,
    `edit/confirm.rs`, `views/hooks.rs`, `outside_hooks.html`).** Add `POST /import/remote-hook`
    guarded by `Owner` (passkey session + CSRF + same-origin) and single-use passkey grant
    `CONFIRM_IMPORT_REMOTE_HOOK` (`import_remote_hook`, matching Decision 0109). Never trust
    form-supplied command/event/matcher: look up `(machine, harness, key)` strictly from the
    hub's stored client reports, refuse hard-blocked / `[redacted]` / truncated (`…`) /
    secret-holding commands, default `Only on <machine>` checked (`machines = ["<machine>"]`),
    set `replaces` only on standard global configs (`cleanup_notice_for`), validate through
    `hook_ops::checked`, and extend `POST /import/keep` to accept remote hook keys. When a
    matching pending `Kind::Hook` proposal is already waiting, highlight **Review proposal**
    first; when signed out, render **Sign in to import** (`/signin?next=/hooks%23outside`).
  - **CLI `--allow-tool` parity (`hook_return.rs`, `bring.rs`, `admin_api.rs`, `cli/mod.rs`).**
    Add `--allow-tool` to `mxtp hooks propose` and hub-local `mxtp hooks import` (while
    keeping remote hook imports passkey-gated on `/hooks#outside` or staged via
    `mxtp hooks propose`).
  - **Universal Import Parity (`documents/strategy.md`).** Codify as a product invariant that
    every item Mixtape surfaces as outside Mixtape (local or remote) must offer a clear UI
    import path alongside CLI parity, subject to passkey and security gates for executable or
    credentialed items.
- **Consequences.** User scripts in `~/.local/bin/*` are recognized as owner hooks across
  all machines, tool-owned hooks appear calmly and can be explicitly imported locally or
  remotely, and every remote outside hook row on `/hooks#outside` has direct passkey-guarded
  import, **Leave it outside**, or **Sign in to import** parity without relaxing Decision
  0109's trust boundary.

## 00XX · 2026-12-11 · Mixtape Live Work Board architecture and security boundaries

- **Context.** Owners coordinating active agent threads, pull requests, and project boards
  across multiple machines need one live overview on Mixtape Hub showing what needs their
  decision right now, what is actively being worked on, what is ready for review, and what
  is merged but still awaiting live deploy — along with safe remote actions (replying to a
  thread or signaling/resuming/canceling a workflow) without ever exposing arbitrary shell
  execution, raw local filesystem paths, or leaked credentials.
- **Decision.**
  - **Pure, strictly bounded core domain (`crates/mixtape-core/src/board/model.rs`).**
    Define zero-I/O, schema-versioned (`BOARD_SCHEMA_VERSION = 1`) DTOs
    (`MachineBoardReport`, `BoardProject`, `BoardThread`, `BoardPr`, `BoardBlocker`,
    `BoardPreviewRef`, `BoardNeedItem`, `BoardWorkstream`, `BoardDoneItem`) with hard
    cardinality, per-field UTF-8 byte bounds, and an aggregate byte-budget estimator
    (`MachineBoardReport::estimated_bytes() <= MAX_REPORT_BYTES`, `512 KiB`) covering
    `MAX_PROJECTS = 64`, `MAX_THREADS = 256`, `MAX_NEEDS = 128`, `MAX_WORKSTREAMS = 256`,
    `MAX_RECENT_DONE = 64`, `MAX_PREVIEWS_PER_ITEM = 8`, `MAX_CHOICES = 8`,
    `MAX_HEADLINE_BYTES = 240`, `MAX_SNIPPET_BYTES = 800`, and
    `MAX_ACTION_MESSAGE_BYTES = 16 KiB`. Fail closed on identifiers via strict ASCII
    allowlists (`is_valid_t3_id`: `[A-Za-z0-9-_.:]`, no leading `-`/`.` or `..`;
    `is_valid_attachment_id`: `[A-Za-z0-9-_]`, no leading `-`, `<= 128` bytes), validate
    `SignalWorkflow::value_json` with a zero-dependency RFC 8259 JSON validator (depth cap
    64), reject embedded NUL bytes and empty/control-only action text, and keep
    `WorkstreamPhase::MergedAwaitingDeploy` strictly distinct from `WorkstreamPhase::Done`
    (`Merged != Done`).
  - **Zero-regex `.t3-project/board.md` parser and deterministic question classifier
    (`board_md.rs`, `classify.rs`).**
    Parse `## Waiting on You` (including inline `[choices: A | B | C]`), `## Working`,
    `## Ready for Review` (extracting PR `#N` and GitHub PR URLs),
    `## Merged (Awaiting Live Deploy)` (mapped exclusively to `MergedAwaitingDeploy`), and
    `## Done (Recent)` without adding any regex dependency. Classify unsettled completed
    assistant turns deterministically outside fenced code blocks (tracking fences opened
    before the 32 KiB tail), blockquotes, inline code, and `http(s)://` URLs anywhere inside
    tokens (including Markdown links and quoted URLs), with strict priority ordering
    (`ApprovalRequest` / `SecretRequest` / `UserInputRequest` > `WorkflowWait` >
    `BoardMdWaiting` > `AssistantQuestion`).
  - **Mandatory secret redaction (`redact.rs`).**
    Route every free-text field in `MachineBoardReport::sanitize` and
    `BoardActionResult::sanitize` through `mixtape_core::catalog::secret` (`mask_secrets`,
    `mask_args`, `looks_secret`, `secret_line` after stripping Markdown/comment prefixes)
    and UTF-8-safe truncation while preserving validated 64-hex `BoardPreviewRef::sha256`
    digests and normalizing `BoardNeedItem::machine_id` to `report.machine_id`, so
    credentials never persist in the hub store or surface in UI snippets.
  - **Allowlisted typed actions and hexagonal `BoardStore` port (`port.rs`).**
    Restrict remote control strictly to typed `BoardAction` variants (`ReplyThread`,
    `SignalWorkflow`, `WithdrawWorkflow`, `ResumeWorkflow`, `CancelWorkflow`) — never
    arbitrary shell commands. Enforce report deduplication, `MAX_REPORT_BYTES`, unpair purge
    (`remove_machine`), claim-once bounded action leases with `expires_at` pruning and
    per-machine active-claim caps, TTL expiry, and cross-machine isolation behind
    `BoardStore` with an in-memory `MemoryBoardStore` fake and contract suite.
  - **Fail-closed local filesystem readers (`crates/mixtape-fs/src/board.rs`).**
    Read `.t3-project/board.md` (`<= 256 KiB`), `environment-id` (`<= 128` bytes), and
    preview attachments (`html <= 2 MiB`, `png`/`jpg`/`jpeg`/`webp <= 4 MiB`, via
    `resolve_attachment_path` and TOCTOU-free `read_attachment_bytes`) with strict
    normalized-parent symlink refusal (`symlink_metadata` + `O_NOFOLLOW | O_NONBLOCK` +
    `(dev, ino)` checks), regular-file verification, extension allowlisting, and automatic
    secret redaction.
- **Consequences.** `mixtape-core` stays 100% pure (zero new dependencies), hub and client
  phases build cleanly against the hexagonal `BoardStore` port and fail-closed `mixtape-fs`
  readers, and security boundaries (no shell execution, no symlink escapes, no raw secrets,
  cross-machine action isolation, and `Merged != Done`) are enforced in the type system and
  contract tests from day one.

## 00XX · 2026-12-11 · Live Work Board Hub ephemeral store & opt-in remote action consent
- **Context.** Multi-machine coding sessions in T3 Code produce high-churn transient status
  (active threads, questions waiting on the owner, `.t3-project/board.md` workstreams, and
  `html_render` preview attachments) that needs a single Tactile Studio control plane on the
  Hub (`/board`) without polluting `~/Knowledge` git history or letting a remote hub execute
  actions on a machine without explicit local consent.
- **Decision.**
  - **Ephemeral `<state_dir>/board/` store (never in git).** `crates/mixtape-web/src/board/store.rs`
    implements `mixtape_core::board::BoardStore` rooted strictly under `<state_dir>/board/`
    (`0700` directories, `0600` files, symlink-refused bounded I/O), persisting a compact
    ephemeral `state.json` snapshot and bounded preview files under
    `<state_dir>/board/previews/<machine_id>/<attachment_id>.<ext>` (auto-pruned when dropped
    from a report, expired, or when the machine is unpaired).
  - **Paired-machine identity binding & server-clock lease invariants (`REV-135b`).**
    `POST /api/board/report`, `PUT /api/board/previews/{file}`, and
    `POST /api/board/actions/{id}/result` bind every write strictly to the authenticated
    paired machine's canonical slug (`sanitize_machine_slug(&client.machine)`). Recording an
    action result ALWAYS stamps `finished_at` from the Hub's server clock (ignoring
    client-supplied timestamps) and scopes expired-lease pruning strictly to the calling
    machine.
  - **Opt-in local consent (`board_remote_actions = false` by default).** Machines report
    read-only board state via WAL-debounced `mxtp daemon` sync (skipping silently when T3
    Code is absent). Neither the Hub nor the client claims or executes remote `BoardAction`s
    unless the machine's owner explicitly opts in locally via
    `mxtp board remote-actions enable` (`board_remote_actions = true` in `client.toml`).
  - **Sandboxed previews & pure SSE live refresh (`R-19`).** Hub previews at
    `GET /board/preview/{machine_id}/{file}` carry strict opaque-origin sandbox headers
    (`Content-Security-Policy: sandbox allow-scripts allow-forms; default-src 'none'; ...`,
    `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, zero
    `allow-same-origin`). Semantic board state or action changes bump `ui_events` (owner
    `/ui/events` generation counter only; `/api/events` remains untouched) and `/board`
    patches sections in place so mounted preview iframes never flicker.
- **Consequences.** `~/Knowledge` stays clean and commit-free of live session churn, a
  compromised machine cannot spoof or expire another machine's board state or leases,
  remote replies require explicit per-machine opt-in, and untrusted `html_render` attachments
  remain strictly sandboxed in an opaque origin.

## 00XX · 2026-12-11 · Zero-decryption browser cookie discovery and Artifacts import parity
- **Context.** Under Decision 0123's strict Allowlist mode, owners had to remember and type
  every domain they wanted to sync by hand on `/cookies`, while signed-out visitors on
  `/artifacts` saw no upload CTA and CLI users expected `mxtp artifacts import` alongside
  `publish` (completing Universal Import Parity across all Mixtape surfaces).
- **Decision.**
  - **Zero-decryption, domain-names-only discovery (`mixtape-core::cookies`, `mixtape-client::cookies::{sqlite,discover,cli}`).**
    Add `Db::open_no_symlinks` and column-selective `Db::column_texts` so discovery reads ONLY
    distinct normalized hostnames (`host_key` in Chromium SQLite, `host` in Firefox SQLite,
    and `url_offset` headers in macOS Safari `.binarycookies`) via symlink-refusing bounded
    reads (`O_NOFOLLOW | O_NONBLOCK`, `(dev, ino)` checked) — never decrypting cookies, never
    touching OS keychains or `Local State` encryption keys, and never reading `value` or
    `encrypted_value` columns. Normalize to registrable site domains, cap at
    `MAX_DISCOVERED_COOKIE_DOMAINS` (200), and exclude IPs, `localhost`, internal/tailnet
    TLDs, secret-shaped strings, hub host, policy-revoked hosts, and a default
    sensitive-domain blocklist (banking, payments, brokerages, password managers, SSO/identity
    providers, `.gov`/`.mil`).
  - **Opt-in reporting, feature-off purge, and Hub Allowlist Picker (`mixtape-web::clients`, `cookies/{pages,admin}`, `distribute/api`).**
    Machines populate `Report::cookie_domains_discovered` only when local cookie source
    consent (`[cookies] source = true`) is enabled. On the hub, `/api/report` drops discovered
    domains while Cookie Sync is off, `clients.rs` sanitizes and caps incoming reports,
    turning Cookie Sync off immediately purges stored discovered domains from `clients.json`,
    `GET /api/admin/cookies/discovered` serves the filtered list, and `/cookies` renders a
    collapsible **From your browsers** picker with calm machine pills, browser badges,
    1-click **Add** (`POST /browser-signins/keep`, Owner + CSRF + same-origin), and **Sign in
    to add** when signed out. Decision 0123's `index.json` `seen` invariant stays intact:
    zero cookie values, names, or counts ever leave a source in Allowlist mode.
  - **Artifacts parity (`artifacts.html`, `cli/artifacts.rs`).**
    Show a calm **Sign in to publish** CTA (`/signin?next=/artifacts`) on `/artifacts` when
    signed out (`!signed_in && can_sign_in`), and expose `mxtp artifacts import` as an alias
    for `mxtp artifacts publish`.
- **Consequences.** Owners can allowlist sites in one click without ever decrypting unselected
  cookies or exposing banking/auth domains, disabling Cookie Sync leaves zero browser discovery
  data behind, and both Cookies and Artifacts achieve full Universal Import Parity across UI
  and CLI.

## 00XX · 2026-12-12 · Sync Mixtape config to T3 Code isolated Antigravity profiles
- **Context.** T3 Code launches Antigravity with an isolated `--gemini-dir` under
  `~/.t3/userdata/providers/antigravity/<sha256(instanceId)>` (`GEMINI_HOME=<profileDir>`).
  T3's `linkAntigravityUserConfig` symlinks `config/skills` and `config/mcp_config.json` from
  `~/.gemini/config/`, never links `config/hooks.json` or `config/AGENTS.md`, and actively deletes
  root `<hash>/AGENTS.md` when `~/.gemini/AGENTS.md` is missing. Meanwhile Mixtape previously
  checked only `.gemini/config` for Antigravity presence, leaving T3-launched Antigravity sessions
  without Mixtape hooks or global instructions and missing T3-only Antigravity installs.
- **Decision.**
  - **Strict, symlink-refusing discovery (`mixtape_fs::harness`).** Add
    `t3_antigravity_config_dirs(home)` scanning `~/.t3/userdata/providers/antigravity/`
    non-recursively for direct 64-character lowercase ASCII hex directories with real `config/`
    subdirectories (capped at `MAX_T3_ANTIGRAVITY_PROFILES = 32`, sorted deterministically),
    refusing any symlink along `<canon_home>/.t3/userdata/providers/antigravity/<hash>/config` via
    `check_no_symlinks_along`. Add `is_present(home, layout)` treating Antigravity as present when
    either `~/.gemini/config` or any valid T3 profile exists, used across `mixtape-fs`,
    `mixtape-client`, and `mixtape-web`.
  - **Strict private-state boundary.** Never read, inspect, or touch `<hash>/antigravity-acp/`
    (OAuth tokens, DBs, logs), `<hash>/t3-runtime-modes.json`, `<hash>/usage-home/`,
    `<hash>/config/config.json`, `<hash>/config/projects/`, `<hash>/config/.migrated`, or root
    `<hash>/AGENTS.md` — enforced both in discovery/planning and as a defense-in-depth allowlist
    check in `mixtape-client::apply`.
  - **Non-destructive per-profile reconciliation (`mixtape-client::{plan,plan::mcp,apply}`).**
    Reconcile `<hash>/config/hooks.json` (setting `mode: Some(0o600)` on `Action::WriteFile` when
    creating a new file, preserving hand-authored hooks and `Keeper` backups, skipping silently if
    already symlinked to `~/.gemini/config/hooks.json`), `<hash>/config/AGENTS.md` (via the
    standard `instruction`/`remove_instruction` pipeline, skipping symlinks resolving through
    `~/.gemini/config/AGENTS.md` to Mixtape's store), and existing non-symlinked
    `<hash>/config/mcp_config.json` (leaving absent files alone so T3 symlinks them on next launch,
    and leaving `config/skills` untouched).
  - **Deduplicated reporting, outside scanning & cache invalidation.** Scan `<hash>/config/hooks.json`
    and `<hash>/config/AGENTS.md` in Outside Mixtape without duplicating `~/.gemini/config/`
    symlinks, count `hooks_managed` in `report::harnesses` by unique `mixtape:*` hook names across
    standalone and T3 profiles, and track `.t3/userdata/providers/antigravity` plus each profile's
    `config/{hooks.json,AGENTS.md}` in `read_cache::store_fingerprint`.
- **Consequences.** T3-launched Antigravity sessions receive Mixtape hooks, global instructions,
  and MCP updates cleanly across standalone and T3-only installs, hand-authored per-profile configs
  and private auth/DB files stay completely untouched, and Hub `/machines` counts stay accurate.

## 00XX · 2026-12-12 · Dreaming 3-way scopes (`Off` / `Suggest` / `On`), Settings placement, dynamic runner allowlist, and Instruction Pruning
- **Context.** Dreaming originally lived on `/memory#dreaming` as a single binary switch limited
  to Memory consolidation, using a static Antigravity tool allowlist. Owners wanted Dreaming to
  maintain **Memory**, **Instructions**, and **Skills** independently — with explicit autonomy
  levels (`Off`, `Suggest`, `On`), lightweight pruning of bloated global instructions, and a single
  configuration home in **Settings** without violating Settings' no-catalog-read invariant.
- **Decision.**
  - **Settings → Dreaming placement (`crates/mixtape-web/src/{edit/settings.rs,dream.rs,views/memory.rs}`).**
    Move the full Dreaming panel (`#dreaming`, `POST /settings/dream`, preserving `POST /memory/dream`
    compatibility) to `/settings`, while keeping a compact status summary bar on `/memory` linking
    straight to `/settings#dreaming`. Render three plain-English 3-way segmented controls
    (`Off` | `Suggest` | `On`) for **Memory** (default `On`), **Instructions** (default `Suggest`),
    and **Skills** (default `Suggest`) using zero-JS radio inputs inside `<form>` plus progressive-enhancement
    autosave. `render_settings` loads hub harness availability strictly via `s.machine_facts()`
    (never `s.snapshot()`), preserving `the_light_pages_never_read_the_catalog`.
  - **CLI & Admin API parity (`crates/mixtape-web/src/admin_api.rs`, `crates/mixtape-client/src/dream.rs`).**
    Expose `GET`/`PATCH /api/admin/dream` (backed by pure `dream::apply_admin_patch` with `Actor::Cli`),
    `mxtp dream status [--json]` showing all three scopes, and `mxtp dream configure --memory|--instructions|--skills ...`.
  - **Dynamic least-privilege runner (`crates/mixtape-client/src/dream.rs`).**
    Replace the static `AGY_DREAM_ALLOW_TOOLS` list with `dream_allow_mcp_tools(scopes)` /
    `agy_dream_allow_tools(scopes)`: allow read tools only for active scopes, direct writes
    (`upsert_memory` + `bring_in`, `upsert_instruction`, `upsert_skill`) only when that surface is
    `On`, and `propose_edit` whenever any surface is `Suggest` (or `Skills = On` fallback). Inject
    explicit per-scope directives into `build_prompt_with_context` and skip cleanly when all three
    scopes are `Off` (`MaybeOutcome::SkippedNoActiveScopes`).
  - **Instructions-only pruning & Decision 0109 / `is_agent()` boundaries (`assets/dream-skill/SKILL.md`).**
    Update the built-in `dream` skill with a hard 3–5 per-run proposal cap, a 2+ session evidence
    bar for global instruction/skill edits, and **Instructions-only pruning & lightening** (trimming
    obsolete model workarounds, removing redundant/contradictory rules, and moving narrow rules into
    focused skills). Preserve the T-107a security boundaries: agents never self-approve proposals
    (`Actor::is_agent()`), and `Skills = On` uses `upsert_skill(..., automated: true, summary)` so
    Decision 0109 automatically routes any script, executable, or scanner-flagged skill to `/proposals`.
- **Consequences.** Owners control Dreaming autonomy per surface from one calm Settings section or
  CLI command, headless agents receive only the exact MCP tools their configured scopes allow,
  `/settings` stays catalog-free, and global `AGENTS.md` files stay lean without risking unreviewed
  script execution or proposal spam.

## 00XX · 2026-12-14 · Mixtape Desktop in-app self-updater
- **Context.** `mxtp` already self-updates from passkey-signed digests, but upgrading Mixtape
  Desktop (`Mixtape.app` on macOS, `~/.local/bin/mixtape-desktop` on Linux) required opening a
  terminal and re-running `install.sh` or manually downloading archives from GitHub Releases.
  Users needed a zero-terminal, verified 1-click update experience both when paired (inside the
  Hub UI) and when unpaired/offline.
- **Decision.**
  - **Engine, verification & socket-safe relaunch (`desktop/src/updater.rs`, `desktop/src/control_socket.rs`, `desktop/src/app.rs`).**
    Implement an HTTPS-only GitHub Releases checker and single-flight downloader/installer that
    validates redirect hosts, verifies `SHA256SUMS` digests before touching installed files,
    atomically replaces `Mixtape.app` (macOS) or user-writable `mixtape-desktop` binaries (Linux),
    and stamps `CARGO_PKG_VERSION` / release tags at build time. Before spawning the updated
    binary on `restart_to_update`, explicitly release the single-instance Unix control socket
    (rebinding it on spawn failure) so the relaunched process binds cleanly instead of forwarding
    back to the exiting instance. Surface tray actions (**Check for updates…**, **Update available**,
    **Restart to finish update**) routing to `/_desktop/this-machine#app-updates` (paired) or
    emitting `focus-app-updates` to `"main"` (unpaired).
  - **Strictly path-scoped IPC bridge (`desktop/src/hub_window.rs`, `desktop/ui/passkey-bridge.js`).**
    Expose only read-only `getUpdateStatus()` on ordinary non-artifact paired Hub pages (so the
    rail dot works without widening write privileges); restrict `checkForUpdates()`,
    `installAppUpdate()`, and `restartToUpdate()` to `/_desktop/this-machine` (and `"main"`);
    and expose no Desktop bridge on `/a/*`, `/s/*`, or `/board/preview/*`.
  - **Zero-terminal Tactile Studio UI (`crates/mixtape-web/templates/{desktop_this_machine.html,base.html}`, `static/{this-machine.js,mixtape.js,mixtape.css}`, `desktop/ui/{index.html,app.js,app.css}`).**
    Add the `#app-updates` card in **This machine** with 1-click **Check for updates**,
    **Update to vX.Y.Z**, **Restart Mixtape**, HTTPS-validated GitHub release notes links, and
    graceful manual-update / older-Desktop fallback (with a collapsed CLI `install.sh` disclosure
    never auto-reopened on poll). Add a subtle, hidden-by-default dot on the **This machine**
    rail link (visible only on `available` / `ready_to_restart`) and a compact update strip in
    `desktop/ui/` listening to `update-status-changed` and `focus-app-updates`.
- **Consequences.** Owners update Mixtape Desktop in one click from either the paired Hub or the
  unpaired Desktop window with SHA-256 verification and clean socket hand-off; web browsers and
  up-to-date Desktop windows see zero visual clutter; and artifact/preview origins remain
  completely isolated from Desktop IPCs.

## 00XX · 2026-12-14 · Manual-only GitHub Actions workflows and zero CI artifact bloat
- **Context.** Mixtape runs CI checks, E2E suites, and release builds locally on maintainer
  hardware (publishing releases via `gh release create`) to avoid GitHub Actions hosted-runner
  minutes and the 0.5 GB account Actions artifact storage cap. Keeping automatic `push`,
  `pull_request`, `schedule`, and `push: tags` triggers or multi-week Playwright/binary artifact
  uploads in `.github/workflows/` meant re-enabling GitHub Actions on the repo would immediately
  consume runner quota and refill artifact storage.
- **Decision.**
  - Restrict `.github/workflows/ci.yml`, `.github/workflows/nightly.yml`, and
    `.github/workflows/release.yml` strictly to `on: workflow_dispatch:` (with an optional
    validated `tag` input on `release.yml`), removing all `push`, `pull_request`, `schedule`, and
    `push: tags` triggers.
  - Remove all `actions/upload-artifact` and `actions/download-artifact` steps from `ci.yml`
    (building `mxtp` and `mixtape-hub` inline in `e2e` instead of uploading `e2e-binaries`, and
    dropping `playwright-report-*`) and `nightly.yml` (dropping `nightly-journeys` and
    `nightly-vms`).
  - Keep `release.yml` documented as a manual fallback behind local maintainer publishing, with
    `retention-days: 1` on its internal cross-runner handoff artifacts and gating the aggregated
    `mixtape-release` upload to tagged runs only.
- **Consequences.** Pushing branches, opening PRs, running nightly clocks, or pushing `v*` tags
  never fires GitHub-hosted runners automatically, and CI/nightly manual runs upload zero Actions
  artifacts.

## 00XX · 2026-12-16 · Cookie sink sourceScheme preservation, live-jar verification, and drift self-healing
- **Context.** On Chromium sinks, two classes of silent sign-in failure occurred on sites like
  Google (`.google.com` + `flow.google.com`):
  1. Cookies with `secure = false` originally set over HTTPS (e.g. `.google.com` `SID`, `HSID`,
     `APISID`, `SIDCC`) were injected over CDP without `sourceScheme`/`sourcePort`, allowing
     Schemeful SameSite to downgrade them as `NonSecure`. Passing `url: "https://..."` with
     `secure: false` was not a valid workaround because Chromium silently coerces `secure` to
     `true`.
  2. `Storage.setCookies` was sent in unverified 200-cookie batches and `cookies.json` blindly
     recorded every planned cookie as injected. One bad cookie could poison an entire batch, and
     cookies dropped by Chrome (or wiped by a crash or restart) stayed missing while `applied_gen`
     matched the hub.
- **Decision.**
  - **Preserve `SourceScheme` end-to-end (`crates/mixtape-core/src/cookies.rs`,
    `crates/mixtape-client/src/cookies/chromium.rs`, `cdp.rs`).** Add backwards-compatible
    `SourceScheme` (`Unspecified` | `NonSecure` | `Secure`) to `CookieMeta`, read Chromium's
    `source_scheme` column (`1 => NonSecure`, `2 => Secure`, absent/other `=> Unspecified`), and
    in CDP `Param::serialize` keep `url: "http://..."` (for `host_only && !secure`) or
    `domain: ".<domain>"` while explicitly emitting `sourceScheme: "Secure", sourcePort: 443`
    unless `!secure && source_scheme == NonSecure` (which emits `NonSecure`/`80`).
  - **Per-cookie batch fallback and metadata-only live-jar verification (`cdp.rs`, `mod.rs`,
    `sink_state.rs`).** When a batched `Storage.setCookies` receives a browser JSON-RPC error,
    fall back to per-cookie `Storage.setCookies(&[single])` (reusing `Param` so `cdp.rs` keeps
    its single `.expose()` site). Add `Cdp::get_cookie_keys()` calling `Storage.getCookies` and
    deserializing only `{ domain, name, path }` (discarding values during JSON parsing so values
    are never retained in memory). Intersect planned injections with the live jar before writing
    `cookies.json`, persist `expires` and `bound_hint` on `InjectedCookie`, and report any
    non-expired, non-device-bound cookie that failed to land (domain/name only, zero values).
  - **Single-connection live-jar drift self-healing & `--force` (`mod.rs`, `cli.rs`).** Reuse one
    `Cdp` connection per tick to probe the live jar before sending `SyncRequest`. If any
    non-expired, non-device-bound cookie recorded in `cookies.json` is missing from Chrome, or if
    `mxtp cookies sync --force` or a fresh `mxtp cookies launch` requested reconciliation, send
    `since: 0` without wiping `cookies.json` beforehand so the hub sends a full snapshot and
    `apply()` heals the jar in one pass. Because persistently dropped cookies are excluded from
    `cookies.json`, background ticks do not enter infinite full-pull loops.
- **Consequences.** `.google.com` and host-only `secure = false` cookies preserve exact
  `secure`, `sourceScheme`, and `sourcePort` semantics in Chromium; bad cookies never poison
  batches; missing or crash-wiped cookies self-heal automatically on the next tick or fresh
  launch; and zero cookie values are logged or retained by verification.

## 00XX · 2026-12-16 · Quiet bottom-left update button for Desktop and Hub
- **Context.** End users should never be sent to GitHub release pages, asked to inspect checksums,
  or required to hunt through **This machine** or **Settings** to keep Mixtape up to date. With
  `T-121a` adding the Hub self-updater (`GET /updates/status`, `GET /updates/version`,
  `POST /updates/check`, `POST /updates/apply`) and broadening Desktop updater IPC across paired
  non-artifact Hub pages, both Desktop and Hub updates can live behind a single calm bottom-left
  control matching T3 Code's update UX.
- **Decision.**
  - **Single bottom-left rail button & anchored popover (`crates/mixtape-web/templates/base.html`, `static/mixtape.css`, `static/mixtape.js`).**
    Remove the competing `This machine` rail dot (`data-desktop-update-dot`) and add a single
    bottom-left `#rail-update` control in `.rail-foot` that stays 100% `hidden` when Desktop, Hub,
    and staged machine builds are up to date. On owner Hub pages (never on `/a`, `/s`,
    `/board/preview`, or unauthenticated views), read `GET /updates/status` once on load and on
    throttled `/ui/events` ticks, and read Desktop status via `window.__MIXTAPE_DESKTOP__`
    (`getUpdateStatus`, `onUpdateStatusChanged`, `update-status-changed`, and
    `mixtape:desktop-update`). Surface calm states: `[↑] Update` (opens anchored popover),
    `[↑] Updating…` (`aria-busy`), `[↻] Restart to update` (accent button calling
    `restartToUpdate()` directly from any page), and `[↻] Restarting…` (polling
    `GET /updates/version` until the updated Hub answers, then reloading cleanly). Render all
    popover DOM strictly via `document.createElement` + `textContent` with zero inline styles
    (preserving `style-src 'self'` CSP), supporting expanded rail, collapsed icon-only rail
    (`html[data-rail-collapsed="true"]`), and mobile drawer (`<= 720px`) cleanly.
  - **Passkey-confirmed Hub updates & calm fallback copy (`crates/mixtape-web/src/edit/settings.rs`, `templates/{settings.html,desktop_this_machine.html}`, `static/this-machine.js`, `desktop/ui/{index.html,app.js}`).**
    Run fresh-tap passkey confirmation (`action: "hub_update"`, with Desktop browser hand-off
    fallback when no local passkey is enrolled) before `POST /updates/apply`. Surface
    `Mixtape Hub vX.Y.Z` + quiet **Check now** + **Update Hub** / **Stage updates** in
    **Settings → Updates** using only in-memory `s.hub_updater.status()` (keeping
    `the_light_pages_never_read_the_catalog` intact). Strip all "GitHub Releases" / "Release notes"
    links and plumbing jargon from **This machine → App updates**, **Settings → Updates**, and the
    unpaired Desktop strip, tucking CLI instructions inside collapsed `Advanced` disclosures.
- **Consequences.** Up-to-date users see zero update chrome anywhere in the sidebar; when an update
  is ready, Desktop, Hub, and staged machine rollouts share one quiet, zero-terminal, passkey-safe
  flow from the bottom-left corner across light/dark themes, collapsed rails, and phones.

## 00XX · 2026-12-20 · Phased Go stack modernization, safety gates, and two-process desktop
- **Context.** Phase 0 baseline measurements across Mixtape's Rust stack (~322k Rust LOC across 13
  workspace crates plus `desktop/`) showed severe local build, disk, and Desktop memory costs:
  - **Build & disk overhead:** ~32.9 GB of Rust `target/` directories across root + 11 worktrees on
    the Linux x86_64 dev/hub host and ~30.3 GB on the Linux ARM64 laptop (plus separate native CI and
    release builds on the macOS ARM64 host). Local `bash scripts/check.sh --fast` took **167.9 s**.
    Because each git worktree owns an isolated `target/`, parallel agent worktrees multiply disk
    and cold-compile costs.
  - **Live runtime footprint (baseline to preserve or beat):** `mxtp hub` ~22 MiB RSS, `mxtp wake`
    ~1.8 MiB RSS, and 6 running client processes totaling ~15.7 MiB PSS (`mxtp mcp-proxy` ~1.25 MiB
    PSS). By contrast, the single-process Tauri v2 Desktop app keeps WebView renderer, GPU, and
    network processes resident on hide-to-tray (~150–300+ MiB background RSS).
  - **Go 1.27 readiness:** Go's content-addressed `GOCACHE` and `GOMODCACHE` are shared safely
    across unlimited git worktrees (~0 MB per-worktree build artifacts, 0.5–3 s incremental checks),
    and Go `1.27.5` provides stdlib `crypto/mldsa` (FIPS 204), `crypto/mlkem`, `crypto/tls`
    `X25519MLKEM768` by default, completed `os.Root`, Green Tea GC, and the `goroutineleak`
    profiler.
- **Decision.** Modernize Mixtape incrementally from Rust to Go behind strict compile-time safety
  gates and golden wire/crypto compatibility suites, without disturbing existing Rust binaries,
  tests, or live installations until cutover:
  - **Pinned toolchain & compile-time safety gates (`mise.toml`, `go.mod`, `.golangci.yml`, `scripts/check-go.sh`, `scripts/check.sh`).**
    Pin `go = "1.27.5"`, `golangci-lint = "2.16.0"`, and
    `go:go.uber.org/nilaway/cmd/nilaway = "v0.0.0-20261219224529-b6c9e6a8ff7a"` in `mise.toml` with
    module `github.com/n0mahd/mixtape`. Enforce `gochecksumtype` (`default-signifies-exhaustive:
    false`, `//sumtype:decl`), `exhaustive` (`default-signifies-exhaustive: false`), `depguard`
    (blocking I/O, syscalls, and adapter imports from `internal/core`, mirroring
    `crates/mixtape-core/tests/suite/dependency_allowlist.rs`), `errcheck`, `errorlint`, `nilerr`,
    `nilnil`, `bodyclose`, `noctx`, `gosec`, `govet` (`shadow`), `staticcheck`, `revive`,
    `nilaway -include-pkgs=github.com/n0mahd/mixtape ./...`, and `go test -race -count=1 ./...`
    via `scripts/check-go.sh` (wired into `scripts/check.sh --go`, `--fast`, and `--full`).
  - **Phased migration plan (rollback via single-binary swap at every stage):**
    1. **Stage 0/1 — Toolchain, Safety Gates & `internal/safefs`/`internal/crypto` Golden Parity:**
       Land toolchain, linters, `internal/safefs`, and bidirectional Rust ↔ Go crypto/wire golden
       vectors.
    2. **Stage 2 — Pure Domain Core, Verifier, Harness Engine & Git Adapter:** Port `mixtape-core`,
       `mixtape-verify`, `mixtape-harness` (all 50 golden fixtures), and `mixtape-git` (`git` CLI
       + `cat-file --batch`), keeping `internal/core` strictly pure under `depguard`.
    3. **Stage 3 — `mxtp` Client, Daemon, Cookies, Overlays & Work Board:** Port `mixtape-client`
       to static `CGO_ENABLED=0` binaries cross-compiled for Linux/macOS x86_64 and ARM64, meeting
       <= 25 MiB idle daemon RSS.
    4. **Stage 4 — Hub, MCP Gateway & Web UI:** Port `mixtape-keystore`, `mixtape-signer`,
       `mixtape-tailscale` (`SO_PEERCRED`), `mixtape-gateway` (`bubblewrap` sandbox), `mixtape-web`
       (74 `html/template` views + build-time Brotli/gzip assets + BREACH gate), and `mixtape-hub`
       (tunnels/relay), passing the full Playwright E2E suite against real production-shape state
       at <= 45 MiB idle RSS.
    5. **Stage 5 — Two-Process Ultra-Light Desktop & `mixtape-passkey-helper`:** Adopt Option B
       (two-process split): a ~12–22 MiB resident pure-Go tray/daemon (`mixtape-desktop`,
       `CGO_ENABLED=0` D-Bus SNI on Linux and minimal `NSStatusItem` + `LocalAuthentication` /
       `Security` shim on macOS owning the control socket, pollers, updater checks, and passkey
       vault/Touch ID/Polkit) plus an on-demand WebView UI child (`mixtape-desktop-ui`) that exits
       completely to 0 MiB RSS on window close while preserving origin checks, `passkey-bridge.js`,
       and `/a`, `/s`, `/board/preview` IPC blocklists; rewrite Linux `mixtape-passkey-helper` as a
       static `CGO_ENABLED=0` Go binary with identical `PKEXEC_UID` + Polkit wire contracts.
    6. **Stage 6 — Live Cutover & Rust Retirement:** Only after multi-host live dogfooding and full
       E2E/visual verification, retire `crates/` and `desktop/Cargo.toml` and update living docs.
  - **Non-negotiable compatibility & security contracts:**
    - **Four live post-quantum cryptographic surfaces:** (1) hybrid `Ed25519 + FIPS 204 ML-DSA-87`
      delegated release signing (2624 B pubkey, 4691 B sig, context `mixtape-release-v1`) alongside
      classical `eddsa`; (2) pure `FIPS 204 ML-DSA-44` T3 overlay signing (empty context, 1334 B
      RFC 9881 DER SPKI wire format: 22 B prefix + 1312 B key); (3) `age` hybrid
      `ML-KEM-768 + X25519` (`age1pq1…` / `AGE-SECRET-KEY-PQ-1…`) for keystore and cookie vault
      with transparent legacy X25519 decryption, crash-safe upgrade, and `scrypt` backup bundles
      (while `mxtp` client never pulls in `age`, `scrypt`, or ML-KEM); and (4) post-quantum TLS
      `X25519MLKEM768`.
    - **Zero-reenrollment `passkeys.json` legacy adapter:** Hub reads existing `webauthn-rs 0.6`
      `passkeys.json` credentials cleanly so live hubs upgrade without re-enrolling passkeys.
    - **Signature & CBOR strictness parity:** Reject small-order Ed25519 public keys/points and
      non-canonical encodings (matching `ed25519-dalek` `verify_strict`), continue accepting high-S
      DER P-256 ECDSA assertions, and reject duplicate keys and trailing bytes in `COSE_Key` CBOR.
    - **Canonical JSON & config preservation:** Always encode hashed/signed manifests, delegations,
      and T3 overlay proof payloads with `SetEscapeHTML(false)` (matching `serde_json`), and
      preserve key order and comments when editing harness configs.
    - **Zero-CGO SQLite & WAL parity:** Never link CGO SQLite (`mattn/go-sqlite3`). Port the
      read-only pure B-tree + WAL parser for Chromium/Firefox cookie databases (zero write locks,
      zero `-shm` files) and keep invoking `sqlite3 -init /dev/null -bail -readonly -json` for
      multi-GiB T3 `statev2.sqlite`.
    - **`os.Root` + `internal/safefs` four containment invariants:** Encapsulate (1) intra-root
      symlink refusal (`Lstat` + `O_NOFOLLOW|O_NONBLOCK` + `(dev, ino)` equality + bounded reads),
      (2) atomic write-and-rename (`O_CREATE|O_EXCL` + `Sync` + `Rename`, keeping
      `.{name}.mixtape-{pid}-{n}` temp naming and macOS APFS rename-before-`0555`-seal order), (3)
      ancestor symlink checks above root directories, and (4) advisory `flock` locking.
    - **Explicit secret-handling policy:** Store all secret values in `[]byte` (never `string`),
      wipe promptly with `defer clear(buf)` + `runtime.KeepAlive`, mask formatting/serialization,
      and keep exposure sites tightly audited.
    - **Native Swift `ios/` wire parity:** Keep `ios/` in native SwiftUI + Safari Web Extension and
      preserve exact wire parity for `/api/pair`, `/api/cookies/policy`, `/api/cookies/sync`,
      `mixtape://pair`, Hub `/board` and `/` `WKWebView` routes, and the native passkey bridge.
- **Consequences.** New Go work runs alongside the intact Rust workspace with sub-second
  incremental feedback, zero per-worktree build bloat, enforced static null/sumtype/boundary
  safety gates, and a clear staged path to ~12–22 MiB background Desktop RSS while preserving
  existing live state, passkeys, PQ crypto, and iOS clients.

## 00XX · 2026-12-20 · Retire legacy Rust workspace after pure-Go cutover

- **Context.** With the pure-Go implementation of `mxtp` (client, hub, relay, MCP gateway,
  cookie sync, artifacts, live work board, and overlays in `cmd/mxtp/` + `internal/`) and
  the two-process Go desktop app (`desktop-go/`) at full functional, live-state, crypto,
  and E2E parity with the legacy Rust/Tauri workspace, maintaining two parallel stacks
  duplicated every fix, slowed local CI, and kept Cargo build artifacts on disk.
- **Decision.** Retire the legacy Rust workspace (`crates/`, `Cargo.toml`, `Cargo.lock`,
  `deny.toml`, `rust-toolchain.toml`, and Rust/Tauri files under `desktop/`), promote
  `desktop-go/` to `desktop/` (`github.com/n0mahd/mixtape/desktop`) while preserving
  `desktop/icons/` and `desktop/linux/`, migrate harness golden fixtures and `HARNESSES.md`
  into `internal/harness/`, and cut `scripts/check.sh`, `docs/build.mjs`, `deploy/`, `e2e/`,
  `.github/workflows/`, and the architecture map test (`internal/core/architecture_map_test.go`)
  over to pure Go (`CGO_ENABLED=0` static binaries for `mxtp`).
- **Consequences.** Full Rust history remains preserved in git at commit `bd4120a7` and
  release tag `v0.1.4`. Every local check (`scripts/check.sh --full`), E2E journey, installer
  test, and cross-platform `mxtp` build now runs on pure Go without Rust or `cargo`.

## 00XX · 2026-12-20 · Retire standalone Gemini CLI harness support

- **Context.** Google retired consumer/individual OAuth on standalone `gemini-cli` on
  2026-12-20, and Antigravity (`agy` / `~/.gemini/config/` / `~/.gemini/antigravity-cli/` /
  T3 Code isolated Antigravity profiles) replaces it as Mixtape's supported Google harness.
  Keeping `gemini-cli` (`gemini`, `~/.gemini/settings.json`, `~/.gemini/skills`,
  `~/.gemini/GEMINI.md`, `~/.gemini/tmp`) as an active harness adds dead UI choices,
  dead hook/switch formatters, and obsolete probes while live `clients.json`, older paired
  `mxtp` clients, and existing `Knowledge` TOML files (`hook.toml`, `mcp.toml`,
  `mixtape/placements.toml`) may still contain legacy `"gemini"` entries.
- **Decision.**
  - Remove `HarnessGemini` (`gemini` / `gemini-cli`) from active harness enums, layouts,
    hook/switch/MCP formatters (`internal/harness/hooks_gemini.go` and its 6 golden
    fixtures), Dreaming agents (`dream.AgentGemini`), Hub UI marks/labels, overlay agent
    lists, Desktop agent detection, E2E harness probes, and user docs while keeping
    Antigravity (`antigravity`, `~/.gemini/config/`, `~/.gemini/antigravity-cli/`, T3
    isolated profiles, and `PreInvocation` hooks) 100% intact.
  - Preserve zero-breakage upgrade compatibility via `kernel.IsRetiredHarness` (`"gemini"` /
    `"gemini-cli"`): `catalog.Report`, `OutsideSkill`, `HarnessFilter`, `Placement`,
    `InstructionSettings`, `HookManifest`, and the TOML parsers in `internal/store/`
    gracefully drop retired `"gemini"` entries while keeping `kernel.ParseHarnessKind`
    strict for unknown harness IDs (such as `"vim"`). Hooks whose `harnesses` list
    referenced only retired `"gemini"` load cleanly as `enabled = false` rather than
    widening to every active harness.
- **Consequences.** Live hubs with legacy `clients.json` or TOML configs and older paired
  clients posting `POST /api/report` upgrade without errors or machine unpairing, while
  newly configured hubs and UI flows surface only the 14 active harnesses (11 agents + 3
  hosts/MCP clients).

## 00XX · 2026-12-21 · Local-first browsing in Mixtape Desktop (amends 0116)

- **Context.** Decision 0116 consolidated Mixtape Desktop on the Hub web UI so users would
  not face two competing web apps. In daily use, however, opening Mixtape Desktop still
  required a network round trip to the Hub before rendering even read-only synced pages
  (`Home`, `Skills`, `Instructions`, `Memory`, `Hooks`, `MCP`, `Subagents`, `Artifacts`,
  `This machine`), and became unusable whenever the laptop was offline or the Hub was
  unreachable — even though `mxtp` already maintains verified read-only copies of those
  synced trees and mirrored artifacts on disk.
- **Decision.**
  - **Local-first default with seamless single-window Hub hand-off:** When paired, Mixtape
    Desktop opens read-only synced pages (`Home`, `Skills`, `Instructions`, `Memory`, `Hooks`,
    `MCP`, `Subagents`, `Artifacts`, `This machine`) directly from local synced files
    (`< 5 ms` warm render, 100% offline). Clicking a live-only page (`Board`, `Machines`,
    `Cookies`, `Settings`), any Edit/New/Manage action, or `?live=1` (**View live on Hub**)
    switches smoothly inside the same WebView window (zero `StopUI()` flash) to `HubOrigin`.
    If `HubOrigin` fails to load while offline or unreachable, Desktop renders a calm
    **Back to Local Mixtape** recovery card instead of a dead browser error.
  - **Process placement & RSS invariant:** `desktop/internal/localui` runs strictly inside
    the disposable `mixtape-desktop-ui` WebView child process, reusing shared read-only view
    builders in `internal/webviews/local_builders.go`. The resident `mixtape-desktop` daemon
    remains pure-Go static (`CGO_ENABLED=0` on Linux, `<= 22 MiB` idle RSS) with zero
    `localui`, `internal/store`, `internal/webviews`, or WebKit imports.
  - **Dual-loopback & IPC security boundaries:**
    - `localui` binds two distinct loopback listeners (`LocalOrigin` and `ArtifactOrigin` on
      `127.0.0.1:0`), each behind an independent 256-bit random `/<64-hex>` capability base,
      enforcing exact `Host` validation (`421`), `GET`/`HEAD`-only methods (`405`), and zero
      cookies.
    - `localui` reads `client.toml` through a byte-only allowlisted parser that never copies
      the machine `token` into a Go `string`, and opens mirrored artifacts read-only via
      `store.OpenArtifactMirrorReadOnly` so live `mxtp` sync staging directories are never
      touched or modified.
    - `ArtifactOrigin` serves mirrored artifacts with `Content-Security-Policy: sandbox`
      (without `allow-same-origin`) and is blocked from top-level navigation by
      `RESPONSE`-stage main-frame walls in both Linux WebKitGTK and macOS `WKWebView`
      (subframe previews only).
    - `mixtape-desktop-ui` registers its ephemeral `LocalOrigin` with the daemon via
      write-once `register_local_origin` IPC. Hub and LocalUI bridges use distinct 256-bit
      nonces (`BridgeNonce` vs `LocalBridgeNonce`, `desktop/internal/policy/local_bridge.js`),
      keeping passkey ceremonies and Hub-only controls strictly locked to `HubOrigin`.
    - When `mxtp` applies a new update, the daemon pushes `EventLocalSynced` so `localui`
      invalidates its snapshot cache and notifies `/ui/events` SSE subscribers for live
      in-place refresh.
  - **Scope of amendment:** Decision 0116 remains in force for all live Hub views, edits and
    mutations, and passkey ceremonies; local-first browsing serves only the initial read-only
    browsing surface inside Mixtape Desktop and does not re-introduce a separate competing UI.
- **Consequences.** Paired Mixtape Desktop opens instantaneously and stays browsable offline
  while preserving single-window Hub parity for edits, live pages, and passkeys, keeping
  closed-to-tray daemon RSS `<= 22 MiB` and isolating local previews behind strict origin,
  capability-path, and IPC nonce walls.

## 00XX · 2026-12-22 · Pluggable persistent Agent Workspaces (Phase 1 backup & visibility)

- **Context.** Alongside local coding harnesses (Claude Code, Codex, OpenCode, Pi,
  Antigravity, Cursor, etc.) and opt-in reusable Subagent prompts (`<knowledge>/agents/<name>.md`),
  owners increasingly run always-on persistent external agents (starting with OpenBot, with
  GrokBot and Muse following) that hold their own identity docs, instructions, long-term
  memory, channels, skills, and MCP server inventories. Users want those workspaces backed
  up in git, searchable alongside Global and Project scopes on the Hub and offline in Mixtape
  Desktop, and visible read-only to Dreaming — without Mixtape patching the external agent's
  runtime or risking credential leaks into git.
- **Decision.**
  - **Distinct domain concept:** Model persistent external agents separately from coding
    harnesses (`internal/harness`) and opt-in Subagents (`<knowledge>/agents/<name>.md`).
    Backed-up workspaces live in the Knowledge git repo under
    `<knowledge>/workspaces/<slug>/` (`workspace.toml` plus plain Markdown files such as
    `INSTRUCTIONS.md`, `SOUL.md`, `IDENTITY.md`, `USER.md`, `AGENTS.md`, `TOOLS.md`,
    `MEMORY.md`, `memory/*.md`, `channels/*.md`, `skills.md`, and sanitized `mcp-servers.md`).
  - **Out-of-git sync state & keystore-only credentials:** Keep mutable sync metadata
    (`last_sync_at`, `last_error`, `external_id`, file SHA-256 baselines, and conflict
    records) out of git in `<state>/agents/<slug>.json` (mode `0600`, atomic, symlink-refused
    via `internal/agents.FileStateStore`) so routine syncs never churn git history when files
    are unchanged. `workspace.toml` references optional auth tokens solely by Hub keystore key
    name (`secret_key`); raw credentials never enter git or sync state.
  - **Pure core + pluggable `Provider` architecture:** Place workspace config, bounded
    snapshot types, deterministic three-way reconciliation, and `StateStore` / `Provider`
    ports in pure `internal/core/agents/` (zero I/O, enforced by `depguard`), with provider
    adapters in `internal/agents/`. Ship **OpenBot** first in Phase 1 (`backup` mode,
    pull-only: `CanPull = true`, `CanPush = false`), while preserving the config/reconciler
    surface for future Phase 2 `two-way` sync.
  - **Security boundaries:**
    - **SSRF & cleartext HTTP guard:** Reject public cleartext `http://` URLs, URL userinfo,
      and link-local/cloud-metadata addresses; `allow_tailnet = true` permits cleartext
      `http://` strictly for Tailscale IP literals (`100.64.0.0/10` or `fd7a:115c:a1e0::/48`),
      while hostnames (including `*.ts.net`) always require `https://`.
    - **Read-only SQLite & symlink/sidecar refusal:** `internal/agents/openbot.go` opens
      `openbot.db` strictly read-only (`sqlite3 -init /dev/null -bail -readonly -json` with
      bounded stdout/timeout, zero CGO) and refuses symlinks on the database and its
      `-wal`, `-shm`, and `-journal` sidecars.
    - **Closed MCP metadata allowlist & fail-closed redaction:** Queries on
      `projection_mcp_servers` select only an explicit metadata allowlist (never
      `headers_json`, `env_json`, `args_json`, `headers`, `env`, `token`, `secret`, or
      `credentials`). Secret-shaped lines and PEM private keys are redacted fail-closed
      before commit, and raw secrets in workspace configs are refused.
    - **Non-echoing errors, scrubbing, and per-slug locking:** Hub `400` validation responses
      on `/agents` never echo secret-shaped form values back in HTML; rendered error messages
      pass through `webviews.SanitizeAgentError` (scrubbing secrets, control characters, URL
      userinfo, and local paths); sync, connect, and disconnect serialize per slug via
      `State.LockAgentWorkspace`.
    - **Offline Desktop parity without daemon bloat:** `desktop/internal/localui` serves
      read-only `/agents`, `/agents/{slug}`, and `Agents` scopes on `/instructions` and
      `/memory` inside the disposable `mixtape-desktop-ui` process, keeping the resident
      `mixtape-desktop` daemon pure-Go (`CGO_ENABLED=0` on Linux, zero `localui`/`store`/
      `webviews` imports).
  - **Zero-terminal UI + CLI + MCP parity:** Provide guided Hub UI connect/browse/disconnect
    flows (`/agents`, `/agents/{slug}`, grouped `Global / Projects / Agents` scope picker on
    `/instructions` and `/memory`, with CLI snippets tucked under collapsible Advanced / CLI
    disclosures), full CLI parity (`mxtp agents list|show|connect|sync|remove` plus opt-in
    `[[agents]]` daemon sync in `client.toml`), read-only Core MCP tools
    (`list_agent_workspaces`, `read_agent_workspace`, allowed under `mixtape:read`), and
    read-only visibility for Dreaming.
- **Consequences.** Persistent external agents integrate cleanly into Mixtape's git-backed
  Hub, offline Desktop reader, CLI, and MCP surface with strict secret isolation and zero
  runtime patching, while leaving a clean hexagonal seam for additional providers and future
  Phase 2 two-way sync.

## 00XX · 2026-12-22 · Scheduled Tasks and Routines Backup

- **Context.** Alongside skills, instructions, memory, hooks, MCP servers, and persistent
  external agent workspaces, owners increasingly maintain recurring scheduled tasks and
  automated routines (such as T3 Code `scheduled_tasks` and OpenBot routines) that encode
  high-value prompts, schedules, execution modes, model preferences, and gate scripts.
  Users want these routines backed up in Knowledge git history with strict secret isolation
  and non-executable script storage, without Mixtape patching T3 Code's runtime database or
  silently overwriting local hand-edits.
- **Decision.**
  - **Git-backed routine layout:** Store backed-up routines under
    `<knowledge>/routines/<slug>/` containing deterministic schema-v1 `routine.toml`,
    `PROMPT.md`, and optional non-executable (`0644`) `gate.sh`. Derive collision-resistant
    slugs deterministically (`<machine-slug>-<title-slug>-<short-id6>`, clamped to 64 chars).
  - **Pure core + adapter split:** Place routine domain types, strict schema-v1 TOML
    parsing/formatting, slug derivation, backup-only three-way reconciliation, and the
    `StateStore` port in pure `internal/core/routines/` (zero I/O, enforced by `depguard`),
    with out-of-git state persistence (`<stateDir>/routines/<source-key>.json`, mode `0600`)
    and the read-only T3 Code collector in `internal/routines/`, and symlink-refused catalog
    loading in `internal/store/routines.go`.
  - **Backup-only reconciliation & deletion safety:** `routines.Reconcile` preserves local
    hand-edits (`LocalDrift` when remote is unchanged, `Conflict` when both sides diverge or
    no baseline exists), never deletes git backups, and marks `RemoteRemoved` only when
    `CompleteInventory == true` (cleared on truncation at `LIMIT 501` or any fail-closed
    redaction omission). Every candidate write independently passes `secret.FirstLine` on
    `routine.toml`, `PROMPT.md`, and `gate.sh`, and attaches `scan.Scan` flags
    (`FormatMarkdown` on `PROMPT.md`, `FormatCode` on `gate.sh`).
  - **Strict closed SQL & JSON projection allowlists:** `internal/routines/t3_collector.go`
    opens `~/.t3/userdata/statev2.sqlite` read-only via `sqlite3 -init /dev/null -bail -readonly -json`
    with `PRAGMA query_only = ON`, symlink/sidecar refusal (`-wal`, `-shm`, `-journal`),
    bounded stdout/stderr/timeout, and immutable URI fallback only when all three sidecars
    are absent. It queries only an explicit 18-column allowlist on `scheduled_tasks` plus
    sanitized project titles/basenames from `projection_projects` — never querying
    `webhook_token`, `webhook_secret`, `last_run_error`, `last_run_webhook_delivery_id`,
    webhook/hook/trigger tables, or ephemeral run counters. JSON blobs decode into strict
    projection structs dropping unknown keys, reducing `schedule_json.signature` to boolean
    `has_signature` only, keeping `has_webhook_trigger` boolean only, and scrubbing `prompt`
    and `gate_script` through `secret.RedactFailClosed`.
- **Consequences.** T3 Code scheduled tasks and manual routines gain a deterministic,
  secret-safe, git-backed representation in Mixtape's store catalog with out-of-git sync
  baselines and clean hexagonal boundaries ready for Hub sync, CLI, and UI wiring.

## 00XX · 2026-12-22 · Agents Phase 2: Discovery, Direct Adapters, Migration, and Opt-In Two-Way Sync

- **Context.** Phase 1 introduced git-backed external agent workspaces under
  `<knowledge>/workspaces/<slug>/` with a read-only OpenBot SQLite/workspace collector in
  backup-only mode. Owners running multiple persistent agents across machines (OpenBot,
  Grok Build, and Muse) also need automatic zero-config discovery on paired machines,
  direct local adapters for Grok Build and Muse, safe cross-platform migration (including
  promoting workspace routines into Mixtape Global schema-v1 routines) and deterministic
  portable bundle exports, and a pure reconciliation/confirmation foundation for opt-in
  two-way sync with explicit conflict resolution.
- **Decision.**
  - **Pure core discovery, migration, and conflict/push primitives (`internal/core/agents/`):**
    - Add bounded `DiscoveredAgent` metadata + aggregate counts (`MaxDiscoveredAgentsPerMachine = 32`),
      `SanitizeDiscoveredAgents` (control-char stripping, secret scrubbing via `secret.FirstLine`
      and `secret.LooksLikeSecret`, deterministic dedupe/sort/cap), and `DeriveWorkspaceSlug`
      for collision-free slug assignment.
    - Add `PlanMigration` supporting all four targets (`openbot`, `grokbot`, `muse`, and
      `mixtape-global`), `copy` and `move` modes, per-category selection (`instructions`,
      `skills`, `memory`, `routines`, `mcp`), plain-English `exact`/`adapted`/`relink`
      compatibility items, deterministic `PlanHash` (SHA-256), mandatory `secret.FirstLine`
      refusal into `SecretBlocks`, `scan.Scan` flagging, and non-executable (`0644`) file
      markers. `mixtape-global` emits valid `internal/core/routines` schema-v1 `routine.toml`
      + `PROMPT.md` files (disabled by default until reviewed).
    - Add `PortableBundleManifest` / `PlanPortableBundle` and streaming deterministic
      `WritePortableBundleZip` in `internal/agents/bundle.go` (fixed UTC timestamps, `0644`
      regular modes, safe path checks, independent `secret.FirstLine` guard on every entry).
    - Extend `reconcile.go` and `port.go` with `Discoverer`, `ConflictChoice`
      (`keep-local` / `keep-remote`), `ApplyConflictResolution`, and `BuildPushConfirmation`
      (deterministic SHA-256 `PlanHash` over sorted `ActionPushRemote` entries).
  - **Discovery heartbeat & direct local adapters (`internal/agents/`, `internal/client/`, `internal/core/catalog/`):**
    - Extend `catalog.Report` with `AgentsDiscovered` (`agents_discovered`) populated during
      `RunPassWarm` by `BuildDiscoveredAgents` (symlink-refused, bounded, never failing a pass).
    - Extend `OpenBotProvider` with read-only `DiscoverOpenBotAgents` (metadata + `COUNT(*)`
      aggregates only, zero prompt/memory body reads, symlink + `-wal`/`-shm`/`-journal`
      refusal) and a strict non-secret `agent_json` allowlist fallback in `projection_agents`.
    - Add `GrokBotLocalProvider` (`~/.grok/`) and `MuseLocalProvider` (`~/.config/muse/` +
      optional `~/.local/share/muse/skills/`) via `safefs.OpenRootNoSymlinkAncestors`,
      hard-excluding credentials, sockets, tracing logs, session JSONL files, env/header/token
      keys, and symlinks, scrubbing all collected Markdown via `secret.RedactFailClosed`, and
      restricting opt-in `Push` strictly to managed Markdown paths (`AGENTS.md`, `memory/*.md`,
      plus `rules/*.md` for GrokBot) with `secret.FirstLine` refusal, symlink refusal, optional
      `replaced/` backups, and `safefs.WriteAtomicUnder` (`0644`).
    - Dispatch `openbot`, `grokbot`, and `muse` backup collectors in `internal/client/agents.go`
      (keeping daemon sync backup-only until dual-consent push wiring lands in a follow-up slice).
- **Consequences.** Mixtape gains a pure, deterministic core and symlink-hardened local
  adapters for multi-provider agent discovery, backup, migration, portable export, and
  opt-in managed Markdown push without compromising core purity, secret isolation, or
  non-executable file invariants.

## 00XX · 2026-12-22 · Headless cookie sink and cookie-blind browser MCP

- **Context.** Headless agent hosts and containers need to launch Mixtape's cookie-sink
  Chromium browser (including Ardia) without a display server and expose signed-in browsing
  to AI agents without handing agents raw CDP access (which would allow arbitrary
  `Runtime.evaluate` JavaScript execution, `Network.getCookies` / `Storage.getCookies`
  cookie exfiltration, navigation to off-allowlist or internal addresses, or access to the
  Mixtape Hub).
- **Decision.**
  - **Ardia + headless sink launching (`internal/cookies/launch.go`, `internal/client/admin.go`):**
    - Add `BrowserArdia` to `linuxChromiumBins` (`ardia`), `macosChromiumApps`
      (`Ardia.app/Contents/MacOS/Ardia`), and the tail of `chromiumSearchOrder` (after
      Chrome, Chromium, Brave, Edge so default preference is preserved unless `--browser ardia`
      or configured).
    - Add `Headless` and `NoSandbox` options to `LaunchOptions` and `--headless` /
      `--no-sandbox` flags to `mxtp cookies launch`. `--headless` passes `--headless=new`,
      `--disable-gpu`, and `--disable-dev-shm-usage`. `--no-sandbox` is strictly opt-in for
      Linux containers and is never passed by default.
  - **Pure-Go cookie-blind browser MCP server (`internal/cookies/browser_mcp.go`, `mxtp cookies browser-mcp`):**
    - Serve a closed 8-tool MCP surface (`browser_navigate`, `browser_snapshot`,
      `browser_click`, `browser_fill`, `browser_press_key`, `browser_scroll`,
      `browser_screenshot`, `browser_status`) over stdio (default) or HTTP (`--listen`).
    - Enforce a closed 17-method CDP allowlist strictly within `Target` (including
      `Target.closeTarget` for popup cleanup), `Page` (excluding `Page.getResourceContent`),
      `Accessibility`, `DOM`, and `Input` over UID-checked loopback CDP (`ConnectCDP` /
      `CheckCDPOwner`). `Runtime.*`, `Network.*`, `Storage.*`, `Debugger.*`, and
      `Page.getResourceContent` are structurally forbidden.
    - Enforce the live Mixtape allowlist directly from `<stateDir>/cookies.json` via
      symlink-refused `os.Lstat` (mtime + size + inode) on every tool call so revocations
      take effect immediately without restart. Require `https://` without userinfo, refuse
      non-public/blocked IP literals and DNS resolutions (loopback, RFC1918, ULA,
      link-local, Tailscale `100.64.0.0/10` and `fd7a:115c:a1e0::/48`, unspecified
      `0.0.0.0/8` / `::`, multicast, stripping IPv6 zone IDs before prefix checks), and
      unconditionally block the Mixtape Hub host.
    - Check both `Page.getFrameTree` and `Target.getTargetInfo` URLs before every action
      and immediately after navigation, clicks, or `Enter`: any off-allowlist redirect,
      URL mismatch, cancelled post-navigation wait, or live domain revocation resets the
      tab to `about:blank` using a non-cancelled cleanup context and closes any spawned
      non-tracked `type == "page"` popup targets via `Target.closeTarget`.
    - Fail closed on password redaction (`[redacted]`) via AX properties, `textbox`/`textField`
      DOM `type="password"` checks (redacting on `DOM.describeNode` errors or past the
      32-check budget), and recursive subtree propagation across child `StaticText` /
      `InlineTextBox` nodes; scrub node fields individually via `secret.RedactFailClosed`
      (failing closed to `[REDACTED]` on ambiguous inputs), never echo filled text back,
      and strip query/fragment strings from returned URLs.
    - Fail closed on HTTP transport: non-loopback `--listen` requires `--auth-token-file`
      (opened once with `O_NOFOLLOW|O_NONBLOCK`, `f.Stat()` regular/`0600` max/size-capped,
      guarded by `authMu` with constant-time Bearer compare and `503` after `Close()`),
      any `Origin` header (even empty) returns `403 Forbidden`, loopback/unauthenticated
      requests validate `Host` against `127.0.0.1` / `::1` / `localhost`, and request
      bodies are capped at 1 MiB with explicit server timeouts.
- **Consequences.** Agents on headless hosts and isolated containers can interact with
  owner-allowlisted signed-in sites through a small, auditable pure-Go MCP server while
  cookies remain blind, arbitrary JS execution stays impossible, and hub revocations cut
  off active tabs immediately.

## 00XX · 2026-12-22 · Custom code-backed hooks

- **Context.** Standard Mixtape hooks bind one script to one static lifecycle event
  (`event = "pre-tool-use"`), which works well for simple single-event rules but forces
  authors who want dynamic logic in code (or lifecycle-only hooks across `session-start`,
  `user-prompt`, and `stop` without touching tool-use events) to duplicate manifests and
  scripts across multiple hook folders.
- **Decision.**
  - **Two hook modes (`internal/core/catalog/hook.go`, `internal/store/hook_files.go`):**
    - Add `HookMode` (`"standard"` default, `"custom"`) and `events = [...]` on
      `HookManifest` / `hook.toml`. Standard hooks remain 100% backward-compatible with
      single `event = "..."` and omit `mode`.
    - Custom (code) hooks set `mode = "custom"` and `events = [...]` (1 to 5 unique
      canonical events in canonical display order, with zero requirement to include a
      tool-use event), forbid `event` and `replaces`, and permit an optional `matcher`
      only when `pre-tool-use` or `post-tool-use` is listed in `events`.
  - **Uniform event environment variable & per-event harness emission (`internal/harness/`,
    `internal/client/`):**
    - `ReadDesired` expands each enabled hook over `EffectiveEvents()`, setting
      `PassEventEnv = hk.Manifest.IsCustom()` and attaching `Matcher` strictly to events
      where `TakesMatcher()` is true (never to `session-start`, `user-prompt`, or `stop`).
    - Harness writers prefix custom hook commands with `MIXTAPE_HOOK_EVENT=<event-id>`
      across Claude Code, Codex, Grok Build, Antigravity, and Copilot CLI so one script
      branches cleanly on the triggering event and exits silently (`exit 0`, no output)
      with zero token overhead when nothing applies.
    - Grok/Claude deduplication matches `(Name, Event)` pairs, and `countManagedHooks`
      counts distinct managed hook slugs across every harness so a custom hook subscribed
      to multiple events reports as one hook.
  - **Hub API, Core MCP, Web UI, and offline Desktop parity (`internal/hubapi/`,
    `internal/web/`, `internal/webviews/`, `desktop/internal/localui/`):**
    - `propose_hook` and `PUT /api/admin/hooks/global/{name}` accept optional `mode` and
      `events` while enforcing the same Standard vs. Custom validation rules; `list_hooks`
      and `read_hook` return `mode` and `events` for custom hooks (keeping `event` for
      standard hooks); approving a custom hook proposal preserves `mode` and `events`
      for both enabled and paused approvals.
    - The hook editor (`hook_form.html`) adds a **Standard | Custom (code)** segmented
      toggle (`name="hook_mode"`) under **When it runs** with progressive enhancement
      under strict CSP (CSS `:has()` + delegated `mixtape.js` starter script fill), and
      `/hooks`, pending hook proposals, and offline Desktop `localui` display a subtle
      `Custom` badge and plain-English `When` labels.
- **Consequences.** Owners and agents can author one code-backed hook that handles
  dynamic logic across any subset of lifecycle events — including pure non-tool lifecycle
  hooks — with uniform `MIXTAPE_HOOK_EVENT` dispatch, zero silent-exit token overhead,
  accurate managed-hook counts, and unchanged behavior for existing standard hooks.

## 00XX · 2026-12-24 · Retire opt-in Subagents feature

- **Context.** Mixtape previously shipped an opt-in **Subagents** feature (`Settings →
  Subagents`, `<knowledge>/agents/<name>.md`, `/subagents*`, `/api/admin/subagents*`,
  `mxtp subagents`, 4 Core MCP tools, and harness rendering into `~/.{claude,codex,grok,config/opencode}/agents/`)
  that stayed off by default and unused in live setups, while persistent external **Agent
  Workspaces** (`/agents`, `<knowledge>/workspaces/<slug>/`) and reusable **Skills** +
  **Slash Commands** cover active workflows cleanly. Keeping Subagents alive added dead
  routes, templates, MCP tools, overlay tabs, Desktop routes, and conceptual confusion
  between Subagents and persistent Agents.
- **Decision.**
  - **Full removal across every Mixtape layer:** Remove `DefAgent`, `OutsideSubagentSummary`,
    `AgentsFromMixtape`, `SubagentsOutside`, `KeepSubagent`/`KeepAgent`, `ProposalSubagent`,
    `AgentDirs`, `ReachAgents`, `DefKindAgent`, `AgentFormat`, `DefFormatCodex`,
    `internal/store/subagents.go`, `internal/client/subagent_return.go`, `mxtp subagents`,
    the 3 `/api/admin/subagents*` routes, the 4 Core MCP tools (`list_subagents`,
    `read_subagent`, `upsert_subagent`, `delete_subagent`), the 12 `/subagents*` /
    `/import/subagent*` / `/settings/subagents` Hub web routes, `views_subagents.go` and its
    4 HTML templates, Desktop `localui` `/subagents*` routes and IPC allowlists, and T3/Herdr
    overlay `/subagents*` endpoints and tabs.
  - **Preserve unrelated boundaries:** Keep Live Work Board child-thread telemetry
    (`subagent_counts`, `SubagentsLabel`), Claude Code transcript session counting
    (`isClaudeSubagentJSONL`, `~/.claude/projects/*/*/subagents/**/*.jsonl`), Grok hook
    event documentation (`SubagentStart`/`Stop`), and shared slash command syncing
    (`DefCommand`, `DefKindCommand`, `<knowledge>/commands/<name>.md`) 100% intact.
  - **Zero-breakage rolling-upgrade & disk-safety contract:**
    - `settings.json` and `PATCH /api/admin/settings` silently ignore legacy
      `"subagents": true|false` and strip it on next save.
    - `clients.json` and `POST /api/report` silently ignore legacy `agents_from_mixtape`
      and `subagents_outside` and strip them on persist.
    - `OpenProposals` (`proposals.json`) skips any persisted legacy `"kind":"subagent"`
      entry on boot without dropping valid proposals, while live `POST /api/proposals`
      returns `400 Bad Request`.
    - `mixtape/placements.toml` / `Keep` ignores legacy `[agent.*]` / `[agents.*]` tables
      and `subagent:*` / `agent:*` keep entries and strips them on rewrite; Desktop
      `localui` ignores unknown `subagents` keys in `mixtape/settings.toml`.
    - Because `mxtp` no longer plans or touches `agents/` directories, any existing
      `<knowledge>/agents/`, `<knowledge>/subagents/`, or
      `~/.{claude,codex,grok,config/opencode}/agents/` files remain completely untouched on
      disk.
- **Consequences.** Mixtape's UI, CLI, Core MCP surface (42 tools), Desktop app, and
  overlays are simpler and free of the Agents-vs-Subagents naming overlap, while existing
  hubs and older paired clients upgrade cleanly without errors or touching user files.

## 00XX · 2026-12-25 · Universal cross-platform low-RAM Desktop engine, hibernation, and zero-leak frontend

- **Context.** Mixtape Desktop's two-process architecture already keeps closed-to-tray
  daemon RSS `<= 22 MiB`, but an open background Hub window left on another workspace or
  macOS Space kept WebKitGTK 4.1 (`WebKitWebProcess` + `WebKitNetworkProcess`) or macOS
  `WKWebView` renderer/JIT/GPU/cache memory resident indefinitely alongside unbounded Go
  helper allocations, 2-second `localui` project polling, and 15-second Hub reachability
  probes. On Linux across diverse GPUs (Wayland/X11, NVIDIA/AMD/Intel/VM), WebKitGTK's
  DMABUF renderer, DFG/FTL JavaScriptCore JIT tiers, and multi-arena glibc heap pools also
  inflated RSS and risked hangs on GPU/driver edge cases.
- **Decision.**
  - **Linux WebKitGTK 4.1 memory & stability diet (`desktop/internal/app/daemon.go`,
    `desktop/internal/webview/webview_linux.go`):**
    - Inject default low-RAM/cross-GPU env vars when spawning `mixtape-desktop-ui` on
      Linux ONLY when unset in the inherited environment (preserving explicit user
      overrides): `WEBKIT_DISABLE_DMABUF_RENDERER=1`, `JSC_useDFGJIT=0`, `JSC_useFTLJIT=0`,
      `MALLOC_ARENA_MAX=2`, and
      `GLIBC_TUNABLES=glibc.malloc.trim_threshold=4194304:glibc.malloc.mmap_threshold=2097152`.
    - Configure `WebKitMemoryPressureSettings` globally for `NetworkProcess` (`32 MiB`,
      `0.60`/`0.80`, `30s`, `kill=0`) before creating any data manager, use an ephemeral
      `WebKitWebsiteDataManager` for `ModeMain`/`ModePasskeyPrompt` and a persistent one
      rooted under `mixtape-desktop` for `ModeHub` (preserving `0600` `cookies.sqlite`),
      construct a dedicated `WebKitWebContext` with `WebProcess` pressure settings
      (`96 MiB`, `0.60`/`0.80`, `15s`, `kill=0`), `WEBKIT_CACHE_MODEL_DOCUMENT_VIEWER`,
      spell-checking off, page-cache off, hardware acceleration off by default (opt-in via
      `MIXTAPE_WEBKIT_HW_ACCEL=1`), and unused WebCore subsystems (`WebGL`, `WebRTC`,
      `EME`, `MSE`, `MediaStream`, accelerated 2D canvas, WebSQL, AppCache, `WebAudio`)
      disabled while keeping standard 2D `<canvas>` and `<video>`/`<audio>`.
    - Add an unresponsive-renderer watchdog on `notify::is-web-process-responsive`
      (12-second grace, rate-limited to 2 auto-recoveries per 60s before showing recovery
      HTML, suppressed while hibernated).
  - **macOS `WKWebView` diet (`desktop/internal/webview/webview_darwin.m`):**
    - Attach `[WKWebsiteDataStore nonPersistentDataStore]` for `ModeMain` and
      `ModePasskeyPrompt` while keeping `defaultDataStore` for `ModeHub` session cookies,
      bound `[NSURLCache sharedURLCache]` to `4 MiB` memory / `16 MiB` disk, and purge
      only `WKWebsiteDataTypeMemoryCache` and `WKWebsiteDataTypeDiskCache` on idle or
      hibernation (never touching cookies or auth storage).
  - **Universal two-stage background hibernation (`desktop/internal/webview/`):**
    - Applies to `ModeHub` only (configurable via `MIXTAPE_IDLE_SECS`, default `30`, and
      `MIXTAPE_HIBERNATE_SECS`, default `300`; `0` disables either stage).
    - **Stage 1 (Soft Idle):** After 30s unfocused/occluded, sets
      `document.documentElement.dataset.windowIdle = "1"`, dispatches
      `mixtape:window-idle`, and notifies Go (`OnWindowIdle(true)`) to pause `localui`
      polling, shrink `ReadCache`, and pause `hubReachability` probes.
    - **Stage 2 (Deep Hibernation):** After 300s unfocused/occluded, checks
      `__MIXTAPE_PASSKEY_BUSY__`, `__MIXTAPE_HAS_UNSAVED_STATE__()`, and
      `__MIXTAPE_DESKTOP_FORM_DIRTY__()` first (skipping and re-checking if busy), then
      strictly validates the trusted native WebView URL against allowed top-frame origins
      (never trusting page JS URLs) alongside `{scrollX, scrollY}`, destroys Linux's
      `WebKitWebView` & `WebKitWebContext` so both `WebKitWebProcess` and
      `WebKitNetworkProcess` exit (with `webkit_web_context_clear_cache` + `malloc_trim(0)`)
      or releases macOS's `WKWebView` while keeping `NSWindow` intact on its Space, and
      calls `runtime.GC(); debug.FreeOSMemory()`. Focus, visibility return, or
      `Navigate`/`Focus`/`Reload` cancels pending hibernation, exits Soft Idle, wakes
      instantly without double-loading, and restores scroll position once on load finish.
  - **Go helper & IPC bridge diet (`desktop/cmd/mixtape-desktop-ui/`,
    `desktop/internal/localui/`, `desktop/internal/policy/`,
    `internal/webviews/assets.go`):**
    - Set `debug.SetGCPercent(25)`, `debug.SetMemoryLimit(16 << 20)`, and
      `webviews.SetPrecompressAssets(false)` in `mixtape-desktop-ui` (Hub default stays
      `true`).
    - Bound `localui`'s `ReadCache` (`512` scans / `512` files / `256` trees, shrunk on
      idle), back off `watchLoop()` from `2s` to `30s` with zero `~/Projects` git polling
      when 0 SSE subscribers exist, pause completely while idle, and align pending IPC
      safety timeouts in `bridge.js`, `local_bridge.js`, and `main_bridge.js` (`60s` for
      fast RPCs, `330s` `> 310s` for long-running RPCs, and no timeout for interactive
      user-prompt methods `passkey_create`, `passkey_get`, and
      `install_linux_passkey_helper`).
- **Consequences.** Closed-to-tray `mixtape-desktop` remains pure-Go (`CGO_ENABLED=0` on
  Linux, `<= 22 MiB` RSS), open Hub windows run leaner across Linux and macOS without
  GPU/JIT blowups, and Stage 2 exits both WebProcess and NetworkProcess (`0 MiB`) while
  dropping remaining UI host private anonymous heap (`Pss_Anon`) well under `60 MiB`
  (`26.5 MiB` measured, alongside ~73 MiB clean shared library `Pss_File` while `GtkWindow`
  remains open) and restoring warmly to the validated native URL and scroll position on
  return.

## 00XX · 2026-12-25 · Zero-WebKit native passkey PIN modal and slim idle desktop daemon

- **Context.** Even after the two-process desktop split and two-stage Hub hibernation,
  unlocking a Tier B encrypted passkey vault spawned `mixtape-desktop-ui` with a full
  `WebKitWebView` / `WKWebView` plus an embedded loopback HTTP server just to render a
  2-field PIN modal (`ModePasskeyPrompt`). Meanwhile, the resident `mixtape-desktop`
  daemon still ran a fixed 15-second `mxtp status --json` tray poller while closed and
  idle, allocated autoreleased `NSString` instances on Go CGo threads in macOS
  `mixtapeTrayUpdate` without an `@autoreleasepool` (leaking memory over long uptimes),
  left macOS's default `NSURLCache` active in the tray daemon, and used a `24 MiB` /
  `GOGC=30` Go GC target.
- **Decision.**
  - **Zero-WebKit native passkey PIN modal (`desktop/internal/webview/prompt.go`,
    `desktop/internal/webview/prompt_linux.go`,
    `desktop/internal/webview/prompt_darwin.go`,
    `desktop/internal/webview/prompt_darwin.m`,
    `desktop/internal/webview/prompt_other.go`,
    `desktop/cmd/mixtape-desktop-ui/main.go`, `desktop/internal/app/daemon.go`):**
    - In `policy.ModePasskeyPrompt`, `mixtape-desktop-ui` dispatches directly to
      `webview.RunPasskeyPrompt` without instantiating `WebKitWebView`,
      `WebKitWebContext`, `WKWebView`, or `localui`.
    - Linux renders a pure-GTK3 dialog (`GtkWindow`, `GtkEntry` masked password fields,
      `GtkCssProvider` Mixtape dark/light palette), overwriting and clearing
      `GtkEntryBuffer` contents before freeing/exiting and zeroing all Go `[]byte` PIN
      buffers and marshaled JSON IPC payloads.
    - macOS renders a pure-AppKit `NSPanel` (`NSSecureTextField`, `NSFloatingWindowLevel`,
      dark/light `NSAppearance`, zero-capacity `NSURLCache`), clearing `stringValue` on
      submit/cancel/close and wrapping every CGo entry point in `@autoreleasepool`.
    - The daemon keeps `policy.VerifyMethodOriginForMode` origin confinement intact using
      a loopback-safe synthetic `MainOrigin` (`http://127.0.0.1:1`) over the existing
      authenticated Unix-socket IPC (`passkey_prompt_info`, `passkey_prompt_submit`,
      `passkey_prompt_cancel`) without spawning an unused HTTP server.
  - **Slim idle daemon footprint (`desktop/internal/tray/tray.go`,
    `desktop/internal/tray/tray_linux.go`, `desktop/internal/tray/tray_darwin.go`,
    `desktop/internal/tray/tray_darwin.m`, `desktop/internal/passkey/darwin_touchid.m`,
    `desktop/cmd/mixtape-desktop/main.go`, `desktop/internal/app/daemon.go`):**
    - Wrap all macOS tray and Touch ID CGo entry points and dispatch blocks in
      `@autoreleasepool` and install a zero-capacity `NSURLCache` on macOS tray start.
    - Deduplicate no-op `tray.MenuState` updates via comparable struct equality across
      both `Daemon.RefreshTray` and native Linux D-Bus / macOS AppKit `tray.Handle`
      implementations (including `ReloadEnabled`) to prevent redundant main-thread wakeups.
    - Tighten `mixtape-desktop` resident Go GC to `GOGC=25` and `GOMEMLIMIT=16 MiB`
      (keeping `runtime.GC(); debug.FreeOSMemory()` after UI child exit).
    - Adapt `Daemon.StartPollers` to back off the `15s` `RefreshTray` poller to `60s`
      when no UI window is open and the last tray status was healthy/idle, while keeping
      `15s` when a UI window is open or status is unhealthy/syncing and triggering an
      immediate refresh on window open, sync, or tray actions.
- **Consequences.** Tier B passkey PIN prompts spawn `0` `WebKitWebProcess` and `0`
  `WebKitNetworkProcess` subprocesses with no unused loopback HTTP server, macOS idle
  tray autorelease leaks are eliminated, and closed-to-tray background wakeups drop 4×
  when healthy and idle while keeping `mixtape-desktop` strictly `CGO_ENABLED=0` on Linux.

## 00XX · 2026-12-26 · Shared UI Model & Pure-Go Native Desktop UI

- **Context.** Mixtape Desktop's WebView-based UI split browsing into a "Local" mode
  with `"View live on Hub"`, `"Edit on Hub"`, and `"Manage on Hub"` hand-off links that
  confused users and duplicated layout/token definitions across CSS and desktop code,
  while open WebKit windows still carried heavy multi-process memory overhead.
- **Decision.**
  - Introduce a pure, zero-I/O `internal/core/ui/` package (strictly compliant with
    `depguard` `core-purity`) as the single source of truth shared by Mixtape Hub web
    views and the upcoming pure-Go native Desktop UI:
    - Embedded Tactile Studio Light & Dark color/stripe/layout tokens (`tokens.json` +
      `DefaultTokens()` + `HexColor()`), guarded against drift by
      `internal/webviews/tokens_parity_test.go` against `internal/webviews/static/mixtape.css`.
    - Unified, JSON-serializable declarative component models (`Screen`, `Shell`,
      `AuthState`, `Section`, `Form`, `BoardScreen`, etc.) with unified passkey/edit-unlock
      state and zero Local-vs-Live mode fields.
    - Canonical 14-surface route registry with multi-pass traversal/scheme validation
      (`IsSafeRoute` / `NormalizeRoute`) and a zero-I/O safe Markdown block parser
      (`ParseMarkdown`, refusing `javascript:`/`data:`/`vbscript:` links).
  - Remove the confusing `"View live on Hub"` footer link (`Page.LiveHref`,
    `a[data-live-href]` in `base.html` and `mixtape.js`) and `"Edit on Hub"` /
    `"Manage on Hub"` split-mode copy from `internal/webviews/`.
- **Consequences.** Web Hub and native Pure-Go Desktop share one verified Tactile Studio
  token contract and declarative screen vocabulary, cannot drift visually, and present one
  unified editing model without split-mode `"View live on Hub"` confusion.

## 00XX · 2026-12-27 · Self-hosted remote access tunnels & one-time passkey recovery codes

- **Context.** Standalone `auth = "passkey"` Hubs need a zero-terminal way to connect to a
  stable HTTPS address (for WebAuthn passkeys and iOS/Desktop pairing) and a safe way for
  owners to recover access if they lose all passkey devices, without introducing any
  Mixtape-hosted cloud service or weakening passkey security boundaries.
- **Decision.**
  - **100% self-hosted Remote access (no Mixtape-hosted relay):** Settings → Remote access
    renders a calm `"Connected via Tailscale"` status row on Tailscale Hubs (zero tunnel
    forms) and, on `auth = "passkey"` Hubs, supports strictly **Cloudflare Named Tunnel**
    (`cloudflared`) and the user's own **Self-hosted Mixtape Relay** (`relay`).
  - **Fresh-tap config, 1-click disconnect, write-only tokens:** Applying or updating tunnel
    config (`POST /settings/tunnel` and `/api/ui/action` `tunnel_apply`) strictly requires a
    fresh passkey tap (`ConfirmTunnelConfig`), reads tokens into wiped `[]byte` buffers, and
    never echoes tokens back. Disconnecting (`POST /settings/tunnel/disconnect` and
    `tunnel_disconnect`) requires signed-in session + CSRF only so external exposure can be
    cut immediately.
  - **Printable one-time recovery codes:** Settings → Recovery codes surfaces secret-free
    counts from `signer.RecoveryCodeStatus(stateDir)` (`"6 of 6 codes remaining"` or
    `"Not set up yet"`), gates Generate/Rotate (`ConfirmRecoveryGenerate`) and Revoke
    (`ConfirmRecoveryRevoke`) behind fresh passkey taps across both Web Hub and
    `/api/ui/action`, returns generated codes once with `Cache-Control: no-store` and
    `NoCompress`, and redeems codes strictly to a single-use 15-minute `/setup/<token>` link.
- **Consequences.** Web Hub and Mixtape Desktop share 1:1 Settings parity for both Remote
  access and Recovery codes (enforced by `TestParitySettingsRemoteAccessAndRecovery` and
  `TestUIAPITunnelAndRecoveryActions`), Mixtape stays strictly self-hosted, and owners have
  both zero-terminal remote access and offline passkey recovery.

## 00XX · 2026-12-27 · Native Desktop In-App Send Update Review Sheet & Signing Modal

- **Context.** Mixtape Desktop previously handled `send_update` (`403 passkey_required` with
  `send_review_url`) by opening the user's system browser, even when a local Desktop passkey
  (macOS Touch ID / Secure Enclave, Linux Polkit fingerprint/password helper, or encrypted
  PIN vault) was already enrolled. Users updating `mxtp` builds, rotating passkeys, or sending
  paused updates had to leave the native app.
- **Decision.**
  - Extend `desktop/internal/nativeui/hubclient.go` with `StartSend` (`POST /send/start`),
    `FetchSendReview` (`GET /api/ui/send/review/{id}`), and `FinishSend` (`POST /send/finish`,
    sending snake_case `internal/crypto.Assertion`), backed by fail-closed `/send/review/<token>`
    path and token validators (`ExtractSendReviewID`, `ValidateSendReviewID`).
  - Add a native Gio review sheet and signing modal (`desktop/internal/nativeui/send_review_modal.go`)
    wired through `authGen`-guarded ceremonies in `desktop/internal/nativeui/app.go`:
    - Preserves the mandatory server-side review-before-sign security gate by fetching
      `GET /api/ui/send/review/{id}` (setting `pr.shown = true`) whenever `needsLook()` is
      true before requesting a signing challenge via `POST /send/start` (`pending`).
    - Renders the update number, spaced 4-byte hex verification code, and bounded scrollable
      change cards (Client builds, Passkeys, Hooks with `Not runnable` pills and bounded diff
      previews, MCP servers, Content-scanner flags, and Other changes) so large updates never
      overflow or thrash Gio's text shaper LRU.
    - Signs directly in-app with the active local Desktop passkey backend (`Touch ID`,
      `Fingerprint`, or `Passkey PIN`), offers 1-click `Enroll this device` when no local
      credential is enrolled, keeps quiet browser fallback (`Open in browser` / `Review & sign
      in browser`) for hardware YubiKeys and phone passkeys or network errors, and settles
      cleanly on `ErrPasskeyCancelled` with zero error loop or surprise browser popup.
- **Consequences.** Owners can review and cryptographically sign updates end-to-end inside
  Mixtape Desktop without touching a browser or terminal, while keeping the review-before-sign
  invariant and browser fallback intact.

## 00XX · 2026-12-28 · Offline Ed25519 release signing (OpenSSH SSHSIG)

- **Context.** Prebuilt Mixtape binaries (`mxtp`, Mixtape Desktop, and `mixtape-deploy.tar.gz`)
  previously verified `SHA256SUMS` over HTTPS from GitHub Releases without an independent
  owner signature, leaving initial installs and in-app self-updates trusting GitHub Releases
  and CI storage. We need offline owner signing that works natively across both Go binaries
  (zero new dependencies) and stock macOS/Linux shell installers (zero third-party tools like
  `minisign` or `cosign`, and without relying on `openssl pkeyutl` which breaks on macOS LibreSSL).
- **Decision.**
  - **Primary + cold-backup Ed25519 keys embedded in code & installers:** Embed two offline
    Ed25519 release-signing public keys (`primary-2026` and `backup-2026`) in
    `internal/crypto/public_release.go` (`PublicReleaseKeys`), `deploy/get.sh`,
    `deploy/install.sh`, `site/public/install.sh`, and `scripts/sign-release.sh`. A unit test
    (`TestPublicReleaseKeysMatchShellInstallers`) enforces 1-to-1 exact set equality across
    Go and all shell scripts and forbids any trust-override / skip-verification environment
    variables in production shell installers.
  - **OpenSSH `PROTOCOL.sshsig` v1 dual verification with namespace & release-tag binding:**
    Every signed release signs `SHA256SUMS` into `SHA256SUMS.sig` in namespace
    `mixtape-release`, with Line 1 of `SHA256SUMS` pinned strictly to
    `# mixtape-release: <tag>` to prevent cross-release downgrade or replay attacks.
    - Go updaters (`internal/webauth/hub_update.go`, `desktop/internal/updater/updater.go`,
      `desktop/internal/app/install.go`) verify `SHA256SUMS` + `SHA256SUMS.sig` fail-closed
      via pure-Go strict Ed25519 `crypto.VerifyPublicRelease` before trusting any checksum or
      downloading any binary/archive, with strict `SHA256SUMS` parsing (rejecting malformed or
      duplicate entries).
    - Shell installers (`deploy/get.sh`, `deploy/install.sh`, `site/public/install.sh`) verify
      fail-closed via stock OpenSSH `ssh-keygen -Y verify` against the two embedded principals
      (`mixtape-release-primary-2026`, `mixtape-release-backup-2026`) and Line 1 tag check
      before trusting any checksum or executing any extracted script.
  - **Offline signing workflow (`scripts/sign-release.sh`):** GitHub Actions never holds a
    release-signing private key. Maintainers sign releases offline in one command via 1Password
    SSH agent (`ssh-keygen -Y sign -U`, so private keys never touch disk) or a local offline
    key file, with immediate self-verification against the embedded public keys.
- **Consequences.** Compromising GitHub Releases or CI artifacts alone can no longer serve
  forged `mxtp` or Mixtape Desktop binaries to existing updaters or fresh shell installers;
  rotating from `primary-2026` to `backup-2026` works seamlessly without breaking existing
  installations.
