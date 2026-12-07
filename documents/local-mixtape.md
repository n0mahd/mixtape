# Local Mixtape

The app a person opens on any of their machines. It shows what Mixtape manages on this
machine and what it found here that isn't in Mixtape, and lets them act on it. Phase 3's
last piece (decision "Local Mixtape is `mixtaped ui`").

## What it is
`mixtaped ui`: the mixtaped every machine already has serves a small web UI for this login and
opens it in the system browser. Same look as the hub (its stylesheet, fonts, scripts and
agent marks are built into mixtaped from `crates/mixtape-web/`, the stylesheet and script
minified by `crates/mixtape-client/build.rs`), server-rendered with askama and the hub's
small script (its `data-load` parts fetch the slow sections after the page), under the
hub's strict CSP. The code is `crates/mixtape-client/src/ui/`.

- **This machine**: each agent and what it gets from Mixtape; what was found here outside
  Mixtape; what was edited here in Mixtape's own files; the last update and what it changed;
  and what the next one would change (the dry run, in plain words).
- **Proposals**: things on their way to the hub, and what the owner decided.

No second front-end stack and no window wrapper. The system browser does the passkey tap
well (WebKitGTK, which a Tauri window uses on Linux, does it badly), and the tap happens
on the hub's page anyway. The desktop app shows the hub's own pages in its main window
(decision "The desktop app shows the hub itself and signs in through the browser"), but
its passkey taps still happen in the system browser: it signs in through a browser
hand-off, and opens there any page that needs a tap.

## Who can reach it
- It listens on `127.0.0.1`, on a port the OS picks, and nowhere else. Browsers can't open
  a Unix socket, so a socket waits for a wrapper.
- Every address starts with a secret made at each start (32 random bytes):
  `http://127.0.0.1:<port>/<secret>/`. Without it every request gets a bare 404. Other
  local users can reach the port but not learn the secret; web pages can't guess it.
- The browser is opened on a file (mode 0600, in a 0700 folder: the login's runtime
  folder, or a snap browser's own one there) that redirects to that address, so the
  secret never shows in the process list, which every local user can read.
- No cookies: browsers send loopback cookies to every port, so another user's server on
  another port could collect one.
- A request whose `Host` isn't `127.0.0.1:<port>` is refused (no DNS rebinding). Every
  change is a POST that carries the page's CSRF token and comes from this origin (`Origin`,
  or `Sec-Fetch-Site: same-origin`). No CORS headers, no framing, no referrer, no caching.
