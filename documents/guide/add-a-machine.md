# Add a machine

Each machine needs mixtaped, paired with your hub. Do this once per machine, and once per
account on it whose agents Mixtape should manage. That includes the hub machine itself if
you run agents there.

## Before you start

- The machine runs Linux (x86_64 or ARM) with systemd, or macOS (Apple silicon or Intel).
- It is on your Tailscale network (your tailnet), signed in as a login the hub allows.
  Devices with a Tailscale tag have no login, so the hub turns them away with a 403.
- It has `git`. It needs no access to your knowledge repo's remote: mixtaped fetches each
  update's files from the hub. Memory notes your agents write on other machines still travel
  through the knowledge repo's git remote, so those machines need the remote (and credentials
  for it) to share memory.
- The hub has mixtaped builds to hand out ([install the hub](install-hub.md)).

## Get the command

On the hub's page, sign in, open **Machines** and press **Add a machine**. Mixtape shows a
command like this:

```sh
curl -fsSL https://hub.example.ts.net:7443/install | sh -s -- K7QF-9XMR2D
```

The code at the end works once, for 15 minutes; capitals and dashes don't matter. Open
**Machines** and press **Add a machine** again for a new one.

Then pick one of the three ways below.

## 1. On the machine

Open a terminal on the machine, as the account whose agents Mixtape should manage (not
root), paste the command and press Enter.

## 2. From another computer, over SSH

Open **Other ways** under the command, or run the same command through `ssh`, as that
account:

```sh
ssh you@laptop 'curl -fsSL https://hub.example.ts.net:7443/install | sh -s -- K7QF-9XMR2D'
```

Keep the single quotes, so the whole command runs on the other machine.

## 3. From your own computer, with mixtaped

On a computer where mixtaped has a CLI token, one command gets a fresh code, installs over
SSH with that computer's own keys, and checks with the hub that the machine paired:

```sh
mixtaped machines add you@laptop
```

To give a computer a CLI token, create one in the hub under **Settings → CLI tokens** (or
run `mixtape-hub token <name>` on the hub machine), run the `mixtaped login …` line it
shows on that computer and paste the token when it asks; it isn't echoed, so it stays out
of your shell history. **Other ways** on the Machines page shows the same command.

The hub itself never runs SSH: it holds no SSH access to your machines.

## What the installer does

1. Checks the machine is Linux or macOS, picks the build for its CPU, and checks it can run
   mixtaped in the background (systemd user services on Linux, launchd on macOS). If it
   can't, or the hub has no build for it, it stops and says why. Nothing is installed or
   paired.
2. Downloads mixtaped from the hub and checks its SHA-256, so a damaged or altered download
   is refused. If the hub refuses the download, you see the hub's message.
3. Installs it as `~/.local/bin/mixtaped`.
4. Pairs it with the hub, using the one-time code. The machine gets its own token.
5. Prints what the first run will change. Run from a terminal, it asks once before going
   on; answer `n` and nothing changes: mixtaped stays paired but doesn't run on its own until
   you start it (the script prints the command). Over SSH it goes on without asking.
6. Runs mixtaped once while you watch and prints a two- or three-line summary: what it
   linked for which agents, and whether anything of yours was replaced.
