// Bringing things into Mixtape (documents/skills.md, "Bringing things in"): the Outside Mixtape
// parts of Skills, Memory and Hooks, Compare, Leave it outside, and Tidy up. Requests
// carry an item's key, never a path; each action is one change with one commit per repo.
// On the hub only the store changes: the originals stay until mixtaped on each machine
// replaces exact copies with Mixtape's links (not driven here; see the Gaps).
//
// Seed, all on the hub's own machine: Claude Code with a real skill folder (pr-review), a
// link to a folder elsewhere in the home (shell-style), a hand-made hook and per-repo
// memory for shop; Codex with a different copy of Mixtape's pdf-tools; Pi with lint-notes;
// ~/.agents with scratchpad.

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { git } from "../../lib/world.mjs";
import { SNAPSHOT_TTL_MS, atHead, lastCommit } from "../../lib/catalog.mjs";
import {
  agentsOnHub,
  clean,
  commitSeed,
  commitsSince,
  placements,
  press,
  remoteHead,
  skillMd,
  tomlTable,
  write,
} from "../../lib/library.mjs";

const PR_REVIEW = skillMd("pr-review", "Review a pull request for correctness", "Read the diff twice.");
const SHELL_STYLE = skillMd("shell-style", "Write portable POSIX shell", "Quote every expansion.");
const LINT_NOTES = skillMd("lint-notes", "Explain lint warnings", "One warning at a time.");
const PDF_THEIRS = skillMd("pdf-tools", "Read and merge PDF files", "Use qpdf; never upload a PDF anywhere.");
const COUPON = "---\nname: coupon-bug\ndescription: Coupons expire at midnight UTC\nmetadata:\n  type: project\n---\nCoupon expiry uses UTC midnight.\n";
const CARDS = "---\nname: test-cards\ndescription: Use the provider's test cards\nmetadata:\n  type: reference\n---\nNever real card numbers.\n";
const HOOK_CMD = "cargo fmt --all --quiet";
const STOP_CMD = "git status --short";
const STOP_CMD_2 = "cargo check --quiet";

/** Claude Code's folder name for a repo's memory: every non-alphanumeric becomes '-'. */
const memoryKey = (dir) => dir.replace(/[^A-Za-z0-9]/g, "-");

test.use({
  worldOptions: {
    tag: "import",
    seedWith: (world) => {
      const h = (rel) => path.join(world.home, rel);
      agentsOnHub(world, ".claude", ".codex", ".pi/agent");
      write(h(".claude/skills/pr-review/SKILL.md"), PR_REVIEW);
      write(h("dotfiles/agent-skills/shell-style/SKILL.md"), SHELL_STYLE);
      fs.symlinkSync(h("dotfiles/agent-skills/shell-style"), h(".claude/skills/shell-style"));
      write(h(".codex/skills/pdf-tools/SKILL.md"), PDF_THEIRS);
      write(h(".pi/agent/skills/lint-notes/SKILL.md"), LINT_NOTES);
      write(h(".agents/skills/scratchpad/SKILL.md"), skillMd("scratchpad", "Keep a running scratchpad"));
      write(
        h(".claude/settings.json"),
        JSON.stringify(
          {
            hooks: {
              Stop: [{ hooks: [{ type: "command", command: STOP_CMD }] }, { hooks: [{ type: "command", command: STOP_CMD_2 }] }],
            },
          },
          null,
          2,
        ) + "\n",
      );
      const mem = h(`.claude/projects/${memoryKey(path.join(world.projectsDir, "shop"))}/memory`);
      write(path.join(mem, "coupon-bug.md"), COUPON);
      write(path.join(mem, "test-cards.md"), CARDS);
      write(path.join(mem, "MEMORY.md"), "- [coupon-bug.md](coupon-bug.md)\n- [test-cards.md](test-cards.md)\n");
      world.claudeMemory = mem;
    },
  },
});
test.describe.configure({ mode: "serial" });

const outsideRow = (page, name) =>
  page.locator("section#outside details.row", { has: page.locator(".row-name", { hasText: new RegExp(`^${name}$`) }) });
const read = (file) => fs.readFileSync(file, "utf8");
const shop = (world) => path.join(world.projectsDir, "shop");
/** Signed updates the hub has stored for machines. */
const signed = (world) => fs.readdirSync(path.join(world.state, "releases")).length;

