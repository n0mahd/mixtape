// Hooks across two machines, and what the Machines page says about each. The owner
// writes hooks in the hub's editor (New hook, Edit hook): one holding a key is refused in
// place, a clean one is created, edited and sent with a passkey tap, and mixtaped writes
// it into Claude Code, Codex and Gemini CLI. A hook that wraps a script only workstation
// has goes in there, is skipped on laptop, and comes out of workstation's settings again
// once the script is gone. Last, laptop's Claude Code memory notes that Mixtape doesn't
// hold yet come back as proposals waiting on Home's To review, a project skill linking out
// of its repository is skipped safely without turning Machines red (it is a store/repo
// skill problem, not a machine fault), and a real machine-level I/O fault (an unwritable
// harness config) shows in red on laptop's card. Machines shows only faults to fix on that
// machine (decision 0089): neither the skipped hook, the notes, nor the skipped skill turns
// a card red.
//
// Seed: both machines run Claude Code, Codex and Gemini CLI. Only workstation has
// ~/.claude/hooks/guard.py.

import fs from "node:fs";
import path from "node:path";
import { execFileSync } from "node:child_process";
import { test, expect, shot, allowConsole } from "../../lib/owner.mjs";
import { machine, sandboxEnv } from "../../lib/world.mjs";
import { atHead, lastCommit } from "../../lib/catalog.mjs";
import { copy, installHarnesses, mixtaped, pairMachine, put, sendNow, updateCount } from "../../lib/distribute.mjs";
import { press, remoteHead } from "../../lib/library.mjs";
import { clientRow, noSideScroll, taps } from "../../lib/day.mjs";

test.use({ worldOptions: { tag: "hooks-day" } });
test.describe.configure({ mode: "serial" });
test.setTimeout(120000);

const REFUSED = /status of 409 \(Conflict\)/;
const GUARD_LINE = "python3 ~/.claude/hooks/guard.py";
const SKIPPED = "hook guard skipped here: ~/.claude/hooks/guard.py is not on this machine";
/** Claude Code's folder name for a repo's memory: every non-alphanumeric becomes '-'. */
const memoryKey = (dir) => dir.replace(/[^A-Za-z0-9]/g, "-");

let workstation;
let laptop;

/** Runs mixtaped on `m`; returns its output. */
async function run(m) {
  const r = await mixtaped(m, ["run"]);
  test.info().attach(`mixtaped run on ${m.name}`, { body: r.out });
  expect(r.code, r.out).toBe(0);
  return r.out;
}

/** Every hook command Mixtape manages in a machine's Claude Code settings, by hook name. */
function claudeHooks(m) {
  const settings = JSON.parse(m.read(".claude/settings.json"));
  const out = {};
  for (const [event, groups] of Object.entries(settings.hooks ?? {}))
    for (const g of groups)
      for (const h of g.hooks) {
        const name = /# mixtape:(\S+)$/.exec(h.command)?.[1];
        if (name) out[name] = { event, matcher: g.matcher, command: h.command, timeout: h.timeout };
      }
  return out;
}

/** The first update both machines take, and update `k` of this day counted from it. */
let first = 1;
const u = (k) => first + k - 1;

test("both machines pair and take the newest update", async ({ owner, world }) => {
  workstation = machine(world, "workstation");
  laptop = machine(world, "laptop");
  for (const m of [workstation, laptop]) installHarnesses(m, ["claude", "codex", "gemini"]);
  put(workstation, ".claude/hooks/guard.py", "import sys\nsys.exit(0)\n");
  await pairMachine(owner, world, workstation);
  await pairMachine(owner, world, laptop);
  await sendNow(owner);
  first = await updateCount(owner);
  for (const m of [workstation, laptop]) {
    expect(await run(m)).toContain(`Update ${u(1)} is applied.`);
    expect(Object.keys(claudeHooks(m))).toEqual(["no-rm"]);
  }
});

