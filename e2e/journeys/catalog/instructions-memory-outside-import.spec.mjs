// Universal Instructions & Memory Import Parity (T-108d):
// - Zero-secret cross-machine discovery for outside agent home instructions
//   (`HarnessReport::instructions_outside`) and outside Claude Code memory notes
//   (`Report::memory_outside`): bodies and secrets never enter `clients.json` or HTML,
//   and 0 faults appear on `/machines`.
// - Automatic ledgered `instruction_return` and `memory_return` stage clean outside files as
//   proposals under `/instructions#instruction-proposals` and `/memory#from-machines`.
// - Signed-out `/instructions` and `/memory` show calm machine pills and "Sign in to import".
// - Machine-qualified "Leave it outside" (`instruction:<machine>:<shown>` /
//   `memory:<machine>:<shown>`) hides only that machine's copy while keeping another
//   machine's identically named file visible.
// - 1-click Merge into Global / Import, Global stray memory import, and "Import all" commit
//   cleanly into Knowledge.

import fs from "node:fs";
import path from "node:path";
import { test, expect, withContext } from "../../lib/owner.mjs";
import { atHead, section } from "../../lib/catalog.mjs";
import { placements, press, write } from "../../lib/library.mjs";
import { installHarnesses, mxtp, pairMachine, sendNow } from "../../lib/distribute.mjs";
import { machine } from "../../lib/world.mjs";

const FAKE_SECRET = ["ghp_", "000000000000000000000000000000000000"].join("");
const BODY_CANARY = "INSTRUCTION_MEMORY_BODY_CANARY_NEVER_IN_CLIENTS_JSON";

test.use({
  worldOptions: {
    tag: "instructions-memory-outside-import",
    seedWith: (world) => {
      write(
        path.join(world.home, ".codex/AGENTS.md"),
        "# Hub Codex\nAlways run cargo fmt before committing.\n",
      );
      write(
        path.join(world.home, ".claude/projects/-tmp-alpha/memory/MEMORY.md"),
        "# Alpha stray note\nCheck staging health before deploys.\n",
      );
      write(
        path.join(world.home, ".claude/projects/-tmp-alpha/memory/leaky.md"),
        `# Leaky stray\nTOKEN=${FAKE_SECRET}\n`,
      );
    },
  },
});
test.describe.configure({ mode: "serial" });

let laptop;
let workstation;

test("pairs laptop + workstation and reports zero-secret outside instructions and memory with zero faults", async ({
  owner,
  world,
}) => {
  await sendNow(owner);

  laptop = machine(world, "laptop");
  installHarnesses(laptop, ["claude", "codex", "copilot"]);
  await pairMachine(owner, world, laptop);

  workstation = machine(world, "workstation");
  installHarnesses(workstation, ["claude", "codex"]);
  await pairMachine(owner, world, workstation);

  // Seed separate home instruction files on laptop + workstation (plus a secret file on laptop).
  write(
    path.join(laptop.home, ".codex/AGENTS.md"),
    `# Laptop Codex\nPrefer small commits. ${BODY_CANARY}\n`,
  );
  write(
    path.join(laptop.home, ".copilot/copilot-instructions.md"),
    `# Leaky Copilot\nTOKEN=${FAKE_SECRET}\n`,
  );
  write(
    path.join(workstation.home, ".codex/AGENTS.md"),
    "# Workstation Codex\nRun clippy with -D warnings.\n",
  );

  // Seed stray Claude Code memory notes on laptop + workstation (plus a secret note on laptop).
  write(
    path.join(laptop.home, ".claude/projects/-tmp-remote/memory/deploy.md"),
    `# Laptop Deploy\nTag releases cleanly. ${BODY_CANARY}\n`,
  );
  write(
    path.join(laptop.home, ".claude/projects/-tmp-remote/memory/secret.md"),
    `# Secret Note\nAPI_KEY=${FAKE_SECRET}\n`,
  );
  write(
    path.join(workstation.home, ".claude/projects/-tmp-remote/memory/deploy.md"),
    "# Workstation Deploy\nVerify migrations on staging.\n",
  );

  const runLaptop = await mxtp(laptop, ["run"]);
  expect(runLaptop.code, runLaptop.err).toBe(0);
  const runWs = await mxtp(workstation, ["run"]);
  expect(runWs.code, runWs.err).toBe(0);

  // File bodies and raw secrets must never enter clients.json.
  const clientsJson = fs.readFileSync(path.join(world.state, "clients.json"), "utf8");
  expect(clientsJson).toContain("~/.codex/AGENTS.md");
  expect(clientsJson).toContain("deploy.md");
  expect(clientsJson).not.toContain(BODY_CANARY);
  expect(clientsJson).not.toContain(FAKE_SECRET);

  // Machines page has zero faults for both machines.
  await owner.goto("/machines");
  await expect(owner.locator(".problem-line")).toHaveCount(0);
});