test("Outside Mixtape lists what agents have that Mixtape doesn't; Import copies one into Global", async ({ owner, world }) => {
  await owner.goto("/skills");
  const names = await owner.locator("section#outside .row-name").allInnerTexts();
  for (const n of ["pr-review", "shell-style", "pdf-tools", "lint-notes", "scratchpad"]) expect(names, n).toContain(n);
  await shot(owner, "outside Mixtape");

  const row = outsideRow(owner, "pr-review");
  await row.locator("summary").click();
  await expect(row.locator(".drawer-desc")).toContainText("~/.claude/skills");
  await shot(owner, "pr-review row open");
  await press(owner, row.getByRole("button", { name: "Import" }), /\/skills/);
  await shot(owner, "pr-review brought in");

  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Bring pr-review into Mixtape from ~/.claude/skills/pr-review");
  expect(commit.files).toEqual(["skills/pr-review/SKILL.md"]);
  expect(atHead(world, world.knowledge, "skills/pr-review/SKILL.md")).toBe(PR_REVIEW.trimEnd());
  expect(remoteHead(world, "Knowledge"), "sent").toBe(commit.sha);
  // The original stays on this machine until mixtaped swaps it for Mixtape's link.
  expect(read(path.join(world.home, ".claude/skills/pr-review/SKILL.md"))).toBe(PR_REVIEW);
  await expect(outsideRow(owner, "pr-review")).toHaveCount(0);
  await expect(owner.locator("section#global .row-name", { hasText: /^pr-review$/ })).toHaveCount(1);
});

test("Compare shows both copies; Keep Mixtape's changes nothing, Take this machine's replaces it", async ({ owner, world }) => {
  const mixtapeCopy = read(path.join(world.knowledge, "skills/pdf-tools/SKILL.md"));
  const before = lastCommit(world, world.knowledge).sha;
  await owner.goto("/skills");
  const row = outsideRow(owner, "pdf-tools");
  await row.locator("summary").click();
  await row.getByRole("link", { name: "Compare" }).click();
  await expect(owner).toHaveURL(/\/import\/compare\?key=/);
  await expect(owner.locator(".compare")).toContainText("Use qpdf; never upload a PDF anywhere.");
  await expect(owner.locator(".compare")).toContainText("Use pdf-tools when asked.");
  await shot(owner, "compare pdf-tools");

  await owner.getByRole("link", { name: "Keep Mixtape's" }).click();
  expect(lastCommit(world, world.knowledge).sha, "keeping Mixtape's commits nothing").toBe(before);

  await owner.goto("/skills");
  await outsideRow(owner, "pdf-tools").locator("summary").click();
  await outsideRow(owner, "pdf-tools").getByRole("link", { name: "Compare" }).click();
  await press(owner, owner.getByRole("button", { name: "Take this machine's" }), /./);
  await shot(owner, "took this machine's pdf-tools");
  const commit = lastCommit(world, world.knowledge);
  expect(commit.sha).not.toBe(before);
  expect(commit.files).toEqual(["skills/pdf-tools/SKILL.md"]);
  expect(atHead(world, world.knowledge, "skills/pdf-tools/SKILL.md")).toBe(PDF_THEIRS.trimEnd());
  expect(atHead(world, world.knowledge, "skills/pdf-tools/SKILL.md")).not.toBe(mixtapeCopy.trimEnd());
  expect(remoteHead(world, "Knowledge")).toBe(commit.sha);
});

test("Leave it outside records the item in [keep] and stops offering it", async ({ owner, world }) => {
  await owner.goto("/skills");
  const row = outsideRow(owner, "scratchpad");
  await row.locator("summary").click();
  await press(owner, row.getByRole("button", { name: "Leave it outside" }), /\/skills/);
  await shot(owner, "scratchpad left outside");
  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toMatch(/^Leave .*scratchpad.* outside Mixtape$/);
  expect(commit.files).toEqual(["mixtape/placements.toml"]);
  expect(tomlTable(placements(world), "keep")).toContain('"skill:~/.agents/skills/scratchpad"');
  await expect(outsideRow(owner, "scratchpad")).toHaveCount(0);
  // Its folder is still where it was.
  expect(fs.existsSync(path.join(world.home, ".agents/skills/scratchpad/SKILL.md"))).toBe(true);
});

test("Import all copies every skill left, a linked folder as real files", async ({ owner, world }) => {
  const before = lastCommit(world, world.knowledge).sha;
  await owner.goto("/skills");
  await press(owner, owner.locator("section#outside").getByRole("button", { name: "Import all" }), /\/skills/);
  await shot(owner, "everything brought in");
  expect(commitsSince(world, world.knowledge, before).length, "one commit").toBe(1);
  expect(atHead(world, world.knowledge, "skills/shell-style/SKILL.md")).toBe(SHELL_STYLE.trimEnd());
  expect(atHead(world, world.knowledge, "skills/lint-notes/SKILL.md")).toBe(LINT_NOTES.trimEnd());
  expect(fs.lstatSync(path.join(world.knowledge, "skills/shell-style")).isSymbolicLink(), "copied, not linked").toBe(false);
  expect(git(world, world.knowledge, "ls-files", "-s", "skills/shell-style/SKILL.md")).toMatch(/^100644 /);
  await expect(owner.locator("section#outside .row-name")).toHaveCount(0);
});

