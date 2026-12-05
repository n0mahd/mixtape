// Local Mixtape, read-only: a paired laptop opens `mixtaped ui` and sees its agents, what
// is outside Mixtape here, the last update and what it changed, and the dry run of the
// next. Then other programs and pages try to reach it without its secret.

import fs from "node:fs";
import { test, expect, shot } from "../../lib/owner.mjs";
import { machine } from "../../lib/world.mjs";
import { mixtaped, commitFiles, installHarnesses, pairMachine, put, sendNow, updateCount } from "../../lib/distribute.mjs";
import { raw, reviewShot, startLocal } from "../../lib/local.mjs";

test.use({ worldOptions: { tag: "local" } });

test("laptop: This machine shows the agents, what's outside Mixtape, the last update and the next", async ({ owner, world }) => {
  const m = machine(world, "laptop");
  installHarnesses(m, ["claude", "codex"]);
  put(m, ".claude/skills/scratchpad/SKILL.md", "---\nname: scratchpad\ndescription: made on this laptop\n---\nNotes.\n");
  await sendNow(owner);
  const n = await updateCount(owner);
  await pairMachine(owner, world, m);
  const first = await mixtaped(m, ["run"]);
  expect(first.code, first.out).toBe(0);
  expect(m.exists(".local/state/mixtape-client/last-update.json"), "a run that changed something is recorded").toBe(true);
  const recorded = fs.statSync(`${m.home}/.local/state/mixtape-client/last-update.json`).mtimeMs;
  const idle = await mixtaped(m, ["run"]);
  expect(idle.code, idle.out).toBe(0);
  expect(fs.statSync(`${m.home}/.local/state/mixtape-client/last-update.json`).mtimeMs, "an idle run writes nothing").toBe(recorded);

  const local = await startLocal(m);
  try {
    const page = await owner.context().newPage();
    const errors = [];
    page.on("console", (msg) => msg.type() === "error" && errors.push(msg.text()));
    await page.goto(local.address);
    await expect(page.getByRole("heading", { name: "This machine", level: 1 })).toBeVisible();
    await expect(page.locator(".running")).toContainText("Local Mixtape · laptop");

    const agents = page.locator("#agents");
    await expect(agents.locator(".agent-name")).toHaveText(["Claude Code", "Codex"]);
    await expect(agents.locator("summary").first()).toContainText("from Mixtape");

    const found = page.locator("#outside");
    await expect(found.locator(".row-name")).toContainText(["scratchpad"]);
    await found.locator("summary", { hasText: "scratchpad" }).click();
    await expect(found.locator(".drawer").first()).toContainText("~/.claude/skills/scratchpad");

    const last = page.locator("#last");
    await expect(last.locator(".row-name")).toHaveText(new RegExp(`Update ${n} · (just now|1 minute ago)`));
    await last.locator("summary").first().click();
    await expect(last.locator(".drawer")).toContainText(`Applied update ${n}`);
    await expect(last.locator(".others summary")).toHaveText(/^Every change · \d+$/);

    const next = page.locator("#next");
    await expect(next.locator(".row-name")).toHaveText(`The hub's latest is update ${n}, which this machine has.`);
    await next.locator("summary").click();
    await expect(next.locator(".drawer")).toContainText("Nothing would change on this machine.");
    await shot(page, "local mixtape: this machine");
    await reviewShot(page, shot, "local mixtape: this machine");
    expect(errors, "no console errors or CSP violations").toEqual([]);
    await page.close();

    // Without the secret, with another Host (DNS rebinding) or as a change from another
    // origin, Local Mixtape answers nothing useful.
    const secret = new URL(local.address).pathname;
    const host = `127.0.0.1:${local.port}`;
    expect((await raw(local.port, { path: "/", headers: { host } })).status).toBe(404);
    expect((await raw(local.port, { path: "/static/mixtape.css", headers: { host } })).status).toBe(404);
    expect((await raw(local.port, { path: secret.slice(0, -2) + "x/", headers: { host } })).status).toBe(404);
    expect((await raw(local.port, { path: secret, headers: { host: `evil.example:${local.port}` } })).status).toBe(404);
    const ok = await raw(local.port, { path: secret, headers: { host } });
    expect(ok.status).toBe(200);
    expect(ok.headers["access-control-allow-origin"]).toBeUndefined();
    expect(ok.headers["referrer-policy"]).toBe("no-referrer");
    expect(ok.headers["set-cookie"]).toBeUndefined();
    const cross = await raw(local.port, { method: "POST", path: secret, headers: { host, origin: "https://evil.example" } });
    expect(cross.status).toBe(403);
    const blind = await raw(local.port, { method: "POST", path: secret, headers: { host } });
    expect(blind.status).toBe(403);

    // A second `mixtaped ui` reuses the running one instead of starting another.
    const again = await mixtaped(m, ["ui", "--print"]);
    expect(again.code, again.out).toBe(0);
    expect(again.out).toContain(local.address);
  } finally {
    await local.stop();
  }
  expect(m.read(".local/state/mixtape-client/ui/lock"), "the address goes when Local Mixtape stops").toBe("");
  expect(m.exists(".run/mixtape-open.html"), "so does the page that opened it").toBe(false);
});

test("laptop: an update the hub has and the laptop hasn't applied is shown from its own commits", async ({ owner, world }) => {
  const m = machine(world, "desk");
  installHarnesses(m, ["claude"]);
  await sendNow(owner);
  await pairMachine(owner, world, m);
  expect((await mixtaped(m, ["run"])).code).toBe(0);
  const applied = JSON.parse(m.read(".local/state/mixtape-client/state.json")).last_applied;

  commitFiles(world, world.knowledge, { "skills/release-notes/SKILL.md": "---\nname: release-notes\ndescription: Write release notes\n---\nNotes.\n" }, "Add release-notes by hand");
  await sendNow(owner);
  const links = () => m.link(".claude/skills/release-notes");
  expect(links(), "nothing is applied by looking").toBeNull();

  const local = await startLocal(m);
  try {
    const page = await owner.context().newPage();
    await page.goto(local.address);
    const next = page.locator("#next");
    await expect(next.locator(".row-name")).toHaveText(`Update ${applied + 1} would make 1 new link here; nothing of yours would be deleted.`);
    await next.locator("summary").click();
    await expect(next.locator(".drawer li")).toContainText(["mixtaped applies it within a minute.", /Link ~\/\.claude\/skills\/release-notes → ~\/\.local\/share\/mixtape\/sources\/knowledge\/skills\/release-notes\./]);
    await shot(page, "local mixtape: the next update before it is applied");
    await reviewShot(page, shot, "local mixtape: the next update before it is applied");
    expect(links(), "the preview writes nothing the agents read").toBeNull();
    expect(m.exists(".cache/mixtape-client/preview/knowledge/skills/release-notes/SKILL.md")).toBe(true);
    await page.close();
  } finally {
    await local.stop();
  }
  expect((await mixtaped(m, ["run"])).code).toBe(0);
  expect(links()).toContain(".local/share/mixtape/sources/knowledge/skills/release-notes");
});
