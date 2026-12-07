// Real Linux machines for the VM journeys (e2e/vm/journeys, `npm run verify:vm`): stock
// cloud images baked once by e2e/vm/bake.sh, each booted under KVM on a copy-on-write
// overlay inside its world, so a golden image is never written to.
//
// A VM reaches the world's throwaway hub at the same address the owner's browser uses
// (`http://localhost:<port>`): an SSH connection as root holds a reverse forward from the
// guest's 127.0.0.1:<port> to this machine's. No TLS, no CA, nothing on the network.
// Dropping that connection takes the machine offline (`disconnectHub`). Commands run
// over separate SSH connections, as `mix` (the machine's user) or root.
//
// Teardown: the `fleet` fixture stops every VM it started when the worker's world goes.
// If the worker dies first, an exit hook kills them, and each VM's QEMU PID stays in
// `<world>/vms/<name>/qemu.pid` for `kill $(cat …)` after an aborted run. Nothing is ever
// killed by name.

import { execFileSync, spawn } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import { test as ownerTest, expect } from "./owner.mjs";
import { REPO, buildBinaries } from "./world.mjs";

export { expect };
export { shot } from "./owner.mjs";

export const CACHE =
  process.env.MIXTAPE_VM_CACHE ?? path.join(process.env.XDG_CACHE_HOME ?? path.join(os.homedir(), ".cache"), "mixtape-vm");
export const KEY = path.join(CACHE, "vm_key");
/** The account every VM has (e2e/vm/cloud-init): passwordless sudo, the cache's key. */
export const USER = "mix";
export const GUEST_HOME = `/home/${USER}`;
export const DISTROS = ["ubuntu", "debian", "arch"];
export const golden = (distro) => path.join(CACHE, `${distro}.golden.qcow2`);

/** The static mixtaped the guests run: any glibc, or none, can start it. */
export const MUSL_MIXTAPED = path.join(REPO, "target/x86_64-unknown-linux-musl/release/mixtaped");

const onPath = (cmd, dirs = process.env.PATH.split(":")) =>
  dirs
    .map((d) => path.join(d, cmd))
    .find((p) => {
      try {
        fs.accessSync(p, fs.constants.X_OK);
        return fs.statSync(p).isFile();
      } catch {
        return false;
      }
    });

/**
 * What this machine lacks to run the VM journeys for `distros`: `{ ok, problems, message }`,
 * where `message` says how to set it up.
 */
export function checkVmEnv(distros = DISTROS) {
  const problems = [];
  if (process.platform !== "linux" || process.arch !== "x64")
    problems.push(`the VM images are x86_64 Linux under KVM; this is ${process.platform} on ${process.arch}`);
  try {
    fs.accessSync("/dev/kvm", fs.constants.R_OK | fs.constants.W_OK);
  } catch {
    problems.push("/dev/kvm is missing or not usable by this user (turn on virtualisation, load kvm, join the kvm group)");
  }
  for (const tool of ["qemu-system-x86_64", "qemu-img", "ssh"])
    if (!onPath(tool)) problems.push(`${tool} isn't installed`);
  if (!fs.existsSync(KEY)) problems.push(`no VM key at ${KEY} (bake.sh makes it)`);
  for (const d of distros) if (!fs.existsSync(golden(d))) problems.push(`no golden image for ${d} at ${golden(d)}`);
  const message = problems.length
    ? [
        "The VM journeys can't run on this machine:",
        ...problems.map((p) => `  - ${p}`),
        "",
        "To set up (once, about 4.5 GB in ~/.cache/mixtape-vm):",
        "  Debian/Ubuntu: sudo apt-get install qemu-system-x86 qemu-utils cloud-image-utils",
        "  Arch:          sudo pacman -S qemu-base cdrtools",
        "  then:          cd e2e && npm run vm:bake",
        "Delete it all again with: e2e/vm/bake.sh --clean",
      ].join("\n")
    : "";
  return { ok: problems.length === 0, problems, message };
}

/**
 * Global setup for the VM config: the hub and debug mixtaped as usual, then a static musl
 * mixtaped for the guests (cargo zigbuild when installed, else cargo with musl-tools).
 * `MIXTAPE_VM_MIXTAPED` names a prebuilt one instead.
 */