test("signed out shows calm machine pills and Sign in to import on /instructions and /memory without leaks", async ({
  browser,
  world,
}, info) => {
  await withContext(browser, { ...info.project.use, baseURL: world.url }, async ({ page }) => {
    await page.goto("/instructions");
    const instrHtml = await page.content();
    expect(instrHtml).not.toContain(FAKE_SECRET);
    await expect(page.locator("#instruction-proposals")).toBeVisible();
    const own = section(page, "Agents' own files");
    const laptopInstr = own.locator('details.row[data-remote="laptop"]', { hasText: "Codex" });
    await expect(laptopInstr).toBeVisible();
    await laptopInstr.locator(":scope > summary").click();
    await expect(laptopInstr.getByRole("link", { name: "Sign in to import" })).toBeVisible();

    await page.goto("/memory");
    const memHtml = await page.content();
    expect(memHtml).not.toContain(FAKE_SECRET);
    await expect(page.locator("#from-machines")).toBeVisible();
    const outsideMem = section(page, "Outside Mixtape");
    const laptopNote = outsideMem.locator('details.row[data-remote="laptop"]', {
      hasText: "deploy.md",
    });
    await expect(laptopNote).toBeVisible();
    await laptopNote.locator(":scope > summary").click();
    await expect(laptopNote.getByRole("link", { name: "Sign in to import" })).toBeVisible();
  });
});

