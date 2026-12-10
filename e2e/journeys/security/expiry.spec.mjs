// Everything the owner starts runs out: a session after 24 hours (crates/mixtape-web/src/auth.rs,
// SESSION_TTL), a passkey ceremony after 5 minutes (FLOW_TTL) and a Send that was started
// but not signed after 10 minutes (distribute.rs, PENDING_TTL). The hub runs on a test
// clock (lib/clock-shim.c), so time passes without waiting; a ceremony is paused between
// its passkey tap and its finish request by holding that request in the browser while
// the clock moves. Attackers: someone replaying a copied cookie the next day, and someone
// finishing a ceremony or a Send long after the owner walked away.

import { swapAuthenticator } from "../../lib/catalog.mjs";
import { test, expect, shot, allowConsole } from "../../lib/owner.mjs";
import { advanceClock, form, ownerSecrets, request, restartHubWithClock, sessionCookieHeader, unmaskCsrf } from "../../lib/security.mjs";

test.use({ worldOptions: { tag: "expiry" } });
test.describe.configure({ mode: "serial" });

const MIN = 60;
const HOUR = 60 * MIN;

/** Saving Settings: a session-authenticated state-changing POST (303 /settings?flash=saved when accepted, 403 when expired). */
const saveSettings = (world, { cookie, csrf }, pushAfterSave = "1") =>
  request(world, {
    method: "POST",
    path: "/settings",
    headers: { "content-type": "application/x-www-form-urlencoded", origin: world.url, cookie: sessionCookieHeader(cookie) },
    body: form(pushAfterSave ? { csrf, push_after_save: pushAfterSave } : { csrf }),
  });

/** Holds the browser's next request to `route` while the hub's clock moves `seconds` on. */
async function lateFinish(page, world, route, seconds) {
  const pattern = `**${route}`;
  const handler = async (r) => {
    advanceClock(world, seconds);
    await r.continue();
  };
  await page.route(pattern, handler);
  return () => page.unroute(pattern, handler);
}

test("a session survives a restart within 24 hours and is refused after", async ({ owner, world }) => {
  // The signed-in tab stays open across intentional hub restarts, so its background
  // /ui/events stream may observe a transient 502 from the test proxy while the hub is down.
  allowConsole(owner, /status of 502/);
  await restartHubWithClock(world);
  const secrets = await ownerSecrets(owner);

  advanceClock(world, 23 * HOUR + 50 * MIN);
  await restartHubWithClock(world, { keepClock: true });
  await owner.goto("/settings");
  await expect(owner).toHaveURL(/\/settings/);
  const shown = await owner.locator('meta[name="mixtape-csrf"]').getAttribute("content");
  expect(unmaskCsrf(shown), "the same session's token").toBe(unmaskCsrf(secrets.csrf));
  await shot(owner, "still signed in after 23 h 50 and a restart");
  const before = await saveSettings(world, secrets, "1");
  expect(before.status).toBe(303);
  expect(before.headers.location).toBe("/settings?flash=saved");

  advanceClock(world, 15 * MIN);
  // The browser still holds the cookie (its Max-Age runs on the browser's own clock); the hub refuses it.
  expect((await owner.context().cookies()).some((c) => c.name === secrets.cookie.name)).toBe(true);
  await owner.goto("/settings");
  await expect(owner).toHaveURL(/\/signin\?next=(\/|%2F)settings/);
  await expect(owner.getByRole("button", { name: /Sign in with a passkey/ })).toBeVisible();
  await expect(owner.locator('meta[name="mixtape-csrf"]')).toHaveCount(0);
  await shot(owner, "signed out after 24 hours");
  await owner.goto("/skills");
  // The rail's "Sign in to edit" link (hidden with the rail footer at phone width, see sessions.spec.mjs).
  await expect(owner.locator('a[href="/signin"][title="Sign in with a passkey to edit"]')).toHaveCount(1);
  await expect(owner.locator('meta[name="mixtape-csrf"]')).toHaveCount(0);
  await shot(owner, "skills: signed out");

  const after = await saveSettings(world, secrets, "");
  expect(after.status, after.body).toBe(403);

  // A restart doesn't bring an expired session back.
  await restartHubWithClock(world, { keepClock: true });
  expect((await saveSettings(world, secrets, "")).status).toBe(403);
  const page = await request(world, { path: "/settings", headers: { cookie: sessionCookieHeader(secrets.cookie) } });
  expect(page.status).toBe(303);
  expect(page.headers.location).toBe("/signin?next=/settings");
});

