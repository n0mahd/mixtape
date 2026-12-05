// Cursor, Gemini CLI, Copilot CLI and Kiro end to end: mixtaped places skills, links
// instructions, writes hooks and skill switches while keeping hand edits, comments and
// trailing commas, and the hub's Machines and Instructions pages show their marks and
// accurate instruction states.

import { test, expect, shot } from "../../lib/owner.mjs";
import { machine } from "../../lib/world.mjs";
import { agentsOnHub } from "../../lib/library.mjs";
import {
  mixtaped,
  commitFiles,
  copy,
  harnessFiles,
  installHarnesses,
  pairMachine,
  put,
  sendNow,
} from "../../lib/distribute.mjs";

test.use({
  worldOptions: {
    tag: "more-agents",
    seedWith: (world) => {
      agentsOnHub(world, ".claude", ".codex", ".cursor", ".gemini/tmp", ".copilot", ".kiro");
    },
  },
});

const SKILLS = ["deploy", "pdf-tools", "review"];

const geminiBefore = `{
  // Set up by hand. Gemini keeps these comments when it saves.
  "general": {
    "vimMode": true
  },
  "skills": {
    "disabled": [
      "my-off-skill", // keep
      "stale-skill"
    ]
  },
  "mixtape:skills": ["stale-skill"],
  "hooks": {
    "disabled": ["catch-all-debug"],
    "BeforeTool": [
      {
        "matcher": "run_shell_command",
        "hooks": [
          {
            "name": "my-check",
            "type": "command",
            "command": "$HOME/bin/my-check.sh", // mine
            "timeout": 5000
          }
        ]
      }
    ]
  }
}
`;

const copilotBefore = `{
  // Copilot CLI accepts comments and trailing commas here.
  "banner": "never",
  "disabledSkills": [
    "Deploy", // switched off by hand in mixed case
    "stale-skill",
  ],
  "mixtape:disabledSkills": ["stale-skill"],
}
`;

const copilotMineHook = JSON.stringify(
  { version: 1, hooks: { sessionStart: [{ type: "command", bash: "echo copilot-mine" }] } },
  null,
  2,
) + "\n";

