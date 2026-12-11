// Remote & tool-owned outside hook import parity (T-108a):
// - ~/.local/bin/* classifies as owner hook (not tool-owned) across paired machines.
// - Tool-owned hooks render calm neutral badges (never red .row-flag) and import on explicit click.
// - Remote outside hooks on /hooks#outside show:
//   - Sign in to import when signed out
//   - Review proposal when a matching pending hook proposal exists
//   - Inline Name + Only on <machine> (checked by default) + passkey-confirmed Import + Leave it outside
// - Importing creates hook.toml + 0755 run.sh cleanly and removes the row from Outside Mixtape.
// - Leaving a remote hook outside records it in placements.toml [keep] and hides it immediately.

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot, withContext } from "../../lib/owner.mjs";
import { machine } from "../../lib/world.mjs";
import { atHead, section } from "../../lib/catalog.mjs";
import { agentsOnHub, write } from "../../lib/library.mjs";
import { installHarnesses, mxtp, pairMachine, sendNow } from "../../lib/distribute.mjs";

test.use({
  worldOptions: {
    tag: "hooks-outside-import",
    seedWith: (world) => {
      agentsOnHub(world, ".claude");
      const localTool = path.join(world.home, ".local/share/omarchy/local-tool.sh");
      write(localTool, "#!/bin/sh\necho local-omarchy\n", 0o755);
      write(
        path.join(world.home, ".claude/settings.json"),
        JSON.stringify(
          {
            hooks: {
              Stop: [
                {
                  hooks: [{ type: "command", command: localTool, timeout: 12 }],
                },
              ],
            },
          },
          null,
          2,
        ) + "\n",
      );
    },
  },
});
test.describe.configure({ mode: "serial" });

let remote;
let guardCmd;
let omarchyCmd;
let extraCmd;

test("seeds paired remote machine with ~/.local/bin, tool-owned, and extra outside hooks", async ({ owner, world }) => {
  await sendNow(owner);

  remote = machine(world, "workstation");
  installHarnesses(remote, ["claude"]);
  await pairMachine(owner, world, remote);

  guardCmd = path.join(remote.home, ".local/bin/agent-signal-guard");
  omarchyCmd = path.join(remote.home, ".local/share/omarchy/hook.sh");
  extraCmd = path.join(remote.home, ".local/bin/dismiss-me");
  write(guardCmd, "#!/bin/sh\necho signal-guard\n", 0o755);
  write(omarchyCmd, "#!/bin/sh\necho omarchy-tool\n", 0o755);
  write(extraCmd, "#!/bin/sh\necho dismiss-me\n", 0o755);
  write(
    path.join(remote.home, ".claude/settings.json"),
    JSON.stringify(
      {
        hooks: {
          PreToolUse: [
            {
              matcher: "Bash",
              hooks: [
                { type: "command", command: guardCmd, timeout: 15 },
                { type: "command", command: omarchyCmd, timeout: 20 },
              ],
            },
          ],
          PostToolUse: [
            {
              matcher: "Edit",
              hooks: [{ type: "command", command: extraCmd, timeout: 5 }],
            },
          ],
        },
      },
      null,
      2,
    ) + "\n",
  );

  // First mxtp run applies the initial release and reports hooks_outside to the hub.
  const first = await mxtp(remote, ["run"]);
  expect(first.code, first.err).toBe(0);
});

test("signed out shows Sign in to import on remote outside hooks and calm pill on tool-owned hooks", async ({
  browser,
  world,
}, info) => {
  await withContext(browser, { ...info.project.use, baseURL: world.url }, async ({ page }) => {
    await page.goto("/hooks#outside");
    const outside = section(page, "Outside Mixtape");

    // ~/.local/bin/agent-signal-guard is classified as owner hook (no tool pill, no red flag).
    const guardRow = outside.locator("details.row", { hasText: "agent-signal-guard" });
    await expect(guardRow).toHaveCount(1);
    await expect(guardRow.locator(".row-flag")).toHaveCount(0);
    await expect(guardRow.locator(".badge-muted", { hasText: "workstation" })).toHaveCount(1);
    await guardRow.locator(":scope > summary").click();
    const guardSignIn = guardRow.getByRole("link", { name: "Sign in to import" });
    await expect(guardSignIn).toBeVisible();
    await expect(guardSignIn).toHaveAttribute("href", "/signin?next=/hooks%23outside");

    // Tool-owned remote hook wears a calm neutral badge (zero red .row-flag) and offers Sign in to import.
    const toolRow = outside.locator("details.row", { hasText: "omarchy/hook.sh" });
    await expect(toolRow).toHaveCount(1);
    await expect(toolRow.locator(".row-flag")).toHaveCount(0);
    await expect(toolRow.locator(".badge-muted", { hasText: "Added by omarchy" })).toHaveCount(1);
    await toolRow.locator(":scope > summary").click();
    await expect(toolRow.getByRole("link", { name: "Sign in to import" })).toBeVisible();
  });
});

