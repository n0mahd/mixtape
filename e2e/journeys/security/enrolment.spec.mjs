// Passkey enrolment & first-run clock:
// - The first-run window closes after first_run_minutes (30m) and points to `mxtp hub setup`.
// - Setup links expire after 15 minutes and work once.
// - During the first-run window, the allowed Tailscale login enrols the first passkey once.
// - Once a passkey exists, another device can't enrol without a session or a setup link,
//   and adding a passkey while signed in requires a fresh tap + CSRF token.

import { swapAuthenticator } from "../../lib/catalog.mjs";
import { test, expect, shot, addAuthenticator, enrolFirstRun, withContext } from "../../lib/owner.mjs";
import { advanceClock, hubCliWithClock, ownerSecrets, post, request, restartHubWithClock } from "../../lib/security.mjs";

test.use({ worldOptions: { label: "enrolment" }, enrol: false });
test.describe.configure({ mode: "serial" });

const enrolStart = (world, body, opts = {}) => post(world, "/auth/enrol/start", { kind: "json", body, origin: world.url, ...opts });

const setupLink = (world) => /(http\S+\/setup\/([0-9a-f]{64}))/.exec(hubCliWithClock(world, "setup")).slice(1);

test("the first-run window closes after 30 minutes and setup links expire after 15 minutes", async ({ owner, world }) => {
  await restartHubWithClock(world);
  advanceClock(world, 29 * 60);
  await owner.goto("/signin");
  await expect(owner.getByText("Open for 1 min.")).toBeVisible();
  await shot(owner, "one minute left");

  advanceClock(world, 2 * 60);
  await owner.goto("/signin");
  await expect(owner.locator("header.masthead h1")).toHaveText("Welcome to Mixtape");
  await expect(owner.locator(".signin-lede")).toHaveText("This hub has no passkey yet, and its first-run window has closed.");
  await expect(owner.locator(".signin pre.ink-block")).toHaveText("mxtp hub setup");
  await expect(owner.getByRole("button", { name: "Create passkey" })).toHaveCount(0);
  await shot(owner, "first-run window closed");

  const res = await enrolStart(world, { token: "", name: "late" });
  expect(res.status).toBe(403);
  expect(res.body).toContain("The first-run window has closed");

  const [, token] = setupLink(world);
  advanceClock(world, 15 * 60 + 5);
  const expired = await request(world, { path: `/setup/${token}` });
  expect(expired.status).toBe(404);
  expect(expired.body).toContain("expired or was already used");
  expect((await enrolStart(world, { token, name: "late" })).status).toBe(403);
});

test("first run: the allowed login creates the first passkey", async ({ owner, world }) => {
  // Fresh hub start with zero passkeys reopens the first-run window for the enrolment ceremony.
  await restartHubWithClock(world);
  await owner.goto("/signin");
  await expect(owner.getByText("Create the passkey that guards changes to this hub")).toBeVisible();
  await expect(owner.getByText(/Open for \d+ min\./)).toBeVisible();
  await shot(owner, "first-run sign-in page");
  await enrolFirstRun(owner, world, "Owner laptop");
  await owner.goto("/settings");
  await expect(owner.locator("section", { has: owner.getByRole("heading", { name: "Passkeys" }) }).locator(".rows li")).toHaveCount(1);
  await shot(owner, "first passkey enrolled and signed in");
});

test("once a passkey exists, another device can't add one without a session", async ({ browser, world }, info) => {
  await withContext(browser, { ...info.project.use, baseURL: world.url }, async ({ page }) => {
    const auth = await addAuthenticator(page);
    await page.goto("/signin");
    await expect(page.getByRole("button", { name: /Sign in with a passkey/ })).toBeVisible();
    await expect(page.getByRole("button", { name: "Create passkey" })).toHaveCount(0);
    await shot(page, "second device only sees sign-in");
    const res = await enrolStart(world, { token: "", name: "intruder" });
    expect(res.status).toBe(403);
    expect(res.body).toContain("Sign in to add another passkey");
    await page.getByRole("button", { name: /Sign in with a passkey/ }).click();
    await expect(page.locator("[data-error]")).toBeVisible();
    expect(await auth.credentials()).toEqual([]);
    await shot(page, "second device can't sign in");
  });
});

test("a signed-in owner adds a second passkey; its session's CSRF token is required", async ({ owner, world, auth }) => {
  const { cookie } = await ownerSecrets(owner);
  const swapped = await swapAuthenticator(owner, auth);
  try {
    const wrong = await enrolStart(world, { token: "", name: "x" }, { cookie, csrf: "0".repeat(64) });
    expect(wrong.status).toBe(403);
    await owner.goto("/settings");
    await owner.getByPlaceholder("Name the new passkey").fill("Owner phone");
    await owner.getByRole("button", { name: "Add a passkey" }).click();
    await owner.waitForURL(/\/settings/);
    await expect(owner.locator("section", { has: owner.getByRole("heading", { name: "Passkeys" }) }).locator(".rows li")).toHaveCount(2);
    await shot(owner, "second passkey added while signed in");
  } finally {
    await swapped.restore();
  }
});

test("a setup link works within 15 minutes and adds a passkey once", async ({ browser, world }, info) => {
  const [url, token] = setupLink(world);
  advanceClock(world, 14 * 60);
  await withContext(browser, { ...info.project.use, baseURL: world.url }, async ({ page }) => {
    await addAuthenticator(page);
    await page.goto(url);
    await expect(page.getByText("Add a passkey to this hub. This link works once.")).toBeVisible();
    await shot(page, "setup link page");
    await page.getByPlaceholder(/Laptop, phone/).fill("Recovery key");
    await page.getByRole("button", { name: "Create passkey" }).click();
    await page.waitForURL(/\/settings/);
    await expect(page.getByText("Recovery key")).toBeVisible();
    const keys = page.locator("section.section", { has: page.locator("h2", { hasText: "Passkeys" }) });
    await expect(keys.locator("ul.rows .row-desc").last()).toContainText("from a setup link");
    await expect(page.locator('meta[name="mixtape-csrf"]')).toHaveCount(1);
    await shot(page, "passkey added from the setup link");
  });
  const again = await request(world, { path: `/setup/${token}` });
  expect(again.status).toBe(404);
  expect(again.body).toContain("expired or was already used");
  expect((await enrolStart(world, { token, name: "intruder" })).status).toBe(403);
  expect((await enrolStart(world, { token: "0".repeat(64), name: "intruder" })).status).toBe(403);
});
