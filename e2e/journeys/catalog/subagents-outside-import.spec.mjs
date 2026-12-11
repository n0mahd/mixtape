// Universal Subagents Import Parity (T-108c):
// - Zero-secret remote `subagents_outside` discovery across Claude Code and Codex `.toml`
//   (prompt bodies and secrets never enter `clients.json` or HTML, 0 `/machines` faults).
// - Automatic ledgered `subagent_return` stages secret-clean outside subagents as
//   `Kind::Subagent` proposals under `/subagents#subagent-proposals`.
// - Signed-out `/subagents` shows calm machine pills and "Sign in to import".
// - Machine-qualified "Leave it outside" (`subagent:<machine>:<shown>`) hides only that
//   machine's item while keeping another machine's identically named subagent visible.
// - 1-click Import for remote staged Codex `.toml` subagents and "Import all" for clean
//   local + remote outside subagents.

import fs from "node:fs";
import path from "node:path";
import { test, expect, withContext } from "../../lib/owner.mjs";
import { atHead, section } from "../../lib/catalog.mjs";
import { placements, press, write } from "../../lib/library.mjs";
import { installHarnesses, mxtp, pairMachine, sendNow } from "../../lib/distribute.mjs";
import { machine } from "../../lib/world.mjs";

const FAKE_SECRET = ["sk_live_", "Q7xK2mP9vR4tY8wZ3nB6cF1h"].join("");
const BODY_CANARY = "PROMPT_BODY_CANARY_NEVER_IN_CLIENTS_JSON";

test.use({
  worldOptions: {
    tag: "subagents-outside-import",
    seedWith: (world) => {
      write(
        path.join(world.home, ".codex/agents/local-codex.toml"),
        'name = "local-codex"\ndescription = "Local Codex reviewer"\ndeveloper_instructions = "Check Cargo.toml carefully."\n',
      );
      write(
        path.join(world.home, ".claude/agents/local-claude.md"),
        "---\nname: local-claude\ndescription: Local Claude planner\n---\nPlan changes clearly.\n",
      );
    },
  },
});
test.describe.configure({ mode: "serial" });

let laptop;
let workstation;

test("enables Subagents and pairs laptop + workstation with Codex TOML, shared, and leaky subagents", async ({
  owner,
  world,
}) => {
  await owner.goto("/subagents");
  await owner.getByRole("button", { name: "Turn on Subagents" }).click();
  await expect(owner).toHaveURL(/\/subagents$/);

  await sendNow(owner);

  laptop = machine(world, "laptop");
  installHarnesses(laptop, ["claude", "codex"]);
  await pairMachine(owner, world, laptop);

  workstation = machine(world, "workstation");
  installHarnesses(workstation, ["claude"]);
  await pairMachine(owner, world, workstation);

  write(
    path.join(laptop.home, ".codex/agents/remote-codex.toml"),
    `name = "remote-codex"\ndescription = "Audits Rust crates"\ndeveloper_instructions = "Audit unsafe code. ${BODY_CANARY}"\n`,
  );
  write(
    path.join(laptop.home, ".claude/agents/shared.md"),
    "---\nname: shared\ndescription: Shared laptop subagent\n---\nLaptop version.\n",
  );
  write(
    path.join(laptop.home, ".claude/agents/leaky.md"),
    `---\nname: leaky\ndescription: Uses ${FAKE_SECRET}\n---\nNever send ${FAKE_SECRET}\n`,
  );
  write(
    path.join(workstation.home, ".claude/agents/shared.md"),
    "---\nname: shared\ndescription: Shared workstation subagent\n---\nWorkstation version.\n",
  );

  const runLaptop = await mxtp(laptop, ["run"]);
  expect(runLaptop.code, runLaptop.err).toBe(0);
  const runWs = await mxtp(workstation, ["run"]);
  expect(runWs.code, runWs.err).toBe(0);

  // Prompt bodies and raw secrets must never enter clients.json.
  const clientsJson = fs.readFileSync(path.join(world.state, "clients.json"), "utf8");
  expect(clientsJson).toContain("remote-codex");
  expect(clientsJson).not.toContain(BODY_CANARY);
  expect(clientsJson).not.toContain(FAKE_SECRET);

  // Machines page has zero faults for both machines.
  await owner.goto("/machines");
  await expect(owner.locator(".problem-line")).toHaveCount(0);
});

test("signed out shows remote outside subagents, pending proposals, and Sign in to import without leaks", async ({
  browser,
  world,
}, info) => {
  await withContext(browser, { ...info.project.use, baseURL: world.url }, async ({ page }) => {
    await page.goto("/subagents");
    const html = await page.content();
    expect(html).not.toContain(FAKE_SECRET);

    await expect(page.locator("#subagent-proposals")).toBeVisible();
    const outside = section(page, "Outside Mixtape");
    const remoteRow = outside.locator('details.row[data-remote="laptop"]', { hasText: "remote-codex" });
    await expect(remoteRow).toBeVisible();
    await remoteRow.locator(":scope > summary").click();
    await expect(remoteRow.getByRole("link", { name: "Sign in to import" })).toBeVisible();
  });
});

