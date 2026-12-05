# Privacy and data inventory

What Mixtape holds about people, where it goes and how long it stays. The `privacy-check` skill
keeps this file true: every merge to `main` that changes personal data, logging, storage or third
parties updates it in the same commit.

Last full check: 2026-11-27 (`privacy-check` baseline).

## Principles

- Mixtape is single-owner and self-hosted: the hub runs on one of the owner's machines, reachable
  only over their Tailscale network. Nothing is sent to a service Mixtape runs.
- Collect the minimum the feature needs; every new personal field is an explicit decision recorded here.
- No tracking of individuals. No usage or error telemetry.
- Secrets never go in git or logs (`Secret<T>`; MCP keys in the hub keystore).

## Personal data held

All on the hub, under its state folder (default `~/.local/state/mixtape-hub`) unless noted.

| Data | Where | Why | Who can see it | Retention | Deleted by |
| --- | --- | --- | --- | --- | --- |
| Allowed Tailscale logins | hub config (`hub.toml`) | Only these logins may open the hub | Hub owner | Until edited | Editing the config |
| Passkey public keys, names, who added them | `passkeys.json` | Passkey sign-in and signing updates | Signed-in owner (Settings) | Until removed | Settings → remove key |
| Paired machines: machine name, OS user name, paired / last-seen times (last-seen written at most once a minute when nothing else changed), the mixtaped version and protocol it last ran (`client_version`, `protocol_version`: from its report or its `User-Agent: mixtaped/<version>` and `X-Mixtape-Protocol` headers), last status report (harnesses found, counts, problems with their kinds, where copies of replaced files were kept, the paths of files edited on that machine in Mixtape's copies that mixtaped kept in the last seven days, at most 50, home shown as `~`; and when it last reached the hub and the start and cause of an outage it just came back from) | `clients.json`, `machines.json` | Machines page, sending updates, naming machines too old for a never-expiring key | Signed-in owner | Until unpaired | Machines → remove |
| Client and CLI tokens | `clients.json`, `cli-tokens.json` | Authenticate mixtaped and the CLI | Nobody: stored only as SHA-256 hashes (0600); each CLI token's last use, at most once a minute | Until removed | Unpair / remove token |
| Which CLI token made a change (its id, never the token) | A `Mixtape-Cli-Token: <id>` trailer on each commit made through `/api/admin/*`, beside `Mixtape-Change: cli` | Tell which terminal changed what in the history | Whoever can read the knowledge or project repo | As long as the history | Rewriting history; removing the token stops new ones |
| One-time codes and recent wrong pairing attempts | `setup-links.json`, `pairing-codes.json` (0600, SHA-256 only; times of wrong codes in the last minute, a count since the last issue) | Setup links, pairing, the wrong-code limit (decision 0039) | Nobody | Until used, expired or voided | Use, expiry, issuing a new code |
| Skills, instructions, memory, projects | The owner's git repos | The product itself | Owner; the repos' own visibility applies | Git history | Git |
| MCP servers (name, command, arguments, env names and non-secret values, agents) | `mcp.toml` in the knowledge repo; per machine, each agent's own MCP config, a copy of that file from before Mixtape's first edit with mixtaped's other copies (it may hold keys the owner put in that file, and never leaves that machine) and `~/.local/state/mixtape-client/codex-mcp.json`; machine reports name servers only | Set up the same servers everywhere | Owner; the repo's visibility applies | Git history; the backup until deleted | Remove on the MCP page / git; delete the backup by hand |
| Servers in the agents' own configs on the hub machine | Read per request, never stored; a server holding a key keeps only its env names in memory, never its values | The MCP page's Outside Mixtape list | Owner with a passkey session only | Not stored | n/a |
| The problems mixtaped's timer last printed (English sentences that can name local paths), to print them again only when they change | Each machine: `~/.local/state/mixtape-client/problems-said.json` (0600) | Keep the log from repeating the same lines every minute | That OS account | Until the problems change | mixtaped, when no problems are left; deleting the file |
| mixtaped's contact with the hub: when it last reached it (`last_hub_ok_at`) and, during an outage, when it began and its cause (`last_contact_error`: DNS, TLS, refused, timeout or other; no address or error text) | Each machine: `~/.local/state/mixtape-client/state.json` (0600), beside what it trusts and applied | Tell the hub, in the next report, that the machine couldn't reach it and why | That OS account; the hub sees it in that one report | The outage until a report carries it; the last-reached time until replaced | mixtaped; unpairing and deleting the file |
| Copies of files and folders mixtaped replaced (instruction files, harness settings, memory notes) and of files edited or added in its own copies before it reset them, which may hold whatever those held | Each machine: `~/.local/state/mixtape-client/replaced/<date>/` (folder 0700, copies 0600 or 0700 when executable) | Nothing is lost when mixtaped replaces something | That OS account | The newest 90 days on which mixtaped kept anything (counted from the newest such day, not the clock), or fewer when the copies pass 512 MB (oldest days first, never the newest, and none for a newest day bigger than that) | mixtaped when it next keeps a copy; deleting the folder |
| What sits in the hub account's agent folders outside Mixtape: skill folders (`~/.claude/skills`, `~/.agents/skills` and each harness's own), Claude Code's plugin list (`~/.claude/plugins/installed_plugins.json`) and plugin skills, Claude Code's per-repo memory notes, hooks in harness settings and the script files those hooks' commands run (at most 256 KB, text, inside the home), and the skills CLI's lock files (`~/.agents/.skill-lock.json` or `$XDG_STATE_HOME/skills/.skill-lock.json`, `<repo>/skills-lock.json`) | Read on the hub when a page needs them and held only in memory; nothing is stored unless the owner acts: **Import** (on those lists, and Home's Import for a hook's script) commits a copy to the owner's Knowledge repo, a hook that can't carry its script is limited to the hub's machine name (`machines` in `hook.toml`), and **Leave outside** records the item's path (home shown as `~`) in `mixtape/placements.toml` `[keep]` | "Outside Mixtape" lists, Tidy up, update checks | Signed-in owner | Copies and `[keep]`: git history; the scan: the hub's run | Git; removing the `[keep]` entry |
| Skill-update check results (each source repo's file listing and fetched file contents) | Hub memory only, for the hub's run; never written to disk | Show and preview updates (single, Update all, Add from GitHub) without asking GitHub again | Signed-in owner | Until the hub restarts | Restarting the hub |
| Auto-updates held for review: per skill its home (Global or project slug), skill name, source slug (`owner/repo`), the reason it was held and the content scanner's flag labels; never file content | `auto-review.json` (0600, atomic `create_new` + `sync_all` + rename; not written by a read-only hub) | Home's To review lists held auto-updates across hub restarts, not only until the next 6-hour check | Signed-in owner | Until the skill is reviewed, updated or its hold clears | Updating or reviewing the skill; the file goes when none are held |
| Global `skills` CLI lock (`$XDG_STATE_HOME/skills/.skill-lock.json` or `~/.agents/.skill-lock.json`) | Hub machine outside git (atomic write, `0600` file; creates parent dir at `0700` if absent, refuses symlinked parent or target) | Keep `npx skills` v1.7.0 in sync when adding or updating global skills on the hub; auto-update switches themselves stay in git (`mixtape/placements.toml`) | Hub OS account | Until removed | Deleting the lock or entry |
| Proposals from paired machines: machine name, OS user name, received and decided times, state (waiting, brought in, declined), the hub's note, and the proposal itself (kind, name, project, where it was found on that machine with home as `~`, and its files' content until decided) | `proposals.json` (0600, atomic `create_new` + `sync_all` + rename; not written by a read-only hub). Notes holding a key are refused, never stored | Memory's From your machines and `/proposals`, so the owner can bring in or decline what machines send | Signed-in owner; each machine sees only its own statuses (`GET /api/proposals`) | Content until Bring in or Decline; the record after that, at most 100 decided and 30 days | Bring in or Decline (content); unpairing the machine; the file goes when it holds nothing |
| How mixtaped's last self-update went: the SHA-256 of the build it replaced and of the signed build, `pending`, `ok`, `rolled_back` or `refused`, a sentence on what failed and when a download was refused; no paths or content | Each machine: `~/.local/state/mixtape-client/update-state.json` (0600, atomic) | Try a broken or mismatched build once, not every minute, and keep saying why on Machines | That OS account; the hub sees the sentence in that machine's reports | Until the next swap | mixtaped; deleting the file (the build is tried again) |
| mixtaped builds: the current and previous binaries, and the links to them | Each machine: `~/.local/lib/mixtape/versions/<sha256-16>/` (0755), `current`, `previous`, `~/.local/bin/mixtaped` | Run the build the owner signed, and go back to the previous one if it fails | That OS account | The two newest that worked | mixtaped, after each swap that holds |
| Keys of Claude Code's notes a machine already sent or held back (32 hex digits each; no names or content) | Each machine: `~/.local/state/mixtape-client/memory-returned.json` (0600) | Send each note once | That OS account | Until the note is gone or changes | mixtaped; deleting the file (each note is then offered again) |
| A machine's wake stream (`GET /api/events`, held open by `mixtaped wake`) | Hub memory only: which client holds how many streams, while they are open; nothing written beyond the last-seen time and build the table above already records, at most once a minute | Cap open streams (4 per machine, 64 in all) and end a machine's stream when it is unpaired | Nobody | While the stream is open | Closing it, unpairing, stopping the hub |
| MCP gateway tokens (one per paired client), with issue and last-use times | `gateway-tokens.json` (0600, SHA-256 only) | Agents reach MCP servers through the hub | Nobody (Machines shows only dates) | Until revoked, unpaired or the machine removed | Machines → Revoke gateway / remove |
| MCP gateway use: time, machine, server, tool, allowed or refused, and how many times in a row a refusal repeated | `gateway-log.jsonl` (0600) | The owner sees what agents did through the gateway | Signed-in owner (Settings) | The last 500 uses | Rotated automatically |
| Copies of an agent's file a key was brought in from, with the key taken out | `brought-in/<date>/` in the hub's state folder (0600 in 0700 folders) | Nothing an agent had is lost when Bring in edits its file | Hub owner | Until deleted | Deleting the folder |
| Background sync delegation (ephemeral Ed25519 key + passkey-signed delegation certificate with the owner's chosen lifetime: 24 h default, 1 week, 3 months, 1 year or never expire) and monotonic revocation cutoff; the chosen lifetime (`delegation_ttl`) | `delegation.json`, `delegation-revoked.json` (0600, atomic `create_new` writes; secret key zeroized in memory, never logged or returned over HTTP); `settings.json` | Auto-sign strictly routine UI edits and clean skill auto-updates for the chosen lifetime without repeated passkey taps; propagate revocations on the next owner tap | Nobody sees the secret key; signed-in owner sees Live / Locked and expiry only (Home, Settings, the rail's LED) | The chosen lifetime (`delegation.json`; a never-expiring key until Lock or removing a passkey); cutoff kept until replaced | Settings / Home → Lock (machines refuse the key once the next passkey-signed update carries the cutoff), removing a passkey, expiry |

