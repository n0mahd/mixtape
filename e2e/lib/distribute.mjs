// Helpers for the distribution journeys: Send, pairing, installing mixtaped and reading
// what it wrote on a fake machine. Everything a machine runs gets that machine's HOME.

import { execFileSync, spawn } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { expect } from "@playwright/test";
import { BIN, git, sandboxEnv } from "./world.mjs";

/** The folder whose presence makes mixtaped treat a harness as set up (Layout::marker). */
export const MARKERS = {
  claude: ".claude",
  codex: ".codex",
  opencode: ".config/opencode",
  pi: ".pi/agent",
  antigravity: ".gemini/config",
  amp: ".config/amp",
  muse: ".config/muse",
  grok: ".grok",
  cursor: ".cursor",
  gemini: ".gemini/tmp",
  copilot: ".copilot",
  kiro: ".kiro",
};

/** Makes the harness folders exist on a machine, as if those agents were installed. */
export function installHarnesses(m, names = Object.keys(MARKERS)) {
  for (const n of names) fs.mkdirSync(path.join(m.home, MARKERS[n]), { recursive: true });
}

/** Writes a file on a machine (relative to its HOME). */
export function put(m, rel, text) {
  const file = path.join(m.home, rel);
  fs.mkdirSync(path.dirname(file), { recursive: true });
  fs.writeFileSync(file, text);
}

/**
 * Every file, folder and link under `dir`: path → content, `dir`, or `-> target`.
 * `skip` lists relative paths left out with everything under them.
 */
export function tree(dir, skip = []) {
  const out = {};
  const walk = (d) => {
    for (const e of fs.readdirSync(d, { withFileTypes: true })) {
      const p = path.join(d, e.name);
      const rel = path.relative(dir, p);
      if (skip.includes(rel)) continue;
      if (e.isSymbolicLink()) out[rel] = `-> ${fs.readlinkSync(p)}`;
      else if (e.isDirectory()) {
        out[rel] = "dir";
        walk(p);
      } else out[rel] = fs.readFileSync(p, "utf8");
    }
  };
  if (fs.existsSync(dir)) walk(dir);
  return out;
}

/** Commits files in a repo by hand, as the owner editing plain files would. */
export function commitFiles(world, dir, files, message) {
  for (const [rel, text] of Object.entries(files)) {
    const file = path.join(dir, rel);
    fs.mkdirSync(path.dirname(file), { recursive: true });
    fs.writeFileSync(file, text);
  }
  git(world, dir, "add", "-A");
  git(world, dir, "commit", "-q", "-m", message);
  return git(world, dir, "rev-parse", "HEAD");
}

/** The commit a bare remote's main points at. */
export const remoteHead = (world, name) => git(world, path.join(world.remotes, `${name}.git`), "rev-parse", "main");

// ---------------------------------------------------------------- the owner's side

/**
 * Presses "Add a machine" on the Machines page and returns the one command it shows and
 * that command's one-time code. Each call goes back to the page, so each gives a new code.
 */
export async function pairCode(owner) {
  await owner.goto("/machines");
  await owner.locator("form.setting-row[action='/machines/pair']").getByRole("button", { name: "Add a machine" }).click();
  const command = (await addMachineSection(owner).locator("pre.ink-block").textContent()).trim();
  const code = command.split(" ").pop();
  return { command, code };
}

/** The "Add a machine" section that holds the install command once the button is pressed. */
export const addMachineSection = (owner) =>
  owner.locator("section.section", { has: owner.getByRole("heading", { name: "Add a machine", level: 2 }) });

/** How many updates Settings lists. */
export async function updateCount(owner) {
  await owner.goto("/settings");
  return Number(await owner.locator("#updates .section-head .count").textContent());
}

/**
 * Gets every saved change into an update and waits until it is stored. Background sync
 * (decision 0108) sends saves on its own, with no tap: this waits for it to settle. While
 * sync is paused, or a new passkey list or mixtaped build waits for the owner, Settings
 * offers Send update instead, and this presses it (one passkey tap).
 */
