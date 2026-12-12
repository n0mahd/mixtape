// Universal Skills Import Parity (T-108e):
// - Zero-secret remote `Report.outside` discovery across paired machines (bodies & secrets
//   never enter `clients.json` or rendered HTML; 0 `/machines` faults).
// - Automatic ledgered `skill_return` stages clean owner skills as `Kind::Skill` proposals
//   under `/skills#skill-proposals` while excluding tool-managed, flagged, and secret skills.
// - Signed-out `/skills` renders `#skill-proposals`, `#outside` machine pills, calm neutral
//   `Installed by Omarchy` (NEVER red/blocked), and `Sign in to import`.
// - Machine-qualified `Leave it outside` (`skill:<machine>:<path>`) isolates laptop vs
//   workstation vs hub-local skills.
// - Passkey-confirmed 1-click remote `Import`, `#skill-proposals` inline `Approve`, opt-in
//   passkey-confirmed `Copy into Mixtape` for tool-managed skills (local + remote `--allow-tool`),
//   and `Import all` (clean local + ready remote, never tool skills) commit cleanly to git.

import fs from "node:fs";
import path from "node:path";
import { test, expect, withContext } from "../../lib/owner.mjs";
import { atHead, section } from "../../lib/catalog.mjs";
import { agentsOnHub, placements, press, skillMd, write } from "../../lib/library.mjs";
import { installHarnesses, mxtp, pairMachine, sendNow } from "../../lib/distribute.mjs";
import { machine } from "../../lib/world.mjs";

const FAKE_SECRET = ["sk_live_", "R9mK4pQ2vX7tY5wZ8nB3cF6h"].join("");
const BODY_CANARY = "SKILL_BODY_CANARY_NEVER_IN_CLIENTS_JSON";

test.use({
  worldOptions: {
    tag: "skills-outside-import",
    seedWith: (world) => {
      const h = (rel) => path.join(world.home, rel);
      agentsOnHub(world, ".claude", ".codex");
      write(
        h(".claude/skills/local-plain/SKILL.md"),
        skillMd("local-plain", "Hub-local plain skill", "Check Cargo.toml on the hub."),
      );
      const omarchyDir = h(".local/share/omarchy/skills/omarchy-local");
      write(
        path.join(omarchyDir, "SKILL.md"),
        skillMd("omarchy-local", "Hub-local Omarchy theme helper", "Theme helper body."),
      );
      fs.symlinkSync(omarchyDir, h(".claude/skills/omarchy-local"));
    },
  },
});
test.describe.configure({ mode: "serial" });

let laptop;
let workstation;

test("pairs laptop + workstation with clean, shared, secret-bearing, and Omarchy tool skills", async ({
  owner,
  world,
}) => {
  await sendNow(owner);

  laptop = machine(world, "laptop");
  installHarnesses(laptop, ["claude", "codex"]);
  await pairMachine(owner, world, laptop);

  workstation = machine(world, "workstation");
  installHarnesses(workstation, ["claude"]);
  await pairMachine(owner, world, workstation);

  // Laptop: clean skill, shared skill, secret-bearing skill, and Omarchy tool-managed skill.
  write(
    path.join(laptop.home, ".claude/skills/remote-clean/SKILL.md"),
    skillMd("remote-clean", "Clean skill from laptop", `Follow conventions. ${BODY_CANARY}`),
  );
  write(
    path.join(laptop.home, ".claude/skills/shared-skill/SKILL.md"),
    skillMd("shared-skill", "Laptop shared skill", "Laptop version of shared-skill."),
  );
  write(
    path.join(laptop.home, ".claude/skills/leaky-skill/SKILL.md"),
    skillMd("leaky-skill", "Has a secret", `API_KEY=${FAKE_SECRET}`),
  );
  const remoteOmarchy = path.join(laptop.home, ".local/share/omarchy/skills/omarchy-remote");
  write(
    path.join(remoteOmarchy, "SKILL.md"),
    skillMd("omarchy-remote", "Omarchy remote helper", "Remote Omarchy theme helper."),
  );
  fs.symlinkSync(remoteOmarchy, path.join(laptop.home, ".claude/skills/omarchy-remote"));

  // Workstation: same-named shared skill to verify machine-qualified Leave outside isolation.
  write(
    path.join(workstation.home, ".claude/skills/shared-skill/SKILL.md"),
    skillMd("shared-skill", "Workstation shared skill", "Workstation version of shared-skill."),
  );

  const runLaptop = await mxtp(laptop, ["run"]);
  expect(runLaptop.code, runLaptop.err).toBe(0);
  const runWs = await mxtp(workstation, ["run"]);
  expect(runWs.code, runWs.err).toBe(0);

  // Skill bodies and raw secrets must never enter clients.json.
  const clientsJson = fs.readFileSync(path.join(world.state, "clients.json"), "utf8");
  expect(clientsJson).toContain("remote-clean");
  expect(clientsJson).toContain("omarchy-remote");
  expect(clientsJson).not.toContain(BODY_CANARY);
  expect(clientsJson).not.toContain(FAKE_SECRET);

  // Zero faults on /machines.
  await owner.goto("/machines");
  await expect(owner.locator(".problem-line")).toHaveCount(0);
});

