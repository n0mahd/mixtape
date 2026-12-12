// Universal Import Parity for Cookies & Artifacts (T-108f):
// - Zero-decryption browser cookie domain discovery (`mxtp cookies discover [--json]`)
// - Opt-in reporting (`[cookies] source = true`) & Hub "From your browsers" allowlist picker
//   with calm machine pills, browser badges, 1-click Add, signed-out CTA, and Admin API
// - Signed-out `/artifacts` "Sign in to publish" CTA & `mxtp artifacts import` CLI alias
//
// Captures real-target PNG screenshots in `target/verify-t108f/` across desktop light/dark
// and phone dark widths with zero console errors and zero horizontal overflow.

import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { devices } from "@playwright/test";
import { test, expect, withContext } from "../../lib/owner.mjs";
import { machine } from "../../lib/world.mjs";
import { createCliToken, mxtp, pairCode } from "../../lib/distribute.mjs";
import { noSideScroll } from "../../lib/day.mjs";

test.use({ worldOptions: { tag: "cookies-discover" } });
test.skip(({ isMobile }) => isMobile, "desktop project drives desktop + phone screenshots");

const VERIFY_DIR = path.resolve(process.cwd(), "..", "target", "verify-t108f");

function seedBrowsers(home) {
  // Chromium DB with encrypted v11 blobs (no OS keyring!) + sensitive/localhost/partitioned rows.
  const chromeDir = path.join(home, ".config/google-chrome/Default/Network");
  fs.mkdirSync(chromeDir, { recursive: true });
  const chromeSql = [
    "CREATE TABLE cookies (host_key TEXT, top_frame_site_key TEXT, name TEXT, value TEXT, encrypted_value BLOB, path TEXT);",
    "INSERT INTO cookies VALUES ('.linear.app', '', 'sid', '', X'763131deadbeef001122334455667788', '/');",
    "INSERT INTO cookies VALUES ('www.notion.so', '', 'tok', '', X'763131deadbeef001122334455667788', '/');",
    "INSERT INTO cookies VALUES ('.chase.com', '', 'bank', '', X'763131deadbeef001122334455667788', '/');",
    "INSERT INTO cookies VALUES ('.1password.com', '', 'vault', '', X'763131deadbeef001122334455667788', '/');",
    "INSERT INTO cookies VALUES ('partitioned.example', 'https://top.example', 'p', '', X'763131deadbeef', '/');",
    "INSERT INTO cookies VALUES ('localhost', '', 'l', 'v', X'', '/');",
    "INSERT INTO cookies VALUES ('127.0.0.1', '', 'i', 'v', X'', '/');",
  ].join("\n");
  execFileSync("sqlite3", ["-bail", path.join(chromeDir, "Cookies")], { input: chromeSql });

  // Firefox DB with linear.app + figma.com + container + bank row.
  const ffRoot = path.join(home, ".mozilla/firefox");
  const ffProf = path.join(ffRoot, "e2e.default-release");
  fs.mkdirSync(ffProf, { recursive: true });
  fs.writeFileSync(
    path.join(ffRoot, "profiles.ini"),
    "[Profile0]\nName=default-release\nIsRelative=1\nPath=e2e.default-release\nDefault=1\n",
  );
  const ffSql = [
    "CREATE TABLE moz_cookies (originAttributes TEXT NOT NULL DEFAULT '', name TEXT, value TEXT, host TEXT, path TEXT);",
    "INSERT INTO moz_cookies VALUES ('', 'sid', 'canary-ff-value-never-shown', '.linear.app', '/');",
    "INSERT INTO moz_cookies VALUES ('', 'fig', 'canary-figma-value-never-shown', 'www.figma.com', '/');",
    "INSERT INTO moz_cookies VALUES ('^userContextId=1', 'c', 'x', 'container.example', '/');",
    "INSERT INTO moz_cookies VALUES ('', 'b', 'x', 'private-bank.example', '/');",
  ].join("\n");
  execFileSync("sqlite3", ["-bail", path.join(ffProf, "cookies.sqlite")], { input: ffSql });
}

