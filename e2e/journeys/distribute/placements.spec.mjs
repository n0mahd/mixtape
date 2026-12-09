// Where skills go (documents/skills.md, decision 0027): per-agent switches and
// "only these projects" in <knowledge>/mixtape/placements.toml, carried by Send and applied
// by mixtaped, and project checkouts on a machine getting their project skills linked.
// Here the owner edits the plain file (a supported way to change Mixtape) and commits it,
// so the journey is about what mixtaped does with it; the hub's switches and Use in… that
// write the same file are driven in catalog/library.spec.mjs.

import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { machine, sandboxEnv } from "../../lib/world.mjs";
import { mixtaped, commitFiles, copy, harnessFiles, installHarnesses, pairMachine, put, remoteHead, sendNow } from "../../lib/distribute.mjs";
import { agentsOnHub, flip } from "../../lib/library.mjs";

test.use({
  // Switches show on a skill's page only for agents set up on the hub's own machine.
  worldOptions: {
    tag: "placements",
    seedWith: (world) => agentsOnHub(world, ".claude", ".codex", ".pi/agent", ".cursor", ".gemini/tmp", ".copilot", ".kiro"),
  },
});
test.describe.configure({ mode: "serial" });

// The folders each agent reads skills from in the home folder (mixtape_harness::layouts).
const READS = {
  "claude-code": [".claude/skills"],
  codex: [".agents/skills", ".codex/skills"],
  "open-code": [".config/opencode/skills", ".claude/skills", ".agents/skills"],
  pi: [".pi/agent/skills", ".agents/skills"],
};

const opencodeText = '// my OpenCode config\n{\n  "theme": "tokyonight", // keep this comment\n  "permission": {\n    "bash": "ask" // mine\n  }\n}\n';
const codexText = '# my Codex config\nmodel = "o4"  # keep me\n';
const piText = JSON.stringify({ defaultModel: "sonnet" }, null, 2) + "\n";

/** Whether `agent` has switched skill `name` off in its own settings on machine `m`. */
function switchedOff(m, agent, name) {
  const read = (rel) => (m.exists(rel) ? m.read(rel) : "");
  switch (agent) {
    case "claude-code":
      return JSON.parse(read(".claude/settings.json") || "{}").skillOverrides?.[name] === "off";
    case "codex":
      return new RegExp(`\\[\\[skills\\.config\\]\\][^\\[]*${name}/SKILL\\.md[^\\[]*enabled = false`).test(read(".codex/config.toml"));
    case "open-code":
      return new RegExp(`"${name}": "deny"`).test(read(".config/opencode/opencode.jsonc"));
    case "pi":
      return (JSON.parse(read(".pi/agent/settings.json") || "{}").skills ?? []).some((s) => s.startsWith("-") && s.includes(`${name}/SKILL.md`));
    default:
      return false;
  }
}

/** Whether `agent` would load skill `name` from its home folders on machine `m`. */
const sees = (m, agent, name) => READS[agent].some((d) => m.exists(`${d}/${name}/SKILL.md`)) && !switchedOff(m, agent, name);

test("switches in placements.toml reach each agent's own setting; the owner's entries stay", async ({ owner, world }) => {
  const m = machine(world, "laptop");
  installHarnesses(m, ["claude", "codex", "opencode", "pi"]);
  put(m, ".config/opencode/opencode.jsonc", opencodeText);
  put(m, ".codex/config.toml", codexText);
  put(m, ".pi/agent/settings.json", piText);

  const head = commitFiles(world, world.knowledge, {
    "mixtape/placements.toml": '[global.pdf-tools]\noff = ["open-code"]\n\n[global.deploy]\noff = ["claude-code", "pi"]\n',
  }, "Switch pdf-tools off for OpenCode and deploy off for Claude Code and Pi");
  await expect.poll(() => remoteHead(world, "Knowledge"), { timeout: 15000 }).toBe(head);
  await sendNow(owner);
  await pairMachine(owner, world, m);
  const run = await mixtaped(m, ["run"]);
  test.info().attach("mixtaped run", { body: run.out });
  expect(run.code, run.out).toBe(0);
  expect(fs.readFileSync(copy(m, "knowledge/mixtape/placements.toml"), "utf8"), "the update carried the file").toContain("open-code");
  expect(head).toBeTruthy();

  // Every format keeps what the owner wrote. A new key after the owner's last one needs a
  // comma after it (before its comment), which is the only change allowed to their lines.
  const opencodeNow = m.read(".config/opencode/opencode.jsonc").split("\n");
  for (const line of opencodeText.split("\n").filter(Boolean).filter((l) => !/^\s*}\s*$/.test(l))) {
    const [, code, comment] = line.match(/^(.*?)(\s*\/\/.*)?$/);
    const kept = opencodeNow.some((l) => l === line || (comment !== undefined && code.trim() !== "" && l === `${code},${comment}`));
    expect(kept, `OpenCode keeps the owner's line ${JSON.stringify(line)}`).toBe(true);
  }
  expect(m.read(".codex/config.toml").startsWith(codexText)).toBe(true);
  expect(JSON.parse(m.read(".pi/agent/settings.json")).defaultModel).toBe("sonnet");

  for (const agent of ["claude-code", "codex", "pi"]) expect(sees(m, agent, "pdf-tools"), `${agent} keeps pdf-tools`).toBe(true);
  expect(sees(m, "open-code", "pdf-tools"), "OpenCode doesn't load pdf-tools").toBe(false);
  for (const agent of ["codex", "open-code"]) expect(sees(m, agent, "deploy"), `${agent} keeps deploy`).toBe(true);
  for (const agent of ["claude-code", "pi"]) expect(sees(m, agent, "deploy"), `${agent} doesn't load deploy`).toBe(false);
});

