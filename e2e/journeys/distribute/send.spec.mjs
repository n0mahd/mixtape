// Send: the owner-signed path (decision 0108 keeps it for while background sync is paused,
// or a passkey list or mixtaped build waits). Saved changes become a numbered update the
// owner's passkey signs. Knowledge is pushed first when it has unpushed commits; public
// skills never are; with nothing new there is no tap and no update; a closed passkey
// prompt sends nothing. This file starts with sync paused.

import fs from "node:fs";
import { test, expect, shot } from "../../lib/owner.mjs";
import { git } from "../../lib/world.mjs";
import { commitFiles, remoteHead, updateCount, sendNow } from "../../lib/distribute.mjs";

test.use({ worldOptions: { tag: "send" }, sync: false });

const signCount = async (auth) => (await auth.credentials())[0].signCount;
const sendButton = (owner) => owner.locator("#updates [data-send-update]").getByRole("button", { name: "Send update" });

test("Send update pushes Knowledge and signs the next update", async ({ owner, world, auth }) => {
  await sendNow(owner); // whatever waits from the start (a build) goes first
  const before = await updateCount(owner);
  const head = commitFiles(world, world.knowledge, { "memory/front-send.md": "---\nname: front-send\ndescription: A note sent by hand\nmetadata:\n  type: project\n  host: all\n---\nSent with Send update.\n" }, "Add a note by hand");
  expect(remoteHead(world, "Knowledge"), "not pushed yet").not.toBe(head);

  // Home says sync is paused and that a change waits; Settings offers Send update.
  await owner.waitForTimeout(3100); // the store snapshot is reused for 3 s
  await owner.goto("/");
  await expect(owner.locator('[data-sync-notice="paused"]')).toContainText(/isn't on your machines yet/);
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
  await sendNow(owner); // whatever is waiting goes first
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

test("Public skills reach machines only after the owner pushes them", async ({ owner, world }) => {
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
  await owner.waitForTimeout(3100); // the store snapshot is reused for 3 s
  await owner.goto("/");
  await expect(owner.locator('[data-sync-notice="paused"]')).toContainText("1 change isn't on your machines yet");
  await sendNow(owner);
  expect(await updateCount(owner)).toBe(before + 1);
  await shot(owner, "public skills sent after the push");
});

test("the old Releases page leads to Settings → Updates", async ({ owner }) => {
  await owner.goto("/releases");
  expect(new URL(owner.url()).pathname).toBe("/settings");
  await expect(owner.locator("#updates")).toBeVisible();
});
