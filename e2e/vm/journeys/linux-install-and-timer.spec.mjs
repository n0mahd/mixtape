// The one-line install on real machines: stock Ubuntu 24.04, Debian 12 and Arch Linux
// VMs under KVM (lib/vm.mjs), all paired with one throwaway hub. The owner works in
// Chromium as in every journey; the VMs run the hub's real install script, the static
// musl mixtaped it hands out, and their own systemd: real `systemctl --user`, a real
// mixtaped.timer firing every minute, real lingering across a real reboot, a real
// OpenSSH sshd for `mixtaped machines add` from the owner's workstation (the hub runs no
// SSH), and a real desktop-file-validate.
// Nothing on any VM is shimmed except the Omarchy launcher and xdg-settings on Arch,
// which a headless VM can't have.

import fs from "node:fs";
import { test, expect, shot, publishGuestBuild, waitUntil, GUEST_HOME } from "../../lib/vm.mjs";
import { pairCode, hubCommand, mixtaped, updateCount } from "../../lib/distribute.mjs";
import { machine } from "../../lib/world.mjs";
import { openEditor, saveText } from "../../lib/catalog.mjs";
import { skillMd } from "../../lib/library.mjs";
import { clientRow, ledgerOf, taps } from "../../lib/day.mjs";

test.use({ worldOptions: { tag: "vm-install" } });
test.describe.configure({ mode: "serial" });

let ubuntu;
let debian;
let arch;
let build;

const DEPLOY_LINK = `${GUEST_HOME}/.local/share/mixtape/sources/knowledge/skills/deploy`;
const DESKTOP = "~/.local/share/applications/Mixtape.desktop";
const both = (r) => `${r.stdout}${r.stderr}`;

/** What a finished install left on `vm`: the checked binary, the timer, lingering. */
async function expectInstalled(vm) {
  const sum = await vm.exec("sha256sum ~/.local/bin/mixtaped && stat -c %a ~/.local/bin/mixtaped", { check: true });
  const [line, mode] = sum.stdout.trim().split("\n");
  expect(line.split(/\s+/)[0], "the binary the hub handed out, byte for byte").toBe(build.sha256);
  expect(mode).toBe("755");
  const config = await vm.read("~/.config/mixtape/client.toml");
  expect(config).toContain(`machine = "${vm.hostname}"`);
  for (const unit of ["mixtaped.service", "mixtaped.timer", "mixtaped-wake.service"])
    expect(await vm.read(`~/.config/systemd/user/${unit}`)).toBe(fs.readFileSync(new URL(`../../../deploy/${unit}`, import.meta.url), "utf8"));
  const timer = await vm.exec("systemctl --user is-enabled mixtaped.timer; systemctl --user is-active mixtaped.timer");
  expect(timer.stdout.trim().split("\n"), both(timer)).toEqual(["enabled", "active"]);
  // The wake listener runs beside the timer, in its own sandbox, on the real systemd.
  const wake = await vm.exec("systemctl --user is-enabled mixtaped-wake.service; systemctl --user is-active mixtaped-wake.service");
  expect(wake.stdout.trim().split("\n"), both(wake)).toEqual(["enabled", "active"]);
}

/** The owner's workstation on this host: a CLI token saved by `mixtaped login`, and the
 * VMs' ssh wrapper first on its PATH, so `ssh mix@vm-debian` reaches the VM by name. */
let ws;
async function workstation(world, vm) {
  if (ws) return ws;
  const m = machine(world, "workstation");
  const made = await hubCommand(world, "token", "workstation");
  expect(made.code, made.out).toBe(0);
  const login = made.out.match(/mixtaped login \S+/)[0].split(" ").slice(1);
  const auth = await mixtaped(m, login, { input: made.out.match(/Token:\s+(\S+)/)[1] });
  expect(auth.code, auth.out).toBe(0);
  ws = { add: (target) => mixtaped(m, ["machines", "add", target], { path: vm.sshWrapperDir() }) };
  return ws;
}

/** mixtaped.timer's last trigger as systemd reports it. */
const lastTrigger = async (vm) =>
  (await vm.exec("systemctl --user show mixtaped.timer -p LastTriggerUSecMonotonic --value", { check: true })).stdout.trim();

/** Waits until mix's mixtaped.timer has fired again since `since` (a lastTrigger value). */
async function nextTrigger(vm, since) {
  return waitUntil(async () => {
    const now = await lastTrigger(vm);
    return now !== since && now !== "0" ? now : null;
  }, `${vm.name}'s mixtaped.timer to fire`, { timeout: 150000 });
}