test("signed out renders #skill-proposals, remote & tool rows, calm badges, zero secrets, and Sign in to import", async ({
  browser,
  world,
}, info) => {
  await withContext(browser, { ...info.project.use, baseURL: world.url }, async ({ page }) => {
    await page.goto("/skills");
    const html = await page.content();
    expect(html).not.toContain(FAKE_SECRET);

    await expect(page.locator("#skill-proposals")).toBeVisible();
    await expect(page.locator("#skill-proposals")).toContainText("remote-clean");

    const outside = section(page, "Outside Mixtape");
    const remoteClean = outside.locator('details.row[data-remote="laptop"]', {
      hasText: "remote-clean",
    });
    await expect(remoteClean).toBeVisible();
    await expect(remoteClean.locator(".badge-ok", { hasText: "Ready to import" })).toBeVisible();
    await remoteClean.locator(":scope > summary").click();
    await expect(remoteClean.getByRole("link", { name: "Sign in to import" })).toBeVisible();

    // Tool-managed remote skill wears calm neutral badge — NEVER red/blocked.
    const remoteTool = outside.locator('details.row[data-remote="laptop"]', {
      hasText: "omarchy-remote",
    });
    await expect(remoteTool).toBeVisible();
    await expect(remoteTool).toHaveAttribute("data-state", "tool");
    await expect(remoteTool.locator(".row-flag")).toHaveCount(0);
    await expect(
      remoteTool.locator(".badge-muted", { hasText: "Installed by Omarchy" }),
    ).toBeVisible();

    // Secret-bearing skill is blocked (never uploaded as a proposal).
    const leakyRow = outside.locator('details.row[data-remote="laptop"]', {
      hasText: "leaky-skill",
    });
    await expect(leakyRow).toBeVisible();
    await expect(leakyRow).toHaveAttribute("data-state", "blocked");
  });
});

