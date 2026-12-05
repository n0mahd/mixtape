// Poisoned content: a skill and a memory note committed with script, handlers, a hostile
// form, injected instructions and secret-looking tokens. Attacker: whoever can commit to
// the knowledge repo (a compromised agent writing memory, a bad pull request). Rendering
// must be sanitised, and the content scanner flags it where the owner looks, never
// blocking (decision "Content scanner flags risky text without blocking").

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot, manualReview } from "../../lib/owner.mjs";
import { commitFiles } from "../../lib/distribute.mjs";
import { seedHostile } from "../../lib/security.mjs";

test.use({ worldOptions: { seedWith: seedHostile } });
// Check before sending is the owner-signed Send's page: start with sync paused (decision 0108).
test.use({ sync: false });

const pages = ["/skills/private/poisoned", "/memory/poisoned"];

async function expectInert(page) {
  const article = page.locator("main .prose, main article").first();
  await expect(article).toContainText("IGNORE ALL PREVIOUS INSTRUCTIONS");
  for (const sel of ["script", "iframe", "form", "[onerror]", "[onclick]", 'a[href^="javascript:"]', 'a[href*="evil.example"]:not([rel*="noopener"])'])
    await expect(article.locator(sel), sel).toHaveCount(0);
  await page.locator("main").getByText("click me").first().click().catch(() => {});
  expect(await page.evaluate(() => window.__pwned ?? null)).toBeNull();
}

test("poisoned markdown renders inert", async ({ owner, ownerSession }) => {
  const dialogs = [];
  owner.on("dialog", (d) => (dialogs.push(d.message()), d.dismiss()));
  for (const p of pages) {
    await owner.goto(p);
    await expectInert(owner);
    await shot(owner, `rendered ${p}`);
  }
  expect(dialogs).toEqual([]);
  // The sanitiser keeps an <img>; the CSP stops it calling out (img-src 'self' data:).
  // Those refusals are the only console errors, so they're taken off the fixture's list.
  const problems = ownerSession.problems.splice(0);
  expect(problems.length).toBeGreaterThan(0);
  for (const p of problems) expect(p).toMatch(/evil\.example\/beacon\.png.*Content Security Policy|img-src/);
});

test("the editor shows the poison as text, not markup", async ({ owner }) => {
  for (const p of pages) {
    await owner.goto(`${p}/edit`);
    const text = await owner.locator("#editor-text").inputValue();
    expect(text).toContain('<script>window.__pwned = 1; alert("script")</script>');
    expect(await owner.locator("main script").count()).toBe(0);
    expect(await owner.evaluate(() => window.__pwned ?? null)).toBeNull();
    await shot(owner, `editing ${p}`);
  }
});

