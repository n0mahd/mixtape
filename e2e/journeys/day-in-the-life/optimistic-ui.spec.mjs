// Changes show at once and save in the background (decision "Optimistic background updates
// and live skill placement toggles"). With background sync unlocked, quick clicks on a
// skill's agent switches flip at once, never reload the page, never ask for the passkey,
// and every one lands: the hub commits each in order and sends them (saves made while an
// earlier update is still pushing go out together in the next), and a paired machine ends
// up with exactly the switches the owner left. Settings' switches and Key lifetime save as
// they change. A change the hub refuses goes back and says why. A skill with a script
// still waits for the passkey: the switch stays as saved and the page asks for the tap.
//
// Everything is real: the hub, the passkey ceremonies (a virtual authenticator whose
// signature counter counts taps) and mixtaped writing each agent's own files.

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot, allowConsole } from "../../lib/owner.mjs";
import { git, machine } from "../../lib/world.mjs";
import { lastCommit } from "../../lib/catalog.mjs";
import { installHarnesses, mixtaped, pairMachine, sendNow, updateCount } from "../../lib/distribute.mjs";
import { agentsOnHub, placements, remoteHead, savedStatus, settled, tomlTable, write } from "../../lib/library.mjs";
import { noSideScroll, served, taps } from "../../lib/day.mjs";

test.use({
  worldOptions: {
    tag: "optimistic",
    seedWith: (world) => {
      agentsOnHub(world, ".claude", ".codex", ".pi/agent");
      // A skill that carries a script: turning it on is never routine.
      write(path.join(world.knowledge, "skills/runner/SKILL.md"), "---\nname: runner\ndescription: Runs a script\n---\nRun run.sh.\n");
      write(path.join(world.knowledge, "skills/runner/run.sh"), "#!/bin/sh\necho run\n");
      fs.chmodSync(path.join(world.knowledge, "skills/runner/run.sh"), 0o755);
      write(path.join(world.knowledge, "mixtape/placements.toml"), '[global.runner]\noff = ["codex"]\n');
      git(world, world.knowledge, "add", "-A");
      git(world, world.knowledge, "commit", "-q", "-m", "Add runner, off for Codex");
      git(world, world.knowledge, "push", "-q");
    },
  },
});
test.describe.configure({ mode: "serial" });
test.setTimeout(120000);

let workstation;
const sw = (page, agent, skill) => page.getByRole("switch", { name: `${agent} uses ${skill}` });
const checked = (locator) => locator.evaluate((el) => el.getAttribute("aria-checked"));

// The folders each agent reads skills from in the home folder (mixtape_harness::layouts).
const READS = {
  "claude-code": [".claude/skills"],
  codex: [".agents/skills", ".codex/skills"],
  pi: [".pi/agent/skills", ".agents/skills"],
};

/** Whether `agent` has switched skill `name` off in its own settings on machine `m`. */
function switchedOff(m, agent, name) {
  const read = (rel) => (m.exists(rel) ? m.read(rel) : "");
  if (agent === "claude-code") return JSON.parse(read(".claude/settings.json") || "{}").skillOverrides?.[name] === "off";
  if (agent === "codex") return new RegExp(`\\[\\[skills\\.config\\]\\][^\\[]*${name}/SKILL\\.md[^\\[]*enabled = false`).test(read(".codex/config.toml"));
  return (JSON.parse(read(".pi/agent/settings.json") || "{}").skills ?? []).some((s) => s.startsWith("-") && s.includes(`${name}/SKILL.md`));
}

/** Whether `agent` would load skill `name` on machine `m`: in a folder it reads, not switched off. */
const sees = (m, agent, name) => READS[agent].some((d) => m.exists(`${d}/${name}/SKILL.md`)) && !switchedOff(m, agent, name);