## Logs

| Log | Contents | Personal data? | Where / readable by | Retention |
| --- | --- | --- | --- | --- |
| `mixtape-hub` (tracing to stderr) | Start-up, passkey enrolled (key name), CLI token created (name), update signed/sent, timed delegation unlock/lock/auto-release (update number, expiry; never secret key), clean skill auto-updates (skill name, source slug, commit SHA; never content), pairing (machine name, OS user), a pinned tree sent to a machine (source, commit, machine name, OS user; never content), a proposal kept or brought in (machine name, OS user, kind, name; never content), push/save failures | Machine names, OS user names. Never tokens, keys or passkey material | systemd user journal of the hub account | journald default |
| `mixtape-hub` gateway lines | A hub server started, stopped or waiting for a named key; an upstream unreachable or refusing the hub's key (server name only) | No. Never arguments, results, headers or keys | systemd user journal of the hub account | journald default |
| `mixtape-hub setup` / `pair-code` (terminal) | One-time setup link / QR code, one-time install command | The setup link and pairing code are short-lived secrets, shown only on the owner's terminal | Owner's terminal | Not stored |
| `mixtaped machines add` (terminal) | The SSH target typed and the install's output, from the owner's own computer (the hub runs no SSH) | SSH target (`user@host`) | Owner's terminal | Not stored |
| `mixtape-hub` CLI API lines | An MCP key set, replaced or removed with a CLI token (key name and token id), background sync paused with a CLI token (token id) | No. Never a key's value, a token or a request body | systemd user journal of the hub account | journald default |
| `mixtaped skills`, `memory`, `hooks`, `mcp` and the other hub commands (terminal) | What the hub answered: names, descriptions, the text asked for with `show`, one line per change. `mcp secrets` prints key names only; `mcp secrets set` reads the value from stdin or a prompt that doesn't echo and refuses one given as an argument, so it never reaches shell history or the process list; `login` reads the token the same way when it isn't given | Whatever the owner keeps in the store | Owner's terminal | Not stored |
| `mixtaped wake` | That it listens to the hub (its address), lost it (address and cause, once per outage), found the login unpaired (once), started a pass. The stream it reads holds only the newest update's number: no personal data | The hub's address | systemd user journal on Linux (`mixtaped-wake.service`); `~/Library/Logs/mixtaped.log` (0600) on macOS | journald default; the macOS file grows until deleted |
| `mixtaped` | What it linked or wrote; problems found, printed by the minute timer only when they change (every report to the hub still carries them all; `--dry-run` and `status` print them all), with the network library's own words for an unreachable hub (`detail:`) only then | Local paths; the hub's address in a network error | systemd user journal on Linux; `~/Library/Logs/mixtaped.log` (0600) on macOS | journald default; the macOS file grows until deleted, now only by what changed |

