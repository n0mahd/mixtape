// The hub from the terminal (decision "Full CLI parity and built-in mixtape agent skill"):
// a CLI token from Settings saved with `mixtaped login` (token on stdin), then skills,
// memory, an MCP key through stdin (never in output or git), settings and background sync, all
// through `/api/admin/*`. A paired machine gets mixtaped's built-in `mixtape` skill.

import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { BIN, git, machine, sandboxEnv } from "../../lib/world.mjs";
import { installHarnesses, mixtaped, pairMachine, sendNow } from "../../lib/distribute.mjs";

test.use({ worldOptions: { tag: "cli-parity" } });

/** `mixtaped ...args` as machine `m` with `input` on stdin (no terminal). */
function mixtapedIn(m, args, input) {
  return new Promise((resolve, reject) => {
    const child = spawn(path.join(BIN, "mixtaped"), args, {
      env: sandboxEnv(m.home),
      stdio: ["pipe", "pipe", "pipe"],
      detached: true,
    });
    let out = "";
    child.stdout.on("data", (d) => (out += d));
    child.stderr.on("data", (d) => (out += d));
    const timer = setTimeout(() => child.kill("SIGKILL"), 90000);
    child.on("error", reject);
    child.on("close", (code) => {
      clearTimeout(timer);
      resolve({ code, out });
    });
    child.stdin.end(input);
  });
}

const SECRET = "e2e-key-value-never-shown-5c1d";

