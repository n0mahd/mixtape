---
name: verify
description: Verify Mixtape end to end, every feature, and look at it. Starts a throwaway hub and client machines, drives the real UI in Chromium with a real (virtual) passkey, runs real mixtaped and real harness binaries, checks security, visuals, accessibility and speed, and leaves screenshots, video and a report. Use after any change to Mixtape before saying it works, when asked to verify, test end to end, QA, check visually, or "make sure everything still works", and to keep the feature map current (see Maintain).
---

# Verify Mixtape

Proof that Mixtape works is what the owner would see and what lands on their machines, not
green unit tests. This skill runs the product for real, in a sandbox, and makes you look
at it.

Code: `e2e/` (Playwright, Node). Feature map: `features/` next to this file. Evidence:
`target/verify/<run>/` (`target/verify/latest` points at the newest).

## What a run does

Each spec file gets its own **world** (`e2e/lib/world.mjs`), built from scratch under
`target/verify/<run>/worlds/`:

- Knowledge, public Skills and a `shop` project as git repos with local bare remotes
  (`e2e/lib/seed.mjs`), so saves commit and Send pushes exactly as with GitHub.
- A real `mixtape-hub` on its own Unix socket, with `HOME`, `XDG_*` and `GIT_CONFIG_GLOBAL`
  inside the world. It never sees the real home folder, Knowledge or harness configs.
- A proxy on `http://localhost:<port>` that adds `Tailscale-User-Login`, as
  `tailscale serve` does (and strips one a client sends). It runs as this user, so each
  world's `hub.toml` names this user's id as `serve_uid` (tailscaled's user, root on a
  real hub); `tailscaledUid: null` keeps the hub's default.
- The owner: Chromium with a CDP virtual authenticator, so first-run enrolment, sign-in
  and signing an update are the real WebAuthn ceremonies (`e2e/lib/owner.mjs`).
- Client machines (`machine(world, name)`): fake homes where the real `mixtaped` pairs,
  pulls the signed update and writes every harness's files.
- Where a journey needs GitHub (Check for updates), a stand-in (`e2e/lib/github.mjs`):
  the hub's `HTTPS_PROXY` points at it and it answers only `api.github.com`, from a git
  repo in the world, with a throwaway CA the hub trusts. Nothing reaches the network.

Every journey runs at desktop (1366×900) and phone (Pixel 7) widths, fails on any console
error or CSP violation, and records a screenshot per meaningful step, a video and a trace.

## Levels

| Level | When | Command (from `e2e/`) |
|---|---|---|
| Doctor | Before anything else; after changing `e2e/lib` | `npx playwright test journeys/doctor.spec.mjs` |
| Touched | After a change: the features it touches (find them in `features/`) | `npx playwright test journeys/<area>` |
| Full | Before merging to `main` or rolling out | `npm run verify`, then `npm run perf` (alone: timings next to other workers are noise), plus the Rust checks below |
| Live | After a deploy: a read-only look at the real hub | `MIXTAPE_VERIFY_LIVE=<hub address> npx playwright test journeys/live` |
| VM | After changing the install script, the systemd units, lingering, the desktop launcher, `mixtaped machines add` or anything clock- or OS-dependent in mixtaped | `npm run vm:bake` (once), then `npm run verify:vm`; on a Mac, `e2e/vm/macos-apfs.sh` (see "VMs") |
| Nightly | Unattended, on a worker machine | See "Nightly" |

Rust checks that belong to a full run:

- `cargo test -p mixtape-web --test feature_map`: every hub route is in the feature map, and
  the map lists no dead routes.
- `cargo test -p mixtape-client --test model`: a bounded model check of how mixtaped accepts
  updates. It covers every sequence of up to 4 answers from a possibly compromised hub, and
  checks that no unsigned, older or re-numbered update is ever accepted and no attacker key
  ever becomes trusted.

## Launch

1. `cd e2e && npm ci` (first time), then `npx playwright install chromium` if Playwright
   asks for it.
2. The first run builds `mixtape-hub` and `mixtaped` (`cargo build`, global setup). A build
   error stops the run. Fix it first.
3. Use at most 4 workers (`MIXTAPE_VERIFY_WORKERS`, default 4). Use 2 when other agents
   share the machine. See the worker limit in the global instructions.

## Doctor

The doctor spec must pass before the rest means anything: every screen returns 200 and
renders for the owner, and a request with no identity is refused. If it fails, read
`target/verify/latest/worlds/*/hub.log` first: a hub that didn't start shows why there.

## Drive