test("machine-qualified Leave outside, 1-click remote Import, and Import all commit cleanly", async ({
  owner,
  world,
}, info) => {
  await owner.goto("/subagents");

  // Pending subagent proposals section surfaces staged proposals from laptop & workstation.
  await expect(owner.locator("#subagent-proposals")).toBeVisible();
  await expect(owner.locator("#subagent-proposals")).toContainText("remote-codex.md");

  // Optional screenshot capture hook when MIXTAPE_SUBAGENTS_SHOTS_DIR is set.
  const shotsDir = process.env.MIXTAPE_SUBAGENTS_SHOTS_DIR;
  if (shotsDir && info.project.name === "desktop") {
    fs.mkdirSync(shotsDir, { recursive: true });
    // Expand one local Codex row and one remote Codex row so drawers & pills are visible.
    const outside = section(owner, "Outside Mixtape");
    await outside.locator("details.row", { hasText: "local-codex" }).locator(":scope > summary").click();
    await outside.locator('details.row[data-remote="laptop"]', { hasText: "remote-codex" }).locator(":scope > summary").click();

    const capture = async (name, viewport, theme) => {
      await owner.setViewportSize(viewport);
      await owner.evaluate((t) => {
        document.documentElement.dataset.theme = t;
        document.documentElement.removeAttribute("data-nav-open");
        window.scrollTo(0, 0);
      }, theme);
      await owner.waitForTimeout(250);
      const overflow = await owner.evaluate(
        () => document.documentElement.scrollWidth > document.documentElement.clientWidth,
      );
      expect(overflow, `${name} must have zero horizontal overflow`).toBe(false);
      await owner.screenshot({
        path: path.join(shotsDir, `${name}.png`),
        fullPage: true,
        animations: "disabled",
      });
    };

    await capture("subagents-desktop-light", { width: 1280, height: 900 }, "light");
    await capture("subagents-desktop-dark", { width: 1280, height: 900 }, "dark");
    await capture("subagents-phone-light", { width: 390, height: 844 }, "light");
    await capture("subagents-phone-dark", { width: 390, height: 844 }, "dark");
    await owner.setViewportSize({ width: 1280, height: 900 });
    await owner.evaluate(() => {
      delete document.documentElement.dataset.theme;
      window.scrollTo(0, 0);
    });
    // Reload clean for action assertions below.
    await owner.goto("/subagents");
  }

  // 1. Leave `shared.md` outside on laptop ONLY: hides laptop's copy, keeps workstation's!
  const outside = section(owner, "Outside Mixtape");
  const laptopShared = outside.locator('details.row[data-remote="laptop"]', { hasText: "shared" });
  await laptopShared.locator(":scope > summary").click();
  await press(owner, laptopShared.getByRole("button", { name: "Leave it outside" }), /\/subagents\?.*done=kept/);
  expect(placements(world)).toContain("subagent:laptop:~/.claude/agents/shared.md");
  await expect(outside.locator('details.row[data-remote="laptop"]', { hasText: "shared" })).toHaveCount(0);
  await expect(outside.locator('details.row[data-remote="workstation"]', { hasText: "shared" })).toHaveCount(1);

  // 2. 1-click Import on laptop's remote Codex `.toml` subagent.
  const remoteCodex = outside.locator('details.row[data-remote="laptop"]', { hasText: "remote-codex" });
  await remoteCodex.locator(":scope > summary").click();
  await press(
    owner,
    remoteCodex.getByRole("button", { name: "Import remote-codex from laptop" }),
    /\/subagents/,
  );
  const importedRemote = atHead(world, world.knowledge, "agents/remote-codex.md");
  expect(importedRemote).toContain("name: remote-codex");
  expect(importedRemote).toContain("Audit unsafe code.");

  // 3. Import all commits remaining clean local Codex `.toml`, local Claude `.md`, and workstation's `shared`.
  await owner.goto("/subagents");
  const importAll = section(owner, "Outside Mixtape").getByRole("button", { name: "Import all subagents" });
  await expect(importAll).toBeVisible();
  await press(owner, importAll, /\/subagents\?.*done=imported/);
  expect(atHead(world, world.knowledge, "agents/local-codex.md")).toContain("Check Cargo.toml carefully.");
  expect(atHead(world, world.knowledge, "agents/local-claude.md")).toContain("Plan changes clearly.");
  expect(atHead(world, world.knowledge, "agents/shared.md")).toContain("Workstation version.");
});