export function buildForVms() {
  const env = checkVmEnv();
  if (!env.ok) throw new Error(env.message);
  buildBinaries();
  if (process.env.MIXTAPE_VM_MIXTAPED) return;
  const args = ["--release", "-q", "-p", "mixtape-client", "--target", "x86_64-unknown-linux-musl"];
  const zig = onPath("cargo-zigbuild");
  try {
    execFileSync("cargo", zig ? ["zigbuild", ...args] : ["build", ...args], { cwd: REPO, stdio: "inherit" });
  } catch {
    throw new Error(
      "Couldn't build the static mixtaped the VMs run. Install the target (rustup target add x86_64-unknown-linux-musl) " +
        "and either musl-tools (Debian/Ubuntu) or cargo-zigbuild with zig, or set MIXTAPE_VM_MIXTAPED to a static build.",
    );
  }
}

/** The mixtaped build the guests get. */
export const guestMixtaped = () => process.env.MIXTAPE_VM_MIXTAPED ?? MUSL_MIXTAPED;

/**
 * Puts the guests' mixtaped where the hub hands builds out (in place of the debug build
 * the world starts with), as the owner would after the musl build in the hub guide.
 * Returns its path and SHA-256.
 */
export function publishGuestBuild(world) {
  const dist = path.join(world.state, "dist");
  fs.mkdirSync(dist, { recursive: true, mode: 0o700 });
  const file = path.join(dist, "mxtp-linux-x86_64");
  fs.copyFileSync(guestMixtaped(), file);
  fs.chmodSync(file, 0o755);
  const sha256 = crypto.createHash("sha256").update(fs.readFileSync(file)).digest("hex");
  return { file, sha256 };
}

// ---------------------------------------------------------------- ssh plumbing

const vmBin = (world) => path.join(world.root, "vmbin");
const sshConfig = (world) => path.join(world.root, "ssh_config");
/** This machine's real ssh, never the wrapper. */
const realSsh = () => onPath("ssh", process.env.PATH.split(":").filter((d) => !d.endsWith("/vmbin"))) ?? "/usr/bin/ssh";

function writeSshWrapper(world) {
  const dir = vmBin(world);
  const file = path.join(dir, "ssh");
  if (fs.existsSync(file)) return dir;
  fs.mkdirSync(dir, { recursive: true });
  if (!fs.existsSync(sshConfig(world))) fs.writeFileSync(sshConfig(world), "");
  // Written by a child so this process never holds an executable open for writing (ETXTBSY).
  execFileSync("sh", ["-c", 'cat > "$1" && chmod 755 "$1"', "sh", file], {
    input: `#!/bin/sh\n# The VMs' names, ports and key for ssh run in the world.\nexec ${realSsh()} -F "${sshConfig(world)}" "$@"\n`,
  });
  return dir;
}

