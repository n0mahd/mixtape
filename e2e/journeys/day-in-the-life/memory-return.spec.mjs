// Claude Code's notes written on laptop come back to the hub (decision "Hub proposals storage
// and cross-machine memory return"). laptop's mixtaped sends each note Mixtape lacks as a
// proposal, once; a note holding a key stays on laptop. The owner sees them on Home's To
// review and on Memory's From your machines, with a preview, brings one in (it commits to
// Knowledge and goes out with a passkey tap), declines another, and the next update
// carries the note to workstation. Nothing is sent twice, and a key sent by hand is
// refused by the hub.
//
// Seed: both machines run Claude Code; laptop has a checkout of shop at ~/Projects/shop.

import fs from "node:fs";
import path from "node:path";
import { execFileSync } from "node:child_process";
import { test, expect, shot } from "../../lib/owner.mjs";
import { machine, sandboxEnv } from "../../lib/world.mjs";
import { lastCommit } from "../../lib/catalog.mjs";
import { copy, installHarnesses, mixtaped, pairMachine, put, sendNow, updateCount } from "../../lib/distribute.mjs";
import { flash, press, remoteHead } from "../../lib/library.mjs";
import { noSideScroll, taps } from "../../lib/day.mjs";

test.use({ worldOptions: { tag: "memory-return" } });
test.describe.configure({ mode: "serial" });
test.setTimeout(120000);

/** Claude Code's folder name for a repo's memory: every non-alphanumeric becomes '-'. */
const memoryKey = (dir) => dir.replace(/[^A-Za-z0-9]/g, "-");
const STAGING = "---\nname: staging\ndescription: Staging resets nightly\n---\nDon't keep data there; it is **gone** by morning.\n";
const FLAKY = "---\nname: flaky-tests\ndescription: Retry the payment tests once\n---\nThey time out on CI.\n";
const KEYED = "Deploy with\nOPENAI_API_KEY=sk-proj-0123456789abcdefABCDEF0123456789abcdefABCD\n";
const LEDGER = ".local/state/mixtape-client/memory-returned.json";

let workstation;
let laptop;
let mem;

async function run(m) {
  const r = await mixtaped(m, ["run"]);
  test.info().attach(`mixtaped run on ${m.name}`, { body: r.out });
  expect(r.code, r.out).toBe(0);
  return r.out;
}

/** The token laptop's mixtaped holds, read the way it does (client.toml). */
const tokenOf = (m) => /^token\s*=\s*"([0-9a-f]+)"/m.exec(m.read(".config/mixtape/client.toml"))[1];

const fromMachines = (owner) => owner.locator("section#from-machines");
const proposalRow = (owner, file) => fromMachines(owner).locator(`details.proposal[data-proposal="${file}"]`);
/** Opens a row's drawer, whether or not it is open already. */
async function expand(row) {
  if (!(await row.evaluate((d) => d.open))) await row.locator(":scope > summary").click();
  await expect(row).toHaveAttribute("open", "");
}

/** The first update both machines take, and update `k` of this day counted from it. */
let first = 1;
const u = (k) => first + k - 1;

test("laptop's mixtaped sends its notes once; a note with a key stays there", async ({ owner, world }) => {
  workstation = machine(world, "workstation");
  laptop = machine(world, "laptop");
  for (const m of [workstation, laptop]) installHarnesses(m, ["claude"]);
  await pairMachine(owner, world, workstation);
  await pairMachine(owner, world, laptop);
  await sendNow(owner);
  first = await updateCount(owner);
  for (const m of [workstation, laptop]) expect(await run(m)).toContain(`Update ${u(1)} is applied.`);

  // The owner's checkout of shop on laptop, where Claude Code writes its notes.
  fs.mkdirSync(path.join(laptop.home, "Projects"), { recursive: true });
  execFileSync("git", ["clone", "-q", path.join(world.remotes, "shop.git"), "shop"], {
    cwd: path.join(laptop.home, "Projects"),
    env: sandboxEnv(laptop.home),
    stdio: "pipe",
  });
  mem = `.claude/projects/${memoryKey(path.join(laptop.home, "Projects/shop"))}/memory`;
  put(laptop, `${mem}/staging.md`, STAGING);
  put(laptop, `${mem}/flaky-tests.md`, FLAKY);
  put(laptop, `${mem}/deploy-keys.md`, KEYED);

  let out = await run(laptop);
  expect(out).toContain("Sent the proposal note staging to the hub.");
  expect(out).toContain("Sent the proposal note flaky-tests to the hub.");
  expect(out).toContain("Claude Code's note deploy-keys.md on shop looks like it holds a key (line 2)");
  expect(out, "the key is never repeated").not.toContain("sk-proj");
  expect(fs.readdirSync(path.join(laptop.home, ".local/state/mixtape-client/outbox"))).toEqual([]);
  expect(fs.statSync(path.join(laptop.home, LEDGER)).mode & 0o777).toBe(0o600);

  // An idle run: nothing new, so nothing is written or sent, and nothing said again.
  const written = fs.statSync(path.join(laptop.home, LEDGER)).mtimeMs;
  out = await run(laptop);
  expect(out).not.toContain("Sent the proposal");
  expect(out).not.toContain("deploy-keys");
  expect(fs.statSync(path.join(laptop.home, LEDGER)).mtimeMs).toBe(written);
  expect(laptop.exists(`${mem}/staging.md`), "nothing on laptop moves").toBe(true);
});

