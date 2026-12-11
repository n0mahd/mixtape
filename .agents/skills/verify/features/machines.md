# Machines (pairing, install, SSH, unpair, status, CLI)

The owner pairs machines with one-time codes, installs mxtp with one line or over SSH
from their own computer (`mxtp machines add`; the hub runs no SSH, decision "Remove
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
  presents Mixtape Desktop pairing, an inline SVG **iPhone QR code** (`mixtape://pair` for
  the iOS app), and a collapsible **Terminal / SSH** drawer holding
  `curl -fsSL <hub>/install | sh -s -- <code>`, `mxtp pair <hub> <code>`,
  `ssh you@machine '<command>'`, and `mxtp machines add you@machine` (each with Copy; no
  hub-side SSH form). A code works once; a wrong hub address is refused before the code is
  spent. Even when `<state>/dist/` is empty, Desktop pairing, iPhone QR, and `mxtp pair`
  still work — only `GET /install` refuses without a matching build in `<state>/dist/`.
- **Local Hub pairing & native macOS Hub**: `mxtp hub pair-local` pairs the local machine
  directly to a local hub without a manual pair-code flow; native macOS hubs run via
  `dev.mxtp.hub.plist` and resolve hostnames via cross-platform `machine_hostname`.
- **Forget / remove**: removing a machine from its row opens a plain form confirmation
  (`confirm=1`) before forgetting the machine and unpairing its clients. Tracking a machine
  before pairing remains available through the CLI (`mxtp machines track` /
  `POST /api/admin/machines`).
- **Unpair** a client (labelled **Unpair**, with confirmation): its token stops working; its files stay.
- **Status & quick actions**: the title count pluralises ("1 machine" vs "N machines"),
  with **Refresh status** and per-machine **Copy sync command**; per machine "N paired",
  per client "Update N, up to date · seen just now" or "Update N, 1 behind", problems it
  reported that need fixing there (only genuine machine faults, in problem red: a refused
  update, an unsynced clock, an mxtp build that was rolled back or didn't match the signed
  digest, a revoked gateway token, a file it can't write; notes not in Mixtape yet go to
  Home's To review, "hook <name> skipped here" shows nowhere, and non-fault catalog/conflict
  items classified as `NotAFault` — including symlinks outside repo / own folders /
  `mcp_by_hand` — belong on Home or their own tabs rather than turning a Machines card red,
  decision 0089), one line "Kept N local edits" (its title says where mxtp keeps them and to
  make the change in Mixtape) for a week after mxtp last kept one, a T3 tip when T3 Code is
  detected, and one row per harness present (skills from Mixtape / outside, instructions
  linked or imported, hooks, subagents). Only agent harnesses are listed: T3 Code, Herdr,
  and `ClaudeDesktop` (which consumes Mixtape via MCP stdio) never show as harness rows or
  under "Not set up here". Outside skills ("N outside") are always in normal ink; before a
  machine has applied its first update, broken links and separate/missing instructions are
  in normal ink too, not warn.
- **Install script** `GET /install`: once pairing succeeded it stops an earlier install's
  timer or launchd agent (a failed download or pairing leaves it running); then it prints the first run's plan (`mxtp run --dry-run`);
  when `/dev/tty` can be opened it asks "Apply this now, and keep this machine up
  to date from here on? [Y/n]" once (read from `/dev/tty`), and "n" leaves mxtp paired
  with the timer or agent not started (on macOS its plist goes to
  `~/.local/share/mixtape/mxtp.plist`, not `~/Library/LaunchAgents`, and an earlier one there
  is removed); stopped part way after pairing (Ctrl-C, a hang-up), it starts an earlier timer or
  agent again and says so (or that it couldn't), and names a plist that would start mxtp
  at the next login; without a terminal (SSH, the journeys) it applies
  as before. The hub's address and each build's SHA-256 are filled in;
  `/install/mxtp-linux-<arch>` (GET) serves `<state>/dist/mxtp-linux-<arch>`; no build
  yet → "No mxtp builds on this hub yet."; other names 404. Paired machines
  download the same file to self-update, only when its SHA-256 is the one an owner-signed
  update names (see mxtp.md).
  Beside the timer it writes `~/.config/systemd/user/mxtp-wake.service` (the file as in
  `deploy/`) and runs `systemctl --user enable --now mxtp-wake.service` after enabling
  the timer; on macOS `mxtp-wake.plist` (`dev.mxtp.mxtp-wake`, KeepAlive) beside
  `mxtp.plist`. If the listener can't start, the install still says Done and that
  mxtp still checks every minute. Stopping an earlier install stops its listener too; a
  "n" or a stop part way starts neither / starts both again with the timer.
- **Install over SSH** with `mxtp machines add <target>` on the owner's computer (CLI
  token): a fresh code, `ssh -o ConnectTimeout=10 -o StrictHostKeyChecking=accept-new --
  <target> sh -c '<download to a file, then run it>' sh '<hub>' '<code>'` (works whatever
  the login shell), then a check with the hub that a new client paired; bad addresses never
  reach ssh. The old `/machines/pair/ssh` route is gone (404) and `mxtp hub add-machine`
  only says where the command went.
- **CLI**: Settings → CLI tokens (shown once; revocable) or `mxtp hub token <name>`;
  `mxtp login` (`mxtp auth <hub> <token>` deprecated), `mxtp machines [list|track|remove|add]`,
  `mxtp pair-code`, `mxtp hub pair-local`.

## How to get to it (user POV)
Left side banner → **Machines** → **Add a machine** (Desktop, iPhone QR, or Terminal drawer).
CLI tokens: left side banner → **Settings** → **CLI tokens**.

## Journeys
- `e2e/journeys/day-in-the-life/hooks-and-machines-day.spec.mjs`: a hook skipped where its
  script isn't, Claude Code notes not in Mixtape yet, and `NotAFault` skill/catalog conflicts
  never turn a Machines card red (notes and skill conflicts route to Home's To review / their
  own tabs; decision 0089; unit test
  `machines_page_shows_only_machine_faults_never_imports_or_skipped_hooks` in
  `crates/mixtape-web/src/views/tests/machines.rs`).
- `e2e/journeys/distribute/machines.spec.mjs`: `The open Machines page picks up a newly paired machine without a reload` · Add a machine shows Desktop / iPhone QR / Terminal pairing (SSH & `mxtp machines add` in the closed Terminal drawer, no form) · Removing a machine asks first, then forgets it · Unpair a client: its token stops working (after its confirmation) · T3 Code, Herdr, and `ClaudeDesktop` host/consume agents and aren't listed as harness rows · Removing a paired machine also unpairs its clients.
- `e2e/journeys/distribute/install.spec.mjs`: with no build, `GET /install` refuses while pairing codes / Desktop / QR / `mxtp pair` still issue cleanly · with only another architecture's build, refuses without installing or spending the code · a tampered `mxtp-linux-<arch>` download is refused by SHA-256 without running or spending the code · the script carries the hub's address and build checksum · running the script installs, pairs, runs the first pass, and sets up systemd timer and wake.
- `e2e/journeys/distribute/cli.spec.mjs`: a CLI token from Settings drives `mxtp machines`
  and `pair-code` and revoking locks it out · The Machines page offers SSH commands and the hub
  runs none (the old `/machines/pair/ssh` route answers 404, `mxtp hub add-machine` points
  to `mxtp machines add`, nothing reaches ssh) · `mxtp machines add` installs and pairs over
  the workstation's own ssh (`sh -c` on the far side, never `curl | sh`; spent code can't
  reuse; failure modes for bad address, unreachable host, failed download, empty script) · the
  admin API refuses calls without a CLI token.