async function runOn(m, n) {
  const r = await mixtaped(m, ["run"]);
  test.info().attach(`mixtaped run on ${m.name} (update ${n})`, { body: r.out });
  expect(r.code, r.out).toBe(0);
  expect(r.out).toContain(`Update ${n} is applied.`);
}

test("a machine pairs, takes update 1 with a tap, and one more tap unlocks background sync", async ({ owner, world, auth }) => {
  workstation = machine(world, "workstation");
  installHarnesses(workstation, ["claude", "codex", "pi"]);
  await pairMachine(owner, world, workstation);
  await sendNow(owner);
  await runOn(workstation, 1);
  expect(sees(workstation, "codex", "runner"), "runner starts off for Codex").toBe(false);
  expect(sees(workstation, "claude-code", "runner")).toBe(true);

  await owner.goto("/");
  const band = owner.locator("section[data-sync]");
  const before = await taps(auth);
  await band.getByRole("button", { name: "Go live" }).click();
  await expect(band).toHaveAttribute("data-sync", "live");
  expect(await taps(auth), "unlocking takes one tap").toBe(before + 1);
});

/** Every GET of `pathname` the page makes from now on (not counting navigations). */
function pageReads(page, pathname) {
  const reads = [];
  page.on("request", (r) => {
    const u = new URL(r.url());
    if (r.method() === "GET" && u.pathname === pathname && !r.isNavigationRequest()) reads.push(u.pathname + u.search);
  });
  return reads;
}

test("quick agent switches flip at once, never reload or ask for a tap, and the machine converges", async ({ owner, world, auth }) => {
  const start = { taps: await taps(auth), updates: await updateCount(owner), head: lastCommit(world, world.knowledge).sha };
  await owner.goto("/skills/private/pdf-tools");
  await owner.evaluate(() => { window.__noReload = true; });
  const reads = pageReads(owner, "/skills/private/pdf-tools");
  for (const agent of ["Claude", "Codex", "Pi"]) await expect(sw(owner, agent, "pdf-tools")).toHaveAttribute("aria-checked", "true");

  // Off for all three, then Claude and Codex back on: five clicks with no wait between.
  const clicks = [["Claude", "false"], ["Codex", "false"], ["Pi", "false"], ["Claude", "true"], ["Codex", "true"]];
  for (const [agent, want] of clicks) {
    await sw(owner, agent, "pdf-tools").click();
    // The switch shows the change as soon as the click is handled, before any answer.
    expect(await checked(sw(owner, agent, "pdf-tools")), `${agent} flips at once`).toBe(want);
  }
  await expect(owner.locator("html")).toHaveAttribute("data-saving", "");
  await shot(owner, "switches flipped at once, saving in the background");
  await settled(owner);
  // The last click may have been saved while an earlier update was still pushing: it goes
  // out with the next update, and either way the page never asks for the passkey.
  await expect(savedStatus(owner)).toContainText(/Synced to your machines|Saved/);
  await expect(savedStatus(owner)).not.toContainText("tap your passkey");
  await shot(owner, "synced, with no tap");

  expect(await owner.evaluate(() => window.__noReload), "the page never reloaded").toBe(true);
  // The saves' own answers carried the parts of the page to draw again.
  expect(reads, "no second read of the page").toEqual([]);
  expect(await taps(auth), "no passkey tap").toBe(start.taps);
  await expect(sw(owner, "Claude", "pdf-tools")).toHaveAttribute("aria-checked", "true");
  await expect(sw(owner, "Codex", "pdf-tools")).toHaveAttribute("aria-checked", "true");
  await expect(sw(owner, "Pi", "pdf-tools")).toHaveAttribute("aria-checked", "false");
  await expect(owner.locator(".aside").getByRole("switch", { name: "Every agent uses pdf-tools" })).toHaveAttribute("aria-checked", "false");

  // Every click is a commit, in order; background sync sends them, the quick ones together.
  const subjects = git(world, world.knowledge, "log", "--format=%s", `${start.head}..HEAD`).split("\n").reverse();
  expect(subjects).toEqual([
    "Turn pdf-tools off for Claude in Mixtape",
    "Turn pdf-tools off for Codex in Mixtape",
    "Turn pdf-tools off for Pi in Mixtape",
    "Turn pdf-tools on for Claude in Mixtape",
    "Turn pdf-tools on for Codex in Mixtape",
  ]);
  expect(tomlTable(placements(world), "global.pdf-tools")).toMatch(/^off = \["pi"\]$/m);
  // The push runs after the answer: wait for it to land.
  const head = git(world, world.knowledge, "rev-parse", "HEAD");
  await expect.poll(() => remoteHead(world, "Knowledge"), { timeout: 15_000 }).toBe(head);
  await expect.poll(async () => (await served(world, workstation)).manifest.sources[0].commit, { timeout: 15_000 }).toBe(head);
  const n = await updateCount(owner);
  expect(n, "the clicks became updates").toBeGreaterThan(start.updates);
  expect(n, "never more updates than clicks").toBeLessThanOrEqual(start.updates + clicks.length);
  expect((await served(world, workstation)).by, "the newest update is signed by the delegation").toBe("delegation");

  // The machine takes the newest update and ends exactly as the owner left the switches.
  await runOn(workstation, n);
  expect(sees(workstation, "claude-code", "pdf-tools"), "Claude back on").toBe(true);
  expect(sees(workstation, "codex", "pdf-tools"), "Codex back on").toBe(true);
  expect(sees(workstation, "pi", "pdf-tools"), "Pi off").toBe(false);
  await noSideScroll(owner);
});