7. Then runs it every minute. On Linux that's a systemd user timer, set to keep
   running after you log out (if that can't be turned on, it says mixtaped only runs while
   you're logged in). On macOS it's a launchd agent, `~/Library/LaunchAgents/mixtaped.plist`,
   logging to `~/Library/Logs/mixtaped.log`.
8. Starts `mixtaped wake` beside it (`mixtaped-wake.service`, or
   `~/Library/LaunchAgents/mixtaped-wake.plist` on macOS), which applies an update the moment
   you send it. If it can't start, the script says so and the minute timer carries on.

mixtaped runs as your account. It never asks for root.

## Check it worked

See what mixtaped would change, without changing anything:

```sh
mixtaped run --dry-run
```

(On macOS `~/.local/bin` usually isn't on your `PATH`; run `~/.local/bin/mixtaped` instead.)

Before you've sent your first update it says "The hub has no signed release yet"
(mixtaped's word for an update). That's fine: send one from **Settings → Updates** ([editing and updates](editing-and-updates.md)).

`mixtaped status` shows the hub, the machine's name, the last update applied and the plan.

On the hub, **Machines** lists the machine and account, with "seen … ago" once mixtaped has
reported in. If it says "Update 3, 1 behind", the machine hasn't picked up the latest yet;
wait for the next run, within a minute.

## Removing Mixtape

### Remove a machine

1. On the hub: **Machines**, press **Remove** next to the machine or **Unpair** next to the
   account, and confirm. Its token stops working at once.
2. On the machine, stop mixtaped and remove its own files. This leaves
   `~/.config/mixtape/hub.toml` alone, so it is safe on the hub machine too:

   ```sh
   systemctl --user disable --now mixtaped.timer mixtaped-wake.service
   rm ~/.config/systemd/user/mixtaped.{service,timer} ~/.config/systemd/user/mixtaped-wake.service ~/.local/bin/mixtaped
   rm -f ~/.config/mixtape/client.toml ~/.config/mixtape/cli.toml
   rm -r ~/.local/state/mixtape-client
   ```

   `~/.local/state/mixtape-client/replaced` holds copies of files mixtaped replaced, and of
   files edited in its own copies, by date; move it somewhere first if you may want any of
   them back.

   On macOS, replace the first two lines with:

   ```sh
   launchctl bootout gui/$(id -u)/dev.mixtapeai.mixtaped
   launchctl bootout gui/$(id -u)/dev.mixtapeai.mixtaped-wake
   rm ~/Library/LaunchAgents/mixtaped.plist ~/Library/LaunchAgents/mixtaped-wake.plist ~/.local/bin/mixtaped
   ```

What stays behind, because your agents are still using it:

- **Links.** The skills, instruction files and subagents mixtaped linked into each agent's
  folders (such as `~/.claude/skills/<name>` or `~/.codex/AGENTS.md`) point into
  `~/.local/share/mixtape/sources`, mixtaped's local copies of your repos. They keep working
  until you delete that folder. To keep a skill, replace its link with a real copy
  (`cp -rL ~/.claude/skills/<name> /tmp/<name> && chmod -R u+w /tmp/<name>`, remove the
  link, move the copy back), or link it to your own checkout of the knowledge repo
  instead. Then delete `~/.local/share/mixtape`; its copies are read-only, so first
  `chmod -R u+w ~/.local/share/mixtape`. `find ~ -maxdepth 4 -lname '*/.local/share/mixtape/*'` lists
  the links that are left.
- **Claude Code's `CLAUDE.md`.** mixtaped added one line to `~/.claude/CLAUDE.md`, an
  `@` import of the instructions in `~/.local/share/mixtape/sources`. Mixtape can't remove
  it yet; delete that line by hand.
- **Hooks.** Hook entries mixtaped wrote into an agent's own settings end in
  `# mixtape:<name>` (Claude Code, Codex and others) or are keys named `mixtape:<name>`
  (Antigravity). Delete those entries by hand; your own entries are untouched.

### Removing the hub

On the hub machine:

```sh
systemctl --user disable --now mixtape-hub
tailscale serve --https=7443 off          # the port you chose
rm ~/.config/systemd/user/mixtape-hub.service ~/.local/bin/mixtape-hub
rm ~/.config/mixtape/hub.toml
rm -r ~/.local/state/mixtape-hub            # passkeys, updates, pairings, mixtaped builds
```

Your knowledge repo is yours and stays where it is, with its whole history. Deleting the
state folder forgets your passkeys and every machine's pairing, so a new hub means
pairing each machine again. Until you remove mixtaped from them, machines keep the setup
they last applied and report that they can't reach the hub; that is harmless. Turning
off "keep running after you log out" (`loginctl disable-linger`) is up to you, as other
services may rely on it.