test("Cursor, Gemini CLI, Copilot CLI and Kiro get their files, keep hand edits and show their marks", async ({ owner, world }, testInfo) => {
  const m = machine(world, "workstation");
  installHarnesses(m, ["claude", "codex", "cursor", "gemini", "copilot", "kiro"]);
  put(m, ".gemini/settings.json", geminiBefore);
  put(m, ".copilot/settings.json", copilotBefore);
  put(m, ".copilot/hooks/mine.json", copilotMineHook);

  commitFiles(
    world,
    world.knowledge,
    { "mixtape/placements.toml": '[global.pdf-tools]\noff = ["gemini", "copilot"]\n' },
    "Switch pdf-tools off for Gemini CLI and Copilot CLI",
  );
  await sendNow(owner);
  await pairMachine(owner, world, m);

  const run = await mixtaped(m, ["run"]);
  expect(run.code, run.out).toBe(0);
  expect(run.out).toContain("is applied.");

  // Skills: Cursor reads ~/.claude/skills; Gemini and Copilot read ~/.agents/skills; Kiro gets its own.
  // Because pdf-tools is off for Gemini and Copilot, Mixtape places it in ~/.codex/skills instead of ~/.agents/skills.
  for (const s of SKILLS) {
    const from = s === "review" ? copy(m, `public-skills/${s}`) : copy(m, `knowledge/skills/${s}`);
    expect(m.link(`.kiro/skills/${s}`)).toBe(from);
  }
  expect(m.exists(".codex/skills/pdf-tools")).toBe(true);
  expect(m.exists(".agents/skills/pdf-tools")).toBe(false);
  for (const dir of [".cursor/skills", ".gemini/skills", ".copilot/skills"]) {
    expect(m.exists(dir), `${dir} gets no duplicate links`).toBe(false);
  }

  // Instructions: Gemini, Copilot, Kiro link Global AGENTS.md; Cursor has no home file.
  const agentsMd = copy(m, "knowledge/AGENTS.md");
  expect(m.link(".gemini/GEMINI.md")).toBe(agentsMd);
  expect(m.link(".copilot/copilot-instructions.md")).toBe(agentsMd);
  expect(m.link(".kiro/steering/AGENTS.md")).toBe(agentsMd);

  // Gemini settings.json: comments, hooks.disabled, owner hook, and owner disabled skill kept; stale Mixtape switch removed; Mixtape hook added; no trailing commas.
  const geminiAfter = m.read(".gemini/settings.json");
  expect(geminiAfter).toContain("// Set up by hand. Gemini keeps these comments when it saves.");
  expect(geminiAfter).toContain('"my-off-skill" // keep');
  expect(geminiAfter).not.toContain("stale-skill");
  expect(geminiAfter).not.toContain("mixtape:skills");
  expect(geminiAfter).toContain('"command": "$HOME/bin/my-check.sh", // mine');
  expect(geminiAfter).toContain('"disabled": ["catch-all-debug"]');
  expect(geminiAfter).toContain('"matcher": "run_shell_command"');
  expect(geminiAfter).toContain('"timeout": 10000');
  expect(geminiAfter).toContain("# mixtape:no-rm");
  expect(geminiAfter).not.toMatch(/,\s*[}\]]/);

  // Copilot settings.json: comments, trailing commas, and hand-disabled "Deploy" kept; stale Mixtape switch removed.
  const copilotAfter = m.read(".copilot/settings.json");
  expect(copilotAfter).toContain("// Copilot CLI accepts comments and trailing commas here.");
  expect(copilotAfter).toContain('"Deploy", // switched off by hand in mixed case');
  expect(copilotAfter).not.toContain("stale-skill");
  expect(copilotAfter).not.toContain("mixtape:disabledSkills");

  // Copilot hooks: Mixtape owns mixtape.json beside the owner's mine.json.
  expect(m.read(".copilot/hooks/mine.json")).toBe(copilotMineHook);
  const copilotHooks = JSON.parse(m.read(".copilot/hooks/mixtape.json"));
  expect(copilotHooks.version).toBe(1);
  expect(copilotHooks.hooks.PreToolUse[0].matcher).toBe("Bash");
  expect(copilotHooks.hooks.PreToolUse[0].command).toContain("# mixtape:no-rm");
  expect(copilotHooks.hooks.PreToolUse[0].timeoutSec).toBe(10);

  // Cursor and Kiro get no hooks written.
  expect(m.exists(".cursor/hooks.json")).toBe(false);
  expect(m.exists(".kiro/hooks")).toBe(false);

  // Idempotent second run.
  const snapshot = harnessFiles(m);
  const again = await mixtaped(m, ["run"]);
  expect(again.code, again.out).toBe(0);
  expect(harnessFiles(m), "second run is idempotent").toEqual(snapshot);

  // Machines page shows all 4 new agents with their brand marks and accurate states.
  await owner.goto("/machines");
  const ledger = owner.locator("section.ledger", {
    has: owner.getByRole("heading", { name: "workstation", exact: true }),
  });
  await expect(ledger.locator("details.row", { hasText: "Cursor" })).toContainText("No global file");
  await expect(ledger.locator("details.row", { hasText: "Cursor" }).locator(".warn")).toHaveCount(0);
  await expect(ledger.locator("details.row", { hasText: "Gemini" })).toContainText("Global AGENTS.md linked");
  await expect(ledger.locator("details.row", { hasText: "Gemini" })).toContainText("1 hook");
  await expect(ledger.locator("details.row", { hasText: "Copilot" })).toContainText("Global AGENTS.md linked");
  await expect(ledger.locator("details.row", { hasText: "Copilot" })).toContainText("1 hook");
  await expect(ledger.locator("details.row", { hasText: "Kiro" })).toContainText("Global AGENTS.md linked");
  // Each mark is drawn from the hub's icon sprite, which holds the brand's drawing.
  const html = await ledger.innerHTML();
  const sprite = html.match(/href="(\/static\/[0-9a-f]{8}\/icons\.svg)#/);
  expect(sprite, "marks come from the sprite").toBeTruthy();
  const drawings = await (await owner.request.get(sprite[1])).text();
  for (const [id, pathStart] of [["cursor", "M11.503.131"], ["gemini", "M11.04 19.32"], ["copilot", "M23.922 16.997"], ["kiro", "M4.594 6.677"]]) {
    expect(html).toContain(`icons.svg#agent-${id}"`);
    expect(drawings).toContain(pathStart);
  }
  await shot(owner, "machines with new agents");

  // Capture explicit 1280px and 390px screenshots of /machines showing the new agents' marks.
  if (testInfo.project.name === "desktop") {
    await owner.setViewportSize({ width: 1280, height: 900 });
    await owner.screenshot({ path: testInfo.outputPath("machines-1280.png"), fullPage: true });
    await owner.setViewportSize({ width: 390, height: 844 });
    await owner.screenshot({ path: testInfo.outputPath("machines-390.png"), fullPage: true });
    await owner.setViewportSize({ width: 1366, height: 900 });
  }

  // Instructions detail page explains Cursor cleanly instead of a broken empty-path string.
  await owner.goto("/instructions/global/AGENTS.md");
  await expect(owner.locator("#main")).toContainText("has no global instructions file (uses editor settings)");
  await expect(owner.locator("#main")).not.toContainText("no  yet");
  await shot(owner, "global instructions with new agents");
});