test("a skill with a script is saved at once but still asks for the passkey to send", async ({ owner, world, auth }) => {
  const before = { taps: await taps(auth), updates: await updateCount(owner) };
  await owner.goto("/skills/private/runner");
  await owner.evaluate(() => { window.__noReload = true; });
  await expect(sw(owner, "Codex", "runner")).toHaveAttribute("aria-checked", "false");
  await sw(owner, "Codex", "runner").click();
  expect(await checked(sw(owner, "Codex", "runner")), "flips at once").toBe("true");
  await settled(owner);
  // The hub saved it but couldn't send it on its own: the page asked for the tap and sent it.
  expect(await taps(auth), "one tap sends it").toBe(before.taps + 1);
  expect(await owner.evaluate(() => window.__noReload), "the page never reloaded").toBe(true);
  await expect(sw(owner, "Codex", "runner")).toHaveAttribute("aria-checked", "true");
  expect(tomlTable(placements(world), "global.runner")).toBe("");
  expect((await served(world, workstation)).by, "signed with the passkey").toBe("passkey");
  expect(await updateCount(owner)).toBe(before.updates + 1);
  await owner.goto("/skills/private/runner");

  // Off again is routine: sent with no tap.
  const off = await taps(auth);
  await sw(owner, "Codex", "runner").click();
  await settled(owner);
  await expect(savedStatus(owner)).toContainText("Synced to your machines");
  expect(await taps(auth)).toBe(off);
  expect(tomlTable(placements(world), "global.runner")).toMatch(/^off = \["codex"\]$/m);

  // Closing the passkey prompt keeps the change saved, as shown, and offers the tap again.
  await auth.refuse();
  try {
    await sw(owner, "Codex", "runner").click();
    await settled(owner);
    await expect(savedStatus(owner)).toContainText("Saved · tap your passkey to send");
    await expect(savedStatus(owner).getByRole("button", { name: "Send" })).toBeVisible();
  } finally {
    await auth.refuse(false);
  }
  await expect(sw(owner, "Codex", "runner")).toHaveAttribute("aria-checked", "true");
  expect(tomlTable(placements(world), "global.runner")).toBe("");
  await shot(owner, "saved, waiting for the passkey");
  const waiting = await taps(auth);
  await savedStatus(owner).getByRole("button", { name: "Send" }).click();
  await expect(savedStatus(owner)).toContainText("Sent to your machines");
  expect(await taps(auth)).toBe(waiting + 1);
});