## Client-side storage

| Key | Holds | Lifetime | Cleared on sign-out? |
| --- | --- | --- | --- |
| `mixtape.rail` (hub, localStorage) | Whether the side rail is collapsed | Until cleared | No (not personal) |
| `mixtape.theme` (hub, localStorage) | System, Light or Dark | Until cleared | No (not personal) |
| `mixtape.fold.*` (hub, sessionStorage) | Which sections are folded | The tab | No (not personal) |
| Service worker `/sw.js` (hub) | Nothing: it has no fetch handler and writes nothing to CacheStorage, so no page or API answer is kept in the browser; on activation it deletes any cache that exists. It is registered only so the hub can be installed as an app | Until unregistered | n/a (holds no data) |
| `mixtape-stars` (public site, localStorage) | Cached GitHub star count and time | 1 hour cache | n/a (no sign-in) |
| Hub session cookie | Passkey session | Session | Yes |

## Third parties

| Service | Receives | Why | Self-hostable? |
| --- | --- | --- | --- |
| Tailscale | Hub traffic metadata, the viewer's login (`Tailscale-User-Login`) | Network access and identity for the hub | Headscale |
| GitHub (owner's repos) | Pushed commits of the owner's knowledge and project repos, when the owner gives them a remote (optional for knowledge: machines fetch from the hub) | Storage and sync the owner chose | Any git host |
| GitHub API (`api.github.com`, public site only) | The visitor's IP and user agent, from their browser | Star count on the landing page | n/a; could be removed |
| GitHub API (`api.github.com`, from the hub) | The hub's IP address, the user agent `mixtape-hub-skill-updates`, and which `owner/repo` (and tree or file) it asks about: the GitHub sources of tracked skills or a repository the owner enters in **Add from GitHub**. No credentials or tokens are sent (anonymous requests); redirects off GitHub's API origin are refused | **Check for updates**, single/batch preview and update, **Add from GitHub** (only on explicit POST submit, never on page load), and the opt-in 6-hour **Auto-update** background timer (disabled by default: makes zero requests unless `[updates] auto-update-all = true` or a skill's `auto-update = true` is set in `mixtape/placements.toml`) | n/a; off by default unless pressed or opted in via `placements.toml` |
| Cloudflare (public site only) | Visitor requests to the static landing page | Hosting the site | Any static host |
| Remote MCP servers the owner adds (`kind = "remote"` in `mcp.toml`) | What the owner's agents ask that server and send it, through the hub: the tool name and its arguments, and the server's answers come back the same way; the owner's key for that server, in the one header the owner named; the requests come from the hub's IP address. Only these request headers are passed on: `content-type`, `accept`, `mcp-session-id`, `mcp-protocol-version`, `last-event-id`, `mcp-method`, `mcp-name` and `mcp-param-*`. No machine name, login, Tailscale header, cookie or the agent's own token is sent, and no user agent is set | The owner's agents use that server's tools, with the key kept on the hub | Whatever the provider offers; the owner chooses each server. Stop it by removing the server (or its key) on the MCP page and sending |
| Services a hub-run MCP server contacts (`kind = "hub"`) | Whatever that program sends, from the hub, with the key the owner gave it in its environment | The owner's agents use that server's tools | The owner chooses each server. Stop it by removing the server (or its key) on the MCP page and sending |

## Usage and error telemetry

None. Mixtape counts nothing and reports no errors anywhere except its own logs.

## Secrets

| Secret | Lives in | Rotate when |
| --- | --- | --- |
| MCP API keys | Hub keystore, `<state>/keystore/<name>.age` (age, X25519; 0600 in a 0700 folder); `mixtape-hub keystore export` backups, encrypted to the owner's passphrase or age recipient | Provider compromise or a hub leak |
| Keystore identity | `<state>/keystore/identity.txt` on the hub (0600) | Hub compromise: restore the keys from a backup into a new hub, which makes its own |
| MCP gateway tokens | Hashes on the hub; on each machine in `~/.local/state/mixtape-client/gateway/` (0600), which agents' configs name by path | Revoking on Machines, or a lost machine |
| Client / CLI tokens | Hashes on the hub; plaintext only on each client (`~/.config/mixtape`, 0600). A CLI token reaches `/api/admin/*` only: it can change the store, set or remove MCP keys (never read one) and pause background sync, but never sign, resume background sync or touch passkeys | Unpairing, a lost machine, or removing it in Settings → CLI tokens |
| Passkey sessions | `sessions.json` on the hub (0600, SHA-256 of each id, the passkey that opened it), 12 h | Sign-out, Sign out everywhere, removing that passkey, expiry |
| Background sync delegate key | `delegation.json` on the hub (0600, ephemeral Ed25519 key certified by owner passkey for the chosen lifetime, at most a year or with no expiry; `delegation-revoked.json` records the cutoff for the next owner release) | Lock (plus one owner passkey tap to push the revocation cutoff to every machine; the only end of a never-expiring key), removing a passkey, expiry |

## Open findings

Not kept in this repository. Unfixed findings live in the maintainer's private register until
they're fixed, so this file never advertises an open hole.

## Accepted risks

- No HSTS header on the hub: it is reachable only over HTTPS on the tailnet (`tailscale serve`),
  with no HTTP listener to downgrade to.