- Go through the owner's real path: click and type in the UI, and run `mixtaped` and
  `mixtape-hub` subcommands as the owner would. Never use internal setters, test-only
  endpoints, or hand-edits to hub state to fake progress. The only exception is the
  security specs, which play an attacker and say which one.
- Use stable handles: roles, labels, visible text, `data-*` attributes. Read the template in
  `crates/mixtape-web/templates/` before writing a selector.
- Never weaken a journey to make it pass. If Mixtape is wrong, keep the right assertion and
  mark the test `test.fail()` with a `bug` annotation, so it flips to an error the day it
  is fixed. Report it, and write it in the feature's Gaps if it can't be driven.

## Evidence

A run isn't verified until you have **looked** at it:

1. Read the per-step screenshots in `target/verify/latest/results/<test>/NN-<step>.png`
   for every feature the change touches, at both widths. Look for clipped or overlapping
   text, horizontal scroll on phone, broken dark mode, and anything off the design
   direction in `documents/design.md` (a quiet working interface; the cassette emblem, slab
   wordmark and scanline banner only on Home).
2. Check side effects, not just screens. The journeys assert commits in the world's repos,
   pushes to its bare remotes, and the files mixtaped wrote under `worlds/*/machines/<name>/`.
   Open them when a result surprises you.
3. Visual baselines (`e2e/baselines/`) fail on any unintended change: the screenshots are
   compared pixel for pixel (no tolerance; rendering is stable run to run), and each screen's
   words are a text baseline beside them (`<screen>.txt`), because a changed sentence moves
   only a few hundred pixels of a full page. When a change is intended, update them with
   `--update-snapshots`, look at every updated image and read every updated text diff, and
   commit them with the change.
4. For a second opinion on looks, give the screenshots to a Gemini sub-agent through the
   owner's subscription (T3 `delegate_task`, provider `antigravity`, `gemini-4-neon`)
   together with `documents/design.md`. Never use OpenRouter for this.
5. Report: what ran, pass/fail per feature, bugs (with screenshot paths), visual findings,
   and the gaps that are still open. The HTML report is `target/verify/latest/report`
   (`npm run report`). To show it to the owner, serve it on this machine's Tailscale
   address and check that URL works before sharing it.

## Live

`journeys/live` checks a deployed hub without touching it: it never signs in, and the
browser aborts (and the journey fails on) anything but GET. Pass the hub's address in
`MIXTAPE_VERIFY_LIVE` (never in the repo); without it the journey skips. Its screenshots hold
the owner's real data, so they stay in `target/verify/` and are never committed or shared.

Also check the live hub's memory on its own machine, after the change is deployed and the
hub has served a few pages: `systemctl --user show mixtape-hub -p MemoryCurrent -p
MemoryPeak` for the unit (hub-run MCP servers included), and `ps -o rss= -p "$(systemctl
--user show -p MainPID --value mixtape-hub)"` for the hub alone, in KiB. Report both with
the run; a resident size well above the last report's is a finding, as is a unit missing
`MALLOC_ARENA_MAX`, `GLIBC_TUNABLES` or `MemoryTHP=disable` (`systemctl --user cat
mixtape-hub`).

## VMs

The main suite's machines are fake homes on this machine, with `systemctl` and `loginctl`
shimmed. The VM level runs the same owner (a throwaway hub, Chromium, a virtual passkey)
against real machines: stock Ubuntu 24.04, Debian 12 and Arch Linux under KVM
(`e2e/lib/vm.mjs`, journeys in `e2e/vm/journeys/`). They run the hub's real install
script and the static musl mixtaped it hands out, with real `systemd --user` timers,
lingering across a real reboot, real sshd for `mixtaped machines add`, and their own clocks.

- **Bake** once: `cd e2e && npm run vm:bake` (or `bash vm/bake.sh --distro ubuntu`).
  It needs `/dev/kvm`, `qemu-system-x86_64`, `qemu-img` and `cloud-localds` (or
  genisoimage/xorriso), downloads the stock cloud images (checked against their published
  checksums), runs each one's cloud-init from `e2e/vm/cloud-init/` and keeps an 8G golden
  qcow2 per distribution plus a throwaway SSH key in `~/.cache/mixtape-vm/` (about 4.5 GB).
