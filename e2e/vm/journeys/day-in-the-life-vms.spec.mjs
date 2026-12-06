// A day with two real machines: stock Ubuntu 24.04 and Arch Linux VMs under KVM
// (lib/vm.mjs), paired to one throwaway hub by the one-liner. Nobody runs mixtaped by
// hand after the install: every update reaches the VMs through their own
// mixtaped.timer, so this is the day as the owner's machines live it.
//
// Background sync is on from the first passkey check (decision 0108); the one tap is
// Send update for the guests' mixtaped build. A skill and the global instructions then
// reach both VMs with no tap. Ubuntu goes offline (its hub link dropped), a routine save
// and a hook change go out signed by the delegation, and Ubuntu's own clock moves a day
// on. Back online, Ubuntu takes both on its own timer: the delegation never expires, it
// ends only with Pause. Last, the check the hub makes before it runs an MCP server walled
// off, run on stock Ubuntu: AppArmor's unprivileged-userns restriction stops bubblewrap
// until the sysctl is turned off.

import { test, expect, shot, publishGuestBuild, waitUntil, GUEST_HOME } from "../../lib/vm.mjs";
import { pairCode, sendNow, updateCount } from "../../lib/distribute.mjs";
import { openEditor, saveText } from "../../lib/catalog.mjs";
import { press, skillMd } from "../../lib/library.mjs";
import { clientRow, noSideScroll, taps } from "../../lib/day.mjs";

test.use({ worldOptions: { tag: "vm-day" } });
test.describe.configure({ mode: "serial" });

let ubuntu;
let arch;
const both = (r) => `${r.stdout}${r.stderr}`;
const copyOf = (rel) => `${GUEST_HOME}/.local/share/mixtape/sources/knowledge/${rel}`;

/** Waits until `vm` has applied update `n` through its own timer. */
const appliedByTimer = (vm, n) =>
  waitUntil(async () => (await vm.lastApplied()) === n, `${vm.name} to apply update ${n} on its own timer`, { timeout: 180000 });

test("Ubuntu and Arch install from the one-liner and take the newest update", async ({ owner, world, fleet }) => {
  publishGuestBuild(world);
  [ubuntu, arch] = await Promise.all([
    fleet.start({ name: "ubuntu", distro: "ubuntu", hostname: "vm-ubuntu" }),
    fleet.start({ name: "arch", distro: "arch", hostname: "vm-arch" }),
  ]);
  await sendNow(owner);
  const first = await updateCount(owner);
  for (const vm of [ubuntu, arch]) {
    await vm.exec("mkdir -p ~/.claude ~/.codex", { check: true });
    const { command } = await pairCode(owner);
    const r = await vm.exec(command);
    test.info().attach(`install on ${vm.name}`, { body: both(r) });
    expect(r.code, both(r)).toBe(0);
    expect(await vm.lastApplied()).toBe(first);
  }
  await owner.goto("/machines");
  for (const vm of [ubuntu, arch])
    await expect(clientRow(owner, vm.hostname).locator(".row-desc.ok")).toHaveText(new RegExp(`^Update ${first}, up to date`));
  await shot(owner, "machines: two real machines up to date");
});

test("a skill and the instructions reach both VMs by their timers with no tap", async ({ owner, auth }) => {
  await owner.goto("/");
  await expect(owner.locator("a.live-pill")).toHaveAttribute("data-sync", /synced|syncing/);
  await shot(owner, "home: background sync on");

  const before = await taps(auth);
  const start = await updateCount(owner);
  await owner.goto("/skills/private/pdf-tools");
  await openEditor(owner, "pdf-tools");
  await saveText(owner, skillMd("pdf-tools", "Read and merge PDF files", "Use qpdf. Never upload a PDF anywhere."));
  await expect(owner).toHaveURL(/\/skills\/private\/pdf-tools\?.*sent=1/);
  await owner.goto("/instructions/global/AGENTS.md");
  await openEditor(owner, "Global AGENTS.md");
  await saveText(owner, "# Global agent instructions\n\nAlways use the simplest solution that works.\n\nWrite the test first.\n");
  await expect(owner).toHaveURL(/sent=1/);
  expect(await taps(auth), "routine work takes no tap").toBe(before);
  const n = await updateCount(owner);
  expect(n, "each save became an update").toBe(start + 2);

  for (const vm of [ubuntu, arch]) {
    await appliedByTimer(vm, n);
    expect(await vm.read(copyOf("skills/pdf-tools/SKILL.md"))).toContain("Never upload a PDF anywhere.");
    expect(await vm.read("~/.codex/AGENTS.md")).toContain("Write the test first.");
  }
  await owner.goto("/machines");
  for (const vm of [ubuntu, arch])
    await expect(clientRow(owner, vm.hostname).locator(".row-desc.ok")).toHaveText(new RegExp(`^Update ${n}, up to date`), { timeout: 25000 });
  await noSideScroll(owner);
  await shot(owner, "machines: both VMs took the routine updates on their own");
  expect(await taps(auth)).toBe(before);
});