test("signed in: direct passkey-confirmed import for remote hooks, tool-owned override, and Leave it outside", async ({
  owner,
  world,
}) => {
  // If the remote run staged any auto-proposal for agent-signal-guard, verify Review proposal first,
  // then decline it so we also exercise the direct Hub import path for agent-signal-guard.
  await owner.goto("/hooks#outside");
  const pending = owner.locator("#hook-proposals");
  if ((await pending.count()) > 0) {
    const outside = section(owner, "Outside Mixtape");
    const guardRow = outside.locator("details.row", { hasText: "agent-signal-guard" });
    await guardRow.locator(":scope > summary").click();
    await expect(guardRow.getByRole("link", { name: "Review proposal" })).toBeVisible();
    // Reject pending proposals so direct import path renders on the remote row.
    while ((await owner.locator("#hook-proposals details.hook-proposal").count()) > 0) {
      const prop = owner.locator("#hook-proposals details.hook-proposal").first();
      await prop.locator(":scope > summary").click();
      await Promise.all([
        owner.waitForNavigation(),
        prop.getByRole("button", { name: /Reject/ }).click(),
      ]);
    }
    await owner.goto("/hooks#outside");
  }

  const outside = section(owner, "Outside Mixtape");

  // 1. Direct passkey-confirmed import of remote ~/.local/bin/agent-signal-guard (Only on workstation checked by default).
  const guardRow = outside.locator("details.row", { hasText: "agent-signal-guard" });
  await expect(guardRow).toHaveCount(1);
  await guardRow.locator(":scope > summary").click();
  await expect(guardRow.getByLabel("Name")).toHaveValue("agent-signal-guard");
  const machineOnly = guardRow.getByLabel("Only on workstation");
  await expect(machineOnly).toBeChecked();
  await expect(guardRow.getByRole("button", { name: "Leave it outside" })).toBeVisible();
  await shot(owner, "remote outside hook expanded");

  await Promise.all([
    owner.waitForNavigation({ url: /\/hooks\?done=hook/ }),
    guardRow.getByRole("button", { name: /^Import / }).click(),
  ]);

  // Verify hook files committed in Knowledge and removed from Outside Mixtape.
  const guardToml = atHead(world, world.knowledge, "hooks/agent-signal-guard/hook.toml");
  expect(guardToml).toContain('event = "pre-tool-use"');
  expect(guardToml).toContain('matcher = "Bash"');
  expect(guardToml).toContain("timeout = 15");
  expect(guardToml).toContain('harnesses = ["claude-code"]');
  expect(guardToml).toContain('machines = ["workstation"]');
  expect(guardToml).toContain(`replaces = "${guardCmd}"`);
  const guardRun = atHead(world, world.knowledge, "hooks/agent-signal-guard/run.sh");
  expect(guardRun).toContain(guardCmd);
  expect(fs.statSync(path.join(world.knowledge, "hooks/agent-signal-guard/run.sh")).mode & 0o111).toBe(0o111);

  await expect(section(owner, "Outside Mixtape").locator("details.row", { hasText: "agent-signal-guard" })).toHaveCount(0);
  await expect(section(owner, "In Mixtape").locator("details.row", { hasText: "agent-signal-guard" })).toHaveCount(1);

  // 2. Direct passkey-confirmed import of remote tool-owned hook with Only on unticked (all machines).
  const toolRow = section(owner, "Outside Mixtape").locator("details.row", { hasText: "omarchy/hook.sh" });
  await expect(toolRow.locator(".row-flag")).toHaveCount(0);
  await expect(toolRow.locator(".badge-muted", { hasText: "Added by omarchy" })).toHaveCount(1);
  await toolRow.locator(":scope > summary").click();
  await toolRow.getByLabel("Name").fill("omarchy-hook");
  await toolRow.getByLabel("Only on workstation").uncheck();
  await Promise.all([
    owner.waitForNavigation({ url: /\/hooks\?done=hook/ }),
    toolRow.getByRole("button", { name: /^Import / }).click(),
  ]);
  const omarchyToml = atHead(world, world.knowledge, "hooks/omarchy-hook/hook.toml");
  expect(omarchyToml).toContain("timeout = 20");
  expect(omarchyToml).not.toContain("machines =");
  await expect(section(owner, "Outside Mixtape").locator("details.row", { hasText: "omarchy/hook.sh" })).toHaveCount(0);

  // 3. Leave it outside on a remote outside hook records it in [keep] and removes it immediately.
  const dismissRow = section(owner, "Outside Mixtape").locator("details.row", { hasText: "dismiss-me" });
  await expect(dismissRow).toHaveCount(1);
  await dismissRow.locator(":scope > summary").click();
  await Promise.all([
    owner.waitForNavigation({ url: /\/hooks\?done=kept/ }),
    dismissRow.getByRole("button", { name: "Leave it outside" }).click(),
  ]);
  expect(atHead(world, world.knowledge, "mixtape/placements.toml")).toContain("hook:~/.claude/settings.json#");
  await expect(section(owner, "Outside Mixtape").locator("details.row", { hasText: "dismiss-me" })).toHaveCount(0);

  // 4. Hub-local tool-owned hook wears calm neutral badge (no red) and imports on explicit click.
  const localToolRow = section(owner, "Outside Mixtape").locator("details.row", { hasText: "local-tool.sh" });
  await expect(localToolRow).toHaveCount(1);
  await expect(localToolRow.locator(".row-flag")).toHaveCount(0);
  await expect(localToolRow.locator(".badge-muted", { hasText: "Added by omarchy" })).toHaveCount(1);
  await localToolRow.locator(":scope > summary").click();
  await Promise.all([
    owner.waitForNavigation({ url: /\/hooks\?done=hook/ }),
    localToolRow.getByRole("button", { name: /^Import / }).click(),
  ]);
  await expect(section(owner, "In Mixtape").locator("details.row", { hasText: "local-tool" })).toHaveCount(1);
});