test("on the Skills list a closed drawer loads when opened, and quick toggles settle without reading the page again", async ({ owner, world, auth }) => {
  const start = { taps: await taps(auth), head: lastCommit(world, world.knowledge).sha };
  await owner.goto("/skills");
  await owner.evaluate(() => { window.__noReload = true; });
  const reads = pageReads(owner, "/skills");
  // A closed row carries only its summary, its switch and a link to the skill's page.
  const pdf = owner.locator('li[data-row="private/pdf-tools"]');
  await expect(pdf.locator(".drawer")).toHaveAttribute("data-drawer-src", /^\/skills\/private\/pdf-tools\/drawer/);
  await expect(pdf.locator(".drawer-later a")).toHaveAttribute("href", "/skills/private/pdf-tools");
  await expect(pdf.getByRole("switch", { name: "Claude uses pdf-tools" })).toHaveCount(0);

  // Opened by a click: the drawer loads once, with every switch.
  await pdf.locator("details.row > summary").click();
  await expect(pdf.getByRole("switch", { name: "Claude uses pdf-tools" })).toBeVisible();
  await expect(pdf.locator(".drawer")).not.toHaveAttribute("data-drawer-src", /./);
  // Opened from the keyboard: Enter on another row's summary, focus staying on it.
  const deploy = owner.locator('li[data-row="private/deploy"]');
  await deploy.locator("details.row > summary").focus();
  await owner.keyboard.press("Enter");
  await expect(deploy.getByRole("switch", { name: "Codex uses deploy" })).toBeVisible();
  await expect(deploy.locator("details.row > summary")).toBeFocused();
  // Space closes and opens it again; the drawer isn't fetched twice.
  const drawers = pageReads(owner, "/skills/private/deploy/drawer");
  await owner.keyboard.press(" ");
  await owner.keyboard.press(" ");
  await expect(deploy.locator("details.row")).toHaveAttribute("open", "");
  expect(drawers).toEqual([]);
  await shot(owner, "two drawers opened, by click and keyboard");

  // Quick clicks: the row switch three times, then two agent switches in the drawer.
  const row = pdf.getByRole("switch", { name: "Every agent uses pdf-tools" });
  const was = await checked(row);
  for (let i = 0; i < 3; i++) await row.click();
  await sw(owner, "Pi", "pdf-tools").click();
  await sw(owner, "Pi", "pdf-tools").click();
  await settled(owner);
  await expect(savedStatus(owner)).not.toContainText("tap your passkey");
  expect(reads, "no second read of /skills").toEqual([]);
  expect(await owner.evaluate(() => window.__noReload), "the page never reloaded").toBe(true);
  expect(await taps(auth), "no passkey tap").toBe(start.taps);
  // The drawers drawn again stayed open and whole.
  await expect(pdf.locator("details.row")).toHaveAttribute("open", "");
  await expect(deploy.getByRole("switch", { name: "Codex uses deploy" })).toBeVisible();

  // What the page shows is what the hub saved: the same after a reload.
  const want = was === "true" ? "false" : "true";
  await expect(row).toHaveAttribute("aria-checked", want);
  const shown = {};
  for (const agent of ["Claude", "Codex", "Pi"]) shown[agent] = await checked(sw(owner, agent, "pdf-tools"));
  expect(Object.values(shown)).toEqual([want, want, want]);
  expect(git(world, world.knowledge, "log", "--format=%s", `${start.head}..HEAD`).split("\n")).toHaveLength(5);
  await owner.goto("/skills?open=private/pdf-tools");
  await expect(owner.locator('li[data-row="private/pdf-tools"] .drawer')).not.toHaveAttribute("data-drawer-src", /./);
  for (const agent of ["Claude", "Codex", "Pi"]) await expect(sw(owner, agent, "pdf-tools")).toHaveAttribute("aria-checked", shown[agent]);
  await expect(owner.getByRole("switch", { name: "Every agent uses pdf-tools" })).toHaveAttribute("aria-checked", want);
  // Put it back on for every agent, for the rest of the day.
  if (want === "false") {
    await owner.getByRole("switch", { name: "Every agent uses pdf-tools" }).click();
    await settled(owner);
  }
});