- It stops after an hour with no request, or on Ctrl-C, a closed terminal or SIGTERM, at
  once (a half-sent request from another user can't hold it open), and clears its
  address. A second `mixtaped ui` reuses a running one only while that one holds the lock
  file the address is written in, never because something answers on the old port
  (another user could be listening there).
- What it shows from this machine (skills found, an agent's edits, diffs) is untrusted
  text: it is escaped, never rendered as HTML or Markdown.
- It holds no MCP key and logs no request or secret. The machine's token stays in
  `client.toml`.

## How it talks to the hub
With this machine's own token from pairing, over the address mixtaped uses. It reads the
latest signed update and checks it exactly as mixtaped does (`release::check`). It adds:

- `POST /api/proposals` and `GET /api/proposals` (planned on the hub; the client's outbox
  and sender are built, and hub storage/approval land next): send a proposal; see this login's.
- `GET /api/pending`: read the update the owner's hub session built and is about to sign.

The token gains no power over the store, and it can't build or sign an update. Proposals wait in the hub's state folder
(`<state>/proposals/`, outside git) until the owner approves them on the hub with a
passkey session; approving is an ordinary Mixtape change (one commit, and Save sends).

## Proposals
- **Import**: a skill folder, a subagent, a hook from an agent's config or a memory note
  found here. Local Mixtape reads it with the hub's own rules (`mixtape_fs::outside`,
  `mixtape_fs::library::read_tree`: bounded, plain files only, links and `.git` left out
  and named) and sends the files.
- **Edited here**: a change to something global, made on this machine. Today that is a
  file in Mixtape's copy that differs from the update it came with: an agent edited a skill
  through mixtaped's link. mixtaped keeps such edits instead of resetting them; Local Mixtape
  lists each one with its diff and sends it with the commit it was edited from. Approving
  applies it only where Knowledge still holds that commit's text; otherwise the owner sees
  both versions.
- On the hub, open proposals are rows in Home's "To review". Each opens a page that
  says which machine and login sent it and when (any agent on that login can read its
  token, so an agent may have written it), and shows every file as escaped text with
  invisible and direction-changing characters made visible, binary files as size and
  hash, and secret-looking values flagged. Approve and Decline need a passkey session.
  The hub computes every diff itself, against the commit the edit started from and
  against Knowledge now; it never shows a diff a machine sent. Approved commits don't end
  "in Mixtape", so the line beside the tap counts them as changed outside Mixtape, and a hook
  is shown in full on the check before sending.
- On the machine nothing moves when a proposal goes. Once the update holding the item
  arrives, mixtaped swaps the person's folder for Mixtape's link only if it is an exact copy
  (decision 0027) and keeps a copy of anything else it replaces.
- **Offline**: proposals wait in `~/.local/state/mixtape-client/outbox/` (0600) and go when
  the hub answers: from the page, or from the next `mixtaped run`, every minute.
- Limits, checked by the hub before it keeps anything: the request body is capped before
  it is parsed; 1 MB and 200 files per proposal, paths at most 8 deep and 255 bytes,
  plain relative parts only (no `..`, `.git`, `\`, NUL or control characters, no two
  that differ only by case), files 0644 or 0755 and no links; 20 open per login and 200
  across the hub; the hub picks each proposal's id and where it goes (kind and slug), and
  shows a name that already exists as a replacement. The machine sends a key of its own
  so a retry from the outbox never makes two. A declined proposal's files are deleted.

## Machine-only overrides
Kept in `~/.config/mixtape/overrides.toml`, on this machine only. They only turn things
off (a skill or a hook here), never on, so nothing runs that didn't arrive signed. mixtaped
leaves them out when it plans, and its report lists them for the hub's Machines page.

## Project skills
Edited in this machine's checkout (found under `project_roots`) and committed there, on
`main`, under the hub's save rules: unchanged since opened, no other uncommitted change
in the path, written atomically and never through a link, exactly those paths
committed, everything put back if the commit fails. One commit pipeline serves both: the
hub's `change::run` lives in `mixtape-fs::change` rather than being copied.

## The signing view
The hub exposes `GET /send/check` and `GET /api/pending` with check codes today; wiring
Local Mixtape's browser flow to poll `/api/pending` and pin the check code (steps 2 and 4
below) is planned next.

1. In Local Mixtape, "Check and send" opens the system browser on the hub, which builds the
   next update in the owner's passkey session and holds its exact bytes (decision 0040).
2. Planned: Local Mixtape reads those bytes with `GET /api/pending` and, before anything else, saves
   the number and SHA-256 it is about to show, so mixtaped on this machine refuses any other
   update with that number. It fetches each pinned tree from the hub (or from the source's
   optional git remote) into a preview copy, checks it against the pinned tree hash, and
   shows from those copies what changes compared with what this machine has: every new or
   changed hook in full, keys added or removed against the keys this machine trusts,
   project and remote changes, counts of skills, notes, instructions and subagents, and the
   dry run here, with a check code from the SHA-256.
3. The owner taps on the hub's page, which shows the same code.
4. Planned: Local Mixtape waits for the stored update and checks it is byte for byte the one it
   showed, signed by a key this machine trusts.

What it protects against: a hub bug that misdescribes an update. What you read comes from
commits this machine checked, not from the hub's words. It also catches the hub storing
something other than what you checked, if the hub then serves that update to this
machine: Local Mixtape says so, and mixtaped here refuses it.

What it does not protect against: a hub that is taken over, which includes anything that
can run script on the hub's origin. The tap happens on a page the hub serves, and a
passkey prompt doesn't show what it signs, so such a hub can use any tap (this one, a
sign-in, a confirmation) to sign another update, and can serve each machine a different
one, so the other machines accept it within a minute and this one may never see it. One
misused tap can be permanent: an update can replace the trusted keys with one the hub
holds, after which it needs no tap, and the way back is pairing every machine again. It
also trusts the machine it runs on.

Preventing that needs signatures a web page cannot ask for: a separate signing key whose
relying party no web origin can claim (a security key driven over CTAP2 by Local Mixtape,
which builds the signed data itself; synced passkeys generally can't be driven that way),
or a second signature from a key Local Mixtape keeps. Machines would have to require it.
That changes what machines accept, so it waits for the owner. A smaller step a machine
could opt into: refuse any update its own signing view didn't show.

## Installing it
Nothing new to download: Local Mixtape is in mixtaped, which the install script already puts
on each machine and the release workflow builds for every platform. The install script
adds a launcher entry with the Mixtape icon where there is a desktop (a `.desktop` file on
Linux, a small app in `~/Applications` on a Mac).

## Left out on purpose
- A window wrapper; MCP servers in proposals (with phase 4's `mcp.toml`; their keys never
  pass through a machine); overrides that turn anything on; changing items of other
  machines. The first-run wizard lives in the desktop app, not here.
