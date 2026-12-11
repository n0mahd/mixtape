// Cookie sync end to end (decision 0110), with nothing faked: a throwaway hub, two real
// mxtp machines (a source whose HOME holds a real Firefox profile, and a sink), and a
// real headless Chromium started with --remote-debugging-port as the sink's browser. The
// owner drives /cookies in a real browser with a virtual passkey.
//
// The values are canaries. Only the kept one may travel, and only inside
// `POST /api/cookies/sync` (the source's push, the sink's answer); every other hub
// answer, page, drawer and file on the hub and the machines is searched for all four.
//
// The hub's own host here is `localhost` (public_url must be https, or http on localhost,
// and mxtp pairs only with the origin the hub names itself by). A `localhost` cookie
// is dropped on the source as IP-like before the host hard block is asked, so this journey
// proves it never leaves the source and can't be kept; the host block itself on a real
// name is covered by the client's and hub's Rust tests.

import { spawn, execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import zlib from "node:zlib";
import { chromium, devices } from "@playwright/test";
import { test, expect, shot, allowConsole, captureViewportSchemes, withContext } from "../../lib/owner.mjs";
import { freePort, machine } from "../../lib/world.mjs";
import { mxtp, pairCode } from "../../lib/distribute.mjs";
import { filesContaining } from "../../lib/security.mjs";
import { noSideScroll } from "../../lib/day.mjs";

test.use({ worldOptions: { tag: "cookies" } });

const HUB_HOST = "localhost";
const SITE = "example-canary.test";
const UNKEPT = "unkept.test";
const CANARY = "mixtape-canary-c00kie-e2e-9f2a";
const HOST_PREFIX_CANARY = "mixtape-canary-hostpfx-e2e-3b8e";
const UNKEPT_CANARY = "mixtape-canary-unkept-e2e-5a6f";
const HUB_CANARY = "mixtape-canary-hubhost-e2e-7d1c";
/** Values that must never leave the source machine at all. */
const NEVER_LEAVE = [HOST_PREFIX_CANARY, UNKEPT_CANARY, HUB_CANARY];
const ALL_CANARIES = [CANARY, ...NEVER_LEAVE];
const SHOTS = "/tmp/mixtape-cookies-screenshots";
const SYNC = "/api/cookies/sync";
const DESKTOP_UA_BASE = "Mozilla/5.0 AppleWebKit/605.1.15 (KHTML, like Gecko) Safari/605.1.15";
const desktopUa = (ver, clientId) => `${DESKTOP_UA_BASE} MixtapeDesktop/${ver}${clientId ? ` MixtapeClient/${clientId}` : ""}`;

async function lockSensitiveActions(owner) {
  await owner.goto("/settings#passkeys");
  await owner.locator("#passkey-lock").getByRole("button", { name: "Lock now" }).click();
  await expect(owner.locator("#passkey-lock")).toContainText("Locked — next sensitive action will ask for your passkey");
}

async function setPolicyMode(page, label) {
  await page.locator("#policy").getByRole("button", { name: label, exact: true }).click();
  await expect(page.locator("#policy button[aria-pressed='true']")).toHaveText(label);
}

async function shotLightDark(page, info, prefix, label, { reloadUrl } = {}) {
  for (const scheme of ["light", "dark"]) {
    await page.emulateMedia({ colorScheme: scheme });
    if (reloadUrl) await page.goto(reloadUrl);
    else if (scheme === "dark") await page.waitForTimeout(150);
    const file = path.join(SHOTS, `${prefix}-${scheme}.png`);
    await page.screenshot({ path: file, fullPage: true });
    await info.attach(`${label} ${scheme}`, { path: file, contentType: "image/png" });
  }
  await page.emulateMedia({ colorScheme: null });
}

/**
 * A real Firefox profile in `home`: `profiles.ini` and a `cookies.sqlite` the `sqlite3`
 * CLI writes in Firefox's own schema. Four cookies: the canary on the site the owner will
 * keep, a `__Host-mixtape` beside it (refused by name), one on a site never kept, and one
 * on the hub's own host (refused by host).
 */
function firefoxProfile(home) {
  const root = path.join(home, ".mozilla/firefox");
  const dir = path.join(root, "e2etest.default-release");
  fs.mkdirSync(dir, { recursive: true });
  fs.writeFileSync(
    path.join(root, "profiles.ini"),
    "[Profile0]\nName=default-release\nIsRelative=1\nPath=e2etest.default-release\nDefault=1\n\n[General]\nStartWithLastProfile=1\nVersion=2\n",
  );
  const expiry = Math.floor(Date.now() / 1000) + 30 * 86400;
  const now = Date.now() * 1000;
  // sameSite: 0 None, 1 Lax, 2 Strict. A host without a leading dot is host-only.
  const row = (name, value, host, sameSite) =>
    `INSERT INTO moz_cookies(originAttributes, name, value, host, path, expiry, lastAccessed, creationTime, isSecure, isHttpOnly, sameSite, rawSameSite) VALUES ('', '${name}', '${value}', '${host}', '/', ${expiry}, ${now}, ${now}, 1, 1, ${sameSite}, ${sameSite});`;
  const sql = [
    "CREATE TABLE moz_cookies (id INTEGER PRIMARY KEY, originAttributes TEXT NOT NULL DEFAULT '', name TEXT, value TEXT, host TEXT, path TEXT, expiry INTEGER, lastAccessed INTEGER, creationTime INTEGER, isSecure INTEGER, isHttpOnly INTEGER, inBrowserElement INTEGER DEFAULT 0, sameSite INTEGER DEFAULT 0, rawSameSite INTEGER DEFAULT 0, schemeMap INTEGER DEFAULT 0, isPartitionedAttributeSet INTEGER DEFAULT 0, CONSTRAINT moz_uniqueid UNIQUE (name, host, path, originAttributes));",
    row("session_canary", CANARY, SITE, 1),
    row("__Host-mixtape", HOST_PREFIX_CANARY, SITE, 2),
    row("unkept_session", UNKEPT_CANARY, `.${UNKEPT}`, 1),
    row("hub_session", HUB_CANARY, HUB_HOST, 1),
    "PRAGMA user_version = 14;",
  ].join("\n");
  execFileSync("sqlite3", ["-bail", path.join(dir, "cookies.sqlite")], { input: sql });
  return dir;
}

/** A real headless Chromium with DevTools on `port`: the sink machine's browser. */
async function startSinkBrowser(port, dataDir) {
  const exe = process.env.MIXTAPE_VERIFY_CHROMIUM || chromium.executablePath();
  const proc = spawn(
    exe,
    [
      "--headless=new",
      `--remote-debugging-port=${port}`,
      `--user-data-dir=${dataDir}`,
      "--no-first-run",
      "--no-default-browser-check",
      "--no-sandbox",
      "--disable-gpu",
      "--password-store=basic",
      "--use-mock-keychain",
      "about:blank",
    ],
    { stdio: ["ignore", "ignore", "pipe"] },
  );
  let err = "";
  proc.stderr.on("data", (d) => (err += d));
  const end = Date.now() + 20000;
  for (;;) {
    if (proc.exitCode !== null) throw new Error(`the sink's Chromium exited (${proc.exitCode}):\n${err}`);
    try {
      const r = await fetch(`http://127.0.0.1:${port}/json/version`);
      if (r.ok) break;
    } catch {
      // not up yet
    }
    if (Date.now() > end) throw new Error(`the sink's Chromium never answered on ${port}:\n${err}`);
    await new Promise((r) => setTimeout(r, 100));
  }
  return proc;
}

/** Every cookie the sink's real Chromium holds: `Storage.getCookies` on its browser target. */
async function browserCookies(port) {
  const v = await (await fetch(`http://127.0.0.1:${port}/json/version`)).json();
  const ws = new WebSocket(v.webSocketDebuggerUrl);
  await new Promise((resolve, reject) => {
    ws.onopen = resolve;
    ws.onerror = () => reject(new Error("the sink's DevTools WebSocket failed"));
  });
  try {
    const result = await new Promise((resolve, reject) => {
      ws.onmessage = (e) => {
        const m = JSON.parse(e.data);
        if (m.id !== 1) return;
        if (m.error) reject(new Error(m.error.message));
        else resolve(m.result);
      };
      ws.send(JSON.stringify({ id: 1, method: "Storage.getCookies" }));
    });
    return result.cookies;
  } finally {
    ws.close();
  }
}

/**
 * Listens on the world's proxy (the one door to the hub, as `tailscale serve` is) and keeps
 * every request and answer body, ungzipped, with its path.
 */
function tapProxy(world) {
  const seen = [];
  world.servers[0].on("request", (req, res) => {
    const entry = { method: req.method, url: req.url, req: [], res: [], enc: "" };
    seen.push(entry);
    req.on("data", (c) => entry.req.push(Buffer.from(c)));
    const write = res.write.bind(res);
    const endRes = res.end.bind(res);
    res.write = (chunk, ...rest) => {
      if (chunk) entry.res.push(Buffer.from(chunk));
      return write(chunk, ...rest);
    };
    res.end = (chunk, ...rest) => {
      if (chunk && typeof chunk !== "function") entry.res.push(Buffer.from(chunk));
      entry.enc = String(res.getHeader("content-encoding") ?? "");
      return endRes(chunk, ...rest);
    };
  });
  const text = (e) => {
    const raw = Buffer.concat(e.res);
    let body = raw;
    try {
      if (e.enc.includes("gzip")) body = zlib.gunzipSync(raw);
    } catch {
      body = raw;
    }
    return { req: Buffer.concat(e.req).toString("latin1"), res: body.toString("latin1") };
  };
  return { seen, text };
}

/** The `/cookies` row of one domain. */
const domainRow = (page, domain) => page.locator("#signin-domains li[data-row]", { has: page.locator(".row-name", { hasText: new RegExp(`^${domain.replace(/\./g, "\\.")}$`) }) });
/** The Machines row of one paired machine. */
const machineRow = (page, name) => page.locator("li[id^='signin-machine-']", { has: page.locator(".row-name", { hasText: name }) });

/** Opens a domain's row (its drawer loads metadata on open) and waits for the drawer. */
async function openDomain(page, domain) {
  const row = domainRow(page, domain);
  const details = row.locator("details.row");
  if (!(await details.evaluate((d) => d.open))) await row.locator("summary").first().click();
  await expect(details).toHaveAttribute("open", "");
  await expect(row.locator(".drawer[id^='cd-'] .drawer-later")).toHaveCount(0);
  return row;
}

// One journey drives both widths itself (desktop and phone screenshots).
test.skip(({ isMobile }) => isMobile, "the desktop project's journey takes the phone screenshots too");

test("cookies: off by default, turned on with a passkey, kept, injected into a real Chromium, revoked, off again", async ({ owner, auth, world, browser }, info) => {
  test.setTimeout(300000);
  fs.rmSync(SHOTS, { recursive: true, force: true });
  fs.mkdirSync(SHOTS, { recursive: true });
  const tap = tapProxy(world);
  const procs = [];
  try {
    // The machines: a source with a Firefox profile, a sink with a real Chromium.
    const source = machine(world, "cookie-source");
    const sink = machine(world, "cookie-sink");
    const profileDir = firefoxProfile(source.home);
    const cdpPort = await freePort();
    const sinkData = path.join(world.root, "sink-chromium");
    procs.push(await startSinkBrowser(cdpPort, sinkData));
    const outputs = [];
    const run = async (m, args) => {
      const r = await mxtp(m, args);
      outputs.push(`${m.name}$ mxtp ${args.join(" ")}\n${r.out}`);
      expect(r.code, `${m.name}: mxtp ${args.join(" ")}\n${r.out}`).toBe(0);
      return r.out;
    };
    for (const m of [source, sink]) {
      const { code } = await pairCode(owner);
      await run(m, ["pair", world.url, code, "--machine", m.name]);
    }
    const sinkCookies = () => browserCookies(cdpPort);
    expect(await sinkCookies(), "the sink's browser starts empty").toEqual([]);

    await test.step("off by default: no nav item, no Home tile, /cookies is one sheet", async () => {
      await owner.goto("/");
      await expect(owner.locator(".rail .nav a[href='/cookies']")).toHaveCount(0);
      await expect(owner.locator(".tiles a.tile[href='/cookies']")).toHaveCount(0);
      await owner.goto("/cookies");
      await expect(owner.getByRole("heading", { name: "Cookies are off", level: 2 })).toBeVisible();
      await expect(owner.locator("#signin-domains")).toHaveCount(0);
      await expect(owner.getByRole("button", { name: "Turn on…" })).toBeVisible();
      await shot(owner, "cookies are off");
    });

    await test.step("turn on with a fresh passkey tap (cookies_on)", async () => {
      // Fresh sign-in starts unlocked for sensitive actions; click Lock now in Settings so
      // turning Cookie sync on exercises a fresh passkey tap.
      await owner.goto("/settings#passkeys");
      await expect(owner.locator("#passkey-lock")).toContainText("Unlocked for sensitive actions (");
      await lockSensitiveActions(owner);
      await owner.goto("/cookies");

      const before = (await auth.credentials())[0].signCount;
      const confirm = owner.waitForResponse((r) => r.url().endsWith("/auth/confirm/finish") && r.ok());
      const start = owner.waitForRequest((r) => r.url().endsWith("/auth/confirm/start") && r.postData()?.includes('"cookies_on"'));
      await owner.getByRole("button", { name: "Turn on…" }).click();
      await start;
      await confirm;
      await owner.waitForURL((u) => u.pathname === "/cookies");
      await expect(owner.getByRole("heading", { name: "Machines", level: 2 })).toBeVisible();
      expect((await auth.credentials())[0].signCount, "the passkey signed the confirmation").toBeGreaterThan(before);

      // Nav: Cookies sits in the primary striped section right after MCP, before the Machines
      // divider, wearing the 5th stripe (cyan).
      const navItems = owner.locator(".rail .nav > li");
      const hrefs = await navItems.locator("a").evaluateAll((as) => as.map((a) => a.getAttribute("href")));
      const at = hrefs.indexOf("/cookies");
      expect(at, `nav: ${hrefs.join(" ")}`).toBeGreaterThan(0);
      expect(hrefs[at - 1]).toBe("/mcp");
      expect(hrefs[at + 1]).toBe("/machines");
      const item = navItems.nth(at);
      await expect(item).not.toHaveClass(/nav-sep/);
      await expect(navItems.nth(at + 1)).toHaveClass(/nav-sep/);
      expect(await owner.locator(".rail .nav > li.nav-sep").count(), "two dividers: Board and Machines").toBe(2);
      expect(await item.locator(".stripe").getAttribute("class")).toBe("stripe stripe-cookies");
      const striped = await owner.locator(".rail .nav .stripe[class*='stripe-']").count();
      expect(striped, "seven striped sections when Board and Cookies are on and Subagents is off").toBe(7);

      await owner.goto("/");
      const tile = owner.locator(".tiles a.tile[href='/cookies']");
      await expect(tile).not.toHaveClass(/unstriped/);
      await expect(tile.locator(".stripe-bar")).toHaveClass(/stripe-cookies/);
      await expect(tile.locator(".label")).toHaveText("Cookies");
      await shot(owner, "home with the cookies tile");
    });

    await test.step("roles set before local consent show actionable hints, Copy button, and desktop-only This machine controls", async () => {
      await owner.goto("/cookies");
      for (const [name, role] of [
        ["cookie-source", "Shares sign-ins"],
        ["cookie-sink", "Receives sign-ins"],
      ]) {
        const row = machineRow(owner, name);
        const saved = owner.waitForResponse((r) => /\/(?:cookies|browser-signins)\/machines\/[^/]+\/role$/.test(r.url()) && r.request().method() === "POST");
        await row.getByRole("button", { name: role, exact: true }).click();
        await expect(machineRow(owner, name).getByRole("button", { name: role, exact: true })).toHaveAttribute("aria-pressed", "true");
        expect((await saved).ok()).toBe(true);
      }
      await owner.reload();
      const src = machineRow(owner, "cookie-source");
      const snk = machineRow(owner, "cookie-sink");
      const sourceId = (await src.getAttribute("id")).replace(/^signin-machine-/, "");
      const sinkId = (await snk.getAttribute("id")).replace(/^signin-machine-/, "");
      await expect(src.locator(".signin-hint")).toContainText("Open Mixtape Desktop on cookie-source → This machine → Share this browser");
      await expect(src.locator(".signin-hint details.cli-disclosure")).not.toHaveAttribute("open", "");
      await src.locator(".signin-hint details.cli-disclosure summary").click();
      await expect(src.locator(".signin-hint")).toContainText("mxtp cookies enable --source");
      await expect(src.locator(".signin-hint button[data-copy]")).toBeVisible();
      await expect(snk.locator(".signin-hint")).toContainText("Open Mixtape Desktop on cookie-sink → This machine → Open synced browser");
      await expect(snk.locator(".signin-hint details.cli-disclosure")).not.toHaveAttribute("open", "");
      await snk.locator(".signin-hint details.cli-disclosure summary").click();
      await expect(snk.locator(".signin-hint")).toContainText("mxtp cookies launch");
      await expect(snk.locator(".signin-hint")).not.toContainText("mxtp cookies enable --sink");
      await expect(snk.locator(".signin-hint button[data-copy]")).toBeVisible();
      await expect(snk.locator(".consent-mark")).toHaveText(["Receiving sign-ins"]);
      // Regular browser hides desktop-only "This machine" links and never renders desktop quick actions.
      await expect(owner.locator(".rail-foot a[href='/_desktop/this-machine']")).toBeHidden();
      await expect(owner.locator("a[href='/_desktop/this-machine#browser-signins']")).toHaveCount(0);
      await shot(owner, "readiness hints before local consent");

      // Desktop app UA matrix: MixtapeDesktop/1 hides links (with 200 fallback); MixtapeDesktop/2
      // shows "This machine" and scopes local action buttons strictly to the matching MixtapeClient/<id>.
      const cookies = await owner.context().cookies();
      const desktopCases = [
        {
          ua: desktopUa(1, sourceId),
          railVisible: false,
          actionRow: null,
          extra: async (p) => {
            const fallback = await p.goto("/_desktop/this-machine");
            expect(fallback?.status()).toBe(200);
            await expect(p.getByText("Open This machine")).toBeVisible();
            await expect(p.locator("body")).not.toContainText("mxtp cookies enable --sink");
          },
        },
        {
          ua: desktopUa(2, sourceId),
          railVisible: true,
          actionRow: "cookie-source",
          actionText: "Share sign-ins from this machine",
          otherRow: "cookie-sink",
          extra: async (p) => {
            await noSideScroll(p);
            await shotLightDark(p, info, "cookies-desktop-app-hints", "cookies desktop app hints", { reloadUrl: "/cookies" });
          },
        },
        {
          ua: desktopUa(2, sinkId),
          railVisible: true,
          actionRow: "cookie-sink",
          actionText: "Open synced browser",
          otherRow: "cookie-source",
          extra: async (p) => {
            await expect(machineRow(p, "cookie-source").locator(".signin-hint")).toContainText(
              "Open Mixtape Desktop on cookie-source → This machine → Share this browser",
            );
          },
        },
        {
          ua: desktopUa(2),
          railVisible: true,
          actionRow: null,
          extra: async (p) => {
            await expect(machineRow(p, "cookie-source").locator(".signin-hint")).toContainText(
              "Open Mixtape Desktop on cookie-source → This machine → Share this browser",
            );
          },
        },
      ];
      for (const tc of desktopCases) {
        await withContext(browser, { baseURL: world.url, viewport: { width: 1366, height: 900 }, userAgent: tc.ua, cookies }, async ({ page: p }) => {
          await p.goto("/cookies");
          const rail = p.locator(".rail-foot a[href='/_desktop/this-machine']");
          if (tc.railVisible) await expect(rail).toBeVisible();
          else await expect(rail).toBeHidden();
          if (tc.actionRow) {
            const btn = machineRow(p, tc.actionRow).locator("a[href='/_desktop/this-machine#browser-signins']");
            await expect(btn).toBeVisible();
            await expect(btn).toHaveText(tc.actionText);
            await expect(machineRow(p, tc.otherRow).locator("a[href='/_desktop/this-machine#browser-signins']")).toHaveCount(0);
            await expect(p.locator("a[href='/_desktop/this-machine#browser-signins']")).toHaveCount(1);
          } else {
            await expect(p.locator("a[href='/_desktop/this-machine#browser-signins']")).toHaveCount(0);
          }
          await tc.extra(p);
        });
      }
      // Phone width readiness hints: check no horizontal overflow and capture screenshot.
      await withContext(
        browser,
        { ...devices["Pixel 7"], baseURL: world.url, viewport: { width: 390, height: 844 }, storageState: await owner.context().storageState() },
        async ({ page: ppage }) => {
          await ppage.goto("/cookies");
          await expect(machineRow(ppage, "cookie-source").locator(".signin-hint")).toBeVisible();
          await noSideScroll(ppage);
          const file = path.join(SHOTS, "cookies-phone-hints-light.png");
          await ppage.screenshot({ path: file, fullPage: true });
          await info.attach("cookies phone hints light", { path: file, contentType: "image/png" });
        },
      );
    });

    await test.step("source agrees locally; hub-controlled sink connects without local sink consent", async () => {
      const said = await run(source, ["cookies", "enable", "--source", "--browser", "firefox"]);
      expect(said).toContain("may now send its browser's cookies");
      // Configure only the test CDP port on sink (leaving local consent.sink = false) to prove
      // hub-controlled sinks receive cookies without local --sink consent.
      fs.appendFileSync(path.join(sink.home, ".config/mixtape/client.toml"), `\n[cookies]\ncdp-port = ${cdpPort}\n`);
      await run(source, ["cookies", "sync"]);
      await run(sink, ["cookies", "sync"]);
    });

    await test.step("after source consent and sink sync, badges update cleanly and hints clear", async () => {
      await owner.goto("/cookies");
      const src = machineRow(owner, "cookie-source");
      const snk = machineRow(owner, "cookie-sink");
      await expect(src.getByRole("button", { name: "Shares sign-ins", exact: true })).toHaveAttribute("aria-pressed", "true");
      await expect(snk.getByRole("button", { name: "Receives sign-ins", exact: true })).toHaveAttribute("aria-pressed", "true");
      // Source shows local consent checkmark; Sink shows hub-active badge (no stale Sink ✓/—).
      await expect(src.locator(".consent-mark")).toHaveText(["Shares sign-ins ✓"]);
      await expect(snk.locator(".consent-mark")).toHaveText(["Receiving sign-ins"]);
      await expect(src.locator(".signin-hint")).toHaveCount(0);
      await expect(snk.locator(".signin-hint")).toHaveCount(0);
      await shot(owner, "roles set: consent marks");
    });

    await test.step("strict Allowlist privacy: nothing unkept leaves the source or appears on Home", async () => {
      const out = await run(source, ["cookies", "sync"]);
      expect(out, "nothing is kept yet, so no value is sent").not.toContain("Cookies: sent");
      await run(sink, ["cookies", "sync"]);
      await owner.goto("/cookies");
      for (const d of [SITE, UNKEPT, HUB_HOST]) {
        await expect(domainRow(owner, d), `${d} must not appear while Allowlist is empty`).toHaveCount(0);
      }
      await expect(owner.locator("#signin-domains .empty")).toContainText("In Only allowed sites mode, nothing is read from your browsers until you add a website above.");
      await expect(owner.locator("fieldset.tabs label.tab", { hasText: "Not synced" })).toHaveCount(0);
      // The hub's host is shown locked in Policy.
      await expect(owner.locator("#policy .chip.locked")).toHaveText(HUB_HOST);

      await owner.goto("/");
      await expect(owner.locator("a[href='/cookies?show=new']")).toHaveCount(0);
      await expect(owner.getByText(/new domains? seen/)).toHaveCount(0);
    });

    await test.step("the hub's own host can't be kept", async () => {
      allowConsole(owner, /status of 400/);
      await owner.goto("/cookies");
      const r = await owner.evaluate(async (domain) => {
        const csrf = document.querySelector('meta[name="mixtape-csrf"]').content;
        const res = await fetch("/cookies/keep", {
          method: "POST",
          headers: { Accept: "application/json", "Content-Type": "application/x-www-form-urlencoded" },
          body: new URLSearchParams({ csrf, domain }).toString(),
        });
        return { status: res.status, body: await res.text() };
      }, HUB_HOST);
      expect(r.status, r.body).toBe(400);
      await owner.reload();
      await expect(domainRow(owner, HUB_HOST)).toHaveCount(0);
    });

    await test.step("Add and keep the site; the source sends it, the sink injects it into real Chromium", async () => {
      await owner.goto("/cookies");
      const addForm = owner.locator("#signin-domains form.signin-add");
      await addForm.locator("input[name='domain']").fill(SITE);
      await addForm.getByRole("button", { name: "Allow website" }).click();
      await expect(domainRow(owner, SITE).locator(".chip.status")).toHaveText("Synced");
      await expect(domainRow(owner, UNKEPT)).toHaveCount(0);
      await expect(owner.locator("fieldset.tabs label.tab", { hasText: "Synced (1)" })).toBeVisible();
      await expect(owner.locator("fieldset.tabs label.tab", { hasText: "Not synced" })).toHaveCount(0);

      const sent = await run(source, ["cookies", "sync"]);
      expect(sent).toMatch(/Cookies: sent 1 for 1 site \(the hub kept 1, dropped 0\)\./);
      const injected = await run(sink, ["cookies", "sync"]);
      expect(injected).toMatch(/Cookies: injected 1 into .*, removed 0\./);

      const jar = await sinkCookies();
      const canary = jar.find((c) => c.name === "session_canary");
      expect(canary, JSON.stringify(jar.map((c) => `${c.domain}/${c.name}`))).toBeTruthy();
      expect(canary.value).toBe(CANARY);
      expect(canary.domain.replace(/^\./, "")).toBe(SITE);
      expect(canary.httpOnly).toBe(true);
      expect(canary.secure).toBe(true);
      expect(canary.sameSite).toBe("Lax");
      for (const c of jar) {
        expect(c.name, "__Host-mixtape is refused by name").not.toBe("__Host-mixtape");
        expect(c.domain.replace(/^\./, ""), `${c.name} on ${c.domain}`).not.toBe(UNKEPT);
        expect(c.domain.replace(/^\./, ""), `${c.name} on ${c.domain}`).not.toBe(HUB_HOST);
        expect(NEVER_LEAVE).not.toContain(c.value);
      }
      expect(jar.map((c) => c.name)).toEqual(["session_canary"]);
    });

    await test.step("the drawer shows names and flags, never a value", async () => {
      await owner.goto("/cookies");
      const row = await openDomain(owner, SITE);
      const drawer = row.locator(".drawer[id^='cd-']");
      const cookieRow = drawer.locator("table.signin-table tbody tr");
      await expect(cookieRow).toHaveCount(1);
      await expect(cookieRow.locator("td").first()).toHaveText("session_canary");
      await expect(cookieRow.locator(".chip-name")).toHaveText(["HttpOnly", "Secure", "SameSite=Lax"]);
      await expect(cookieRow.locator("td").nth(2)).toHaveText(/^in (29|30) days$/);
      await expect(drawer).not.toContainText("__Host-mixtape");
      const drawerHtml = await drawer.innerHTML();
      const html = await owner.content();
      const text = await owner.locator("body").innerText();
      for (const v of ALL_CANARIES) {
        expect(drawerHtml).not.toContain(v);
        expect(html).not.toContain(v);
        expect(text).not.toContain(v);
      }
      // The drawer's own answer, fetched as the page does.
      const fragment = await owner.evaluate(async (d) => (await fetch(`/cookies/d/${d}/drawer`)).text(), SITE);
      expect(fragment).toContain("session_canary");
      for (const v of ALL_CANARIES) expect(fragment).not.toContain(v);
      await shot(owner, "drawer: metadata only");
    });

    await test.step("the live filter: defaults to Kept when kept sites exist, and q/show work", async () => {
      await owner.goto("/cookies");
      const rows = owner.locator("#signin-domains li[data-row]");
      await expect(rows).toHaveCount(1);
      await expect(rows.first().locator(".row-name")).toHaveText(SITE);
      await expect(owner.locator("fieldset.tabs label.tab", { hasText: "Not synced" })).toHaveCount(0);
      const filterCases = [
        { act: () => owner.locator("fieldset.tabs label.tab", { hasText: "All" }).click(), count: 1 },
        { act: () => owner.locator("#signin-search").fill("example-canary"), count: 1, first: SITE, url: /q=example-canary/ },
        { act: () => owner.locator("#signin-search").fill(UNKEPT), count: 0, empty: "No domains match." },
        { act: () => owner.locator("#signin-search").fill(""), count: 1 },
        { act: () => owner.locator("fieldset.tabs label.tab", { hasText: "Synced" }).click(), count: 1, first: SITE, url: /show=kept/ },
        { act: () => owner.locator("fieldset.tabs label.tab", { hasText: "Blocked" }).click(), count: 0, empty: "No domains match.", url: /show=revoked/ },
        // A filter by cookie name finds its domain.
        { act: () => owner.goto("/cookies?q=session_canary&show=all"), count: 1, first: SITE },
      ];
      for (const tc of filterCases) {
        await tc.act();
        await expect(rows).toHaveCount(tc.count);
        if (tc.first) await expect(rows.first().locator(".row-name")).toHaveText(tc.first);
        if (tc.empty) await expect(owner.locator("#signin-domains .empty")).toHaveText(tc.empty);
        if (tc.url) await expect(owner).toHaveURL(tc.url);
      }
    });

    await test.step("desktop app Blocklist confirmation hands off cleanly with context, then stays verified for 24h", async () => {
      await withContext(browser, { baseURL: world.url, viewport: { width: 1366, height: 900 }, userAgent: desktopUa(2) }, async ({ page: dpage }) => {
        // Sign in a fresh desktop session (browser approval tap unlocks sensitive actions
        // across both browser and Mixtape Desktop immediately).
        await dpage.goto("/signin?next=%2Fcookies");
        const signInPopup = dpage.waitForEvent("popup");
        await dpage.getByRole("button", { name: "Sign in through your browser" }).click();
        await (await signInPopup).close();
        const signInApprove = await dpage.locator("[data-handoff]").getByRole("link", { name: "Open it again" }).getAttribute("href");
        await owner.goto(signInApprove);
        await owner.getByRole("button", { name: "Approve with a passkey" }).click();
        await expect(owner.locator(".signin-lede")).toContainText("Approved");
        await dpage.waitForURL(/\/cookies$/);

        // Fresh desktop sign-in is already unlocked: switching to All except blocked completes
        // directly with no browser hand-off.
        await setPolicyMode(dpage, "All except blocked");
        await expect(dpage.locator("#policy [data-handoff]")).toHaveCount(0);
        await setPolicyMode(dpage, "Only allowed sites");

        // Lock sensitive-action verification from the owner's browser so Desktop must hand off.
        await lockSensitiveActions(owner);

        let unexpectedPopup = false;
        dpage.on("popup", () => { unexpectedPopup = true; });
        await dpage.locator("#policy").getByRole("button", { name: "All except blocked", exact: true }).click();
        const handoff = dpage.locator("#policy [data-handoff]");
        await expect(handoff).toBeVisible();
        await expect(handoff).toContainText("Needs a passkey tap in your browser");
        expect(unexpectedPopup, "clicking All except blocked does not steal focus to the browser unannounced").toBe(false);
        const code = (await handoff.locator("code").textContent()).trim();
        expect(code).toMatch(/^\d{3} \d{3}$/);
        const approveHref = await handoff.getByRole("link", { name: "Confirm in browser" }).getAttribute("href");
        expect(approveHref).toMatch(/\/auth\/app\/confirm\//);

        await shotLightDark(dpage, info, "cookies-desktop-confirm-handoff", "cookies desktop confirm handoff");

        // Open the dedicated confirmation page in the owner's passkey-capable browser.
        await owner.goto(approveHref);
        await expect(owner.locator(".confirm-summary")).toContainText("All except blocked mode");
        await expect(owner.locator(".app-code")).toHaveText(code);
        await expect(owner.locator(".confirm")).toContainText("24 hours");
        await shotLightDark(owner, info, "cookies-browser-confirm-action", "cookies browser confirm action");

        await owner.getByRole("button", { name: "Approve with a passkey" }).click();
        await expect(owner.locator(".signin-lede")).toContainText("Approved");

        // The desktop app receives the grant and finishes switching to All except blocked automatically.
        await expect(dpage.locator("#policy button[aria-pressed='true']")).toHaveText("All except blocked", { timeout: 10_000 });
        await setPolicyMode(dpage, "Only allowed sites");
        // Second sensitive action in the desktop app within 24h completes directly with no browser hand-off.
        await setPolicyMode(dpage, "All except blocked");
        await expect(dpage.locator("#policy [data-handoff]")).toHaveCount(0);
        await setPolicyMode(dpage, "Only allowed sites");
      });
    });

    await test.step("screenshots: desktop and phone, light and dark", async () => {
      await captureViewportSchemes(owner, browser, world, info, {
        dir: SHOTS,
        views: [
          {
            name: "cookies",
            url: "/cookies",
            afterGoto: async (page) => {
              await openDomain(page, SITE);
              await expect(page.locator("#signin-domains table.signin-table")).toBeVisible();
            },
          },
          { name: "home", url: "/" },
        ],
      });
    });

    await test.step("Revoke says the session stays valid, and the sink really deletes the cookie", async () => {
      await owner.goto("/cookies");
      const row = await openDomain(owner, SITE);
      await row.locator("details.confirm-remove > summary").click();
      const box = row.locator("form.confirm-box");
      await expect(box.locator(".confirm-text")).toHaveText(
        `Removes it from Mixtape and your agent machines' browsers. The session stays valid at ${SITE} until you sign out there.`,
      );
      await shot(owner, "revoke: the honest confirm");
      await box.getByRole("button", { name: "Block", exact: true }).click();
      await expect(domainRow(owner, SITE).locator(".chip.status")).toHaveText("Blocked");

      const out = await run(sink, ["cookies", "sync"]);
      expect(out).toMatch(/Cookies: injected 0 into .*, removed 1\./);
      expect((await sinkCookies()).map((c) => c.name), "session_canary was deleted from the real browser").toEqual([]);
      await run(source, ["cookies", "sync"]);
      await owner.goto("/cookies?show=revoked");
      await expect(owner.locator("#signin-domains li[data-row]")).toHaveCount(1);
    });

    await test.step("Keep again, then Revoke all with a fresh tap (cookies_revoke_all)", async () => {
      await owner.goto("/cookies");
      const row = await openDomain(owner, SITE);
      await row.getByRole("button", { name: `Allow ${SITE}` }).click();
      await expect(domainRow(owner, SITE).locator(".chip.status")).toHaveText("Synced");
      expect(await run(source, ["cookies", "sync"])).toContain("Cookies: sent 1 for 1 site");
      expect(await run(sink, ["cookies", "sync"])).toMatch(/injected 1 into/);
      expect((await sinkCookies()).find((c) => c.name === "session_canary")?.value).toBe(CANARY);

      await owner.goto("/cookies");
      const start = owner.waitForRequest((r) => r.url().endsWith("/auth/confirm/start") && r.postData()?.includes('"cookies_revoke_all"'));
      const before = (await auth.credentials())[0].signCount;
      await owner.getByRole("button", { name: "Revoke all…" }).click();
      await start;
      await owner.waitForURL((u) => u.pathname === "/cookies");
      await expect(domainRow(owner, SITE).locator(".chip.status")).toHaveText("Blocked");
      // Already re-verified within 24 hours from turning cookies on: no second passkey tap needed.
      expect((await auth.credentials())[0].signCount).toBe(before);
      const vault = path.join(world.state, "cookies/vault");
      expect(fs.existsSync(vault) ? fs.readdirSync(vault).filter((f) => f.endsWith(".age")) : [], "the vault is empty").toEqual([]);

      expect(await run(sink, ["cookies", "sync"])).toMatch(/removed 1\./);
      expect(await sinkCookies(), "Revoke all removed it from the real browser").toEqual([]);
    });

    await test.step("allow a website by URL directly on /cookies (stripping www.), then remove it cleanly", async () => {
      await owner.goto("/cookies");
      const addForm = owner.locator("#signin-domains form.signin-add");
      await addForm.locator("input[name='domain']").fill("https://www.Linear.App/team/inbox");
      await addForm.getByRole("button", { name: "Allow website" }).click();
      await expect(domainRow(owner, "linear.app").locator(".chip.status")).toHaveText("Synced");
      await expect(owner.locator("#page-totals")).toHaveText("1 domain · 0 cookies");
      await expect(domainRow(owner, "linear.app")).toContainText("Waiting for sharing browser to sync");
      await expect(addForm.locator("input[name='domain']")).toHaveValue("");
      const row = await openDomain(owner, "linear.app");
      await row.getByRole("button", { name: "Remove linear.app" }).click();
      await expect(domainRow(owner, "linear.app")).toHaveCount(0);
      await expect(owner.locator("#page-totals")).toHaveText("0 domains · 0 cookies");
    });

    await test.step("blocking a website works via secondary Block button, Blocked tab, and All except blocked mode", async () => {
      // Secondary Block button in Only allowed sites mode uses formaction via optimistic.js.
      await owner.goto("/cookies");
      const addForm = owner.locator("#signin-domains form.signin-add");
      await addForm.locator("input[name='domain']").fill("https://www.bank-allowlist.example/login");
      await addForm.getByRole("button", { name: "Block", exact: true }).click();
      await expect(domainRow(owner, "bank-allowlist.example").locator(".chip.status")).toHaveText("Blocked");
      await expect(owner.locator("#page-totals")).toHaveText("0 domains · 0 cookies");

      // Switching to the Blocked tab updates the form to Block website (Enter submits block).
      await owner.locator("fieldset.tabs label.tab", { hasText: "Blocked" }).click();
      await expect(owner).toHaveURL(/show=revoked/);
      await expect(addForm.getByRole("button", { name: "Block website" })).toBeVisible();
      await addForm.locator("input[name='domain']").fill("https://www.bank-tab.example/auth");
      await addForm.locator("input[name='domain']").press("Enter");
      await expect(domainRow(owner, "bank-tab.example").locator(".chip.status")).toHaveText("Blocked");

      // Switching to All except blocked mode defaults the form to Block website on all tabs.
      await setPolicyMode(owner, "All except blocked");
      await expect(addForm.getByRole("button", { name: "Block website" })).toBeVisible();
      await addForm.locator("input[name='domain']").fill("https://www.bank-mode.example/dashboard");
      await addForm.getByRole("button", { name: "Block website" }).click();
      await expect(domainRow(owner, "bank-mode.example").locator(".chip.status")).toHaveText("Blocked");

      // Switching back to Only allowed sites restores Allow website + Block.
      await setPolicyMode(owner, "Only allowed sites");
      await expect(addForm.getByRole("button", { name: "Allow website" })).toBeVisible();
      await expect(addForm.getByRole("button", { name: "Block", exact: true })).toBeVisible();

      // Clean up the test block rules.
      await owner.goto("/cookies?show=revoked");
      for (const d of ["bank-allowlist.example", "bank-tab.example", "bank-mode.example"]) {
        const row = await openDomain(owner, d);
        await row.getByRole("button", { name: `Remove ${d}` }).click();
        await expect(domainRow(owner, d)).toHaveCount(0);
      }
    });

    await test.step("turning off needs no tap, empties the vault and the sink's browser", async () => {
      // Kept and injected once more, so turning off has something to take back.
      await owner.goto("/cookies");
      const row = await openDomain(owner, SITE);
      await row.getByRole("button", { name: `Allow ${SITE}` }).click();
      await expect(domainRow(owner, SITE).locator(".chip.status")).toHaveText("Synced");
      await run(source, ["cookies", "sync"]);
      await run(sink, ["cookies", "sync"]);
      expect((await sinkCookies()).map((c) => c.name)).toEqual(["session_canary"]);
      const vault = path.join(world.state, "cookies/vault");
      expect(fs.readdirSync(vault).filter((f) => f.endsWith(".age")).length).toBe(1);

      // A passkey prompt now would fail: off must not ask for one.
      await auth.refuse(true);
      let asked = false;
      owner.on("request", (r) => {
        if (r.url().includes("/auth/confirm/")) asked = true;
      });
      await owner.goto("/settings#browser-signins");
      const toggle = owner.locator("#browser-signins").getByRole("switch", { name: /Sync browser sign-ins/ });
      await expect(toggle).toHaveAttribute("aria-checked", "true");
      await toggle.click();
      await expect(owner.locator("#browser-signins").getByRole("switch", { name: /Sync browser sign-ins/ })).toHaveAttribute("aria-checked", "false");
      expect(asked, "no passkey ceremony to turn off").toBe(false);
      await auth.refuse(false);

      expect(fs.readdirSync(vault).filter((f) => f.endsWith(".age")), "the vault is purged").toEqual([]);
      await expect(owner.locator(".rail .nav a[href='/cookies']")).toHaveCount(0);
      await owner.goto("/");
      await expect(owner.locator(".tiles a.tile[href='/cookies']")).toHaveCount(0);
      await expect(owner.getByText(/new domains? seen on/)).toHaveCount(0);
      await owner.goto("/cookies");
      await expect(owner.getByRole("heading", { name: "Cookies are off", level: 2 })).toBeVisible();
      await shot(owner, "off again");

      const out = await run(sink, ["cookies", "sync"]);
      expect(out).toMatch(/removed 1\./);
      expect(await sinkCookies(), "off removed every injected cookie from the real browser").toEqual([]);
      const status = JSON.parse(await run(sink, ["cookies", "status", "--json"]));
      expect(status.hub.enabled).toBe(false);
      expect(status.sink.injected).toBe(0);
    });

    await test.step("no value anywhere it shouldn't be", async () => {
      // Every hub answer and request through the one door: only the sync route carries
      // the kept value; the other three never left the source at all.
      expect(tap.seen.length).toBeGreaterThan(20);
      let pushed = 0;
      let answered = 0;
      for (const e of tap.seen) {
        const { req, res } = tap.text(e);
        const route = e.url.split("?")[0];
        for (const v of NEVER_LEAVE) {
          expect(req, `${e.method} ${e.url} request`).not.toContain(v);
          expect(res, `${e.method} ${e.url} answer`).not.toContain(v);
        }
        if (route === SYNC) {
          if (req.includes(CANARY)) pushed++;
          if (res.includes(CANARY)) answered++;
        } else {
          expect(req, `${e.method} ${e.url} request`).not.toContain(CANARY);
          expect(res, `${e.method} ${e.url} answer`).not.toContain(CANARY);
        }
      }
      expect(pushed, "the source pushed the kept value").toBeGreaterThanOrEqual(1);
      expect(answered, "the sink was answered with it").toBeGreaterThanOrEqual(1);

      // Nothing the hub or the machines wrote holds a value in the clear: index.json, the
      // vault's names, logs, client state. Only the source's own Firefox profile and the
      // sink's own browser hold them.
      const hits = filesContaining(world.root, ALL_CANARIES, [profileDir, sinkData, path.join(world.root, "video")]);
      expect(hits).toEqual([]);
      for (const o of outputs) for (const v of ALL_CANARIES) expect(o).not.toContain(v);
    });

  } finally {
    for (const p of procs) if (p.exitCode === null) p.kill("SIGKILL");
  }
});