export async function sendNow(owner) {
  let state = "";
  await expect
    .poll(
      async () => {
        state = await syncState(owner);
        return state;
      },
      { timeout: 30000, intervals: [250, 500, 1000] },
    )
    .not.toBe("busy");
  if (state !== "send") return;
  await owner.locator("#updates [data-send-update] [data-action='send']").click();
  // Sent (through "Check before sending" when hooks or passkeys changed), or nothing new.
  await Promise.race([
    owner.waitForURL(/flash=sent/),
    owner.locator("#updates").getByText(NOTHING_NEW).waitFor(),
  ]);
}

/**
 * Settings' view of background sync: "send" when it offers an owner-signed Send, "busy"
 * while a round runs or a change waits for one, else the sync key's state ("synced",
 * "held", "paused" or "off").
 */
export async function syncState(owner) {
  await owner.goto("/settings");
  if (await owner.locator("#updates [data-send-update]").count()) return "send";
  const state = (await owner.locator("#sync").getAttribute("data-sync")) ?? "off";
  const sending = await owner.locator("#updates").getByText("Background sync is sending it.").count();
  return state === "syncing" || sending ? "busy" : state;
}

/** Pause sync in Settings: changes stay on the hub until Resume. */
export async function pauseSync(owner) {
  await owner.goto("/settings#sync");
  await owner.locator("#sync").getByRole("button", { name: "Pause sync" }).click();
  await owner.locator('#sync[data-sync="paused"]').waitFor();
}

/** Resume sync in Settings: one passkey tap. */
export async function resumeSync(owner) {
  await owner.goto("/settings#sync");
  await owner.locator("#sync").getByRole("button", { name: "Resume sync" }).click();
  await owner.locator('#sync[data-sync]:not([data-sync="paused"]):not([data-sync="off"])').waitFor();
}

/** What Send says when the machines already have everything (decision 0040's branch). */
export const NOTHING_NEW = "Your machines already have everything.";

// ---------------------------------------------------------------- the machine's side

/** Puts the debug mixtaped where the hub hands builds out, as the owner would after a build. */
export function publishBuild(world) {
  const arch = { x64: "x86_64", arm64: "aarch64" }[os.arch()] ?? os.arch();
  const dist = path.join(world.state, "dist");
  fs.mkdirSync(dist, { recursive: true });
  const file = path.join(dist, `mixtaped-linux-${arch}`);
  fs.copyFileSync(path.join(BIN, "mixtaped"), file);
  return { arch, file };
}

/**
 * Writes an executable without this process ever holding it open for writing, so a fork
 * elsewhere can't inherit the handle and make exec fail with ETXTBSY (see commit 9ff1304).
 */
export function writeExecutable(file, text) {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  execFileSync("sh", ["-c", 'cat > "$1" && chmod 755 "$1"', "sh", file], { input: text });
}

/**
 * Fake machine tools in `<root>/fakebin`: `machine/systemctl` and `machine/loginctl` record
 * their arguments and do nothing (so no install can reach the real systemd user session),
 * and `ssh` runs its command locally as the machine named by the target, in that
 * machine's HOME under `<root>/machines/<host>`, with the shims first on PATH.
 */