test("three stock distributions boot under KVM and reach the hub at its own address", async ({ owner, world, fleet, auth }) => {
  build = publishGuestBuild(world);
  [ubuntu, debian, arch] = await Promise.all([
    fleet.start({ name: "ubuntu", distro: "ubuntu", hostname: "vm-ubuntu" }),
    fleet.start({ name: "debian", distro: "debian", hostname: "vm-debian" }),
    fleet.start({ name: "arch", distro: "arch", hostname: "vm-arch" }),
  ]);
  const os = {};
  for (const vm of [ubuntu, debian, arch]) {
    const r = await vm.exec(". /etc/os-release && echo \"$ID ${VERSION_ID:-rolling}\" && uname -m && cat /proc/sys/kernel/hostname", { check: true });
    test.info().attach(`${vm.name}: os, arch, hostname`, { body: r.stdout });
    const [id, machineArch, hostname] = r.stdout.trim().split("\n");
    os[vm.name] = id;
    expect(machineArch).toBe("x86_64");
    expect(hostname).toBe(vm.hostname);
    expect(await vm.reachesHub(), `${vm.name} reaches ${world.url}`).toBe(true);
  }
  expect(os.ubuntu).toMatch(/^ubuntu 24\.04$/);
  expect(os.debian).toMatch(/^debian 12$/);
  expect(os.arch).toMatch(/^arch /);

  // The stock facts later journeys stand on.
  expect((await debian.exec("command -v git")).code, "stock Debian has no git").not.toBe(0);
  const userns = await ubuntu.exec("cat /proc/sys/kernel/apparmor_restrict_unprivileged_userns", { check: true });
  expect(userns.stdout.trim(), "stock Ubuntu 24.04 restricts unprivileged user namespaces").toBe("1");

  // Under decision 0108, the owner's first passkey sign-in activates seamless background
  // sync and sends Update 1 automatically without a separate Send tap.
  expect(await updateCount(owner)).toBe(1);
});

test("Ubuntu 24.04 (headless): the one-liner from Machines installs, checks, pairs and starts the timer, and adds no launcher", async ({ owner, world }) => {
  await ubuntu.exec("mkdir -p ~/.claude", { check: true });
  const { command } = await pairCode(owner);
  expect(command).toMatch(new RegExp(`^curl -fsSL ${world.url}/install \\| sh -s -- \\S+$`));
  await shot(owner, "machines: the install command");

  const r = await ubuntu.exec(command);
  test.info().attach("install on Ubuntu", { body: both(r) });
  expect(r.code, both(r)).toBe(0);
  expect(both(r)).toContain("Downloading mixtaped for linux on x86_64");
  expect(both(r)).toContain(`Paired ${ubuntu.hostname} (mix)`);
  expect(both(r)).toContain("What mixtaped will change on this machine:");
  expect(both(r)).toContain("Done. mixtaped checks for updates every minute (log: journalctl --user -u mixtaped).");
  expect(both(r)).not.toContain("Couldn't turn on lingering");
  await expectInstalled(ubuntu);
  expect((await ubuntu.exec("loginctl show-user mix -p Linger --value")).stdout.trim()).toBe("yes");
  expect((await ubuntu.exec("readlink ~/.claude/skills/deploy")).stdout.trim(), "the first pass ran before Done").toBe(DEPLOY_LINK);
  expect(await ubuntu.lastApplied()).toBe(1);
  expect(await ubuntu.exists(DESKTOP), "no launcher entry on a machine with no desktop").toBe(false);

  await owner.goto("/machines");
  await expect(clientRow(owner, ubuntu.hostname).locator(".row-desc.ok")).toHaveText(/^Update 1, up to date/);
  await shot(owner, "machines: vm-ubuntu installed by the one-liner");
});

test("Ubuntu's mixtaped.timer fires on its own, twice, and each pass succeeds", async () => {
  const start = await lastTrigger(ubuntu);
  const first = await nextTrigger(ubuntu, start);
  await nextTrigger(ubuntu, first);
  const service = await ubuntu.exec("systemctl --user show mixtaped.service -p Result -p ExecMainStatus", { check: true });
  expect(service.stdout).toContain("Result=success");
  expect(service.stdout).toContain("ExecMainStatus=0");
  const log = await ubuntu.mixtapedLog();
  test.info().attach("mixtaped.service on Ubuntu (journal)", { body: log });
  expect(await ubuntu.lastApplied()).toBe(1);
});

