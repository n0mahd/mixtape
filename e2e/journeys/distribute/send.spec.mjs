// Owner-signed Send & "Check before sending" (decisions 0040 & 0108, sync paused):
// - Hooks added outside Mixtape can't be sent without first viewing Check before sending, and
//   a hook committed while that page is open is not included in what is signed.
// - Send pushes Knowledge, signs with one tap, refuses no-op / cancelled taps, never pushes
//   public skills until the owner does, and /releases redirects to /settings#updates.

import fs from "node:fs";
import { test, expect, shot } from "../../lib/owner.mjs";
import { git, machine } from "../../lib/world.mjs";
import { commitFiles, confirmReview, installHarnesses, mixtaped, pairMachine, remoteHead, sendNow, sendWithReview, updateCount } from "../../lib/distribute.mjs";
import { ownerSecrets, request } from "../../lib/security.mjs";

test.use({ worldOptions: { tag: "send" }, sync: false });
test.describe.configure({ mode: "serial" });

const signCount = async (auth) => (await auth.credentials())[0].signCount;
const sendButton = (owner) => owner.locator("#updates [data-send-update]").getByRole("button", { name: "Send update" });

function commitHook(world, name, message) {
  commitFiles(
    world,
    world.knowledge,
    {
      [`hooks/${name}/hook.toml`]: `description = "${name}"\nevent = "pre-tool-use"\nmatcher = "Bash"\nrun = "run.sh"\n`,
      [`hooks/${name}/run.sh`]: "#!/bin/sh\nexit 0\n",
    },
    message,
  );
  git(world, world.knowledge, "update-index", "--chmod=+x", `hooks/${name}/run.sh`);
  git(world, world.knowledge, "commit", "-q", "--amend", "--no-edit");
}

const post = (world, route, body, { cookie, csrf }) =>
  request(world, {
    method: "POST",
    path: route,
    headers: { "content-type": "application/json", origin: world.url, cookie: `__Host-mixtape=${cookie}`, "x-mixtape-csrf": csrf },
    body: JSON.stringify(body),
  });