- `e2e/journeys/distribute/catch-up.spec.mjs`: a machine paired while background sync signs
  the newest update is handed the owner-signed one first and one `mxtp run` applies it
  and the delegated one on top, with no tap; pairing it again keeps what it applied · two
  machines pairing as `ubuntu`/`verify` both stay paired (the second as `ubuntu-2`) and both
  report; pairing one again replaces only its own entry and keeps its applied update.
- Status and drift: `mxtp.spec.mjs` (laptop one update behind, then up to date).
- `e2e/journeys/day-in-the-life/multi-machine-day.spec.mjs`: two machines' agents and
  "Update N, up to date"; laptop "Update 1, 4 behind" while off; "Kept 1 local edit" (its
  title names `~/.local/state/mixtape-client/replaced`) after it catches up; machines that
  missed an owner-signed hook change are handed it first and take it and the delegated
  update after it in one run, with no tap.

- VM level (`npm run verify:vm`, real machines under KVM):
  `e2e/vm/journeys/linux-install-and-timer.spec.mjs`: the one-liner on stock Ubuntu 24.04
  (headless: no launcher), the real `mxtp.timer` firing twice on its own, Arch with
  `XDG_CURRENT_DESKTOP=Hyprland` (a `Mixtape.desktop` that `desktop-file-validate`
  accepts, chrome or brave window class by the default browser, its Exec line opens the
  hub; no polkit, so no lingering, and the script says so), `mxtp machines add` from a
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
- Files on the fake machine: `~/.local/bin/mxtp` (mode 755, same SHA-256 as the build),
  `~/.config/mixtape/client.toml` (mode 600, `machine`, `hub`, `adopt`),
  `~/.config/systemd/user/mxtp.{service,timer}` equal to `deploy/`, the shim logs
  `.fake-systemctl.log` / `.fake-loginctl.log`; `<world>/ssh.log` with the exact ssh argv.