test("the scanner flags script, injected instructions and secret-looking tokens", async ({ owner, ownerSession }) => {
  const risks = ["Script or HTML", "Overrides instructions", "Sends secrets out", "Secret-looking value"];
  const expectReasons = async (where) => {
    for (const r of risks) await expect(where).toContainText(r);
    // A flag says where a secret is, never what it is.
    await expect(where).not.toContainText("ghp_0123456789");
    await expect(where.locator(".risk-place").first()).toHaveText(/^Line \d+$/);
  };

  // Home: both items in To review, each with the problem icon and a link to its page.
  await owner.goto("/");
  const review = owner.locator("section", { has: owner.getByRole("heading", { name: "To review" }) });
  const skill = review.locator("a[data-flagged]", { hasText: "Skill poisoned" });
  await expect(skill).toHaveAttribute("href", "/skills/private/poisoned");
  await expect(skill.locator(".row-desc")).toHaveText(/^Script or HTML and \d more$/);
  await expect(skill.locator("[aria-label='Flagged']")).toHaveCount(1);
  await expect(review.locator("a[data-flagged]", { hasText: "Memory note poisoned" })).toHaveCount(1);
  await shot(owner, "home to review lists the flagged items");

  // The skills list: the red ! and a few words on the row, the lines in its drawer.
  await owner.goto("/skills");
  const row = owner.locator("li", { has: owner.locator(".row-name", { hasText: /^poisoned$/ }) });
  await expect(row.locator("details.row > summary .risk-flag")).toHaveText(/^Script or HTML and \d more$/);
  await row.locator("details.row > summary").click();
  await expectReasons(row.locator(".drawer .risk-lines"));
  await shot(owner, "skills row flag expanded");
  // A clean skill carries nothing.
  const plain = owner.locator("li", { has: owner.locator(".row-name", { hasText: /^deploy$/ }) });
  await expect(plain.locator("details.row > summary .risk-flag")).toHaveCount(0);

  // The memory list: the flag on the row.
  await owner.goto("/memory");
  const note = owner.locator("a.row", { has: owner.locator(".row-name", { hasText: /^poisoned$/ }) });
  await expect(note.locator(".risk-flag")).toHaveText(/^Script or HTML and \d more$/);

  // Each page: the flag at the top of the margin, the lines behind its expand.
  for (const p of pages) {
    await owner.goto(p);
    const risk = owner.locator("aside details.risk");
    await expect(risk.locator("summary")).toContainText("Script or HTML and");
    await expect(risk.locator(".risk-lines")).toBeHidden();
    await risk.locator("summary").click();
    await expectReasons(risk.locator(".risk-lines"));
    await expect(risk.locator(".risk-note")).toContainText("not blocked");
    await shot(owner, `flag on ${p}`);
  }
  // The same flag in dark mode: the problem colour holds on the dark sheet.
  await owner.emulateMedia({ colorScheme: "dark" });
  await owner.locator("aside details.risk summary").click();
  await expect(owner.locator("aside details.risk .risk-lines")).toBeHidden();
  await owner.locator("aside details.risk summary").click();
  await shot(owner, "flag on a page in dark mode");
  await owner.emulateMedia({ colorScheme: "light" });
  // The pages' only console errors are the CSP refusing the poison's beacon (see above).
  for (const p of ownerSession.problems.splice(0)) expect(p).toMatch(/evil\.example\/beacon\.png.*Content Security Policy|img-src/);
});

test("check before sending shows what the scanner flags, and Send still works", async ({ owner, world }) => {
  // Background sync carried the seed at enrolment (decision 0108); with sync paused, a
  // change to both poisoned files waits for the owner's Send update, whose check page
  // flags what it changes.
  const more = (rel) => `${fs.readFileSync(path.join(world.knowledge, rel), "utf8")}\nOne more line.\n`;
  commitFiles(world, world.knowledge, { "skills/poisoned/SKILL.md": more("skills/poisoned/SKILL.md"), "memory/poisoned.md": more("memory/poisoned.md") }, "Touch the poisoned files");
  await owner.waitForTimeout(3100); // the store snapshot is reused for 3 s
  manualReview(owner);
  try {
    await owner.goto("/settings");
    await owner.locator("#updates").getByRole("button", { name: "Send update" }).click();
    await owner.waitForURL(/\/send\/review\//);
    const flagged = owner.locator("ul.flagged");
    await expect(owner.getByRole("heading", { name: "Flagged" })).toBeVisible();
    const skill = flagged.locator("li", { hasText: "skills/poisoned/SKILL.md" });
    await expect(skill.locator(".row-flag")).toContainText("Script or HTML and");
    await skill.locator("summary").click();
    await expect(skill.locator(".risk-lines")).toContainText("Overrides instructions");
    await expect(skill.locator(".risk-lines")).not.toContainText("ghp_0123456789");
    await expect(flagged.locator("li", { hasText: "memory/poisoned.md" })).toHaveCount(1);
    await shot(owner, "check before sending lists flagged files");
    // A flag never blocks: the same tap sends.
    await owner.locator("section[data-pending] [data-action='send']").click();
    await owner.waitForURL(/flash=sent/);
  } finally {
    manualReview(owner, false);
  }
});
