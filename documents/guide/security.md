# Security

Mixtape puts instructions, skills and hooks in front of your agents, and hooks run
commands. So the question that matters is: who can change what your machines get? The
short answer is only you, with your passkey, as long as the hub's own machine is safe.

## Two locks on the hub

1. **Your Tailscale login.** The hub isn't on the public internet. It answers only
   devices on your Tailscale network (your tailnet) signed in as a login in
   `allowed_logins`. Other people's logins and tagged devices get a 403. That's enough
   to read. The hub takes the login only from Tailscale itself: on a connection to its
   socket from any other process, even one running as your account, the login doesn't
   count. But the hub machine's own login is allowed too, and anything running on that
   machine can come in through Tailscale with it (see "What to keep in mind").
2. **Your passkey.** Every change (saving, sending, pairing a machine) also needs a
   passkey session. Adding or removing a passkey, and creating a CLI token, each ask for
   a fresh tap from a passkey you already have, even when you're signed in. A passkey is
   held by your device (laptop, phone or security key) and never leaves it.

   When a passkey is added, your next sign-in with another one says so once ("A passkey
   was added: Phone, …"). Removing a passkey signs out every browser it signed in, and
   **Settings → Passkeys → Sign out everywhere** signs out every browser at once.

While a new hub has no passkey, it lets your Tailscale login create the first one for 30
minutes after it starts. After that, a new passkey needs `mixtape-hub setup`, run on the
hub machine itself.

## What the passkey protects, and what it doesn't

An update is signed by your passkey, at the moment you tap it. The hub holds no key that
could sign one. So nobody can send a change to your machines without getting you to tap:
not someone who steals your signed-in session, not another device on your tailnet, not
whoever can write to your GitHub repo.

That stops at the hub's own machine. The hub serves the page that asks for your tap, so a
hub machine or account that has itself been taken over can misuse your next tap. A
machine you pair while the hub is compromised also trusts what the hub gives it: the
installer, the mxtp build and the list of passkeys. Treat the hub's machine and account
as you would a password manager's: keep it updated, and keep other people and untrusted
software off that account. Signing on a device that shows what is being signed is
planned.

## Machines check every update

Each machine learns your passkeys when it pairs. On every run, mxtp:

- refuses an update that isn't signed by one of those passkeys,
- refuses an update older than the one it last applied, or a different one reusing its
  number, so an old update can't be replayed,
- checks every repo it downloads against the exact contents the update names, before
  using it.

## Where the files come from

Machines fetch the files an update names from the hub, and from the repo's git remote
(such as GitHub) only when the hub can't serve them. Mixtape trusts neither copy: packs
from the hub are unpacked with strict checks in an isolated staging area, checked against
the signed tree hash and tree safety rules (size/file caps, safe paths, no escaping
symlinks or special entries) before moving into place, so a hub or a remote can't change
what your agents get.

A machine's token (never a gateway or CLI admin token) lets it download exactly the files
of the commits your verified updates named, for your knowledge and public skills repos:
the files as they are at that commit, with no history, no other commit and no other repo.
Removing a machine on the Machines page ends its token. Keep the knowledge repo private
anyway; it holds your memory and instructions.

## mxtp stays in its lane

- It runs as your own account, never as root.
- It never runs the content it receives. It only writes links and config entries.
- It changes only entries it manages, and leaves your own files and hand edits alone.
- If the hub can't be reached, it changes nothing.

Hooks are commands your agents run, on every machine that gets them. They reach a
machine only inside an update you signed, and you see each new or changed hook, and any
change to the passkeys your machines trust, before you sign.

An update carries your knowledge repo as it is when you send, not only what you edited
in Mixtape. Anything you or an agent committed to it some other way goes out with the next
update, hooks included.

Knowledge doesn't leave the hub before you tap your passkey: opening Check before sending does not
push the knowledge repo. After your passkey signature checks out, the hub pushes only the
exact commit you reviewed and then stores the update; if the push fails, nothing is stored.
If you run your own sync job on the hub's knowledge repo, it can still push Mixtape's
commits before you've checked them.

When Bring in carries a hook's script into Mixtape, it checks the script for secrets; that
check is a best-effort guard for common key shapes, and Check before sending, which marks
each carried script, is where you confirm it holds no key.

## Each machine has its own token

Pairing uses a one-time code such as `K7QF-9XMR2D` that expires after 15 minutes. The hub
takes at most five wrong codes a minute, and after twenty wrong codes it cancels every
code it has handed out, so guessing one doesn't work. The machine then gets its own
token; the hub keeps only a hash of it. Remove a machine on the **Machines** page and
its token stops working.

## Keys for MCP servers stay on the hub

A key an MCP server needs is kept only in the hub's keystore, encrypted, and is never
shown again once set. Your agents don't get the key: they talk to the server through the
hub's MCP gateway with their machine's own gateway token, and the hub adds the key on the
way. It sends a key only to the server it belongs to, at the address in your signed
update, and it starts a server that needs a key on the hub itself, again only from a
signed update.

A server of `kind = "hub"` runs on the hub itself, walled off in a sandbox
([bubblewrap](https://github.com/containers/bubblewrap)). On disk it can:

- read the system's programs and libraries, and the files its own command needs (the
  program, the folder it was installed with, and any path its arguments name, unless that
  path is broad, private or a credential store);
- write only in a folder of its own on the hub, where it starts and keeps its downloads
  (`npx -y`, `uvx`), and in its own `/tmp`;
- see its own key, in its environment, and nothing else of the hub's.

On disk it can't see your home folder (SSH keys, browser profiles, other agents' keys), the
hub's keystore, passkeys, sessions or tokens, the hub's config, your knowledge, skills or
project repos, or other servers. It can't gain privileges, and anything it starts stops
with it.

Over the network it can reach what the hub's machine can: the internet, so it can call its
API, but also services that listen only on that machine (a browser's remote-debugging port,
which controls that browser; T3 Code's server; `sshd`; `adb`; a local database), your LAN
and your tailnet. A request from the hub's own machine reaches the hub as your Tailscale
login, so a hub server can read what Mixtape shows (memory, skills, instructions, hooks, MCP
servers, machines), though not change anything: that needs your passkey. The check before
sending and the MCP page say so for each one: "Runs on the hub. Can use the network, read what Mixtape shows, and reach other services on this machine." Add only hub servers you trust with
that and with their key, and keep such services off the hub's machine; one that needs files
on a machine stays a `local` server without a key.

If the hub has no bubblewrap, it starts no hub server, and the MCP page marks each one
"Not started". Install it (`bubblewrap` in every distribution) and restart the hub.

Each tool call through the gateway shows in **Settings → MCP gateway use**: when, which
machine, which server and tool, and whether it was let through, never what was sent or
returned. A server's `tools` list limits which tools agents can call, and its `machines`
list which machines may use it. To cut a machine off, use **Revoke gateway** on the
**Machines** page; it asks for a passkey tap and works at once, and that machine gets a
new token only when you pair it again.

## What to keep in mind

- Anything running as your account on the hub machine can reach the hub's local socket,
  but it can't sign in there as you by sending a made-up login: the hub believes the
  Tailscale login only on connections from tailscaled (root), or from the user id in
  `serve_uid`. That account can still change the hub's config or program and restart it,
  and can edit your repos directly, so keep that machine's account to yourself.
- **The hub machine's own login is let in.** Any process on the hub machine, another
  user's included, can open the hub's own Tailscale address (`https://<hub>.ts.net:<port>`).
  That connection comes from the hub machine, so `tailscale serve` attaches the hub
  machine's Tailscale login, and the installer puts that login in `allowed_logins`. Such a
  process can read everything the hub shows, and while no passkey exists (the first-run
  window) it can enrol the first passkey. Changes after that still need your passkey.
  Two ways to close it: use a hub machine that only you use, or sign the hub machine into
  Tailscale with a tag or a separate login that isn't in `allowed_logins`.
- `serve_uid` can be only `0` (tailscaled running as root, as the Tailscale packages run
  it) or your own user id: the socket's folder and the socket itself let in only you and
  root, and the hub refuses any other value when it starts. Your own user id means
  tailscaled runs as you, and then the check does nothing; the hub warns about that when
  it starts.
- **Prebuilt releases and verification.** `deploy/get.sh` and `deploy/install.sh` check
  every downloaded file (the deploy archive, `mixtape-hub` and each `mxtp` build) against
  `SHA256SUMS` fetched over the same HTTPS connection from the same GitHub release. That
  only catches a corrupted or mismatched file; the trust root is the repository's release
  (whoever can publish one) and `deploy/get.sh` on `main`. Each tagged release file also
  carries a GitHub build-provenance attestation tying it to the tag and workflow that
  built it
  (`gh attestation verify <file> -R n0mahd/mixtape --signer-workflow n0mahd/mixtape/.github/workflows/release.yml --source-ref refs/tags/<tag>`);
  the installers do not verify attestations automatically, and there is no separate owner
  signing key yet.
- The `mxtp` builds the hub hands out are checked by SHA-256 against the hub's own
  checksum, not signed with a separate key yet.
- Nothing yet scans skills, memory or hooks for risky instructions. Mixtape shows them
  safely in its pages, but what they tell an agent to do is up to you to check.
- Add a second passkey, so losing one device doesn't lock you out.
