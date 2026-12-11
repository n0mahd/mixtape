// Per-machine skill controls (Option C — Smart Hybrid): collapsed summary on normal skills,
// auto-expanded Machines disclosure on requires-skipped or overridden skills, 1-click reversible
// state machine (Auto <-> Off, Auto-missing <-> On), Reset shortcut, /skills row meta + drawer
// Manage machines link, zero-JS POST-Redirect-GET, and real mxtp enforcement + stale adopted
// symlink pruning.

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { machine } from "../../lib/world.mjs";
import {
  installHarnesses,
  mxtp,
  pairMachine,
  seesSkill as sees,
  sendNow,
} from "../../lib/distribute.mjs";
import { agentsOnHub, commitSeed, flip } from "../../lib/library.mjs";

const MISSING_BIN = "nonexistent-xcodebuild-t106";

test.use({
  worldOptions: {
    tag: "skill-machines",
    seedWith: (world) => {
      agentsOnHub(world, ".claude", ".codex", ".pi/agent");
      const skillDir = path.join(world.knowledge, "skills/apple-release");
      fs.mkdirSync(skillDir, { recursive: true });
      fs.writeFileSync(
        path.join(skillDir, "SKILL.md"),
        [
          "---",
          "name: apple-release",
          "description: Build and upload macOS and iOS releases",
          "requires:",
          `  - ${MISSING_BIN}`,
          "---",
          "",
          "# Apple Release",
          "",
          "Run xcodebuild archive and notarize.",
          "",
        ].join("\n"),
      );
      commitSeed(world, world.knowledge, "Add requires-gated apple-release skill");
    },
  },
});
test.describe.configure({ mode: "serial" });