test("a sign-in finished after 5 minutes is refused; a fresh one works", async ({ owner, world }) => {
  allowConsole(owner, /status of 403/);
  await owner.goto("/signin?next=/settings");
  let stop = await lateFinish(owner, world, "/auth/signin/finish", 5 * MIN + 5);
  await owner.getByRole("button", { name: /Sign in with a passkey/ }).click();
  await expect(owner.locator(".signin [data-error]")).toHaveText("That sign-in expired. Try again.");
  await expect(owner).toHaveURL(/\/signin/);
  await shot(owner, "sign-in expired");
  await stop();
  await owner.goto("/settings");
  await expect(owner).toHaveURL(/\/signin/);

  // Control: the same ceremony finished just inside its window signs in.
  stop = await lateFinish(owner, world, "/auth/signin/finish", 4 * MIN + 50);
  await owner.getByRole("button", { name: /Sign in with a passkey/ }).click();
  await owner.waitForURL(/\/settings/);
  await stop();
  await expect(owner.locator('meta[name="mixtape-csrf"]')).toHaveCount(1);
  await shot(owner, "signed in with a fresh attempt");
  // The new session writes cleanly, and the earlier save stayed put while expired writes were refused.
  await expect(owner.locator('input[name="push_after_save"]')).toBeChecked();
  const saved = await saveSettings(world, await ownerSecrets(owner), "");
  expect(saved.status).toBe(303);
  expect(saved.headers.location).toBe("/settings?flash=saved");
});

test("a Send signed after 10 minutes is refused and stores nothing; Send again works", async ({ owner, world }) => {
  allowConsole(owner, /status of 403/);
  await owner.goto("/settings#updates");
  const before = await owner.locator("#updates .rows li").count();
  let stop = await lateFinish(owner, world, "/send/finish", 10 * MIN + 5);
  await owner.getByRole("button", { name: "Send update" }).click();
  // The world's new mxtp build waits for the owner's Send update. The first
  // owner-signed update carries hooks/passkeys, so Send goes through Check before sending
  // where the owner fixture taps Send and /send/finish is held past the 10-minute window.
  await expect(owner.locator("[data-error]").first()).toHaveText("That request expired. Send again.");
  await shot(owner, "send expired");
  await stop();
  await owner.goto("/settings#updates");
  await expect(owner.locator("#updates .rows li")).toHaveCount(before);
  await expect(owner.locator("#updates .section-head .count")).toHaveText(String(before));

  // Control: Send again, signed just inside the window.
  stop = await lateFinish(owner, world, "/send/finish", 9 * MIN + 50);
  await owner.getByRole("button", { name: "Send update" }).click();
  await owner.waitForURL(/flash=sent/);
  await stop();
  await expect(owner.locator("#updates .rows li")).toHaveCount(before + 1);
  await expect(owner.locator("#updates .rows li").first()).toContainText(`Update ${before + 1}`);
  await shot(owner, "sent with a fresh attempt");
});

test("adding a passkey finished after 5 minutes is refused; a fresh attempt adds it", async ({ owner, world, auth }) => {
  allowConsole(owner, /status of 403/);
  // A second authenticator beside the first, as in enrolment.spec.mjs: the first confirms
  // the action (decision 0038), and WebAuthn registers the new passkey on the second.
  let swapped = await swapAuthenticator(owner, auth);
  const passkeys = owner.locator("section", { has: owner.getByRole("heading", { name: "Passkeys" }) });
  await owner.goto("/settings");
  await expect(passkeys.locator(".rows li")).toHaveCount(1);
  await owner.getByPlaceholder("Name the new passkey").fill("Late key");
  let stop = await lateFinish(owner, world, "/auth/enrol/finish", 5 * MIN + 5);
  await owner.getByRole("button", { name: "Add a passkey" }).click();
  await expect(passkeys.locator("[data-error]")).toHaveText("That passkey request expired. Try again.");
  await shot(owner, "adding a passkey expired");
  await stop();
  await swapped.restore();
  swapped = await swapAuthenticator(owner, auth);
  await owner.goto("/settings");
  await expect(passkeys.locator(".rows li")).toHaveCount(1);
  await expect(owner.getByText("Late key")).toHaveCount(0);

  await owner.getByPlaceholder("Name the new passkey").fill("Second key");
  stop = await lateFinish(owner, world, "/auth/enrol/finish", 4 * MIN + 50);
  await owner.getByRole("button", { name: "Add a passkey" }).click();
  await expect(passkeys.locator(".rows li")).toHaveCount(2);
  await stop();
  await swapped.restore();
  await expect(passkeys.getByText("Second key")).toBeVisible();
  await shot(owner, "second passkey added with a fresh attempt");
});