test("New hook refuses a key in place, then creates a clean hook that every agent gets", async ({ owner, world, auth }) => {
  const before = lastCommit(world, world.knowledge).sha;
  await owner.goto("/hooks");
  await owner.getByRole("link", { name: "New hook" }).click();
  await expect(owner).toHaveURL(/\/hooks\/new$/);
  await owner.getByLabel("Name", { exact: true }).fill("fmt-check");
  await owner.getByLabel("Description").fill("Check formatting before a commit");
  await owner.getByText("Before a tool", { exact: true }).click();
  await owner.getByLabel("Tools").fill("Bash");
  await owner.getByLabel("Timeout in seconds").fill("20");
  await owner.getByLabel("Text").fill("#!/bin/sh\nexport OPENAI_API_KEY=sk-proj-0123456789abcdefABCDEF0123456789abcdefABCD\ncargo fmt --check\n");

  allowConsole(owner, REFUSED);
  await owner.getByRole("button", { name: "Create" }).click();
  const error = owner.locator("form.hook-form > [data-error]");
  await expect(error).toBeVisible();
  await expect(error).toContainText("looks like a key");
  await expect(owner.getByLabel("Name", { exact: true }), "the form keeps what was typed").toHaveValue("fmt-check");
  await noSideScroll(owner);
  await shot(owner, "new hook: a key is refused");
  expect(lastCommit(world, world.knowledge).sha, "nothing committed").toBe(before);
  expect(fs.existsSync(path.join(world.knowledge, "hooks/fmt-check")), "nothing written").toBe(false);

  await owner.getByLabel("Text").fill("#!/bin/sh\ncargo fmt --check >/dev/null 2>&1 || exit 2\nexit 0\n");
  const tapped = await taps(auth);
  await press(owner, owner.getByRole("button", { name: "Create" }), /\/hooks\?.*sent=1/);
  expect(await taps(auth), "background sync sends a new hook with no tap").toBe(tapped);
  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Create hook fmt-check in Mixtape");
  await expect.poll(() => remoteHead(world, "Knowledge"), { timeout: 15_000 }).toBe(commit.sha);
  await expect.poll(() => updateCount(owner), { timeout: 15_000 }).toBe(u(2));
  await shot(owner, "fmt-check created and sent");

  expect(await run(workstation)).toContain(`Update ${u(2)} is applied.`);
  const script = copy(workstation, "knowledge/hooks/fmt-check/run.sh");
  expect(claudeHooks(workstation)["fmt-check"]).toEqual({
    event: "PreToolUse",
    matcher: "Bash",
    command: `${script} # mixtape:fmt-check`,
    timeout: 20,
  });
  expect(workstation.read(".codex/hooks.json")).toContain(`${script} # mixtape:fmt-check`);
  expect(workstation.read(".gemini/settings.json")).toContain(`${script} # mixtape:fmt-check`);
  expect(fs.statSync(script).mode & 0o111, "the script runs").not.toBe(0);
});

test("Edit hook changes its script and tools; the next update rewrites every agent's entry", async ({ owner, world }) => {
  await owner.goto("/hooks");
  const row = owner.locator("section.section", { has: owner.locator("h2", { hasText: "In Mixtape" }) }).locator("details.row", { hasText: "fmt-check" });
  await row.locator(":scope > summary").click();
  await row.getByRole("link", { name: "Edit hook" }).click();
  await expect(owner).toHaveURL(/\/hooks\/global\/fmt-check\/edit$/);
  await expect(owner.locator("header.masthead h1")).toHaveText("Edit fmt-check");
  await owner.getByLabel("Tools").fill("Bash|Edit");
  await owner.getByLabel("Script text").fill("#!/bin/sh\n# Also after edits.\ncargo fmt --check >/dev/null 2>&1 || exit 2\nexit 0\n");
  await noSideScroll(owner);
  await shot(owner, "edit fmt-check");
  await press(owner, owner.getByRole("button", { name: "Save" }), /\/hooks\?.*sent=1/);
  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Edit hook fmt-check in Mixtape");
  expect(commit.files.sort()).toEqual(["hooks/fmt-check/hook.toml", "hooks/fmt-check/run.sh"]);
  expect(atHead(world, world.knowledge, "hooks/fmt-check/hook.toml")).toContain('matcher = "Bash|Edit"');
  await expect.poll(() => remoteHead(world, "Knowledge"), { timeout: 15_000 }).toBe(commit.sha);
  await expect.poll(() => updateCount(owner), { timeout: 15_000 }).toBe(u(3));

  for (const m of [workstation, laptop]) {
    expect(await run(m)).toContain(`Update ${u(3)} is applied.`);
    expect(claudeHooks(m)["fmt-check"].matcher).toBe("Bash|Edit");
    expect(fs.readFileSync(copy(m, "knowledge/hooks/fmt-check/run.sh"), "utf8")).toContain("Also after edits.");
  }
});

