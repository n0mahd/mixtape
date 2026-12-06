# Machines (pairing, install, SSH, unpair, status, CLI)

The owner pairs machines with one-time codes, installs mixtaped with one line or over SSH
from their own computer (`mixtaped machines add`; the hub runs no SSH, decision "Remove
SSH from the hub"), watches what each machine reports, and manages machines from a
workstation CLI (decisions 0019, 0031).

## Routes
- `GET /machines`
- `GET /machines/list` (the list polls itself every 10 s)
- `POST /machines/pair`
- `POST /machines/forget`
- `POST /machines/{id}/remove`
- `GET /install`
- `GET /install/{name}`
- `POST /api/pair`
- `POST /settings/tokens`
- `POST /settings/tokens/{id}/remove`
- `GET /api/admin/machines`
- `POST /api/admin/machines`
- `DELETE /api/admin/machines/{target}`
- `POST /api/admin/pair-code`

## Sub-features
- **Add a machine**: one **Add a machine** button issues a one-time code (15 minutes) and
  shows `curl -fsSL <hub>/install | sh -s -- <code>` with Copy, plus a closed **Other ways**
  row holding `ssh you@machine '<command>'` and `mixtaped machines add you@machine` (each
  with Copy); no form, since the hub runs no SSH. A code
  works once; a wrong hub address is refused before the code is spent. Without mixtaped builds
  in `<state>/dist/`, the page says so and offers no command.
- **Forget / remove**: removing a machine from its row opens a plain form confirmation
  (`confirm=1`) before forgetting the machine and unpairing its clients. Tracking a machine
  before pairing remains available through the CLI (`mixtaped machines track` /
  `POST /api/admin/machines`).
- **Unpair** a client (labelled **Unpair**, with confirmation): its token stops working; its files stay.
- **Status**: the title count pluralises ("1 machine" vs "N machines"); per machine "N paired",
  per client "Update N, up to date · seen just now" or "Update N, 1 behind", problems it
  reported that need fixing there (only faults, in problem red: a refused update, an
  unsynced clock, a mixtaped build that was rolled back or didn't match the signed digest,
  a revoked gateway token, a file it can't write, a folder of the owner's
  own in the way, a link out of the repository with "Its symlink points outside the
  repository, so Mixtape won't follow it."; notes not in Mixtape yet go to Home's To
  review and "hook <name> skipped here" shows nowhere, decision 0089), one line "Kept N local edits" (its title says where mixtaped keeps them and to
  make the change in Mixtape) for a week after mixtaped last kept one, and one row per harness present
  (skills from Mixtape / outside, instructions linked or imported, hooks, subagents). Only
  agents are listed: T3 Code and Herdr, which host agents, never show as rows or under
  "Not set up here". Outside skills ("N outside") are always in normal ink; before a
  machine has applied its first update, broken links and separate/missing instructions
  are in normal ink too, not warn.
- **Install script** `GET /install`: once pairing succeeded it stops an earlier install's
  timer or launchd agent (a failed download or pairing leaves it running); then it prints the first run's plan (`mixtaped run --dry-run`);
  when `/dev/tty` can be opened it asks "Apply this now, and keep this machine up
  to date from here on? [Y/n]" once (read from `/dev/tty`), and "n" leaves mixtaped paired
  with the timer or agent not started (on macOS its plist goes to
  `~/.local/share/mixtape/mixtaped.plist`, not `~/Library/LaunchAgents`, and an earlier one there
  is removed); stopped part way after pairing (Ctrl-C, a hang-up), it starts an earlier timer or
  agent again and says so (or that it couldn't), and names a plist that would start mixtaped
  at the next login; without a terminal (SSH, the journeys) it applies
  as before. The hub's address and each build's SHA-256 are filled in;
  `/install/mixtaped-linux-<arch>` (GET) serves `<state>/dist/mixtaped-linux-<arch>`; no build
  yet → "This hub has no mixtaped builds to hand out yet."; other names 404. Paired machines
  download the same file to self-update, only when its SHA-256 is the one an owner-signed
  update names (see mixtaped.md).
  Beside the timer it writes `~/.config/systemd/user/mixtaped-wake.service` (the file as in
  `deploy/`) and runs `systemctl --user enable --now mixtaped-wake.service` after enabling
  the timer; on macOS `mixtaped-wake.plist` (`dev.mixtapeai.mixtaped-wake`, KeepAlive) beside
  `mixtaped.plist`. If the listener can't start, the install still says Done and that
  mixtaped still checks every minute. Stopping an earlier install stops its listener too; a
  "n" or a stop part way starts neither / starts both again with the timer.
- **Install over SSH** with `mixtaped machines add <target>` on the owner's computer (CLI
  token): a fresh code, `ssh -o ConnectTimeout=10 -o StrictHostKeyChecking=accept-new --
  <target> sh -c '<download to a file, then run it>' sh '<hub>' '<code>'` (works whatever
  the login shell), then a check with the hub that a new client paired; bad addresses never
  reach ssh. the old `/machines/pair/ssh` route is gone (404) and `mixtape-hub add-machine` only says
  where the command went.
- **CLI**: Settings → CLI tokens (shown once; revocable) or `mixtape-hub token <name>`;
  `mixtaped login` (`mixtaped auth <hub> <token>` deprecated), `mixtaped machines [list|track|remove|add]`, `mixtaped pair-code`.

## How to get to it (owner's view)
Front page → V Machines. CLI tokens: Settings (top right) → III CLI tokens.

## Journeys
- `e2e/journeys/day-in-the-life/hooks-and-machines-day.spec.mjs`: a hook skipped where its
  script isn't and Claude Code notes not in Mixtape yet never turn a card red (they show on
  Home's To review); a skill linking out of its repository shows in problem red with "Its
  symlink points outside the repository, so Mixtape won't follow it." (decision 0089;
  unit test `machines_page_shows_only_machine_faults_never_imports_or_skipped_hooks`).