test("a switch flipped on the skill page reaches the machine's agent settings, and back", async ({ owner, world }) => {
  const m = machine(world, "desk");
  installHarnesses(m, ["claude", "codex", "pi"]);
  put(m, ".codex/config.toml", codexText);
  await pairMachine(owner, world, m);

  // Only Codex's switches: the other journeys here change Claude's, Pi's and OpenCode's.
  const sw = (agent, skill) => owner.getByRole("switch", { name: `${agent} uses ${skill}` });
  await owner.goto("/skills/private/pdf-tools");
  await expect(sw("Codex", "pdf-tools")).toHaveAttribute("aria-checked", "true");
  await flip(owner, sw("Codex", "pdf-tools"));
  await owner.goto("/skills/private/deploy");
  await expect(sw("Codex", "deploy")).toHaveAttribute("aria-checked", "true");
  await flip(owner, sw("Codex", "deploy"));
  await shot(owner, "deploy switched off for Codex");
  // The switches commit and send; Send now finds nothing left, or sends what is.
  await sendNow(owner);

  let run = await mixtaped(m, ["run"]);
  test.info().attach("mixtaped run after switching off", { body: run.out });
  expect(run.code, run.out).toBe(0);
  expect(sees(m, "codex", "pdf-tools"), "Codex doesn't load pdf-tools").toBe(false);
  expect(sees(m, "codex", "deploy"), "Codex doesn't load deploy").toBe(false);
  expect(sees(m, "claude-code", "pdf-tools"), "Claude keeps pdf-tools").toBe(true);
  expect(sees(m, "pi", "pdf-tools"), "Pi keeps pdf-tools").toBe(true);
  expect(m.read(".codex/config.toml").startsWith(codexText), "Codex keeps the owner's lines").toBe(true);

  await owner.goto("/skills/private/pdf-tools");
  await flip(owner, sw("Codex", "pdf-tools"));
  await sendNow(owner);
  run = await mixtaped(m, ["run"]);
  expect(run.code, run.out).toBe(0);
  expect(sees(m, "codex", "pdf-tools"), "Codex loads pdf-tools again").toBe(true);
  expect(m.read(".codex/config.toml"), "pdf-tools's switch entry is gone").not.toMatch(/pdf-tools\/SKILL\.md/);
  expect(sees(m, "codex", "deploy"), "the other switch stays").toBe(false);
});