test("a hook wrapping workstation's own script: installed there, skipped on laptop, removed when the script goes", async ({ owner, world }) => {
  await owner.goto("/hooks/new");
  await owner.getByLabel("Name", { exact: true }).fill("guard");
  await owner.getByLabel("Description").fill("Run the workstation's guard");
  await owner.getByText("Before a tool", { exact: true }).click();
  await owner.getByLabel("Tools").fill("Bash");
  await owner.getByLabel("Text").fill(`#!/bin/sh\n# Wraps the guard that lives on workstation.\n${GUARD_LINE}\n`);
  await press(owner, owner.getByRole("button", { name: "Create" }), /\/hooks\?.*sent=1/);
  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Create hook guard in Mixtape");
  await expect.poll(() => remoteHead(world, "Knowledge"), { timeout: 15_000 }).toBe(commit.sha);
  await expect.poll(() => updateCount(owner), { timeout: 15_000 }).toBe(u(4));

  let out = await run(workstation);
  expect(out).toContain(`Update ${u(4)} is applied.`);
  expect(out).not.toContain("hook guard skipped");
  expect(Object.keys(claudeHooks(workstation)).sort()).toEqual(["fmt-check", "guard", "no-rm"]);

  out = await run(laptop);
  expect(out).toContain(`Update ${u(4)} is applied.`);
  expect(out).toContain(SKIPPED);
  expect(Object.keys(claudeHooks(laptop)).sort(), "the rest still go in").toEqual(["fmt-check", "no-rm"]);
  expect(laptop.read(".codex/hooks.json")).not.toContain("mixtape:guard");
  expect(laptop.read(".gemini/settings.json")).not.toContain("mixtape:guard");

  // A hook skipped where its script isn't is the owner's choice working, not a fault.
  await owner.goto("/machines");
  await expect(clientRow(owner, "laptop").locator(".row-desc.ok")).toHaveText(new RegExp(`^Update ${u(4)}, up to date`));
  for (const name of ["laptop", "workstation"]) {
    await expect(clientRow(owner, name)).not.toContainText("skipped here");
    await expect(clientRow(owner, name).locator(".row-desc.warn"), `${name}'s card isn't red`).toHaveCount(0);
    await expect(clientRow(owner, name).locator(".fault"), `${name} has no faults`).toHaveCount(0);
  }
  await noSideScroll(owner);
  await shot(owner, "machines: guard skipped on laptop, nothing red");

  // The script goes from workstation: the next run takes guard out of every agent there.
  fs.rmSync(path.join(workstation.home, ".claude/hooks/guard.py"));
  out = await run(workstation);
  expect(out).toContain(SKIPPED);
  expect(Object.keys(claudeHooks(workstation)).sort()).toEqual(["fmt-check", "no-rm"]);
  expect(workstation.read(".codex/hooks.json")).not.toContain("mixtape:guard");
  expect(workstation.read(".gemini/settings.json")).not.toContain("mixtape:guard");
  await owner.goto("/machines");
  await expect(clientRow(owner, "workstation")).not.toContainText("skipped here");
  await expect(clientRow(owner, "workstation").locator(".row-desc.warn")).toHaveCount(0);
  await expect(clientRow(owner, "workstation").locator(".fault")).toHaveCount(0);
  await shot(owner, "machines: guard skipped on workstation too, nothing red");
});