test("offline a day on its own clock, Ubuntu takes the delegated updates when it is back", async ({ owner, auth }) => {
  const kept = await ubuntu.lastApplied();
  await ubuntu.disconnectHub();
  expect(await ubuntu.reachesHub(), "Ubuntu is offline").toBe(false);

  // While Ubuntu is away: a routine save and a hook change, both signed by the
  // delegation with no tap; Arch takes them.
  const before = await taps(auth);
  await owner.goto("/memory/user-tz");
  await openEditor(owner, "user-tz");
  await saveText(owner, "---\nname: user-tz\ndescription: The owner's time zone\nmetadata:\n  type: user\n  host: all\n---\nEastern, and the VMs keep their own clocks. See [[verify-outcomes]].\n");
  await expect(owner).toHaveURL(/sent=1/);
  await owner.goto("/hooks/global/no-rm/edit");
  await owner.getByLabel("Script text").fill("#!/bin/sh\n# Tightened today.\nexit 0\n");
  await press(owner, owner.getByRole("button", { name: "Save" }), /\/hooks\?.*sent=1/);
  expect(await taps(auth), "no tap for either").toBe(before);
  await waitUntil(async () => (await updateCount(owner)) === kept + 2, "both saves to become updates", { timeout: 30000 });
  const newest = await updateCount(owner);
  await appliedByTimer(arch, newest);

  // A day passes on Ubuntu's clock (and only there). The delegation never expires, so
  // back online Ubuntu takes both on its own timer.
  await ubuntu.setClockOffset(25 * 3600);
  expect(await ubuntu.clock()).toBeGreaterThan(Math.floor(Date.now() / 1000) + 24 * 3600);
  await ubuntu.reconnectHub();
  await appliedByTimer(ubuntu, newest);
  const log = await ubuntu.mixtapedLog();
  test.info().attach("mixtaped.service on Ubuntu (clock +25h)", { body: log });
  expect(log).not.toContain("refused");
  for (const vm of [ubuntu, arch]) expect(await vm.read(copyOf("hooks/no-rm/check.sh"))).toContain("Tightened today.");
  expect(await ubuntu.read("~/.claude/settings.json")).toContain("mixtape:no-rm");
  await ubuntu.restoreClock();
  expect(Math.abs((await ubuntu.clock()) - Math.floor(Date.now() / 1000))).toBeLessThan(120);

  await owner.goto("/machines");
  for (const vm of [ubuntu, arch])
    await expect(clientRow(owner, vm.hostname).locator(".row-desc.ok")).toHaveText(new RegExp(`^Update ${newest}, up to date`), { timeout: 25000 });
  await shot(owner, "machines: ubuntu caught up after a day away");
});

test("stock Ubuntu 24.04: AppArmor stops the hub's bubblewrap check until unprivileged user namespaces are allowed", async () => {
  // The same check the hub makes before it runs any MCP server walled off
  // (mixtape-gateway's Isolation::check): bubblewrap from /usr/bin, root's alone, builds
  // the namespaces a server gets and runs `true`.
  const probe = `set -- --unshare-all --share-net --unshare-user --disable-userns --die-with-parent --new-session --cap-drop ALL
for p in /usr /etc /bin /sbin /lib /lib64 /lib32 /opt; do
  if [ -L "$p" ]; then set -- "$@" --symlink "$(readlink "$p")" "$p"; elif [ -d "$p" ]; then set -- "$@" --ro-bind "$p" "$p"; fi
done
exec env -i PATH=/usr/bin:/bin /usr/bin/bwrap "$@" --proc /proc --dev /dev --tmpfs /tmp -- true`;
  const bwrap = await ubuntu.exec("stat -c %U:%a /usr/bin/bwrap && bwrap --version", { check: true });
  test.info().attach("bwrap on Ubuntu", { body: bwrap.stdout });
  expect(bwrap.stdout.split("\n")[0], "root's alone, not setuid").toBe("root:755");

  const stock = await ubuntu.exec(probe);
  test.info().attach("probe with stock AppArmor", { body: both(stock) });
  expect(stock.code, "stock AppArmor refuses the sandbox").not.toBe(0);
  expect(both(stock)).toMatch(/Permission denied|Operation not permitted|No permissions/);

  await ubuntu.exec("sysctl -qw kernel.apparmor_restrict_unprivileged_userns=0", { as: "root", check: true });
  try {
    const open = await ubuntu.exec(probe);
    test.info().attach("probe with the restriction off", { body: both(open) || "(no output)" });
    expect(open.code, both(open)).toBe(0);
  } finally {
    await ubuntu.exec("sysctl -qw kernel.apparmor_restrict_unprivileged_userns=1", { as: "root", check: true });
  }
});