function freePort() {
  return new Promise((resolve, reject) => {
    const s = net.createServer();
    s.listen(0, "127.0.0.1", () => {
      const { port } = s.address();
      s.close(() => resolve(port));
    });
    s.on("error", reject);
  });
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const alive = (pid) => {
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
};

/** Runs a program without blocking this process (the hub's proxy lives here). */
function run(program, args, { timeout = 300000, input, stdio } = {}) {
  return new Promise((resolve, reject) => {
    const child = spawn(program, args, { stdio: stdio ?? [input === undefined ? "ignore" : "pipe", "pipe", "pipe"] });
    let stdout = "";
    let stderr = "";
    child.stdout?.on("data", (d) => (stdout += d));
    child.stderr?.on("data", (d) => (stderr += d));
    const timer = setTimeout(() => child.kill("SIGKILL"), timeout);
    child.on("error", reject);
    child.on("close", (code) => {
      clearTimeout(timer);
      resolve({ code, stdout, stderr });
    });
    if (input !== undefined) child.stdin.end(input);
  });
}

const quote = (s) => `'${String(s).replace(/'/g, `'\\''`)}'`;

// Every VM still running in this process, killed on exit if teardown never ran.
const LIVE = new Set();
process.on("exit", () => {
  for (const vm of LIVE) if (vm.pid && alive(vm.pid)) process.kill(vm.pid, "SIGKILL");
});

// ---------------------------------------------------------------- one VM

export class Vm {
  constructor(world, { name, distro, hostname = `vm-${name}`, memoryMb = 1536, cpus = 2 }) {
    if (!DISTROS.includes(distro)) throw new Error(`unknown distro ${distro} (${DISTROS.join(", ")})`);
    Object.assign(this, { world, name, distro, hostname, memoryMb, cpus });
    this.dir = path.join(world.root, "vms", name);
    this.disk = path.join(this.dir, "run.qcow2");
    this.console = path.join(this.dir, "console.log");
    this.pidFile = path.join(this.dir, "qemu.pid");
    this.alias = hostname;
    this.hubWanted = false;
  }

  /** Control socket for one kind of connection (`hub`, `root`, `mix`), in a short folder. */
  ctl(kind) {
    return path.join(this.world.runtime, `${this.name}-${kind}`);
  }

  sshArgs(user, extra = []) {
    return ["-F", sshConfig(this.world), "-l", user, ...extra];
  }

  async boot() {
    fs.mkdirSync(this.dir, { recursive: true });
    execFileSync("qemu-img", ["create", "-q", "-f", "qcow2", "-F", "qcow2", "-b", golden(this.distro), this.disk]);
    this.sshPort = await freePort();
    writeSshWrapper(this.world);
    fs.appendFileSync(
      sshConfig(this.world),
      [
        `Host ${this.alias}`,
        "  HostName 127.0.0.1",
        `  Port ${this.sshPort}`,
        `  HostKeyAlias ${this.alias}`,
        `  User ${USER}`,
        `  IdentityFile ${KEY}`,
        "  IdentitiesOnly yes",
        `  UserKnownHostsFile ${path.join(this.world.root, "known_hosts")}`,
        "  StrictHostKeyChecking accept-new",
        "  LogLevel ERROR",
        "  ConnectTimeout 10",
        "  ServerAliveInterval 5",
        "  ServerAliveCountMax 6",
        "",
      ].join("\n"),
    );
    const r = await run(
      "qemu-system-x86_64",
      [
        "-name", `mixtape-${this.name}`,
        "-machine", "q35",
        "-accel", "kvm",
        "-cpu", "host",
        "-m", String(this.memoryMb),
        "-smp", String(this.cpus),
        "-drive", `file=${this.disk},if=virtio,format=qcow2`,
        "-netdev", `user,id=n0,hostfwd=tcp:127.0.0.1:${this.sshPort}-:22`,
        "-device", "virtio-net-pci,netdev=n0",
        "-device", "virtio-rng-pci",
        "-display", "none",
        "-serial", `file:${this.console}`,
        "-daemonize",
        "-pidfile", this.pidFile,
      ],
      { timeout: 60000, stdio: ["ignore", "ignore", "pipe"] },
    );
    if (r.code !== 0) throw new Error(`qemu didn't start ${this.name} (${r.code}): ${r.stderr}`);
    this.pid = Number(fs.readFileSync(this.pidFile, "utf8").trim());
    LIVE.add(this);
    await this.waitForSsh();
    await this.exec(
      `hostnamectl set-hostname ${quote(this.hostname)} 2>/dev/null || { echo ${quote(this.hostname)} > /etc/hostname; hostname ${quote(this.hostname)}; }
grep -q ' ${this.hostname}$' /etc/hosts || echo '127.0.1.1 ${this.hostname}' >> /etc/hosts`,
      { as: "root", check: true },
    );
    await this.reconnectHub();
    return this;
  }

  /** The last lines of the serial console, for errors. */
  consoleTail(lines = 40) {
    try {
      return fs.readFileSync(this.console, "utf8").split("\n").slice(-lines).join("\n");
    } catch {
      return "(no console log)";
    }
  }

  async waitForSsh(ms = 240000, until = async () => true) {
    const end = Date.now() + ms;
    for (;;) {
      if (!alive(this.pid)) throw new Error(`${this.name}'s QEMU exited. Console:\n${this.consoleTail()}`);
      const r = await run(realSsh(), [...this.sshArgs("root", ["-o", "ControlPath=none", "-o", "ConnectTimeout=5", "-T"]), this.alias, "true"], {
        timeout: 20000,
      });
      if (r.code === 0 && (await until())) return;
      if (Date.now() > end) throw new Error(`timed out waiting for ssh on ${this.name}. Console:\n${this.consoleTail()}`);
      await sleep(2000);
    }
  }

  /** Starts a background master connection for `kind`, optionally holding the hub forward. */
  async openMaster(kind, user, forward = false) {
    const ctl = this.ctl(kind);
    fs.rmSync(ctl, { force: true });
    const log = fs.openSync(path.join(this.dir, `ssh-${kind}.log`), "a");
    const port = this.world.port;
    const extra = ["-M", "-N", "-f", "-S", ctl, "-o", "ControlPersist=yes", "-o", "ExitOnForwardFailure=yes"];
    if (forward) extra.push("-R", `127.0.0.1:${port}:127.0.0.1:${port}`);
    // -f backgrounds ssh with its stdio still open: a file, never a pipe this process waits on.
    const r = await new Promise((resolve, reject) => {
      const child = spawn(realSsh(), [...this.sshArgs(user, extra), this.alias], { stdio: ["ignore", log, log] });
      child.on("error", reject);
      child.on("exit", (code) => resolve(code));
    });
    fs.closeSync(log);
    if (r !== 0) throw new Error(`ssh ${kind} connection to ${this.name} failed (${r}); see ${path.join(this.dir, `ssh-${kind}.log`)}`);
  }

  async closeMaster(kind) {
    const ctl = this.ctl(kind);
    if (!fs.existsSync(ctl)) return;
    await run(realSsh(), [...this.sshArgs("root", ["-S", ctl, "-O", "exit"]), this.alias], { timeout: 15000 });
    fs.rmSync(ctl, { force: true });
  }

  /**
   * Runs `cmd` with sh on the VM as `as` ("mix" or "root") and resolves to
   * `{ code, stdout, stderr }`. As mix, XDG_RUNTIME_DIR is set so `systemctl --user` works
   * and ~/.local/bin is on PATH. `check: true` throws on a non-zero exit.
   */
  async exec(cmd, { as = USER, timeout = 300000, input, check = false } = {}) {
    const kind = as === "root" ? "root" : "mix";
    if (!fs.existsSync(this.ctl(kind))) await this.openMaster(kind, as);
    const prelude =
      as === "root" ? "" : `: "\${XDG_RUNTIME_DIR:=/run/user/$(id -u)}"; export XDG_RUNTIME_DIR; PATH="$HOME/.local/bin:$PATH"; `;
    const args = [...this.sshArgs(as, ["-S", this.ctl(kind), "-o", "ControlMaster=no", "-T"]), this.alias, "--", `sh -c ${quote(prelude + cmd)}`];
    const r = await run(realSsh(), args, { timeout, input });
    if (check && r.code !== 0) throw new Error(`on ${this.name} as ${as}: ${cmd}\nexit ${r.code}\n${r.stdout}${r.stderr}`);
    return r;
  }

  /** A file's text on the VM (`~` is mix's home), or null when it isn't there. */
  async read(file, { as = USER } = {}) {
    const r = await this.exec(`cat ${file.replace(/^~/, GUEST_HOME)}`, { as });
    return r.code === 0 ? r.stdout : null;
  }

  async exists(file, { as = USER } = {}) {
    return (await this.exec(`test -e ${file.replace(/^~/, GUEST_HOME)}`, { as })).code === 0;
  }

  /** The update mixtaped last applied here (its state file), or null before any. */
  async lastApplied({ as = USER } = {}) {
    const text = await this.read(`${GUEST_HOME}/.local/state/mixtape-client/state.json`, { as });
    return text ? (JSON.parse(text).last_applied ?? null) : null;
  }

  /** Lines mixtaped.service logged on this VM since boot (the system journal, read as root). */
  async mixtapedLog() {
    const r = await this.exec(`journalctl -b --no-pager -o cat _SYSTEMD_USER_UNIT=mixtaped.service _UID=$(id -u ${USER})`, { as: "root" });
    return r.stdout;
  }

  /** mix's login sessions right now (lingering alone keeps none). */
  async sessionsOf(user = USER) {
    const r = await this.exec(`loginctl list-sessions --no-legend | awk -v u=${user} '$3 == u { print $1 }'`, { as: "root" });
    return r.stdout.split("\n").filter(Boolean);
  }

  /** The hub answers at the address the guest knows it by (`world.url`). Asked as root, so
   * checking never gives mix a login session. */
  async reachesHub() {
    const r = await this.exec(`curl -s -o /dev/null -m 5 -w '%{http_code}' ${this.world.url}/install`, { as: "root" });
    return r.stdout.trim() !== "000" && r.stdout.trim() !== "";
  }

  /** Takes the machine offline: drops the reverse forward to the hub. */
  async disconnectHub() {
    this.hubWanted = false;
    await this.closeMaster("hub");
  }

  /** Brings it back: opens the reverse forward again and checks the hub answers. */
  async reconnectHub() {
    this.hubWanted = true;
    await this.closeMaster("hub");
    await this.openMaster("hub", "root", true);
    if (!(await this.reachesHub())) throw new Error(`${this.name} can't reach the hub at ${this.world.url} through the forward`);
  }

  /** Sets the guest's wall clock to the real time plus `seconds` (NTP off, so it stays). */
  async setClockOffset(seconds) {
    const at = Math.floor(Date.now() / 1000) + seconds;
    await this.exec(`timedatectl set-ntp false 2>/dev/null || true; date -u -s @${at} >/dev/null`, { as: "root", check: true });
  }

  /** Puts the guest's clock back to the real time and NTP back on. */
  async restoreClock() {
    const now = Math.floor(Date.now() / 1000);
    await this.exec(`date -u -s @${now} >/dev/null && { timedatectl set-ntp true 2>/dev/null || true; }`, { as: "root", check: true });
  }

  /** The guest's clock, seconds since the epoch. */
  async clock() {
    return Number((await this.exec("date +%s", { as: "root", check: true })).stdout.trim());
  }

  /**
   * Reboots the guest for real and waits for it to come back (a new boot id). Only root
   * connects afterwards (and the hub forward, if it was up), so mix has no login session
   * until a journey runs something as mix.
   */
  async reboot() {
    const before = (await this.exec("cat /proc/sys/kernel/random/boot_id", { as: "root", check: true })).stdout.trim();
    await this.exec("systemctl reboot", { as: "root", timeout: 15000 });
    for (const kind of ["hub", "root", "mix"]) {
      await this.closeMaster(kind).catch(() => {});
      fs.rmSync(this.ctl(kind), { force: true });
    }
    await this.waitForSsh(240000, async () => {
      const r = await run(realSsh(), [...this.sshArgs("root", ["-o", "ControlPath=none", "-T"]), this.alias, "cat /proc/sys/kernel/random/boot_id"], {
        timeout: 20000,
      });
      return r.code === 0 && r.stdout.trim() !== before;
    });
    if (this.hubWanted) await this.reconnectHub();
  }

  /**
   * The folder holding an `ssh` that reaches this VM by its hostname (`ssh mix@vm-debian`),
   * through the world's ssh_config; put it first on PATH for `mixtaped machines add`.
   */
  sshWrapperDir() {
    return writeSshWrapper(this.world);
  }

  /** Powers the guest off (or kills it after 30 s) and closes its connections. */
  async stop() {
    if (!this.pid || !alive(this.pid)) {
      LIVE.delete(this);
      return;
    }
    await this.exec("systemctl poweroff", { as: "root", timeout: 10000 }).catch(() => {});
    for (const kind of ["hub", "root", "mix"]) await this.closeMaster(kind).catch(() => {});
    const end = Date.now() + 30000;
    while (alive(this.pid) && Date.now() < end) await sleep(500);
    if (alive(this.pid)) process.kill(this.pid, "SIGKILL");
    LIVE.delete(this);
  }
}

