// The page's own live parts (filters, polled lists, parts loaded after the page) are run by
// a few lines in mixtape.js, not a framework (decision "Zero-htmx frontend, subsetted
// fonts, build-time compressed assets, and lean desktop bundle"). Nothing they swap in can
// run script, they never ask another origin for anything, and without script the same
// forms still work as plain GETs.

import http from "node:http";
import fs from "node:fs";
import path from "node:path";
import { test, expect, shot, allowConsole } from "../../lib/owner.mjs";
import { git } from "../../lib/world.mjs";
import { handCommit } from "../../lib/catalog.mjs";

// Attacker: text an agent or a pull request could put in a skill's description.
const HOSTILE = `Looks fine <img src=x onerror="window.__xss='img'"><script>window.__xss='script'</script> "quoted" & done`;

test.use({
  worldOptions: {
    label: "live-swap",
    seedWith: (world) => {
      const dir = path.join(world.knowledge, "skills", "hostile");
      fs.mkdirSync(dir, { recursive: true });
      fs.writeFileSync(path.join(dir, "SKILL.md"), `---\nname: hostile\ndescription: '${HOSTILE.replace(/'/g, "''")}'\n---\n# hostile\n\nNothing.\n`);
      handCommit(world, world.knowledge, "A hostile skill");
      git(world, world.knowledge, "push", "-q");
    },
  },
});

/** A server on another origin that counts what it is asked. */
async function otherOrigin() {
  const hits = [];
  const server = http.createServer((req, res) => {
    hits.push(req.url);
    res.writeHead(200, { "content-type": "text/html", "access-control-allow-origin": "*" });
    res.end(`<div id="results"><p class="pwned">from elsewhere</p><script>window.__xss='other'</script></div>`);
  });
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  return { hits, url: `http://127.0.0.1:${server.address().port}`, close: () => server.close() };
}

test("a hostile skill's text stays text when the filter swaps the list in", async ({ owner }) => {
  await owner.goto("/skills");
  await owner.evaluate(() => { window.__xss = undefined; });
  const filter = owner.getByLabel("Filter skills");
  const [res] = await Promise.all([
    owner.waitForResponse((r) => new URL(r.url()).pathname === "/skills" && new URL(r.url()).searchParams.get("q") === "Looks fine"),
    filter.fill("Looks fine"),
  ]);
  expect(res.request().method()).toBe("GET");
  const row = owner.locator('#results li[data-row="private/hostile"]');
  await expect(row).toHaveCount(1);
  await expect(owner.locator("#results .row-name")).toHaveText(["hostile"]);
  // Matched by its description, and flagged for what it holds.
  await expect(row).toContainText("Script or HTML");
  // Its drawer, fetched as the row opens, is swapped in the same way.
  await row.locator("details.row > summary").click();
  await expect(row.locator(".drawer")).toContainText("SKILL.md");
  expect(await owner.locator("#results img:not([class]), #results script").count()).toBe(0);
  expect(await owner.evaluate(() => window.__xss)).toBeUndefined();
  // The filtered list has its own address; Back loads the unfiltered page afresh.
  expect(new URL(owner.url()).searchParams.get("q")).toBe("Looks fine");
  await shot(owner, "hostile description shown as text after a live filter");
  await owner.goBack();
  await expect(owner).toHaveURL(/\/skills(\?scope=[^&]*)?$/);
  await expect(filter).toHaveValue("");
  await expect(owner.locator("#results .row-name", { hasText: "deploy" })).toHaveCount(1);
});

test("a fragment's script never runs, and nothing is fetched from another origin", async ({ owner }) => {
  const other = await otherOrigin();
  // The inline handler is refused by the CSP too, which Chrome reports.
  allowConsole(owner, /inline event handler violates the following Content Security Policy/, /Failed to load resource/);
  try {
    // The hub's answer to the poll, replaced: a script and an inline handler ride along,
    // with a part that asks to load from another origin.
    await owner.route("**/machines/list", (route) =>
      route.fulfill({
        status: 200,
        contentType: "text/html; charset=utf-8",
        body:
          `<div id="machine-list" class="machine-list" data-poll="/machines/list"><p class="swapped">swapped in</p>` +
          `<script>window.__xss='fragment'</script><img src="x" onerror="window.__xss='handler'">` +
          `<div class="far" data-load="${other.url}/load">waiting</div></div>`,
      }),
    );
    await owner.goto("/machines");
    await owner.evaluate(() => { window.__xss = undefined; });
    await owner.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
    await expect(owner.locator("#machine-list .swapped")).toHaveText("swapped in");
    expect(await owner.locator("#machine-list script").count()).toBe(0);
    await expect(owner.locator("#machine-list .far")).toHaveText("waiting");
    expect(await owner.evaluate(() => window.__xss)).toBeUndefined();
    await owner.unroute("**/machines/list");

    // Attacker markup that slipped into a page: a poll, a filter and a part pointing at
    // another origin. None of them asks it for anything.
    await owner.goto("/skills");
    await owner.evaluate((url) => {
      const poll = document.createElement("div");
      poll.id = "evil-poll";
      poll.setAttribute("data-poll", `${url}/poll`);
      document.body.append(poll);
      const form = document.querySelector("form[data-live]");
      form.setAttribute("action", `${url}/live`);
      document.dispatchEvent(new Event("visibilitychange"));
    }, other.url);
    await owner.getByLabel("Filter skills").fill("deploy");
    await owner.getByLabel("Filter skills").press("Enter");
    await owner.waitForTimeout(800);
    expect(other.hits, "requests that reached the other origin").toEqual([]);
    await expect(owner.locator(".pwned")).toHaveCount(0);
    expect(await owner.evaluate(() => window.__xss)).toBeUndefined();
    await shot(owner, "nothing fetched from another origin");
  } finally {
    other.close();
  }
});

test("without script, the filter is a plain GET that still works", async ({ owner, browser }, testInfo) => {
  const context = await browser.newContext({
    ...testInfo.project.use,
    baseURL: new URL(owner.url()).origin,
    storageState: await owner.context().storageState(),
    javaScriptEnabled: false,
  });
  const page = await context.newPage();
  try {
    await page.goto("/skills");
    await page.getByLabel("Filter skills").fill("deploy");
    await Promise.all([page.waitForURL(/[?&]q=deploy/), page.getByLabel("Filter skills").press("Enter")]);
    await expect(page.locator("#results .row-name")).toHaveText(["deploy"]);
    await page.goto("/memory");
    await page.getByLabel("Filter memory").fill("time zone");
    await Promise.all([page.waitForURL(/[?&]q=time\+zone/), page.getByLabel("Filter memory").press("Enter")]);
    await expect(page.locator("#results .row-name")).toHaveText(["user-tz"]);
    // Without JS, the editor hides the JS-only Preview toggle and still renders the textarea;
    // Settings exposes the <noscript> Save button for Push project repos.
    await page.goto("/skills/private/deploy/edit");
    await expect(page.locator("#editor-text")).toBeVisible();
    await expect(page.locator(".editor-tabs")).toBeHidden();
    await page.goto("/settings");
    await expect(page.locator("#updates").getByRole("button", { name: "Save", exact: true })).toBeVisible();
    await shot(page, "memory filtered without script");
  } finally {
    await context.close();
  }
});