test("a note, then all notes, come into memory/projects byte for byte", async ({ owner, world }) => {
  const store = path.join(world.knowledge, "memory/projects/shop");
  await owner.goto("/memory");
  const outside = owner.locator("section#outside");
  await expect(outside).toContainText("coupon-bug.md");
  await shot(owner, "memory outside Mixtape");
  await press(owner, outside.getByRole("button", { name: "Import coupon-bug.md" }), /\/memory/);
  await shot(owner, "coupon-bug brought in");
  let commit = lastCommit(world, world.knowledge);
  expect(commit.files.sort()).toEqual(["memory/projects/shop/coupon-bug.md", "memory/projects/shop/index.md"]);
  expect(read(path.join(store, "coupon-bug.md")), "byte for byte").toBe(COUPON);
  expect(read(path.join(store, "index.md"))).toContain("[coupon-bug.md](coupon-bug.md) · from verify-hub");

  await press(owner, owner.locator("section#outside").getByRole("button", { name: "Import all" }), /\/memory/);
  await shot(owner, "all notes brought in");
  commit = lastCommit(world, world.knowledge);
  expect(read(path.join(store, "test-cards.md"))).toBe(CARDS);
  expect(read(path.join(store, "MEMORY.md"))).toBe(read(path.join(world.claudeMemory, "MEMORY.md")));
  expect(remoteHead(world, "Knowledge")).toBe(commit.sha);
  await expect(owner.locator("section#outside").getByRole("button", { name: /^Import (?!all)/ })).toHaveCount(0);
});

test("Import all on Hooks brings every hand-made hook, and background sync sends them", async ({ owner, world }) => {
  const before = lastCommit(world, world.knowledge).sha;
  const updates = signed(world);
  await owner.goto("/hooks");
  const outside = owner.locator("section#outside");
  await expect(outside).toContainText(STOP_CMD);
  await expect(outside).toContainText(STOP_CMD_2);
  await shot(owner, "hooks outside Mixtape");
  // Hooks and their scripts sync like any save (decision 0108): no check page, no tap.
  await press(owner, outside.getByRole("button", { name: "Import all" }), /\/hooks\?.*sent=1/);
  expect(commitsSince(world, world.knowledge, before).length, "one commit").toBe(1);
  const scripts = lastCommit(world, world.knowledge).files.filter((f) => f.endsWith("/run.sh"));
  expect(scripts).toHaveLength(2);
  const texts = scripts.map((f) => atHead(world, world.knowledge, f)).join("\n");
  expect(texts).toContain(STOP_CMD);
  expect(texts).toContain(STOP_CMD_2);
  for (const f of scripts) expect(git(world, world.knowledge, "ls-files", "-s", f), f).toMatch(/^100755 /);
  await expect.poll(() => signed(world), "one update, signed by background sync").toBe(updates + 1);
  await shot(owner, "both hooks synced");
});

test("bringing one hook in commits it as hook.toml and run.sh and syncs it", async ({ owner, world }) => {
  // The owner adds a hook to Claude Code by hand.
  const settings = path.join(world.home, ".claude/settings.json");
  const json = JSON.parse(read(settings));
  json.hooks.PostToolUse = [{ matcher: "Edit|Write", hooks: [{ type: "command", command: HOOK_CMD, timeout: 30 }] }];
  write(settings, JSON.stringify(json, null, 2) + "\n");
  await owner.waitForTimeout(SNAPSHOT_TTL_MS);
  const updates = signed(world);

  await owner.goto("/hooks");
  const row = owner.locator("section#outside details.row", { hasText: HOOK_CMD });
  await row.locator("summary").click();
  await expect(row.locator("pre.ink-block")).toHaveText(HOOK_CMD);
  await row.getByLabel("Name").fill("fmt");
  await shot(owner, "hook outside Mixtape");
  await press(owner, row.getByRole("button", { name: "Import" }), /\/hooks\?done=hook&.*sent=1/);

  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Bring the hook fmt into Mixtape from ~/.claude/settings.json");
  expect(commit.files.sort()).toEqual(["hooks/fmt/hook.toml", "hooks/fmt/run.sh"]);
  const toml = atHead(world, world.knowledge, "hooks/fmt/hook.toml");
  expect(toml).toMatch(/^event = "post-tool-use"$/m);
  expect(toml).toMatch(/^matcher = "Edit\|Write"$/m);
  expect(toml).toMatch(/^timeout = 30$/m);
  expect(toml).toMatch(/^harnesses = \["claude-code"\]$/m);
  expect(atHead(world, world.knowledge, "hooks/fmt/run.sh")).toBe(`#!/bin/sh\n# Brought into Mixtape from ~/.claude/settings.json (PostToolUse).\n${HOOK_CMD}`);
  expect(git(world, world.knowledge, "ls-files", "-s", "hooks/fmt/run.sh")).toMatch(/^100755 /);
  // Background sync pushes and signs it with no tap (decision 0108).
  await expect.poll(() => remoteHead(world, "Knowledge"), "pushed by background sync").toBe(commit.sha);
  await expect.poll(() => signed(world), "one update, signed by background sync").toBe(updates + 1);
  await shot(owner, "hook synced");
});