test("the hub refuses a note holding a key, even sent by hand", async ({ world }) => {
  const body = JSON.stringify({
    key: "0123456789abcdef0123456789abcdef",
    kind: "note",
    name: "deploy-keys",
    files: [{ path: "deploy-keys.md", content: Buffer.from(KEYED).toString("base64") }],
    found: "~/notes/deploy-keys.md",
    project: "shop",
  });
  const r = await fetch(`${world.url}/api/proposals`, {
    method: "POST",
    headers: { authorization: `Bearer ${tokenOf(laptop)}`, "content-type": "application/json" },
    body,
  });
  const text = await r.text();
  expect(r.status, text).toBe(400);
  expect(text).toContain("deploy-keys.md looks like it holds a key (line 2)");
  expect(text).not.toContain("sk-proj");
  const none = await fetch(`${world.url}/api/proposals`, { method: "POST", body });
  expect(none.status, "no machine token, no proposal").toBe(401);
});

test("Home's To review leads to Memory, where each note shows with a preview", async ({ owner }) => {
  await owner.goto("/");
  const row = owner.locator("a.row", { hasText: "2 notes from laptop wait to come in" });
  await expect(row).toHaveAttribute("href", "/memory#from-machines");
  await expect(row.locator(".link-cap")).toHaveText("Review");
  await expect(owner.getByText("aren't in Mixtape yet"), "no second line for the same notes").toHaveCount(0);
  await noSideScroll(owner);
  await shot(owner, "home: notes from laptop");
  await row.click();
  await expect(owner).toHaveURL(/\/memory#from-machines$/);
  await expect(fromMachines(owner).locator(".section-head .count")).toHaveText("2");
  const staging = proposalRow(owner, "staging.md");
  await expect(staging.locator("summary .row-meta")).toHaveText("laptop");
  await expect(staging.locator("summary .row-desc")).toHaveText("Staging resets nightly");
  await expand(staging);
  await expect(staging.locator(".proposal-preview strong")).toHaveText("gone");
  await expect(staging.locator(".facts")).toContainText(`~/${mem}/staging.md`);
  await expect(staging.locator(".facts")).toContainText("memory/projects/shop/staging.md");
  await expect(fromMachines(owner)).not.toContainText("deploy-keys");
  await noSideScroll(owner);
  await shot(owner, "memory: from your machines, staging open");
});

test("Bring in commits the note and syncs it with no tap; Decline drops the other", async ({ owner, world, auth }) => {
  await owner.goto("/memory");
  const staging = proposalRow(owner, "staging.md");
  await expand(staging);
  const tapped = await taps(auth);
  await press(owner, staging.getByRole("button", { name: "Import staging.md from laptop" }), /\/memory\?.*sent=1/);
  expect(await taps(auth), "background sync sends it with no tap").toBe(tapped);
  const commit = lastCommit(world, world.knowledge);
  expect(commit.subject).toBe("Bring Claude Code's note staging.md on shop in from laptop");
  expect(commit.files).toEqual(["memory/projects/shop/staging.md"]);
  expect(fs.readFileSync(path.join(world.knowledge, "memory/projects/shop/staging.md"), "utf8")).toBe(STAGING);
  await expect.poll(() => remoteHead(world, "Knowledge"), { timeout: 15_000 }).toBe(commit.sha);
  await expect(proposalRow(owner, "staging.md")).toHaveCount(0);
  await shot(owner, "memory: staging brought in");

  const flaky = proposalRow(owner, "flaky-tests.md");
  await expand(flaky);
  await Promise.all([
    owner.waitForURL(/\/memory\?done=declined#from-machines$/),
    flaky.getByRole("button", { name: "Decline flaky-tests.md from laptop" }).click(),
  ]);
  await expect(flash(owner)).toContainText("Declined.");
  await expect(fromMachines(owner)).toHaveCount(0);
  expect(lastCommit(world, world.knowledge).sha, "declining commits nothing").toBe(commit.sha);
  const kept = fs.readFileSync(path.join(world.state, "proposals.json"), "utf8");
  expect(kept, "the hub keeps no note text once decided").not.toContain(Buffer.from(FLAKY).toString("base64"));
  expect(kept).not.toContain(Buffer.from(STAGING).toString("base64"));
  await noSideScroll(owner);
  await shot(owner, "memory: flaky-tests declined");

  await owner.goto("/");
  await expect(owner.getByText(/from laptop wait/)).toHaveCount(0);
});

test("the next update carries the note to workstation, and laptop sends nothing again", async () => {
  expect(await run(workstation)).toContain(`Update ${u(2)} is applied.`);
  expect(fs.readFileSync(copy(workstation, "knowledge/memory/projects/shop/staging.md"), "utf8")).toBe(STAGING);
  const out = await run(laptop);
  expect(out).toContain(`Update ${u(2)} is applied.`);
  expect(out, "the declined note isn't offered again").not.toContain("Sent the proposal");

  // Edited on laptop, it is a new proposal.
  put(laptop, `${mem}/flaky-tests.md`, FLAKY.replace("once", "twice"));
  expect(await run(laptop)).toContain("Sent the proposal note flaky-tests to the hub.");
});