test("Check before sending gates outside hooks and signs only what the page showed", async ({ owner, world }) => {
  const laptop = machine(world, "laptop");
  installHarnesses(laptop, ["claude"]);
  await pairMachine(owner, world, laptop);

  // 1. Straight to /send/start gets review URL without challenge until the review page is served.
  commitHook(world, "outside", "A hook added outside Mixtape");
  const { cookie, csrf } = await ownerSecrets(owner);
  const as = { cookie: cookie.value, csrf };
  const start = await post(world, "/send/start", { next: "/settings" }, as);
  expect(start.status, start.body).toBe(200);
  const opts = JSON.parse(start.body);
  expect(opts.review).toMatch(/^\/send\/review\/[0-9a-f]+$/);
  expect(opts.challenge, "no challenge before the page is shown").toBeUndefined();
  const pending = opts.review.split("/").pop();
  const early = JSON.parse((await post(world, "/send/start", { next: "/settings", pending }, as)).body);
  expect(early.challenge, "nothing to sign before the page is shown").toBeUndefined();
  expect(early.review).toMatch(/^\/send\/review\//);

  await sendWithReview(owner, { look: true });
  await expect(owner.locator("li", { hasText: "outside" })).toContainText("exit 0");
  await shot(owner, "check before sending lists the new hook");
  await confirmReview(owner);
  let run = await mixtaped(laptop, ["run"]);
  expect(run.code, run.out).toBe(0);
  expect(laptop.read(".claude/settings.json")).toContain("# mixtape:outside");

  // 2. A hook committed while Check before sending is open is excluded from the signed update.
  commitHook(world, "shown", "A hook the owner will look at");
  await sendWithReview(owner, { look: true });
  await expect(owner.locator("li", { hasText: "shown" })).toBeVisible();
  await expect(owner.locator("li", { hasText: "late" })).toHaveCount(0);
  await shot(owner, "the page shows only the hook that was there");
  commitHook(world, "late", "A hook written while the page was open");
  await confirmReview(owner);

  run = await mixtaped(laptop, ["run"]);
  expect(run.code, run.out).toBe(0);
  const settings = laptop.read(".claude/settings.json");
  expect(settings).toContain("# mixtape:shown");
  expect(settings, "what was signed is what the page showed").not.toContain("# mixtape:late");

  // The late hook waits for its own check; confirm it so the store is clean for the Send tests.
  await sendWithReview(owner, { look: true });
  await expect(owner.locator("li", { hasText: "late" })).toBeVisible();
  await shot(owner, "the late hook gets its own check");
  await confirmReview(owner);
});

test("Send update pushes Knowledge and signs the next update", async ({ owner, world, auth }) => {
  await sendNow(owner);
  const before = await updateCount(owner);
  const head = commitFiles(world, world.knowledge, { "memory/front-send.md": "---\nname: front-send\ndescription: A note sent by hand\nmetadata:\n  type: project\n  host: all\n---\nSent with Send update.\n" }, "Add a note by hand");
  expect(remoteHead(world, "Knowledge"), "not pushed yet").not.toBe(head);

  await expect
    .poll(
      async () => {
        await owner.goto("/");
        return (await owner.locator('[data-sync-notice="paused"]').textContent().catch(() => "")) ?? "";
      },
      { timeout: 6000, intervals: [300, 500, 1000] },
    )
    .toMatch(/isn't on your machines yet/);
  await shot(owner, "home with a change waiting, sync paused");
  await owner.goto("/settings#updates");
  const taps = await signCount(auth);
  await sendButton(owner).click();
  await owner.waitForURL(/flash=sent/);
  await expect(owner.locator(".flash")).toHaveText(/^Sent/);
  expect(await signCount(auth), "one passkey tap").toBe(taps + 1);

  expect(remoteHead(world, "Knowledge"), "Send pushed Knowledge").toBe(head);
  expect(await updateCount(owner)).toBe(before + 1);
  await expect(owner.locator("#updates .rows")).toContainText(`Update ${before + 1} · `);
  await expect(owner.locator("#updates .rows li").first()).toContainText("Verify laptop");
  await expect(owner.locator("#updates")).toContainText("Your machines have every saved change");
  await shot(owner, "settings lists the update");
  expect(fs.readFileSync(world.hubLog, "utf8")).toContain(`update ${before + 1} signed and sent`);
});

test("a save while sync is paused waits, with no tap, until Send update", async ({ owner, world, auth }) => {
  const before = await updateCount(owner);
  await owner.goto("/memory/user-tz/edit");
  const text = owner.locator("#editor-text");
  await text.fill((await text.inputValue()).replace("Eastern.", "Eastern, saved and sent."));
  await shot(owner, "editing a memory note");
  const taps = await signCount(auth);
  await owner.getByRole("button", { name: "Save" }).click();
  await owner.waitForURL(/saved=/);
  await expect(owner.locator(".flash")).toContainText("Saved");
  expect(await signCount(auth), "a save never asks for a tap").toBe(taps);
  expect(await updateCount(owner)).toBe(before);
  expect(git(world, world.knowledge, "show", "HEAD:memory/user-tz.md")).toContain("Eastern, saved and sent.");

  await sendNow(owner);
  expect(await signCount(auth), "one tap sends it").toBe(taps + 1);
  expect(remoteHead(world, "Knowledge")).toBe(git(world, world.knowledge, "rev-parse", "HEAD"));
  expect(await updateCount(owner)).toBe(before + 1);
  await shot(owner, "saved, then sent");
});

test("Send with nothing new asks for no tap and adds no update", async ({ owner, auth }) => {
  await sendNow(owner);
  const before = await updateCount(owner);
  await expect(owner.locator("#updates")).toContainText("Your machines have every saved change");
  await owner.goto("/");
  await expect(owner.locator('[data-action="send"]'), "Home offers no Send").toHaveCount(0);

  const taps = await signCount(auth);
  await sendNow(owner);
  await shot(owner, "send with nothing new");
  expect(await signCount(auth), "no tap").toBe(taps);
  expect(await updateCount(owner)).toBe(before);
  await expect(owner.locator("#updates")).toContainText("Your machines have every saved change");
});

test("Closing the passkey prompt sends nothing", async ({ owner, world, auth }) => {
  const before = await updateCount(owner);
  commitFiles(world, world.knowledge, { "memory/cancelled.md": "---\nname: cancelled\ndescription: Not sent\nmetadata:\n  type: project\n  host: all\n---\nWaits.\n" }, "A change to cancel");
  await owner.goto("/settings#updates");
  await auth.refuse();
  try {
    await sendButton(owner).click();
    await expect(owner.locator("#updates").getByRole("alert")).toHaveText("The passkey prompt was closed. Try again.");
    await shot(owner, "passkey prompt closed");
    expect(await updateCount(owner)).toBe(before);
  } finally {
    await auth.refuse(false);
  }
  await sendNow(owner);
  expect(await updateCount(owner)).toBe(before + 1);
});

test("Public skills reach machines only after the owner pushes them, and /releases redirects", async ({ owner, world }) => {
  await sendNow(owner);
  const before = await updateCount(owner);
  const head = commitFiles(world, world.publicSkills, { "review/SKILL.md": "---\nname: review\ndescription: Review code for correctness and tests\n---\n# review\n\nCheck the tests too.\n" }, "Public skill edit, not pushed");
  const pushedBefore = remoteHead(world, "Skills");

  await owner.goto("/settings");
  await sendButton(owner).click();
  await expect(owner.locator("#updates").getByText("Public skills reach your machines after you push them.")).toBeVisible();
  await shot(owner, "public skills note");
  expect(remoteHead(world, "Skills"), "Mixtape never pushes public skills").toBe(pushedBefore);
  expect(await updateCount(owner)).toBe(before);

  git(world, world.publicSkills, "push", "-q", "origin", "main");
  expect(remoteHead(world, "Skills")).toBe(head);
  await expect
    .poll(
      async () => {
        await owner.goto("/");
        return (await owner.locator('[data-sync-notice="paused"]').textContent().catch(() => "")) ?? "";
      },
      { timeout: 6000, intervals: [300, 500, 1000] },
    )
    .toContain("1 change isn't on your machines yet");
  await sendNow(owner);
  expect(await updateCount(owner)).toBe(before + 1);
  await shot(owner, "public skills sent after the push");

  await owner.goto("/releases");
  expect(new URL(owner.url()).pathname).toBe("/settings");
  await expect(owner.locator("#updates")).toBeVisible();
});