/** Starts a VM in `world` (see Vm); stop it with `vm.stop()`, or let `fleet` do it. */
export async function startVm(world, opts) {
  const vm = new Vm(world, opts);
  try {
    return await vm.boot();
  } catch (e) {
    await vm.stop().catch(() => {});
    throw e;
  }
}

/**
 * The owner's test (lib/owner.mjs) plus `fleet`: `fleet.start({ name, distro, … })` boots
 * a VM in the worker's world, and every VM it started is stopped at teardown, before the
 * world goes. A machine without KVM or baked images fails the run with how to set it up.
 */
export const test = ownerTest.extend({
  fleet: [
    async ({ world }, use) => {
      const vms = [];
      const fleet = {
        vms,
        async start(opts) {
          const env = checkVmEnv([opts.distro]);
          if (!env.ok) throw new Error(env.message);
          const vm = new Vm(world, opts);
          vms.push(vm);
          return vm.boot();
        },
      };
      await use(fleet);
      await Promise.all(vms.map((vm) => vm.stop().catch(() => {})));
    },
    { scope: "worker", timeout: 180000 },
  ],
});

/** Waits until `check()` is truthy (polling every `every` ms), or fails saying `what`. */
export async function waitUntil(check, what, { timeout = 180000, every = 5000 } = {}) {
  const end = Date.now() + timeout;
  let last;
  for (;;) {
    last = await check();
    if (last) return last;
    if (Date.now() > end) throw new Error(`timed out after ${timeout / 1000}s waiting for ${what}`);
    await sleep(every);
  }
}