test("mixtaped drives the hub's pages from the terminal and machines get the mixtape skill", async ({ owner, world }) => {
  const ws = machine(world, "workstation");
  await owner.goto("/settings#cli-tokens");
  const form = owner.locator("form[action='/settings/tokens']");
  await form.getByLabel("Name the CLI token").fill("workstation");
  await form.getByRole("button", { name: "Create token" }).click();
  const token = (await owner.locator("#cli-tokens pre[data-token]").textContent()).trim();

  // login reads the token from stdin, so it never sits in the process list or history.
  const login = await mixtapedIn(ws, ["login", world.url], `${token}\n`);
  expect(login.code, login.out).toBe(0);
  expect(login.out).toContain(`Saved CLI token for ${world.url}`);
  expect(login.out).not.toContain(token);

  // Skills: add from a folder, list (and --json), toggle an agent off.
  const folder = path.join(ws.home, "drafts/release-notes");
  fs.mkdirSync(folder, { recursive: true });
  fs.writeFileSync(path.join(folder, "SKILL.md"), "---\nname: release-notes\ndescription: Writes release notes\n---\n# Release notes\n");
  fs.writeFileSync(path.join(folder, "template.md"), "## Changes\n");
  const add = await mixtaped(ws, ["skills", "add", folder]);
  expect(add.code, add.out).toBe(0);
  expect(add.out).toMatch(/^Saved to hub/m);
  expect(fs.readFileSync(path.join(world.knowledge, "skills/release-notes/template.md"), "utf8")).toBe("## Changes\n");
  const trailer = git(world, world.knowledge, "log", "-1", "--format=%B");
  expect(trailer).toContain("Mixtape-Change: cli");
  expect(trailer).not.toContain(token);

  const list = await mixtaped(ws, ["skills", "list"]);
  expect(list.out).toContain("release-notes  (private)");
  const listed = JSON.parse((await mixtaped(ws, ["skills", "list", "--json"])).out);
  expect(listed.skills.map((s) => s.name)).toContain("release-notes");

  const off = await mixtaped(ws, ["skills", "toggle", "release-notes", "--agent", "codex", "--off"]);
  expect(off.code, off.out).toBe(0);
  expect((await mixtaped(ws, ["skills", "list"])).out).toMatch(/release-notes {2}\(private\) {2}off for codex/);
  await owner.goto("/skills");
  await expect(owner.getByText("release-notes").first()).toBeVisible();
  await shot(owner, "skills: release-notes added from the CLI");

  // Memory from stdin.
  const note = await mixtapedIn(ws, ["memory", "set", "deploy-notes", "--file", "-"], "# Deploy\nRun the tests first.\n");
  expect(note.code, note.out).toBe(0);
  expect((await mixtaped(ws, ["memory", "list"])).out).toContain("deploy-notes.md");
  expect((await mixtaped(ws, ["memory", "show", "deploy-notes"])).out).toContain("Run the tests first.");

  // An MCP key: never an argument, read from stdin, never answered with or committed.
  const argv = await mixtaped(ws, ["mcp", "secrets", "set", "search-key", SECRET]);
  expect(argv.code).not.toBe(0);
  expect(argv.out).toContain("never goes on the command line");
  const set = await mixtapedIn(ws, ["mcp", "secrets", "set", "search-key"], `${SECRET}\n`);
  expect(set.code, set.out).toBe(0);
  expect(set.out).toContain("search-key");
  expect(set.out).not.toContain(SECRET);
  const keys = await mixtaped(ws, ["mcp", "secrets", "list", "--json"]);
  expect(JSON.parse(keys.out).secrets).toContain("search-key");
  expect(keys.out).not.toContain(SECRET);
  expect(git(world, world.knowledge, "log", "-p", "--all")).not.toContain(SECRET);

  // Settings and background sync (decision 0108).
  const settings = await mixtaped(ws, ["settings", "show"]);
  expect(settings.out).toMatch(/Push after save: (on|off)/);
  expect(settings.out).not.toContain("Send on save");
  const changed = await mixtaped(ws, ["settings", "set", "--push-after-save", "false"]);
  expect(changed.code, changed.out).toBe(0);
  expect(changed.out).toContain("Push after save: off");
  const sync = await mixtaped(ws, ["sync", "status"]);
  expect(sync.out).toContain("Background sync: on");
  // A CLI token can pause background sync, never resume it: that takes the passkey.
  const pause = await mixtaped(ws, ["sync", "pause", "--json"]);
  expect(pause.code, pause.out).toBe(0);
  expect(JSON.parse(pause.out).paused).toBe(true);
  expect((await mixtaped(ws, ["sync", "status"])).out).toContain("Background sync: paused");
  for (const p of ["/api/admin/sync/unlock", "/api/admin/sync/start"]) {
    const res = await fetch(`${world.url}${p}`, { method: "POST", headers: { authorization: `Bearer ${token}` } });
    expect(res.status, p).toBeGreaterThanOrEqual(400);
  }

  // A paired machine gets the built-in mixtape skill beside the owner's.
  const laptop = machine(world, "laptop");
  installHarnesses(laptop, ["claude"]);
  await sendNow(owner);
  await pairMachine(owner, world, laptop);
  const run = await mixtaped(laptop, ["run"]);
  expect(run.code, run.out).toBe(0);
  const skill = laptop.read(".claude/skills/mixtape/SKILL.md");
  expect(skill).toContain("name: mixtape");
  expect(skill).toContain("mxtp skills add");
  const built = path.join(laptop.home, ".local/share/mixtape/builtin-skills/mixtape/SKILL.md");
  expect(fs.statSync(built).mode & 0o777).toBe(0o444);
  expect(laptop.link(".claude/skills/release-notes")).toContain("knowledge/skills/release-notes");
  const before = fs.statSync(built).mtimeMs;
  const idle = await mixtaped(laptop, ["run"]);
  expect(idle.code, idle.out).toBe(0);
  expect(fs.statSync(built).mtimeMs, "an idle run leaves it alone").toBe(before);

  // Removing the token locks the CLI out, with the way back in.
  await owner.goto("/settings#cli-tokens");
  await owner.locator("#cli-tokens summary", { hasText: "Revoke" }).click();
  await owner.getByRole("button", { name: "Confirm revoke workstation" }).click();
  await expect(owner.locator(".flash")).toHaveText("CLI token revoked.");
  const locked = await mixtaped(ws, ["skills", "list"]);
  expect(locked.code).not.toBe(0);
  expect(locked.out).toContain("mxtp login");
});