test("laptop's memory notes wait on Home, skipped skills stay off Machines, and a write fault shows in red there", async ({ owner, world }) => {
  const git = (cwd, ...args) => execFileSync("git", args, { cwd, env: sandboxEnv(laptop.home), stdio: "pipe" });
  // The owner's own checkouts on laptop: Knowledge (where memory links go) and shop.
  git(laptop.home, "clone", "-q", path.join(world.remotes, "Knowledge.git"), "Knowledge");
  fs.mkdirSync(path.join(laptop.home, "Projects"), { recursive: true });
  git(path.join(laptop.home, "Projects"), "clone", "-q", path.join(world.remotes, "shop.git"), "shop");
  fs.appendFileSync(path.join(laptop.home, ".config/mixtape/client.toml"), 'memory_store = "~/Knowledge"\n');
  const shop = path.join(laptop.home, "Projects/shop");
  // Two notes Claude Code wrote for shop on laptop, not in Mixtape yet.
  const mem = `.claude/projects/${memoryKey(shop)}/memory`;
  put(laptop, `${mem}/flaky-tests.md`, "---\nname: flaky-tests\ndescription: Retry the payment tests once\n---\nThey time out on CI.\n");
  put(laptop, `${mem}/staging.md`, "---\nname: staging\ndescription: Staging resets nightly\n---\nDon't keep data there.\n");
  let out = await run(laptop);
  expect(out).toContain("2 notes in ~/.claude/projects/");
  expect(fs.lstatSync(path.join(laptop.home, mem)).isDirectory(), "the notes' folder stays").toBe(true);
  expect(laptop.exists(`${mem}/staging.md`)).toBe(true);

  // Notes to bring in aren't a fault: laptop's card stays calm.
  await owner.goto("/machines");
  const row = clientRow(owner, "laptop");
  await expect(row.locator(".row-desc.ok")).toHaveText(new RegExp(`^Update ${u(4)}, up to date`));
  await expect(row).not.toContainText("in Mixtape yet");
  await expect(row.locator(".row-desc.warn"), "laptop's card isn't red").toHaveCount(0);
  await expect(row.locator(".fault"), "laptop has no faults").toHaveCount(0);
  await expect(row.getByRole("link")).toHaveCount(0);
  await noSideScroll(owner);
  await shot(owner, "machines: laptop's notes aren't a fault");

  // laptop's mixtaped sent them to the hub (decision "Hub proposals storage and
  // cross-machine memory return"), so they wait on Home's To review as one line for the machine, leading to
  // Memory where they can be brought in; the "aren't in Mixtape yet" line isn't repeated.
  expect(out).toContain("Sent the proposal note staging to the hub.");
  await owner.goto("/");
  const notes = owner.locator("a.row", { hasText: "2 notes from laptop wait to come in" });
  await expect(notes).toHaveAttribute("href", "/memory#from-machines");
  await expect(notes.locator(".link-cap")).toHaveText("Review");
  await expect(owner.getByText("aren't in Mixtape yet")).toHaveCount(0);
  await noSideScroll(owner);
  await shot(owner, "home: laptop's notes to bring in");
  await notes.click();
  await expect(owner).toHaveURL(/\/memory#from-machines$/);
  await expect(owner.locator("header.masthead h1")).toHaveText("Memory");
  await expect(owner.locator("section#from-machines details.proposal")).toHaveCount(2);
  await shot(owner, "memory, from Home's To review");

  // A project skill whose SKILL.md links out of the shop repository is skipped safely on
  // laptop, and does NOT turn Machines red (decision 0089: skill problems belong on Skills
  // or Home, not as red machine faults on Machines).
  put(laptop, "notes/scratch.md", "---\nname: scratch\ndescription: A scratchpad\n---\nScratch.\n");
  fs.mkdirSync(path.join(shop, ".agents/skills/scratch"), { recursive: true });
  fs.symlinkSync(path.join(laptop.home, "notes/scratch.md"), path.join(shop, ".agents/skills/scratch/SKILL.md"));
  out = await run(laptop);
  expect(out).toContain("skill scratch skipped: SKILL.md (external symlink)");

  await owner.goto("/machines");
  await expect(row.locator(".row-desc.ok")).toHaveText(new RegExp(`^Update ${u(4)}, up to date`));
  await expect(row.locator(".row-desc.warn"), "skipped skill does not turn laptop red").toHaveCount(0);
  await expect(row.locator(".fault"), "skipped skill is not a machine fault").toHaveCount(0);
  await expect(row).not.toContainText("skill scratch skipped");
  await expect(row).not.toContainText("in Mixtape yet");
  await noSideScroll(owner);
  await shot(owner, "machines: skipped skill stays off laptop's card");

  // A genuine machine-level I/O fault (unwritable harness config directory) DOES show in
  // red on laptop's card, in a short headline that opens to mixtaped's full sentence.
  const geminiDir = path.join(laptop.home, ".gemini");
  fs.rmSync(path.join(geminiDir, "settings.json"));
  fs.chmodSync(geminiDir, 0o500);
  try {
    const failed = await mixtaped(laptop, ["run"]);
    test.info().attach("mixtaped run on laptop (write fault)", { body: failed.out });
    expect(failed.code, failed.out).not.toBe(0);
    expect(failed.out).toContain("~/.gemini/settings.json");

    await owner.goto("/machines");
    const fault = row.locator(".fault");
    await expect(fault).toHaveCount(1);
    await expect(fault).toContainText("~/.gemini/settings.json");
    await expect(row).not.toContainText("skill scratch skipped");
    await expect(row).not.toContainText("in Mixtape yet");
    await noSideScroll(owner);
    await shot(owner, "machines: laptop's write fault shows in red");
  } finally {
    fs.chmodSync(geminiDir, 0o755);
  }
});