test("cookies zero-decryption browser discovery picker and artifacts import parity", async ({ owner, world, browser }) => {
  test.setTimeout(180000);
  fs.mkdirSync(VERIFY_DIR, { recursive: true });

  const ws = machine(world, "workstation");
  seedBrowsers(ws.home);

  const run = async (args) => {
    const r = await mxtp(ws, args);
    expect(r.code, `mxtp ${args.join(" ")}\n${r.out}`).toBe(0);
    return r.out;
  };

  const { code } = await pairCode(owner);
  await run(["pair", world.url, code, "--machine", "workstation"]);

  await test.step("mxtp cookies discover reads local browser domains read-only with zero decryption", async () => {
    const raw = await run(["cookies", "discover", "--json"]);
    const parsed = JSON.parse(raw);
    expect(parsed.zero_decryption).toBe(true);
    const domains = parsed.domains.map((d) => d.domain);
    expect(domains).toEqual(["figma.com", "linear.app", "notion.so"]);
    const linear = parsed.domains.find((d) => d.domain === "linear.app");
    expect(linear.browsers).toEqual(["firefox", "chrome"]);
    for (const secret of ["canary-ff-value-never-shown", "canary-figma-value-never-shown", "chase.com", "1password.com", "private-bank.example", "partitioned.example", "container.example"]) {
      expect(raw).not.toContain(secret);
    }
  });

  await test.step("turn on Cookie Sync, opt in locally, and verify From your browsers picker + screenshots", async () => {
    await owner.goto("/cookies");
    await owner.getByRole("button", { name: "Turn on…" }).click();
    await owner.waitForURL((u) => u.pathname === "/cookies");
    await expect(owner.getByRole("heading", { name: "Machines", level: 2 })).toBeVisible();

    // Before local source consent, `mxtp run` reports ZERO discovered domains.
    await run(["run"]);
    await owner.goto("/cookies");
    await expect(owner.locator("#signin-discovered")).toBeHidden();

    // Enable local source consent and run a pass to report discovered domains.
    await run(["cookies", "enable", "--source"]);
    await run(["run"]);

    // Verify GET /api/admin/cookies/discovered via CLI token.
    const { token: cliToken } = await createCliToken(owner, "discover-check");
    const apiRes = await owner.request.get("/api/admin/cookies/discovered", {
      headers: { Authorization: `Bearer ${cliToken}` },
    });
    expect(apiRes.status()).toBe(200);
    const apiJson = await apiRes.json();
    expect(apiJson.enabled).toBe(true);
    expect(apiJson.domains.map((d) => d.domain)).toEqual(["figma.com", "linear.app", "notion.so"]);

    // Desktop Light screenshot + assertions.
    await owner.emulateMedia({ colorScheme: "light" });
    await owner.goto("/cookies");
    const discovered = owner.locator("#signin-discovered");
    await expect(discovered).toBeVisible();
    await expect(discovered.getByRole("heading", { name: "From your browsers", level: 2 })).toBeVisible();
    for (const d of ["figma.com", "linear.app", "notion.so"]) {
      await expect(discovered.locator(`li[data-discovered-row="${d}"]`)).toBeVisible();
    }
    const linearRow = discovered.locator('li[data-discovered-row="linear.app"]');
    await expect(linearRow).toContainText("workstation");
    await expect(linearRow).toContainText("Chrome");
    await expect(linearRow).toContainText("Firefox");
    const pageHtml = await owner.content();
    for (const excluded of ["chase.com", "1password.com", "private-bank.example", "canary-ff-value-never-shown"]) {
      expect(pageHtml).not.toContain(excluded);
    }
    await noSideScroll(owner);
    await owner.screenshot({
      path: path.join(VERIFY_DIR, "cookies-discover-desktop-light.png"),
      fullPage: true,
    });

    // Desktop Dark screenshot.
    await owner.emulateMedia({ colorScheme: "dark" });
    await owner.waitForTimeout(150);
    await noSideScroll(owner);
    await owner.screenshot({
      path: path.join(VERIFY_DIR, "cookies-discover-desktop-dark.png"),
      fullPage: true,
    });
    await owner.emulateMedia({ colorScheme: null });

    // Phone Dark screenshot (`390x844`, checking zero horizontal overflow & clean badge wrapping).
    await withContext(
      browser,
      {
        ...devices["Pixel 7"],
        baseURL: world.url,
        viewport: { width: 390, height: 844 },
        colorScheme: "dark",
        storageState: await owner.context().storageState(),
      },
      async ({ page: phone }) => {
        await phone.goto("/cookies");
        await expect(phone.locator("#signin-discovered")).toBeVisible();
        await noSideScroll(phone);
        await phone.screenshot({
          path: path.join(VERIFY_DIR, "cookies-discover-phone-dark.png"),
          fullPage: true,
        });
      },
    );

    // Signed-out visitor on `/cookies` sees Sign in to add CTA instead of Add buttons.
    await withContext(
      browser,
      { baseURL: world.url, viewport: { width: 1366, height: 900 }, colorScheme: "light" },
      async ({ page: guest }) => {
        await guest.goto("/cookies");
        await expect(guest.locator("#signin-discovered")).toBeVisible();
        const cta = guest.locator('#signin-discovered a[href="/signin?next=/cookies%23signin-discovered"]').first();
        await expect(cta).toBeVisible();
        await expect(cta).toHaveText("Sign in to add");
        await expect(guest.locator('#signin-discovered button[type="submit"]')).toHaveCount(0);
      },
    );

    // 1-click Add moves linear.app into the allowlist and removes it from From your browsers.
    const kept = owner.waitForResponse((r) => r.url().endsWith("/browser-signins/keep") && r.request().method() === "POST");
    await owner.locator('#signin-discovered li[data-discovered-row="linear.app"] button[type="submit"]').click();
    expect((await kept).ok()).toBe(true);
    await expect(owner.locator('#signin-discovered li[data-discovered-row="linear.app"]')).toHaveCount(0);
    await expect(owner.locator('#signin-domains li[data-row]', { hasText: "linear.app" })).toBeVisible();

    // Persistence across reload.
    await owner.reload();
    await expect(owner.locator('#signin-discovered li[data-discovered-row="linear.app"]')).toHaveCount(0);
    await expect(owner.locator('#signin-domains li[data-row]', { hasText: "linear.app" })).toBeVisible();
  });

  await test.step("artifacts: mxtp artifacts import alias and signed-out Sign in to publish CTA", async () => {
    // Enable Artifacts in Settings.
    await owner.goto("/settings#artifacts");
    const artSwitch = owner.locator("#artifacts").getByRole("switch", { name: /Artifacts/ });
    await artSwitch.click();
    await expect(artSwitch).toHaveAttribute("aria-checked", "true");
    await owner.goto("/artifacts");
    await expect(owner.locator("#publish")).toBeVisible();

    // Publish an HTML file via the new `mxtp artifacts import` CLI alias.
    const sampleHtml = path.join(ws.home, "report.html");
    fs.writeFileSync(sampleHtml, "<!doctype html><h1>Parity Report</h1><p>Imported via CLI alias.</p>");
    const out = await run(["artifacts", "import", sampleHtml, "--slug", "parity-report", "--title", "Parity Report"]);
    expect(out).toContain("Published parity-report v1");

    // Signed-out desktop light context on /artifacts sees Sign in to publish CTA + artifact list.
    await withContext(
      browser,
      { baseURL: world.url, viewport: { width: 1366, height: 900 }, colorScheme: "light" },
      async ({ page: guest }) => {
        await guest.goto("/artifacts");
        const cta = guest.locator('#publish a[href="/signin?next=/artifacts"]');
        await expect(cta).toBeVisible();
        await expect(cta).toHaveText("Sign in to publish");
        await expect(guest.locator("[data-art-drop]")).toHaveCount(0);
        await expect(guest.locator("#list")).toContainText("Parity Report");
        await noSideScroll(guest);
        await guest.screenshot({
          path: path.join(VERIFY_DIR, "artifacts-signed-out-desktop-light.png"),
          fullPage: true,
        });
      },
    );
  });
});