test("a refused change goes back and says why", async ({ owner, world }) => {
  await owner.goto("/skills/private/deploy");
  await owner.evaluate(() => { window.__noReload = true; });
  await expect(sw(owner, "Codex", "deploy")).toHaveAttribute("aria-checked", "true");
  const head = lastCommit(world, world.knowledge).sha;
  // The skill goes away behind the page's back, so the hub refuses the switch.
  allowConsole(owner, /status of 404/);
  git(world, world.knowledge, "rm", "-q", "-r", "skills/deploy");
  git(world, world.knowledge, "commit", "-q", "-m", "Remove deploy by hand");
  await owner.waitForTimeout(3100); // the hub's shared read of the store lasts 3 seconds
  // Every state the switch shows, from the click on.
  await sw(owner, "Codex", "deploy").evaluate((el) => {
    window.__shown = [];
    new MutationObserver(() => window.__shown.push(el.getAttribute("aria-checked"))).observe(el, { attributeFilter: ["aria-checked"] });
  });
  await sw(owner, "Codex", "deploy").click();
  await settled(owner);
  expect(await owner.evaluate(() => window.__shown), "off at once, then back").toEqual(["false", "true"]);
  await expect(sw(owner, "Codex", "deploy")).toHaveAttribute("aria-checked", "true");
  await expect(owner.locator("form [data-error]:not([hidden])").first()).toContainText("Nothing changed");
  await expect(savedStatus(owner)).toHaveAttribute("data-state", "error");
  expect(await owner.evaluate(() => window.__noReload)).toBe(true);
  expect(git(world, world.knowledge, "rev-parse", "HEAD~1")).toBe(head);
  await shot(owner, "refused switch put back");
});

test("Settings switches and Live duration save as they change, with no reload", async ({ owner }) => {
  await owner.goto("/settings");
  await owner.evaluate(() => { window.__noReload = true; });
  const send = owner.getByRole("checkbox", { name: /Send on save/ });
  await expect(send).toBeChecked();
  await owner.locator("label.switch", { hasText: "Send on save" }).click();
  await expect(send).not.toBeChecked();
  await settled(owner);
  await expect(savedStatus(owner)).toContainText("Saved");

  const lifetime = owner.locator("#background-sync").getByLabel("Live duration", { exact: true });
  await lifetime.selectOption("1w");
  await settled(owner);

  const auto = owner.getByRole("switch", { name: "Auto-update tracked skills" });
  const was = await checked(auto);
  await auto.click();
  expect(await checked(auto), "flips at once").toBe(was === "true" ? "false" : "true");
  await expect(auto).toContainText(was === "true" ? "Off" : "On");
  await settled(owner);
  expect(await owner.evaluate(() => window.__noReload), "the page never reloaded").toBe(true);
  await noSideScroll(owner);
  await shot(owner, "settings saved in the background");

  // What was saved is what the page shows after a reload.
  await owner.reload();
  await expect(send).not.toBeChecked();
  await expect(owner.locator("#background-sync").getByLabel("Live duration", { exact: true })).toHaveValue("1w");
  await expect(owner.getByRole("switch", { name: "Auto-update tracked skills" })).toHaveAttribute("aria-checked", was === "true" ? "false" : "true");
  // Put sending back for the rest of the day.
  await owner.locator("label.switch", { hasText: "Send on save" }).click();
  await settled(owner);
  await owner.reload();
  await expect(send).toBeChecked();
});