test("captures visual proof screenshots and verifies instructions & memory universal import flows", async ({
  owner,
  world,
}, info) => {
  const shotsDir = process.env.MIXTAPE_T108D_SHOTS_DIR;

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

  await owner.goto("/instructions");
  await expect(owner.locator("#instruction-proposals")).toBeVisible();

  if (shotsDir && info.project.name === "desktop") {
    fs.mkdirSync(shotsDir, { recursive: true });
    const own = section(owner, "Agents' own files");
    await own
      .locator('details.row[data-remote="workstation"]', { hasText: "Codex" })
      .locator(":scope > summary")
      .click();
    await capture("instructions-desktop-light", { width: 1280, height: 900 }, "light");
    await capture("instructions-desktop-dark", { width: 1280, height: 900 }, "dark");
    await owner.evaluate(() => {
      delete document.documentElement.dataset.theme;
      window.scrollTo(0, 0);
    });
    await owner.goto("/instructions");
  }

  // 1. Machine-qualified Leave outside on laptop's Codex file hides laptop, keeps workstation!
  const own = section(owner, "Agents' own files");
  const laptopCodex = own.locator('details.row[data-remote="laptop"]', { hasText: "Codex" });
  await laptopCodex.locator(":scope > summary").click();
  await press(
    owner,
    laptopCodex.getByRole("button", { name: "Leave it outside" }),
    /\/instructions\?.*done=kept/,
  );
  expect(placements(world)).toContain("instruction:laptop:~/.codex/AGENTS.md");
  await expect(
    section(owner, "Agents' own files").locator('details.row[data-remote="laptop"]', {
      hasText: "Codex",
    }),
  ).toHaveCount(0);
  await expect(
    section(owner, "Agents' own files").locator('details.row[data-remote="workstation"]', {
      hasText: "Codex",
    }),
  ).toHaveCount(1);

  // 2. 1-click Merge into Global on workstation's remote Codex instruction file.
  const wsCodex = section(owner, "Agents' own files").locator(
    'details.row[data-remote="workstation"]',
    { hasText: "Codex" },
  );
  await wsCodex.locator(":scope > summary").click();
  await press(
    owner,
    wsCodex.getByRole("button", { name: /Merge .* into Global/ }),
    /\/instructions/,
  );
  expect(atHead(world, world.knowledge, "AGENTS.md")).toContain("Run clippy with -D warnings.");

  // 3. Import all on /instructions merges remaining clean hub-local Codex instruction file.
  await owner.goto("/instructions");
  const importAllInstr = section(owner, "Agents' own files").getByRole("button", {
    name: "Import all",
  });
  await expect(importAllInstr).toBeVisible();
  await press(owner, importAllInstr, /\/instructions\?.*done=instruction-merged/);
  const globalAfter = atHead(world, world.knowledge, "AGENTS.md");
  expect(globalAfter).toContain("Always run cargo fmt before committing.");
  expect(globalAfter).not.toContain(FAKE_SECRET);

  // 4. Memory page: capture desktop light + phone dark screenshots, then test actions.
  await owner.goto("/memory");
  await expect(owner.locator("#from-machines")).toBeVisible();

  if (shotsDir && info.project.name === "desktop") {
    const outsideMem = section(owner, "Outside Mixtape");
    await outsideMem
      .locator('details.row[data-remote="workstation"]', { hasText: "deploy.md" })
      .locator(":scope > summary")
      .click();
    await capture("memory-desktop-light", { width: 1280, height: 900 }, "light");
    await capture("memory-phone-dark", { width: 390, height: 844 }, "dark");
    await owner.setViewportSize({ width: 1280, height: 900 });
    await owner.evaluate(() => {
      delete document.documentElement.dataset.theme;
      window.scrollTo(0, 0);
    });
    await owner.goto("/memory");
  }

  // 5. Machine-qualified Leave outside on laptop's deploy.md hides laptop, keeps workstation!
  const outsideMem = section(owner, "Outside Mixtape");
  const laptopMem = outsideMem.locator('details.row[data-remote="laptop"]', {
    hasText: "deploy.md",
  });
  await laptopMem.locator(":scope > summary").click();
  await press(
    owner,
    laptopMem.getByRole("button", { name: "Leave it outside" }),
    /\/memory\?.*done=kept/,
  );
  expect(placements(world)).toContain(
    "memory:laptop:~/.claude/projects/-tmp-remote/memory/deploy.md",
  );
  await expect(
    section(owner, "Outside Mixtape").locator('details.row[data-remote="laptop"]', {
      hasText: "deploy.md",
    }),
  ).toHaveCount(0);
  await expect(
    section(owner, "Outside Mixtape").locator('details.row[data-remote="workstation"]', {
      hasText: "deploy.md",
    }),
  ).toHaveCount(1);

  // 6. 1-click Import on hub-local stray memory note (`MEMORY.md` -> Global `memory/tmp-alpha-memory.md`).
  const strayRow = section(owner, "Outside Mixtape").locator("div.row", {
    hasText: "MEMORY.md",
  });
  await expect(strayRow).toBeVisible();
  await press(
    owner,
    strayRow.getByRole("button", { name: /^Import MEMORY\.md/ }),
    /\/memory\?.*done=imported/,
  );
  expect(atHead(world, world.knowledge, "memory/tmp-alpha-memory.md")).toContain(
    "Check staging health before deploys.",
  );

  // 7. Import all on /memory commits workstation's staged note cleanly without leaking secret notes.
  await owner.goto("/memory");
  const importAllMem = section(owner, "Outside Mixtape").getByRole("button", {
    name: "Import all",
  });
  await expect(importAllMem).toBeVisible();
  await press(owner, importAllMem, /\/memory\?.*done=notes/);
  expect(atHead(world, world.knowledge, "memory/tmp-remote-deploy.md")).toContain(
    "Verify migrations on staging.",
  );
});