test("machine-qualified Leave outside, passkey-confirmed remote Import, tool Copy into Mixtape, and Import all", async ({
  owner,
  world,
}, info) => {
  // Stage laptop's remote tool skill explicitly with `--allow-tool` so we also verify
  // remote tool-managed `Copy into Mixtape` UI and visual badge states.
  const proposeTool = await mxtp(laptop, ["skills", "propose", "omarchy-remote", "--allow-tool"]);
  expect(proposeTool.code, proposeTool.err).toBe(0);

  await owner.goto("/skills");
  await expect(owner.locator("#skill-proposals")).toBeVisible();

  // Optional screenshot capture hook when MIXTAPE_SKILLS_SHOTS_DIR is set.
  const shotsDir = process.env.MIXTAPE_SKILLS_SHOTS_DIR;
  if (shotsDir && info.project.name === "desktop") {
    fs.mkdirSync(shotsDir, { recursive: true });
    const outside = section(owner, "Outside Mixtape");

    // Expand one pending proposal, one remote clean row, and one remote tool row so pills,
    // badges, and inline Approve / Import / Copy into Mixtape / Leave outside actions are visible.
    await owner
      .locator("#skill-proposals details.row")
      .first()
      .locator(":scope > summary")
      .click();
    await outside
      .locator('details.row[data-remote="laptop"]', { hasText: "remote-clean" })
      .locator(":scope > summary")
      .click();
    await outside
      .locator('details.row[data-remote="laptop"]', { hasText: "omarchy-remote" })
      .locator(":scope > summary")
      .click();

    const capture = async (name, viewport, theme, scrollSelector = null, fullPage = true) => {
      await owner.setViewportSize(viewport);
      await owner.evaluate(
        ({ t, sel }) => {
          document.documentElement.dataset.theme = t;
          document.documentElement.removeAttribute("data-nav-open");
          if (sel) {
            const el = document.querySelector(sel);
            if (el) el.scrollIntoView({ behavior: "instant", block: "start" });
          } else {
            window.scrollTo(0, 0);
          }
        },
        { t: theme, sel: scrollSelector },
      );
      await owner.waitForTimeout(250);
      const overflow = await owner.evaluate(
        () => document.documentElement.scrollWidth > document.documentElement.clientWidth,
      );
      expect(overflow, `${name} must have zero horizontal overflow`).toBe(false);
      await owner.screenshot({
        path: path.join(shotsDir, `${name}.png`),
        fullPage,
        animations: "disabled",
      });
    };

    await capture("skills-desktop-light", { width: 1280, height: 900 }, "light", null, true);
    await capture("skills-desktop-dark", { width: 1280, height: 900 }, "dark", null, true);
    await capture(
      "skills-outside-desktop-light",
      { width: 1280, height: 900 },
      "light",
      "#outside",
      false,
    );
    await capture(
      "skills-outside-phone-dark",
      { width: 390, height: 844 },
      "dark",
      null,
      true,
    );

    await owner.setViewportSize({ width: 1280, height: 900 });
    await owner.evaluate(() => {
      delete document.documentElement.dataset.theme;
      window.scrollTo(0, 0);
    });
    await owner.goto("/skills");
  }

  // 1. Machine-qualified Leave outside on laptop's `shared-skill`: hides laptop's copy, keeps workstation's.
  const outside = section(owner, "Outside Mixtape");
  const laptopShared = outside.locator('details.row[data-remote="laptop"]', {
    hasText: "shared-skill",
  });
  await laptopShared.locator(":scope > summary").click();
  await press(owner, laptopShared.getByRole("button", { name: "Leave it outside" }), /\/skills/);
  expect(placements(world)).toContain("skill:laptop:~/.claude/skills/shared-skill");
  await expect(
    outside.locator('details.row[data-remote="laptop"]', { hasText: "shared-skill" }),
  ).toHaveCount(0);
  await expect(
    outside.locator('details.row[data-remote="workstation"]', { hasText: "shared-skill" }),
  ).toHaveCount(1);

  // 2. Passkey-confirmed 1-click Import on laptop's `remote-clean`.
  const remoteClean = outside.locator('details.row[data-remote="laptop"]', {
    hasText: "remote-clean",
  });
  await remoteClean.locator(":scope > summary").click();
  await Promise.all([
    owner.waitForNavigation({ url: /\/skills/ }),
    remoteClean.getByRole("button", { name: "Import remote-clean from laptop" }).click(),
  ]);
  expect(atHead(world, world.knowledge, "skills/remote-clean/SKILL.md")).toContain(
    "Follow conventions.",
  );

  // 3. Opt-in passkey-confirmed Copy into Mixtape for remote Omarchy tool skill.
  await owner.goto("/skills");
  const remoteTool = section(owner, "Outside Mixtape").locator(
    'details.row[data-remote="laptop"]',
    { hasText: "omarchy-remote" },
  );
  await remoteTool.locator(":scope > summary").click();
  await Promise.all([
    owner.waitForNavigation({ url: /\/skills/ }),
    remoteTool.getByRole("button", { name: "Copy omarchy-remote from laptop into Mixtape" }).click(),
  ]);
  expect(atHead(world, world.knowledge, "skills/omarchy-remote/SKILL.md")).toContain(
    "Remote Omarchy theme helper.",
  );

  // 4. Opt-in passkey-confirmed Copy into Mixtape for hub-local Omarchy tool skill in #built-in.
  await owner.goto("/skills");
  const builtIn = owner.locator("section#built-in");
  const builtInFold = builtIn.locator(":scope > details.folded");
  if ((await builtInFold.getAttribute("open")) === null) {
    await builtInFold.locator(":scope > summary").click();
  }
  const localTool = builtIn.locator("details.row", { hasText: "omarchy-local" });
  await expect(localTool).toHaveAttribute("data-state", "tool");
  await localTool.locator(":scope > summary").click();
  await Promise.all([
    owner.waitForNavigation({ url: /\/skills/ }),
    localTool.getByRole("button", { name: "Copy omarchy-local into Mixtape" }).click(),
  ]);
  expect(atHead(world, world.knowledge, "skills/omarchy-local/SKILL.md")).toContain(
    "Theme helper body.",
  );

  // 5. Import all commits remaining clean hub-local (`local-plain`) + workstation's `shared-skill`
  //    (with passkey confirmation because remote proposals are included).
  await owner.goto("/skills");
  const importAll = section(owner, "Outside Mixtape").getByRole("button", {
    name: "Import all skills",
  });
  await expect(importAll).toBeVisible();
  await Promise.all([owner.waitForNavigation({ url: /\/skills/ }), importAll.click()]);
  expect(atHead(world, world.knowledge, "skills/local-plain/SKILL.md")).toContain(
    "Check Cargo.toml on the hub.",
  );
  expect(atHead(world, world.knowledge, "skills/shared-skill/SKILL.md")).toContain(
    "Workstation version of shared-skill.",
  );
});
