# Editing and updates

## What you can edit

Open **Skills**, **Instructions** or **Memory**, pick an item and press the pencil at
the top of its page. You need to be signed in with your passkey; Mixtape asks if you
aren't.

Hooks are shown but not edited in the hub yet. Edit them in your knowledge repo
(`hooks/<name>/`) and commit as usual.

## Every save is a commit

Save writes the file and makes one git commit of exactly that file, named like
"Edit skill writing in Mixtape". Nothing is lost: you can see or undo any change with git.

Mixtape refuses a save, and keeps your text on screen, if:

- the file changed since you opened it, or
- the file has other changes you haven't committed outside Mixtape, or
- a project repo isn't on its `main` branch.

The note under the editor says where the save goes.

## Save sends

With **Send changes to my machines when I save** on (the default), Save on a global skill,
instruction file or memory page asks for one passkey tap. That tap:

1. saves and commits the edit,
2. pushes your knowledge repo, when it has a remote (machines fetch from the hub; the
   remote is your backup),
3. builds an update and signs it with your passkey.

You'll see "Saved". Each machine's mxtp hears of it within a second or two and applies
it (`mxtp wake`); if that listener isn't running or can't reach the hub, mxtp still
checks every minute.

If you close the passkey prompt, the edit is still saved. The page says "Saved. Not on
your machines yet" and offers a **Send** button.

Next to the passkey prompt, one line says what you're signing, such as "Update 4 · 1 note
changed" or "Update 5 · AGENTS.md and 2 skills changed".

## Hooks and passkeys get a look first

Hooks run by themselves on every machine, and an update carries everything committed to
your knowledge repo, including what an agent or another machine committed there. So when
an update adds or changes a hook, Save (or **Send**) shows a check page before the passkey
tap:

- each hook's name, when it runs ("Before a tool runs · Bash"), and its script in full
  when it's new, or what changed when it's changed;
- any passkey the update adds or removes, such as "This update adds the passkey 'Phone'";
- one line such as "3 notes and 1 skill changed outside Mixtape", with the names behind it.

Press **Send** to sign exactly what the page shows. Anything committed after the page
opened waits for the next update. **Not now** keeps your edit saved but not sent.

Removing a hook needs no look. Your first update lists every hook and every passkey your
machines will trust. If a hook's script isn't marked as runnable in git, the page says so,
and your machines skip that hook until you fix it (`chmod +x`, then commit). A hook whose
folder or script is a link, or holds one, is flagged the same way and skipped: what runs
must be in the hook's own folder.

Skills and subagents can declare hooks of their own in their frontmatter (a `hooks:`
block), which run while that skill or subagent is in use. When that block is new or
changes, the page lists it with the other hooks, as "Hooks in the skill pdf". For a skill
with such a block, any change in its folder (a script its hooks run, say) is shown the
same way.

## Settings → Updates

- **Send changes to my machines when I save.** Off means Save only saves. Send later with
  **Send now**.
- **Also push project repos after saving.** Pushes a project's `main` after each save to
  it. If that repo deploys from `main`, the push may deploy it.
- **Send now.** Sends everything saved since the last update, with one passkey tap. If
  nothing changed, it says "Your machines already have everything." and sends nothing.
- **The list below** shows each update sent, with its number, date and the passkey that
  signed it.

## What reaches your machines

| You edit | Where it's saved | How it reaches machines |
|---|---|---|
| Global skills, instructions | Your knowledge repo | The next update (Save sends) |
| Public skills | Your public skills repo | The next update; when that repo has a remote, after you push it yourself |
| Memory | Your knowledge repo | Through git; mxtp doesn't install memory pages |
| Subagents (`agents/<name>.md`) | Your knowledge repo | The next update; mxtp links them for Claude Code only, for now |
| MCP servers (`mcp.toml`) | Your knowledge repo | The next update; mxtp writes them into each harness's MCP config |
| Project skills, instructions | That project's repo, on `main` | Through the project repo itself |

Mixtape never pushes the public skills repo. Check it for private details, then push it by
hand. Until then Mixtape says "Public skills reach your machines after you push them".

Project files are committed but not sent: they live in the project, and anyone who
pulls the project gets them.

Memory goes straight to git. Your agents also write memory themselves, without a passkey,
and read it from the knowledge repo on each machine. Saving a memory page in the hub
still sends an update, because the knowledge repo changed.

## MCP servers

List your local (stdio) MCP servers once and Mixtape sets them up for every agent on every
machine (Claude Code, Codex, OpenCode, Pi, Antigravity). Open **MCP** in the hub:

- **Add a server**: its name, the command and arguments, env values, which agents get it,
  and paths a machine must have. Save commits it to `mcp.toml` in your knowledge repo and
  sends it, like any other edit. Each row has **Edit** and **Remove**.
- Each server shows where it is set up: one row per machine, one column per agent, from the
  machines' last reports (on, skipped because a path is missing, also set up by hand, or
  not for that agent).
- **Outside Mixtape** lists the servers your agents on the hub's machine already have.
  **Import** copies one into `mcp.toml`; the copy in the agent stays until you remove it.
- Before an update with a new or changed server is signed, the hub shows it to you first,
  as it does hooks.

**Servers that need a key go through the hub.** A key never goes in `mcp.toml` or on a
machine: it lives in the hub's keystore, set under **MCP → Secrets** (the field is write-only,
and saving asks for a passkey tap; the key is never shown again). A server that needs one
is a `hub` server (a command the hub runs, with the key in its environment) or a `remote`
one (an address the hub forwards to, adding the key). Agents reach both through the hub's
gateway with their machine's own gateway token, which mxtp keeps in a private file and
points Claude Code, OpenCode and Pi at; Codex and Antigravity can't read a token from a
file, so they don't get these servers. A value that looks like a key anywhere else is
refused: "This looks like a key or token, so it can't go in mcp.toml. Set it as a key on the
MCP page and name it as {secret:<name>} in a hub or remote server."

**Import** (with its key): a server an agent on the hub's machine has with one key in its
env or headers (Pi, Antigravity or Codex) can move in one confirmed step. The page lists
each step: store the key, add the server to `mcp.toml`, remove its entry from the agent's
file, and keep a copy of that file with the key taken out. Claude Code's `~/.claude.json`
is never edited, so for Claude Code you move a keyed server by hand.

You can also edit the file by hand, commit it, then send an update:

```toml
version = 1

[servers.cua-driver]
kind = "local"                                   # runs on each machine
command = "~/.local/bin/cua-driver"
args = ["mcp"]
env = { CUA_TELEMETRY_ENABLED = "0" }            # no keys
requires = ["~/.local/bin/cua-driver"]           # optional: skip machines without it
harnesses = { only = ["claude-code", "codex"] }  # optional; or { except = [...] }
description = "Desktop automation"               # optional
```

A server that needs a key:

```toml
[servers.search]
kind = "remote"
url = "https://mcp.example.com/mcp"
key = "search"                  # a name under MCP → Secrets
header = "bearer"               # optional: Authorization: Bearer (default) or a header name
tools = ["search"]              # optional: only these tools
machines = ["laptop"]           # optional: only these machines

[servers.github]
kind = "hub"
command = "github-mcp-server"
args = ["stdio"]
env = { GITHUB_TOKEN = "{secret:github}" }   # the whole value names the key
```

- Names are lowercase-with-hyphens. Agent names are the ones `hook.toml` uses
  (`claude-code`, `codex`, `open-code`, `pi`, `antigravity`).
- `~/` or `$HOME/` at the start of `command`, an argument, an `env` value or a `requires`
  path becomes that machine's home folder. Nothing else is expanded.
- A server runs a program installed on each machine: its command is a name on the
  machine's PATH or a full path, and it can't run files from your knowledge repo yet.
- A skill whose folder holds its own plugin, MCP servers or hooks file isn't installed;
  the check before sending shows those files.
- A server that's wrong is skipped and reported on the Machines page; the others still go
  out.
- In Claude Code the servers come from a plugin Mixtape keeps in `~/.claude/skills/mixtape-mcp`,
  so their tools are named `mcp__plugin_mixtape-mcp_<server>__<tool>`. If you also set a
  server up by hand (`claude mcp add`), Mixtape says so: remove your copy to avoid duplicates.
- In other agents a server you set up by hand under the same name is left as it is and
  reported; remove it there if you want Mixtape's.
- The first time Mixtape changes an agent's own MCP config file it keeps a copy of it as it
  was, with the other copies mxtp keeps (`~/.local/state/mixtape-client/replaced/`).

## "N changes aren't on your machines yet"

Home (with a **Send** button) and **Settings → Updates** count the commits in your
knowledge repo (and pushed public skills) since the last update. Memory your agents wrote counts too, since it's in
the same repo. Press **Send now** to send them.

"Nothing has been sent to your machines yet" means you have never sent an update. Send
one before your first machine can apply anything.