test("per-machine controls: Smart Hybrid UI, autosave, no-JS, and real mxtp sync", async ({
  owner,
  browser,
  world,
}) => {
  test.slow();
  await sendNow(owner);

  // Pair 3 machines: macbook-air has the required CLI; workstation and studio-mini do not.
  const mac = machine(world, "macbook-air");
  const pro = machine(world, "workstation");
  const mini = machine(world, "studio-mini");
  for (const m of [mac, pro, mini]) {
    installHarnesses(m, ["claude", "codex", "pi"]);
  }
  const macBinDir = path.join(mac.home, ".local/bin");
  fs.mkdirSync(macBinDir, { recursive: true });
  const fakeBin = path.join(macBinDir, MISSING_BIN);
  fs.writeFileSync(fakeBin, "#!/bin/sh\nexit 0\n", { mode: 0o755 });

  // Seed a pre-existing adopted symlink in workstation's ~/.pi/agent/skills to verify pruning.
  const adoptedKnowledge = path.join(pro.home, "Knowledge/skills/apple-release");
  fs.mkdirSync(adoptedKnowledge, { recursive: true });
  fs.writeFileSync(path.join(adoptedKnowledge, "SKILL.md"), "---\nname: apple-release\n---\n");
  fs.mkdirSync(path.join(pro.home, ".pi/agent/skills"), { recursive: true });
  fs.symlinkSync(adoptedKnowledge, path.join(pro.home, ".pi/agent/skills/apple-release"));

  for (const m of [mac, pro, mini]) {
    await pairMachine(owner, world, m);
  }
  // Configure adopt = ["~/Knowledge"] on workstation so the stale adopted link is pruned.
  const proCfgPath = path.join(pro.home, ".config/mixtape/client.toml");
  fs.appendFileSync(proCfgPath, '\nadopt = ["~/Knowledge"]\n');

  for (const m of [mac, pro, mini]) {
    const run = await mxtp(m, ["run"]);
    expect(run.code, `${m.name}: ${run.out}`).toBe(0);
  }
  expect(sees(mac, "claude-code", "apple-release")).toBe(true);
  expect(sees(pro, "claude-code", "apple-release")).toBe(false);
  expect(sees(mini, "claude-code", "apple-release")).toBe(false);
  expect(
    fs.existsSync(path.join(pro.home, ".pi/agent/skills/apple-release")),
    "stale adopted symlink in ~/.pi/agent/skills must be pruned when skipped by requires",
  ).toBe(false);

  // 1. /skills list: calm row meta & drawer note + Manage machines link; normal row stays quiet.
  await owner.goto("/skills");
  const appleRow = owner.locator('li[data-row="private/apple-release"] > details.row');
  await expect(appleRow.locator(":scope > summary .row-meta")).toHaveText("1 of 3 machines");
  await expect(appleRow.locator(":scope > summary .row-meta")).toHaveAttribute(
    "title",
    "On macbook-air; off on workstation, studio-mini",
  );
  const deployRow = owner.locator('li[data-row="private/deploy"] > details.row');
  await expect(deployRow.locator(":scope > summary .row-meta")).toHaveCount(0);

  await appleRow.locator(":scope > summary").click();
  const drawer = appleRow.locator(".drawer");
  await expect(drawer.locator(".drawer-machines")).toContainText("On 1 of 3 machines");
  await expect(drawer.locator(".drawer-machines")).toContainText(
    `${MISSING_BIN} not installed on workstation, studio-mini`,
  );
  await expect(drawer.locator(".drawer-foot")).not.toContainText("needs ");
  await shot(owner, "skills list with machine meta and open drawer");

  // Click "Manage machines" -> lands on detail page with #machines open.
  await drawer.getByRole("link", { name: "Manage machines" }).click();
  await expect(owner).toHaveURL(/\/skills\/private\/apple-release\?open=machines#machines$/);

  // 2. Detail page for requires-skipped skill: auto-expanded, no legacy "Skipped on" fact.
  await expect(owner.locator("dl.facts")).toContainText("Needs");
  await expect(owner.locator("dl.facts")).not.toContainText("Skipped on");
  const machines = owner.locator("details#machines");
  await expect(machines).toHaveAttribute("open", "");
  await expect(machines.locator(".aside-machines-count")).toHaveText("1 of 3");

  const proSwitch = owner.getByRole("switch", { name: "Use apple-release on workstation" });
  await expect(proSwitch).toHaveAttribute("aria-checked", "false");
  await expect(proSwitch).toContainText(`${MISSING_BIN} not installed`);
  const proSubId = await proSwitch.getAttribute("aria-describedby");
  expect(proSubId).toBeTruthy();
  await expect(owner.locator(`#${proSubId}`)).toHaveText(`${MISSING_BIN} not installed`);
  await shot(owner, "apple-release detail machines auto-open");

  // Flip workstation ON despite missing CLI (optimistic autosave).
  await flip(owner, proSwitch);
  await expect(proSwitch).toHaveAttribute("aria-checked", "true");
  await expect(proSwitch).toContainText(`On without ${MISSING_BIN}`);
  await expect(machines.locator(".aside-machines-count")).toHaveText("2 of 3");
  await expect(owner.getByRole("button", { name: /Reset to automatic/ })).toBeVisible();
  await shot(owner, "apple-release workstation forced on");

  // Click workstation switch again -> immediately returns to Auto (missing tool, NOT Turned off!).
  await flip(owner, proSwitch);
  await expect(proSwitch).toHaveAttribute("aria-checked", "false");
  await expect(proSwitch).toContainText(`${MISSING_BIN} not installed`);
  await expect(owner.getByRole("button", { name: /Reset to automatic/ })).toHaveCount(0);

  // Flip ON again, sync to workstation -> real mxtp installs apple-release without skipping,
  // while still reporting missing_requires so the Hub remembers the tool is absent.
  await flip(owner, proSwitch);
  await expect(proSwitch).toHaveAttribute("aria-checked", "true");
  await sendNow(owner);
  const proRunOn = await mxtp(pro, ["run"]);
  expect(proRunOn.code, proRunOn.out).toBe(0);
  expect(sees(pro, "claude-code", "apple-release")).toBe(true);

  // Reload after mxtp run, then click the MachineMode::On switch OFF directly -> must settle
  // immediately OFF with `not installed` (never snapping back ON, never trapped in explicit Off!).
  await owner.reload();
  await expect(proSwitch).toHaveAttribute("aria-checked", "true");
  await expect(proSwitch).toContainText(`On without ${MISSING_BIN}`);
  await flip(owner, proSwitch);
  await expect(proSwitch).toHaveAttribute("aria-checked", "false");
  await expect(proSwitch).toContainText(`${MISSING_BIN} not installed`);
  await expect(owner.getByRole("button", { name: /Reset to automatic/ })).toHaveCount(0);
  await sendNow(owner);
  const proRunAuto = await mxtp(pro, ["run"]);
  expect(proRunAuto.code, proRunAuto.out).toBe(0);
  expect(sees(pro, "claude-code", "apple-release")).toBe(false);

  // Also verify "Reset to automatic" shortcut returns workstation from forced ON back to Auto.
  await flip(owner, proSwitch);
  await expect(proSwitch).toHaveAttribute("aria-checked", "true");
  await owner.getByRole("button", { name: /Reset to automatic/ }).click();
  await expect(owner.locator("html")).not.toHaveAttribute("data-saving", "");
  await expect(proSwitch).toHaveAttribute("aria-checked", "false");
  await expect(proSwitch).toContainText(`${MISSING_BIN} not installed`);
  await expect(owner.getByRole("button", { name: /Reset to automatic/ })).toHaveCount(0);

  // 3. Normal skill detail page: collapsed quiet 1-liner "Machines · All 3".
  await owner.goto("/skills/private/deploy");
  const deployMachines = owner.locator("details#machines");
  await expect(deployMachines).not.toHaveAttribute("open", "");
  await expect(deployMachines.locator(".aside-machines-count")).toHaveText("All 3");
  await shot(owner, "deploy detail machines collapsed");

  // Expand, turn studio-mini OFF, verify real mxtp removes it silently, then Reset.
  await deployMachines.locator("summary").click();
  const miniSwitch = owner.getByRole("switch", { name: "Use deploy on studio-mini" });
  await flip(owner, miniSwitch);
  await expect(miniSwitch).toHaveAttribute("aria-checked", "false");
  await expect(miniSwitch).toContainText("Turned off");
  await expect(deployMachines.locator(".aside-machines-count")).toHaveText("2 of 3");
  await expect(owner.getByRole("button", { name: /Use on all machines/ })).toBeVisible();

  await sendNow(owner);
  const miniRunOff = await mxtp(mini, ["run"]);
  expect(miniRunOff.code, miniRunOff.out).toBe(0);
  expect(sees(mini, "claude-code", "deploy")).toBe(false);

  // Reset via "Use on all machines".
  await owner.getByRole("button", { name: /Use on all machines/ }).click();
  await expect(owner.locator("html")).not.toHaveAttribute("data-saving", "");
  await expect(deployMachines.locator(".aside-machines-count")).toHaveText("All 3");
  await expect(miniSwitch).toHaveAttribute("aria-checked", "true");
  await expect(owner.getByRole("button", { name: /Use on all machines/ })).toHaveCount(0);

  // 4. Zero-JS POST-Redirect-GET works cleanly.
  const cookies = await owner.context().cookies();
  const noJsCtx = await browser.newContext({
    baseURL: world.url,
    javaScriptEnabled: false,
    extraHTTPHeaders: { "Tailscale-User-Login": "owner@example.test" },
  });
  await noJsCtx.addCookies(cookies);
  const noJsPage = await noJsCtx.newPage();
  try {
    await noJsPage.goto("/skills/private/deploy?open=machines#machines");
    await expect(noJsPage.locator("details#machines")).toHaveAttribute("open", "");
    await noJsPage.getByRole("switch", { name: "Use deploy on studio-mini" }).click();
    await expect(noJsPage).toHaveURL(/\/skills\/private\/deploy\?.*open=machines.*#machines$/);
    await expect(noJsPage.getByRole("switch", { name: "Use deploy on studio-mini" })).toHaveAttribute(
      "aria-checked",
      "false",
    );
    await expect(noJsPage.getByRole("switch", { name: "Use deploy on studio-mini" })).toContainText(
      "Turned off",
    );
    await noJsPage.getByRole("button", { name: /Use on all machines/ }).click();
    await expect(noJsPage.locator("details#machines .aside-machines-count")).toHaveText("All 3");
  } finally {
    await noJsCtx.close();
  }
});
