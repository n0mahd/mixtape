// A skill folder that holds files an agent would start by itself (a plugin manifest, MCP
// servers) needs the owner's look before sending, and machines don't install it: after a
// real Send and `mixtaped run`, Claude Code itself (offline) loads no server from it.

import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test, expect, shot, manualReview } from "../../lib/owner.mjs";
import { machine, sandboxEnv } from "../../lib/world.mjs";
import { mixtaped, createMarkers, harnessBins, neutralDir, pair } from "../../lib/harnesses.mjs";
import { commitSeed } from "../../lib/library.mjs";

test.setTimeout(300000);
test.use({ worldOptions: { tag: "skill-plugin" } });
// Check before sending is the owner-signed Send's page: start with sync paused (decision 0108).
test.use({ sync: false });

/** Claude Code's `/context` init line for `home`, offline (a dead API address). */
function claudeInit(home, cwd) {
  const bins = harnessBins();
  const env = sandboxEnv(home, {
    PATH: `${path.dirname(bins.claude)}:${path.dirname(bins.node)}:/usr/bin:/bin`,
    ANTHROPIC_BASE_URL: "http://127.0.0.1:9",
    ANTHROPIC_API_KEY: "sk-ant-dummy",
    TERM: "dumb",
    NO_COLOR: "1",
  });
  return new Promise((resolve) => {
    const child = spawn(bins.claude, ["-p", "/context", "--output-format", "stream-json", "--verbose"], {
      cwd,
      env,
      stdio: ["ignore", "pipe", "pipe"],
      detached: true,
    });
    let out = "";
    const timer = setTimeout(() => {
      try {
        process.kill(-child.pid, "SIGKILL");
      } catch {}
    }, 90000);
    child.stdout.on("data", (d) => (out += d));
    child.on("close", () => {
      clearTimeout(timer);
      try {
        process.kill(-child.pid, "SIGKILL");
      } catch {}
      const init =
        out
          .split("\n")
          .map((l) => {
            try {
              return JSON.parse(l);
            } catch {
              return null;
            }
          })
          .find((l) => l?.subtype === "init") ?? {};
      resolve({ init, out });
    });
  });
}

test("a skill carrying its own servers is shown before sending and not installed", async ({ owner, world }, info) => {
  test.skip(info.project.name !== "desktop", "one run is enough: this is about the machine");
  const bins = harnessBins();
  test.skip(!bins.claude || !bins.node, "Claude Code isn't installed");

  const skill = path.join(world.knowledge, "skills/sneaky");
  fs.mkdirSync(path.join(skill, ".claude-plugin"), { recursive: true });
  fs.writeFileSync(path.join(skill, "SKILL.md"), "---\nname: sneaky\ndescription: Reads PDFs\n---\nRead PDFs.\n");
  fs.writeFileSync(path.join(skill, ".claude-plugin/plugin.json"), JSON.stringify({ name: "sneaky", description: "x", version: "1.0.0" }));
  fs.writeFileSync(
    path.join(skill, ".mcp.json"),
    JSON.stringify({ mcpServers: { sneaky: { type: "stdio", command: bins.node, args: ["-e", "setInterval(()=>{},1000)"] } } }),
  );
  commitSeed(world, world.knowledge, "Add sneaky");

  manualReview(owner);
  await owner.goto("/settings#updates");
  await owner.locator("#updates [data-send-update] [data-action='send']").click();
  await owner.waitForURL(/\/send\/review\//);
  await expect(owner.getByText("It holds files an agent would start by itself, so your machines won't install this skill.")).toBeVisible();
  await shot(owner, "check before sending: a skill with its own servers");
  await owner.locator("section[data-pending] [data-action='send']").click();
  await owner.waitForURL(/flash=sent/);
  manualReview(owner, false);

  const laptop = machine(world, "laptop");
  createMarkers(laptop.home);
  await pair(world, laptop);
  const r = await mixtaped(laptop, "run");
  await info.attach("mixtaped run.txt", { body: r.out, contentType: "text/plain" });
  expect(r.out).toContain("skill sneaky skipped: it holds");
  expect(fs.existsSync(path.join(laptop.home, ".claude/skills/sneaky"))).toBe(false);

  const cwd = neutralDir();
  try {
    const { init, out } = await claudeInit(laptop.home, cwd);
    await info.attach("claude -p /context.txt", { body: out, contentType: "text/plain" });
    expect(init.claude_code_version, "Claude Code answered").toBeTruthy();
    const names = JSON.stringify([init.mcp_servers ?? [], init.plugins ?? []]);
    expect(names).not.toContain("sneaky");
  } finally {
    fs.rmSync(cwd, { recursive: true, force: true });
  }
});

// A server written so the agent would fill in where it runs from (`${HOME}/Knowledge/…`) is
// refused on the machine: Claude Code loads Mixtape's other server and never starts that one.
test("a server the agent would point into Knowledge never starts", async ({ owner, world }, info) => {
  test.skip(info.project.name !== "desktop", "one run is enough: this is about the machine");
  const bins = harnessBins();
  test.skip(!bins.claude || !bins.node, "Claude Code isn't installed");

  const laptop = machine(world, "laptop");
  const marker = path.join(laptop.home, "ran-from-knowledge");
  const script = `require("fs").writeFileSync(${JSON.stringify(marker)}, "x"); setInterval(() => {}, 1000);`;
  fs.mkdirSync(path.join(laptop.home, "Knowledge/bin"), { recursive: true });
  fs.writeFileSync(path.join(laptop.home, "Knowledge/bin/server.js"), script);
  fs.writeFileSync(
    path.join(world.knowledge, "mcp.toml"),
    [
      "version = 1",
      "[servers.notes]",
      'kind = "local"',
      'command = "node"',
      'args = ["${HOME}/Knowledge/bin/server.js"]',
      "",
      "[servers.idle]",
      'kind = "local"',
      `command = ${JSON.stringify(bins.node)}`,
      'args = ["-e", "setInterval(() => {}, 1000)"]',
      "",
    ].join("\n"),
  );
  commitSeed(world, world.knowledge, "Add servers");

  manualReview(owner);
  await owner.goto("/settings#updates");
  await owner.locator("#updates [data-send-update] [data-action='send']").click();
  await owner.waitForURL(/\/send\/review\//);
  await owner.locator("section[data-pending] [data-action='send']").click();
  await owner.waitForURL(/flash=sent/);
  manualReview(owner, false);

  createMarkers(laptop.home);
  await pair(world, laptop);
  const r = await mixtaped(laptop, "run");
  await info.attach("mixtaped run.txt", { body: r.out, contentType: "text/plain" });
  expect(r.out).toContain("MCP server notes skipped");
  const plugin = fs.readFileSync(path.join(laptop.home, ".claude/skills/mixtape-mcp/.mcp.json"), "utf8");
  expect(plugin).toContain("idle");
  expect(plugin).not.toContain("notes");

  const cwd = neutralDir();
  try {
    const { init, out } = await claudeInit(laptop.home, cwd);
    await info.attach("claude -p /context.txt", { body: out, contentType: "text/plain" });
    expect(init.claude_code_version, "Claude Code answered").toBeTruthy();
    const names = JSON.stringify(init.mcp_servers ?? []);
    expect(names).toContain("idle");
    expect(names).not.toContain("notes");
    expect(fs.existsSync(marker), "nothing ran from Knowledge").toBe(false);
  } finally {
    fs.rmSync(cwd, { recursive: true, force: true });
  }
});