- `e2e/journeys/distribute/machines.spec.mjs`: `The open Machines page picks up a newly paired machine without a reload`.
- `e2e/journeys/distribute/machines.spec.mjs`: Add a machine shows one install command
  that works once (Other ways closed until opened: the `ssh you@machine '…'` variant and
  `mixtaped machines add you@machine`, no form) · Removing a machine asks first, then forgets it · Unpair a client: its
  token stops working (after its confirmation) · T3 Code and Herdr host agents but aren't
  listed as agents · Removing a paired machine also unpairs its clients
- `e2e/journeys/distribute/install.spec.mjs`: before a build is published, /install says so ·
  the script carries the hub's address and the build's checksum · running the script
  installs, pairs and sets up the timer on a fresh machine
- `e2e/journeys/security/install.spec.mjs`: a hub with a build for another architecture only
  says so ("This hub has no mixtaped build for linux on <arch>."), installs nothing and leaves
  the code unspent · a tampered `mixtaped-linux-<arch>` download (swapped at the proxy) is
  refused: non-zero exit, no `~/.local/bin/mixtaped`, no client.toml, no units, no
  systemctl/loginctl calls, the binary never runs, and the same code then pairs with the
  genuine build
- `e2e/journeys/distribute/ssh.spec.mjs`: The Machines page offers SSH commands and the hub
  runs none (the old `/machines/pair/ssh` route answers 404, `mixtape-hub add-machine` points to `mixtaped
  machines add`, nothing reaches ssh) · mixtaped machines add installs and pairs over the
  workstation's own ssh (`sh -c` on the far side, never `curl | sh`; the code it used can't
  pair another login) · mixtaped machines add says why an install failed and never calls it
  installed (bad address never reaches ssh, unreachable host, a failed download, an install
  that exits cleanly without pairing)
- `e2e/journeys/distribute/same-name.spec.mjs`: two machines pairing as `ubuntu`/`verify`
  both stay paired (the second as `ubuntu-2`) and both report; pairing one again replaces
  only its own entry and keeps its applied update
- `e2e/journeys/distribute/catch-up.spec.mjs`: a machine paired while background sync signs
  the newest update is handed the owner-signed one first and one `mixtaped run` applies it
  and the delegated one on top, with no tap; pairing it again keeps what it applied
- `e2e/journeys/distribute/cli.spec.mjs`: a CLI token from Settings drives mixtaped machines
  and pair-code · mixtaped machines add installs over the workstation's own ssh · the admin
  API refuses calls without a CLI token
- Status and drift: `mixtaped.spec.mjs` (laptop one update behind, then up to date).
- `e2e/journeys/day-in-the-life/multi-machine-day.spec.mjs`: two machines' agents and
  "Update N, up to date"; laptop "Update 1, 4 behind" while off; "Kept 1 local edit" (its
  title names `~/.local/state/mixtape-client/replaced`) after it catches up; machines that
  missed an owner-signed hook change are handed it first and take it and the delegated
  update after it in one run, with no tap.
