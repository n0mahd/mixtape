// Hooks carry their scripts (decision "A hook brought into Mixtape carries its script"):
// bringing in a hand-made hook copies the script it runs into the hook's folder, Check
// before sending shows it, and a paired machine without the script runs the hook. A hook
// brought in before (a run.sh that only calls a file in the hub's home) is flagged on Check
// before sending, skipped by mxtp on a machine without the file, and repaired from Home.
//
// Seed, on the hub's own machine: Claude Code with a hand-made hook `bash
// ~/.claude/hooks/guard.sh`, and the scripts guard.sh and legacy.sh in ~/.claude/hooks.

import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { git, machine, sandboxEnv } from "../../lib/world.mjs";
import { atHead, lastCommit } from "../../lib/catalog.mjs";
import { agentsOnHub, expectPushed, press, write } from "../../lib/library.mjs";
import { mxtp, commitFiles, installHarnesses, pairMachine, sendNow } from "../../lib/distribute.mjs";

const GUARD = "bash ~/.claude/hooks/guard.sh";
const LEGACY = "bash ~/.claude/hooks/legacy.sh";
const wrapper = (command) => `#!/bin/sh\n# Brought into Mixtape from ~/.claude/settings.json (PreToolUse).\n${command}\n`;

test.use({
  worldOptions: {
    tag: "hook-scripts",
    seedWith: (world) => {
      const h = (rel) => path.join(world.home, rel);
      agentsOnHub(world, ".claude");
      write(h(".claude/hooks/guard.sh"), '#!/bin/sh\necho "guard ran"\n', 0o755);
      write(h(".claude/hooks/legacy.sh"), '#!/bin/sh\necho "legacy ran"\n', 0o755);
      write(
        h(".claude/settings.json"),
        JSON.stringify({ hooks: { PreToolUse: [{ matcher: "Bash", hooks: [{ type: "command", command: GUARD, timeout: 10 }] }] } }, null, 2) + "\n",
      );
    },
  },
});
test.describe.configure({ mode: "serial" });

/** The command mxtp wrote for hook `name` in a machine's Claude Code settings. */
function installed(m, name) {
  const settings = JSON.parse(m.read(".claude/settings.json"));
  for (const group of settings.hooks?.PreToolUse ?? []) {
    for (const h of group.hooks ?? []) if (h.command?.endsWith(`# mixtape:${name}`)) return h.command;
  }
  return null;
}

/** Runs an installed hook command as Claude Code would (`sh -c`, JSON on stdin). */
const runHook = (m, command) =>
  execFileSync("sh", ["-c", command], { cwd: m.home, env: sandboxEnv(m.home), input: "{}", encoding: "utf8" });

let laptop;

test("a hook brought in before is flagged, skipped where its script is missing, and repaired from Home", async ({ owner, world }) => {
  // The owner's store as the old Bring in left it: run.sh only calls a file in the home.
  const legacyToml = `description = "Brought in from Claude Code's ~/.claude/settings.json"\nevent = "pre-tool-use"\nmatcher = "Bash"\nrun = "run.sh"\ntimeout = 10\nharnesses = ["claude-code"]\nreplaces = "${LEGACY}"\n`;
  commitFiles(world, world.knowledge, { "hooks/legacy/hook.toml": legacyToml, "hooks/legacy/run.sh": wrapper(LEGACY) }, "Old wrapper");
  fs.chmodSync(path.join(world.knowledge, "hooks/legacy/run.sh"), 0o755);
  git(world, world.knowledge, "commit", "-q", "-am", "Runnable");
  await expectPushed(world, lastCommit(world, world.knowledge).sha);

  laptop = machine(world, "laptop-hooks");
  installHarnesses(laptop, ["claude"]);
  await pairMachine(owner, world, laptop);

  // The commit made by hand syncs on its own (decision 0108).
  await sendNow(owner);

  const run = await mxtp(laptop, ["run"]);
  test.info().attach("mxtp run before the repair", { body: run.out, contentType: "text/plain" });
  expect(run.out).toContain("hook legacy skipped here: ~/.claude/hooks/legacy.sh is not on this machine");
  expect(installed(laptop, "legacy"), "not installed where its script is missing").toBeNull();

  // Home's To Review offers the one-time repair.
  await expect
    .poll(async () => (await (await owner.request.get("/")).text()).includes('data-repair="legacy"'), {
      timeout: 10_000,
      intervals: [100, 200, 500],
    })
    .toBe(true);
  await owner.goto("/");
  const row = owner.locator("[data-repair='legacy']");
  await expect(row).toContainText("legacy calls a script outside Mixtape");
  await expect(row).toContainText("~/.claude/hooks/legacy.sh");
  await shot(owner, "to review offers bring its script in");
  await press(owner, row.getByRole("button", { name: "Import the script" }), /\/\?.*sent=1/);
  await expect(owner.locator(".flash")).toContainText("Its script is in Mixtape now");
  await expect(owner.locator("[data-repair]")).toHaveCount(0);
  await shot(owner, "repaired");

  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Bring legacy's script ~/.claude/hooks/legacy.sh into Mixtape");
  expect(commit.files.sort()).toEqual(["hooks/legacy/legacy.sh", "hooks/legacy/run.sh"]);
  expect(atHead(world, world.knowledge, "hooks/legacy/run.sh")).toBe(wrapper('bash "$(dirname "$0")/legacy.sh"').trimEnd());
  expect(git(world, world.knowledge, "ls-files", "-s", "hooks/legacy/legacy.sh")).toMatch(/^100755 /);

  const again = await mxtp(laptop, ["run"]);
  test.info().attach("mxtp run after the repair", { body: again.out, contentType: "text/plain" });
  expect(again.out).not.toContain("hook legacy skipped");
  const command = installed(laptop, "legacy");
  expect(command, again.out).not.toBeNull();
  expect(laptop.exists(".claude/hooks/legacy.sh"), "the machine never had the script").toBe(false);
  expect(runHook(laptop, command)).toBe("legacy ran\n");
});

test("bringing in a hook that calls a script carries it, shows it before sending, and runs on a paired machine", async ({ owner, world }) => {
  await owner.goto("/hooks");
  const row = owner.locator("section#outside details.row", { hasText: GUARD });
  await row.locator("summary").click();
  await expect(row.locator(".drawer")).toContainText("Its script ~/.claude/hooks/guard.sh comes along.");
  await expect(row.locator(".problem-line")).toHaveCount(0);
  await row.getByLabel("Name").fill("guard");
  await shot(owner, "hook outside mixtape with its script");
  // It syncs with no check page or tap (decision 0108).
  await press(owner, row.getByRole("button", { name: "Import" }), /sent=1/);
  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Bring the hook guard into Mixtape from ~/.claude/settings.json");
  expect(commit.files.sort()).toEqual(["hooks/guard/guard.sh", "hooks/guard/hook.toml", "hooks/guard/run.sh"]);
  expect(atHead(world, world.knowledge, "hooks/guard/hook.toml")).not.toContain("machines");
  await sendNow(owner);

  const run = await mxtp(laptop, ["run"]);
  test.info().attach("mxtp run", { body: run.out, contentType: "text/plain" });
  const command = installed(laptop, "guard");
  expect(command, run.out).not.toBeNull();
  expect(laptop.exists(".claude/hooks/guard.sh")).toBe(false);
  expect(runHook(laptop, command)).toBe("guard ran\n");

  await owner.goto("/hooks");
  const mixtape = owner.locator("details.row", { hasText: "guard" }).first();
  await mixtape.locator(":scope > summary").click();
  await shot(owner, "hooks page after bringing it in");
});