export function writeFakeBin(root) {
  const bin = path.join(root, "fakebin");
  const shims = path.join(bin, "machine");
  for (const tool of ["systemctl", "loginctl"])
    writeExecutable(path.join(shims, tool), `#!/bin/sh\nprintf '%s\\n' "${tool} $*" >> "$HOME/.fake-${tool}.log"\nexit 0\n`);
  writeExecutable(
    path.join(bin, "ssh"),
    `#!/bin/sh
# Fake ssh: logs its arguments, then runs the last one as the machine after --.
printf '%s\\n' "$*" >> "${root}/ssh.log"
target=""; seen=""
for a; do
  if [ -n "$seen" ] && [ -z "$target" ]; then target="$a"; fi
  [ "$a" = "--" ] && seen=1
  cmd="$a"
done
host="\${target#*@}"
home="${root}/machines/$host"
[ -d "$home" ] || { echo "ssh: Could not resolve hostname $host: Name or service not known" >&2; exit 255; }
exec "${shims}/../run-as" "$host" "$home" "$cmd"
`,
  );
  // Runs a command as a machine: its HOME, its name (a private UTS namespace) and the shims.
  // `setsid` detaches from any controlling /dev/tty so the install script runs non-interactively
  // even when the hub itself was spawned under a PTY (as during SSH install journeys).
  writeExecutable(
    path.join(bin, "run-as"),
    `#!/bin/sh
host="$1"; home="$2"; cmd="$3"
exec setsid -w env -i PATH="${shims}:/usr/local/bin:/usr/bin:/bin" HOME="$home" USER=verify LANG=C.UTF-8 \\
  XDG_CONFIG_HOME="$home/.config" XDG_DATA_HOME="$home/.local/share" XDG_STATE_HOME="$home/.local/state" \\
  XDG_CACHE_HOME="$home/.cache" GIT_CONFIG_GLOBAL="$home/.gitconfig" GIT_CONFIG_NOSYSTEM=1 \\
  unshare -r -u sh -c 'hostname "$1" && exec sh -c "$2"' sh "$host" "$cmd"
`,
  );
  return { bin, shims, ssh: path.join(bin, "ssh"), runAs: path.join(bin, "run-as"), log: path.join(root, "ssh.log") };
}

/**
 * Runs a program without blocking: the proxy in front of the hub lives in this process,
 * so a synchronous child that talks to the hub (as `machine().mixtaped` does) would wait
 * on a proxy that can't answer. Resolves to `{ code, out }` with stdout and stderr.
 */
export function run(program, args, { env, timeout = 90000, input } = {}) {
  return new Promise((resolve, reject) => {
    // detached: true starts a new session without a controlling /dev/tty, so the install
    // script's interactive prompt never hangs when Playwright itself runs under a PTY.
    const stdin = input === undefined ? "ignore" : "pipe";
    const child = spawn(program, args, { env, stdio: [stdin, "pipe", "pipe"], detached: true });
    if (input !== undefined) child.stdin.end(input);
    let out = "";
    child.stdout.on("data", (d) => (out += d));
    child.stderr.on("data", (d) => (out += d));
    const timer = setTimeout(() => {
      try {
        process.kill(-child.pid, "SIGKILL");
      } catch {
        child.kill("SIGKILL");
      }
    }, timeout);
    child.on("error", reject);
    child.on("close", (code) => {
      clearTimeout(timer);
      resolve({ code, out });
    });
  });
}

/** `mixtaped ...args` as machine `m`; `path` puts extra folders first on its PATH. */
export function mixtaped(m, args, { path: extra, input } = {}) {
  const env = sandboxEnv(m.home, extra ? { PATH: `${extra}:${process.env.PATH}` } : {});
  return run(path.join(BIN, "mixtaped"), args, { env, input });
}

/** Runs a shell command as machine `m` (its HOME, its hostname, systemctl shimmed). */
export const runAsMachine = (fake, m, command) => run(fake.runAs, [m.name, m.home, command]);

/** `mixtape-hub ...args` as the hub's user, with the world's extra environment. */
export const hubCommand = (world, ...args) =>
  run(path.join(BIN, "mixtape-hub"), args, {
    env: sandboxEnv(world.home, { ...world.env, MIXTAPE_HUB_CONFIG: world.config }),
    timeout: 240000,
  });

/** Pairs machine `m` with a fresh code from the Machines page. */
export async function pairMachine(owner, world, m) {
  const { code } = await pairCode(owner);
  const r = await mixtaped(m, ["pair", world.url, code, "--machine", m.name]);
  expect(r.code, r.out).toBe(0);
  return r;
}

/** A machine's harness files: everything but mixtaped's own copies and state. */
export const harnessFiles = (m) => tree(m.home, [".local/share/mixtape", ".local/state/mixtape-client"]);

/** The local copy of a source on a machine. */
export const copy = (m, rel) => path.join(m.home, ".local/share/mixtape/sources", rel);