test("Arch with Hyprland: the install adds a valid Omarchy launcher entry, chrome or brave by the default browser", async ({ owner, world }) => {
  // A headless VM has no Omarchy; its launcher script is stubbed, and records its arguments.
  await arch.exec(
    `mkdir -p ~/.claude ~/stubs
cat > ~/stubs/omarchy-launch-webapp <<'STUB'
#!/bin/sh
printf '%s\\n' "$*" >> "$HOME/stubs/launched"
STUB
chmod 755 ~/stubs/omarchy-launch-webapp`,
    { check: true },
  );
  const desktopEnv = 'export XDG_CURRENT_DESKTOP=Hyprland PATH="$HOME/stubs:$PATH"; ';

  let { command } = await pairCode(owner);
  let r = await arch.exec(desktopEnv + command);
  test.info().attach("install on Arch (Hyprland)", { body: both(r) });
  expect(r.code, both(r)).toBe(0);
  expect(both(r)).toContain(`Paired ${arch.hostname} (mix)`);
  await expectInstalled(arch);
  // The stock Arch cloud image has no polkit, so logind refuses mix's own lingering, and
  // the script says what that means.
  expect((await arch.exec("loginctl show-user mix -p Linger --value")).stdout.trim()).toBe("no");
  expect(both(r)).toContain("Couldn't turn on lingering (loginctl enable-linger), so mixtaped only runs while you're logged in.");

  let desktop = await arch.read(DESKTOP);
  test.info().attach("Mixtape.desktop (chromium default)", { body: desktop ?? "(missing)" });
  expect(desktop).toContain(`Exec=omarchy-launch-webapp "${world.url}/"`);
  expect(desktop).toContain("StartupWMClass=chrome-localhost__-Default");
  expect(desktop).toContain(`Icon=${GUEST_HOME}/.local/share/applications/icons/Mixtape.png`);
  const icon = await arch.exec("head -c 4 ~/.local/share/applications/icons/Mixtape.png | od -An -tx1", { check: true });
  expect(icon.stdout.trim().split(/\s+/), "the hub's PNG icon").toEqual(["89", "50", "4e", "47"]);
  const valid = await arch.exec(`desktop-file-validate ${DESKTOP}`);
  test.info().attach("desktop-file-validate", { body: both(valid) || "(no output)" });
  expect(valid.code, both(valid)).toBe(0);
  expect(both(valid)).not.toMatch(/error:/);
  // The entry's Exec line, run as the launcher would, opens the hub.
  const launch = await arch.exec(`${desktopEnv}eval "$(sed -n 's/^Exec=//p' ${DESKTOP})" && cat ~/stubs/launched`, { check: true });
  expect(launch.stdout.trim()).toBe(`${world.url}/`);

  // With Brave as the default browser, a reinstall names Brave's window class.
  await arch.exec("printf '#!/bin/sh\\necho brave-browser.desktop\\n' > ~/stubs/xdg-settings && chmod 755 ~/stubs/xdg-settings", { check: true });
  ({ command } = await pairCode(owner));
  r = await arch.exec(desktopEnv + command);
  test.info().attach("reinstall on Arch (Brave default)", { body: both(r) });
  expect(r.code, both(r)).toBe(0);
  expect(both(r)).not.toContain("Stopped part way");
  desktop = await arch.read(DESKTOP);
  expect(desktop).toContain("StartupWMClass=brave-localhost__-Default");
  expect((await arch.exec(`desktop-file-validate ${DESKTOP}`)).code).toBe(0);
  await expectInstalled(arch);
  expect(await arch.lastApplied()).toBe(1);
});

test("Debian 12 (stock) has no git: mixtaped machines add refuses cleanly before installing or pairing", async ({ world }) => {
  expect((await debian.exec("command -v git")).code, "stock Debian has no git").not.toBe(0);
  await debian.exec("mkdir -p ~/.claude", { check: true });

  const r = await (await workstation(world, debian)).add(`mix@${debian.hostname}`);
  test.info().attach("mixtaped machines add mix@vm-debian (no git)", { body: r.out });
  expect(r.code, r.out).not.toBe(0);
  expect(r.out).toContain("git is required for mixtaped");
  expect(r.out).toContain("Nothing was installed or paired");
  expect((await debian.exec("test -e ~/.local/bin/mixtaped || test -e ~/.config/mixtape/client.toml")).code).not.toBe(0);
  expect(await debian.lastApplied(), "nothing applied without git").toBeNull();
  // The workstation checks with the hub, so a refused install is never called installed.
  expect(r.out).not.toContain("Installed and paired");
});