test("a checkout of shop gets its project skill linked, kept out of git", async ({ owner, world }) => {
  const m = machine(world, "box");
  installHarnesses(m, ["claude", "codex"]);
  const checkout = path.join(m.home, "Projects/shop");
  execFileSync("git", ["clone", "-q", path.join(world.remotes, "shop.git"), checkout], { env: sandboxEnv(m.home) });

  const head = commitFiles(world, world.knowledge, { "mixtape/placements.toml": '[global.review]\nonly-projects = ["shop"]\n' }, "review only in shop");
  await expect.poll(() => remoteHead(world, "Knowledge"), { timeout: 15000 }).toBe(head);
  await sendNow(owner);
  await pairMachine(owner, world, m);
  const run = await mixtaped(m, ["run"]);
  test.info().attach("mixtaped run", { body: run.out });
  expect(run.code, run.out).toBe(0);

  // Claude Code doesn't read .agents/skills, so the project skill is linked for it.
  expect(fs.readlinkSync(path.join(checkout, ".claude/skills/stock"))).toBe("../../.agents/skills/stock");
  expect(fs.existsSync(path.join(checkout, ".claude/skills/stock/SKILL.md"))).toBe(true);
  const exclude = fs.readFileSync(path.join(checkout, ".git/info/exclude"), "utf8");
  expect(exclude).toContain(".claude/skills/stock");
  expect(execFileSync("git", ["status", "--porcelain"], { cwd: checkout, env: sandboxEnv(m.home), encoding: "utf8" }), "the checkout stays clean").toBe("");

  // review is used in shop only: linked into the checkout, not the home folders.
  expect(m.exists(".claude/skills/review")).toBe(false);
  expect(m.exists(".agents/skills/review")).toBe(false);
  expect(fs.existsSync(path.join(checkout, ".claude/skills/review/SKILL.md"))).toBe(true);
});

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

  const head = commitFiles(
    world,
    world.knowledge,
    { "mixtape/placements.toml": '[global.pdf-tools]\noff = ["gemini", "copilot"]\n' },
    "Switch pdf-tools off for Gemini CLI and Copilot CLI",
  );
  await expect.poll(() => remoteHead(world, "Knowledge"), { timeout: 15000 }).toBe(head);
  await sendNow(owner);
  await pairMachine(owner, world, m);

  const run = await mixtaped(m, ["run"]);
  expect(run.code, run.out).toBe(0);
  expect(run.out).toContain("is applied.");

  for (const s of ["deploy", "pdf-tools", "review"]) {
    const from = s === "review" ? copy(m, `public-skills/${s}`) : copy(m, `knowledge/skills/${s}`);
    expect(m.link(`.kiro/skills/${s}`)).toBe(from);
  }
  expect(m.exists(".codex/skills/pdf-tools")).toBe(true);
  expect(m.exists(".agents/skills/pdf-tools")).toBe(false);
  for (const dir of [".cursor/skills", ".gemini/skills", ".copilot/skills"]) {
    expect(m.exists(dir), `${dir} gets no duplicate links`).toBe(false);
  }

  const agentsMd = copy(m, "knowledge/AGENTS.md");
  expect(m.link(".gemini/GEMINI.md")).toBe(agentsMd);
  expect(m.link(".copilot/copilot-instructions.md")).toBe(agentsMd);
  expect(m.link(".kiro/steering/AGENTS.md")).toBe(agentsMd);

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

  const copilotAfter = m.read(".copilot/settings.json");
  expect(copilotAfter).toContain("// Copilot CLI accepts comments and trailing commas here.");
  expect(copilotAfter).toContain('"Deploy", // switched off by hand in mixed case');
  expect(copilotAfter).not.toContain("stale-skill");
  expect(copilotAfter).not.toContain("mixtape:disabledSkills");

  expect(m.read(".copilot/hooks/mine.json")).toBe(copilotMineHook);
  const copilotHooks = JSON.parse(m.read(".copilot/hooks/mixtape.json"));
  expect(copilotHooks.version).toBe(1);
  expect(copilotHooks.hooks.PreToolUse[0].matcher).toBe("Bash");
  expect(copilotHooks.hooks.PreToolUse[0].command).toContain("# mixtape:no-rm");
  expect(copilotHooks.hooks.PreToolUse[0].timeoutSec).toBe(10);
  expect(m.exists(".cursor/hooks.json")).toBe(false);
  expect(m.exists(".kiro/hooks")).toBe(false);

  const snapshot = harnessFiles(m);
  const again = await mixtaped(m, ["run"]);
  expect(again.code, again.out).toBe(0);
  expect(harnessFiles(m), "second run is idempotent").toEqual(snapshot);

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
  const html = await ledger.innerHTML();
  const sprite = html.match(/href="(\/static\/[0-9a-f]{8}\/icons\.svg)#/);
  expect(sprite, "marks come from the sprite").toBeTruthy();
  const drawings = await (await owner.request.get(sprite[1])).text();
  for (const [id, pathStart] of [["cursor", "M11.503.131"], ["gemini", "M11.04 19.32"], ["copilot", "M23.922 16.997"], ["kiro", "M4.594 6.677"]]) {
    expect(html).toContain(`icons.svg#agent-${id}"`);
    expect(drawings).toContain(pathStart);
  }
  await shot(owner, "machines with new agents");

  if (testInfo.project.name === "desktop") {
    await owner.setViewportSize({ width: 1280, height: 900 });
    await owner.screenshot({ path: testInfo.outputPath("machines-1280.png"), fullPage: true });
    await owner.setViewportSize({ width: 390, height: 844 });
    await owner.screenshot({ path: testInfo.outputPath("machines-390.png"), fullPage: true });
    await owner.setViewportSize({ width: 1366, height: 900 });
  }

  await owner.goto("/instructions/global/AGENTS.md");
  await expect(owner.locator("#main")).toContainText("has no global instructions file (uses editor settings)");
  await expect(owner.locator("#main")).not.toContainText("no  yet");
  await shot(owner, "global instructions with new agents");
});