- **Run**: `npm run verify:vm` (one worker; about 20 minutes, mostly waiting on the
  machines' own minute timers). Global setup builds the static guest mixtaped (`cargo
  zigbuild`, or `cargo build` with musl-tools) and says how to set up whatever is missing.
- Each VM boots from a copy-on-write overlay in its world (`worlds/*/vms/<name>/`, with its
  serial console log), so golden images are never written. The guest reaches the hub at
  the browser's own `http://localhost:<port>` through an SSH reverse forward held as root;
  `vm.disconnectHub()` drops it to take the machine offline.
- **Mac**: `e2e/vm/macos-apfs.sh` on an Apple Silicon Mac (CI runs it on `macos-15`):
  the served install script under macOS's `/bin/sh` (bash 3.2), the Mac crates' tests on
  APFS, and mixtaped against an empty home. It runs in a `mktemp -d` home with a fake
  `launchctl` and checks the real `~/Library/LaunchAgents` is untouched.

## Real harnesses

The journeys in `journeys/harnesses/` run the installed harness binaries (Claude Code,
Codex, OpenCode, Pi and the rest) against a machine's fake home. They use only offline
commands that list what each harness loaded, so the check is that the harness itself sees
the skill, obeys the switch and finds the instructions. Files that merely look right on disk
don't count. They never copy the owner's logins into a world: OAuth refresh tokens rotate,
and a copy breaks the real login. A harness without an offline probe is listed as a gap in
`features/harnesses.md`. A harness that isn't installed is skipped, with the reason given.

## Cleanup

Each world's fixture teardown stops only the processes that world started (its hub and
proxy; Playwright closes its browsers). Nothing is ever killed by process name. After an
aborted run, stop leftover hubs with `kill $(cat target/verify/<run>/worlds/*/hub.pid)`, not by name.
The VM level's `fleet` fixture powers off every VM it started; after an aborted run, stop
leftovers with `kill $(cat target/verify/<run>/worlds/*/vms/*/qemu.pid)`. Delete the baked
images and key with `e2e/vm/bake.sh --clean` (or `rm -rf ~/.cache/mixtape-vm`). Every file in `target/verify/<run>/` stays as
evidence until the next run. Keep only the last two runs: after the report is written and
leftovers are stopped, delete older ones, newest kept by time, never by name pattern alone:
`ls -1dt target/verify/2*/ | tail -n +3 | xargs -r rm -rf`. A world's repos, machines and VM
overlays (`worlds/`) are the bulk of a run; once the report is read, delete the previous
run's `worlds/` too (`rm -rf target/verify/<previous run>/worlds`), keeping its report,
screenshots and video.

## Maintain

The feature map is how coverage is judged, so keep it true in the same commit as the
change:

- **New or changed route, screen or behaviour**: add or update its feature file (Routes,
  Sub-features, How to get to it, Journeys, Evidence, Gaps, Gotchas) and its journeys.
  `feature_map.rs` fails if a route is missing from the map.
- **Re-recorded baselines**: a baseline records whatever is on screen, broken or not, so a
  re-record is a review, not a formality. Before committing, a person or an agent opens
  every re-recorded image at desktop *and* phone width and confirms that the screen looks
  as `documents/design.md` intends. Say who looked in the commit message. Never re-record
  just to make a red run green. New screens also get a structural style check in
  `journeys/visual/` (a known control's computed style at desktop width), because an
  unclosed `@media` block can leave a screen unstyled on desktop while every other test
  passes.
- **Removed feature**: delete its journeys and its feature-file entries. The test also
  fails on routes the hub no longer serves.
- **Something tripped you up** (a flaky wait, a selector that moved, a sandbox leak): write
  it in that feature's Gotchas.
- **A gap was closed**: remove it from Gaps. A gap that stays open is debt. Add it to the
  debt register in `documents/strategy.md` if it matters.
- **Update logic changed** (`mixtape-client/src/release.rs`, `pass.rs`, signing): extend the
  model in `crates/mixtape-client/tests/model.rs` to cover the new rule.

## Nightly

`.github/workflows/nightly.yml` runs every journey at both widths, `npm run perf` and the
VM level on GitHub's runners each night (and by hand); `ci.yml` runs the desktop journeys
in three shards on every push. Both skip the pixel and text baselines
(`--ignore-snapshots`): they are recorded on the owner's machine and fonts differ on the
runners, so they stay part of the full local run.

Run the full level unattended on a worker machine: a separate checkout of the pushed
branch, with Chromium and the harness binaries installed and no access to the owner's real
home folder or logins. Browser runs are heavy, so give it the machine to itself. The
worker runs this skill at the Full level, commits nothing, and ends with the report from
Evidence step 5 (failures first). How a given owner starts such a worker is kept in their
own notes, not in this repo.