test("Debian 12 with git installed: mixtaped machines add installs over real SSH and applies the update", async ({ owner, world }) => {
  const polkit = (await debian.exec("test -e /usr/share/polkit-1/actions || command -v pkcheck")).code === 0;
  const apt = await debian.exec(
    "sudo DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=600 -qq update && sudo DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=600 -qq install -y git >/dev/null",
    { timeout: 900000 },
  );
  expect(apt.code, both(apt)).toBe(0);

  const r = await (await workstation(world, debian)).add(`mix@${debian.hostname}`);
  test.info().attach("mixtaped machines add mix@vm-debian (with git)", { body: r.out });
  expect(r.code, r.out).toBe(0);
  expect(r.out).toContain(`Installing mixtaped on mix@${debian.hostname} over SSH`);
  expect(r.out).toContain(`Paired ${debian.hostname} (mix)`);
  expect(r.out).toContain(`Installed and paired on mix@${debian.hostname}.`);
  await expectInstalled(debian);

  // Lingering on stock Debian: whatever logind decides, the script must tell the truth.
  const linger = (await debian.exec("loginctl show-user mix -p Linger --value")).stdout.trim();
  test.info().annotations.push({ type: "stock Debian", description: `polkit ${polkit ? "present" : "absent"}; Linger=${linger}` });
  if (linger !== "yes") expect(r.out).toContain("Couldn't turn on lingering (loginctl enable-linger)");
  else expect(r.out).not.toContain("Couldn't turn on lingering");

  expect(await debian.lastApplied()).toBe(await updateCount(owner));
  expect((await debian.exec("readlink ~/.claude/skills/deploy")).stdout.trim()).toBe(DEPLOY_LINK);

  await owner.goto("/machines");
  await expect(ledgerOf(owner, debian.hostname).locator(".ledger-sum")).toHaveText("1 paired");
  await expect(clientRow(owner, debian.hostname).locator(".row-desc.ok")).toHaveText(/up to date/);
  await shot(owner, "machines: vm-debian installed over ssh");
});

test("after a real reboot, lingering keeps Ubuntu syncing with nobody logged in; Arch, without lingering, waits for a login", async ({ owner, auth }) => {
  await Promise.all([ubuntu.reboot(), arch.reboot()]);
  for (const vm of [ubuntu, arch]) expect(await vm.sessionsOf("mix"), `${vm.name}: mix isn't logged in`).toEqual([]);
  // logind starts lingering users' managers shortly after boot; sshd may answer first.
  await waitUntil(
    async () => (await ubuntu.exec("loginctl show-user mix -p State --value", { as: "root" })).stdout.trim() === "lingering",
    "ubuntu: logind to list mix as lingering after the reboot",
    { timeout: 60000, every: 2000 },
  );
  const archManager = await arch.exec("systemctl is-active user@$(id -u mix).service", { as: "root" });
  expect(archManager.stdout.trim(), "Arch: no lingering, so no user manager for mix").toBe("inactive");
  const archBefore = await arch.lastApplied({ as: "root" });

  // A change the owner makes while the machines sit there with no one logged in.
  const before = await taps(auth);
  await owner.goto("/skills/private/pdf-tools");
  await openEditor(owner, "pdf-tools");
  await saveText(owner, skillMd("pdf-tools", "Read and merge PDF files", "Rebooted machines get this too."));
  await expect(owner).toHaveURL(/sent=1/);
  expect(await taps(auth), "background sync needs no extra passkey tap").toBe(before);
  const n = await updateCount(owner);
  const skill = `${GUEST_HOME}/.local/share/mixtape/sources/knowledge/skills/pdf-tools/SKILL.md`;

  await waitUntil(async () => (await ubuntu.lastApplied({ as: "root" })) === n, `ubuntu to apply update ${n} on its own`);
  expect(await ubuntu.read(skill, { as: "root" })).toContain("Rebooted machines get this too.");
  expect(await ubuntu.sessionsOf("mix"), "ubuntu: still nobody logged in").toEqual([]);
  test.info().attach("mixtaped.service on ubuntu after reboot", { body: await ubuntu.mixtapedLog() });

  // Arch gets a full timer minute more, and still applies nothing while nobody is logged in.
  await new Promise((r) => setTimeout(r, 70000));
  expect(await arch.lastApplied({ as: "root" }), "arch: nothing runs without a login").toBe(archBefore);
  // mix logs in (any command over ssh): the user manager starts and the timer catches up.
  expect((await arch.exec("systemctl --user is-active mixtaped.timer")).stdout.trim()).toBe("active");
  await waitUntil(async () => (await arch.lastApplied()) === n, `arch to apply update ${n} once mix is logged in`);
  expect(await arch.read(skill)).toContain("Rebooted machines get this too.");

  await owner.goto("/machines");
  for (const vm of [ubuntu, arch])
    await expect(clientRow(owner, vm.hostname).locator(".row-desc.ok")).toHaveText(new RegExp(`^Update ${n}, up to date`));
  await shot(owner, "machines: rebooted VMs up to date");
});