## Gaps
- In the main suite the install script's `systemctl --user` and `loginctl enable-linger`
  are shims that only record their arguments, and the journey runs
  `~/.local/bin/mxtp run` by hand. The VM level runs them for real (above), including
  stock Debian 12 refusing before pairing when `git` is absent (decision 0088).
- The script can't name the machine; mxtp pairs under the hostname. The fake machine gets
  its name from a private UTS namespace (`unshare -r -u`); without unprivileged user
  namespaces the SSH and install journeys can't name machines.
- In the main suite `ssh` is a fake that runs the command locally. The VM level drives
  real OpenSSH (keys, accept-new host keys) to a Debian VM; Tailscale SSH isn't driven, and
  neither is an interactive ssh prompt (the journeys run without a terminal).
- Only the build for this machine's architecture is published and checked.

## Gotchas
- VM level: stock images differ from desktops. The Arch cloud image has no polkit (so
  `loginctl enable-linger` is refused for mix) and no `hostname` command; read
  `/proc/sys/kernel/hostname` (as mxtp does). Run anything that must not give `mix` a
  login session (the reboot/lingering check) as root: `vm.exec(cmd, { as: "root" })`.
- The ssh variant and `mxtp machines add` only exist after **Add a machine**: they
  live in the closed Terminal / SSH drawer, so open its summary first.
- Remove and Unpair are `<details class="confirm-remove">`: the labelled **Remove** /
  **Unpair** summary (named "Remove <machine>" / "Unpair <user> on <machine>") opens a box
  whose own **Remove** / **Unpair** button posts.
- `machine().mxtp(...)` in `world.mjs` is synchronous and blocks the event loop the proxy
  runs on: any mxtp command that talks to the hub then times out ("error sending request").
  Use the async `mxtp(m, args)` in `e2e/lib/distribute.mjs`. Same for running the install
  script or `mxtp machines add` (they curl the proxy).
- Write fake executables with `writeExecutable` (a separate `sh` writes them) to avoid
  ETXTBSY, as in commit 9ff1304.
- The fake ssh needs the machine folder `<world>/machines/<host>` to exist (call
  `machine(world, host)` first); otherwise it answers like an unknown host (exit 255).
- An unpaired client's `mxtp run` reports the hub `401 Unauthorized: Unknown client token`
  and exits non-zero (never silently `0` on auth failure).