- `e2e/journeys/day-in-the-life/hooks-and-machines-day.spec.mjs`: "hook guard skipped
  here: ~/.claude/hooks/guard.py is not on this machine" as a warning; laptop's Claude Code
  memory notes Mixtape lacks as a quiet notice (`muted`, not `warn`) with **Import on
  Memory** leading to `/memory`; a project skill whose SKILL.md links outside its folder
  as a warning with the fix ("Replace the symlink with a regular file inside the skill
  folder so Mixtape can sync it.").

- VM level (`npm run verify:vm`, real machines under KVM):
  `e2e/vm/journeys/linux-install-and-timer.spec.mjs`: the one-liner on stock Ubuntu 24.04
  (headless: no launcher), the real `mixtaped.timer` firing twice on its own, Arch with
  `XDG_CURRENT_DESKTOP=Hyprland` (a `Mixtape.desktop` that `desktop-file-validate`
  accepts, chrome or brave window class by the default browser, its Exec line opens the
  hub; no polkit, so no lingering, and the script says so), `mixtaped machines add` from a
  workstation over real sshd to stock Debian 12 (refused cleanly without git, then
  installed once git is there), and after a real reboot: lingering keeps Ubuntu syncing
  with nobody logged in, while Arch (no lingering) applies nothing until mix logs in ·
  `e2e/vm/journeys/day-in-the-life-vms.spec.mjs`: two VMs taking routine updates through
  their own timers, one offline a day on its own clock taking the delegated note and hook
  change when it is back (the delegation never expires, decision 0108), and stock Ubuntu's
  AppArmor stopping the hub's bubblewrap check.

## Evidence
- Screenshots: machines before pairing, pairing command (and with other ways open), two
  machines paired, laptop remove asked / forgotten, spare paired / unpair asked /
  unpaired, other ways: commands only, box paired from a workstation, cli token created / revoked, machines: fresh
  installed by the script; nothing paired after the refused / tampered install, paired with
  the genuine build.
- Files on the fake machine: `~/.local/bin/mixtaped` (mode 755, same SHA-256 as the build),
  `~/.config/mixtape/client.toml` (mode 600, `machine`, `hub`, `adopt`),
  `~/.config/systemd/user/mixtaped.{service,timer}` equal to `deploy/`, the shim logs
  `.fake-systemctl.log` / `.fake-loginctl.log`; `<world>/ssh.log` with the exact ssh argv.

## Gaps
- In the main suite the install script's `systemctl --user` and `loginctl enable-linger`
  are shims that only record their arguments, and the journey runs
  `~/.local/bin/mixtaped run` by hand. The VM level runs them for real (above), including
  stock Debian 12 refusing before pairing when `git` is absent (decision 0088).
- The script can't name the machine; mixtaped pairs under the hostname. The fake machine gets
  its name from a private UTS namespace (`unshare -r -u`); without unprivileged user
  namespaces the SSH and install journeys can't name machines.
- In the main suite `ssh` is a fake that runs the command locally. The VM level drives
  real OpenSSH (keys, accept-new host keys) to a Debian VM; Tailscale SSH isn't driven, and
  neither is an interactive ssh prompt (the journeys run without a terminal).
- Only the build for this machine's architecture is published and checked.
- Reloading Settings right after creating a CLI token resubmits the POST (no redirect after
  it), which would create a second token; the journey navigates instead.

## Gotchas
- VM level: stock images differ from desktops. The Arch cloud image has no polkit (so
  `loginctl enable-linger` is refused for mix) and no `hostname` command; read
  `/proc/sys/kernel/hostname` (as mixtaped does). Run anything that must not give `mix` a
  login session (the reboot/lingering check) as root: `vm.exec(cmd, { as: "root" })`.
- The ssh variant and `mixtaped machines add` only exist after **Add a machine**: they
  live in the closed **Other ways** row, so open its summary first.
- Remove and Unpair are `<details class="confirm-remove">`: the labelled **Remove** /
  **Unpair** summary (named "Remove <machine>" / "Unpair <user> on <machine>") opens a box
  whose own **Remove** / **Unpair** button posts.
- `machine().mixtaped(...)` in `world.mjs` is synchronous and blocks the event loop the proxy
  runs on: any mixtaped command that talks to the hub then times out ("error sending request").
  Use the async `mixtaped(m, args)` in `e2e/lib/distribute.mjs`. Same for running the install
  script or `mixtaped machines add` (they curl the proxy).
- Write fake executables with `writeExecutable` (a separate `sh` writes them) to avoid
  ETXTBSY, as in commit 9ff1304.
- The fake ssh needs the machine folder `<world>/machines/<host>` to exist (call
  `machine(world, host)` first); otherwise it answers like an unknown host (exit 255).
- An unpaired client's `mixtaped run` says "couldn't reach the hub (the hub answered 401
  Unauthorized: Unknown client token.)" and exits 0.