test("a hook already brought into Mixtape isn't offered again", async ({ owner, world }) => {
  await owner.goto("/hooks");
  const outside = owner.locator("section#outside");
  await shot(owner, "hooks after bringing every one in");
  // Every hand-made hook is now in Mixtape, so none is offered to bring in.
  await expect(outside.getByRole("button", { name: "Import" })).toHaveCount(0, { timeout: 2000 });
  await expect(outside.getByRole("button", { name: "Import all" })).toHaveCount(0, { timeout: 2000 });
});

test("Tidy up plans each change, compares copies, and runs as one commit per repo", async ({ owner, world }) => {
  // Since the page last loaded: a project copy of a Global skill with one line more, a
  // real folder in the project's .claude/skills, and a new skill outside Mixtape.
  write(path.join(shop(world), ".agents/skills/review/SKILL.md"), skillMd("review", "Review code for correctness", "Use review when asked.\n\nShop: check prices are in cents."));
  write(path.join(shop(world), ".claude/skills/test-data/SKILL.md"), skillMd("test-data", "Make realistic test orders"));
  commitSeed(world, shop(world), "Add review and test-data", false);
  write(path.join(world.home, ".claude/skills/late-skill/SKILL.md"), skillMd("late-skill", "Arrived after the rest"));
  await owner.waitForTimeout(SNAPSHOT_TTL_MS);

  await owner.goto("/skills");
  await owner.locator(".tidy-offer").getByRole("link", { name: "Tidy up" }).click();
  await expect(owner).toHaveURL(/\/skills\/tidy$/);
  const outside = owner.locator("fieldset.choice-row", { hasText: "late-skill" });
  await expect(outside.getByLabel("Import")).toBeChecked();
  const dup = owner.locator("fieldset.choice-row", { hasText: "review" });
  const share = owner.getByRole("checkbox", { name: /Move test-data to \.agents\/skills/ });
  await expect(dup.getByLabel("Keep both")).toBeChecked();
  await expect(share).toBeChecked();
  await shot(owner, "tidy up plan");

  // Compare copies: Global's and the project's, side by side.
  await dup.getByRole("link", { name: "Compare" }).click();
  await expect(owner).toHaveURL(/\/import\/compare-copies\?/);
  await expect(owner.locator(".compare")).toContainText("Shop: check prices are in cents.");
  await shot(owner, "compare copies of review");
  await owner.getByRole("link", { name: "Back to Tidy up" }).click();
  await expect(owner).toHaveURL(/\/skills\/tidy$/);

  const kBefore = lastCommit(world, world.knowledge).sha;
  const sBefore = lastCommit(world, shop(world)).sha;
  await owner.locator("fieldset.choice-row", { hasText: "review" }).getByLabel("Keep in Global").check();
  await press(owner, owner.getByRole("button", { name: "Tidy up", exact: true }), /./);
  await shot(owner, "tidied");

  expect(commitsSince(world, world.knowledge, kBefore)).toEqual([expect.stringMatching(/^Tidy up: /)]);
  expect(commitsSince(world, shop(world), sBefore)).toEqual([expect.stringMatching(/^Tidy up shop: /)]);
  expect(atHead(world, world.knowledge, "skills/late-skill/SKILL.md")).toContain("name: late-skill");
  expect(fs.existsSync(path.join(shop(world), ".agents/skills/review")), "the project's copy dropped").toBe(false);
  expect(fs.existsSync(path.join(shop(world), ".agents/skills/test-data/SKILL.md")), "moved to .agents/skills").toBe(true);
  expect(fs.existsSync(path.join(shop(world), ".claude/skills/test-data")), "out of .claude/skills").toBe(false);
  expect(clean(world, shop(world))).toBe(true);
  expect(Number(git(world, world.knowledge, "log", "-1", "--format=%ct")), "Knowledge commits first").toBeLessThanOrEqual(
    Number(git(world, shop(world), "log", "-1", "--format=%ct")),
  );
  await owner.goto("/skills/tidy");
  await expect(owner.locator("p.empty")).toContainText("Nothing to tidy");
});

