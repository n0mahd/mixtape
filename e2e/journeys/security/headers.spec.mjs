// Headers: every response carries the hub's strict CSP and the other headers
// security_headers() in crates/mixtape-web/src/lib.rs promises, and no served HTML holds
// inline script, inline handlers or inline style that the CSP would have to allow. Built-in
// files are versioned and cached for good; pages are compressed only for the hub's own
// pages, never where a one-time secret or a stream is, and their CSRF token is masked
// afresh in every answer (decision "Immutable static assets, BREACH-gated compression, SVG
// sprites, lazy drawers, and POST fragment settles").

import http from "node:http";
import { test, expect, shot } from "../../lib/owner.mjs";
import { ownerSecrets, request, sessionCookieHeader } from "../../lib/security.mjs";
import { agentsOnHub } from "../../lib/library.mjs";

// Claude Code on the hub, so pages draw agent marks from the sprite.
test.use({ worldOptions: { label: "headers", seedWith: (world) => agentsOnHub(world, ".claude") } });

const CSP =
  "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self' data:; " +
  "connect-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'";

const pages = [
  "/", "/skills", "/skills/private/deploy", "/skills/public/review", "/skills/shop/stock",
  "/instructions", "/instructions/global/AGENTS.md", "/instructions/shop/AGENTS.md",
  "/memory", "/memory/user-tz", "/hooks", "/mcp", "/machines", "/settings", "/signin",
  "/skills/private/deploy/edit", "/memory/user-tz/edit", "/instructions/global/AGENTS.md/edit",
];
// Everything else a GET can reach, including redirects and errors.
const others = ["/releases", "/install", "/install/mxtp", "/setup/0000", "/no-such-page", "/static/mixtape.css", "/static/mixtape.js", "/static/fonts/inter.woff2", "/sw.js", "/static/manifest.webmanifest"];

function expectHeaders(res, p) {
  const h = res.headers;
  expect(h["content-security-policy"], p).toBe(CSP);
  expect(h["x-content-type-options"], p).toBe("nosniff");
  expect(h["x-frame-options"], p).toBe("DENY");
  expect(h["referrer-policy"], p).toBe("same-origin");
  expect(h["cross-origin-opener-policy"], p).toBe("same-origin");
  expect(h["cross-origin-resource-policy"], p).toBe("same-origin");
  // E2E hubs run on plain http://localhost where HSTS is intentionally omitted;
  // HTTPS hubs emit `max-age=31536000` (covered by Rust unit/integration tests).
  expect(h["strict-transport-security"], p).toBeUndefined();
  expect(h["permissions-policy"], p).toBe("camera=(), microphone=(), geolocation=(), interest-cohort=()");
  // Built-in files set their own caching (see the static files test below).
  if (p === "/sw.js") expect(h["cache-control"], p).toBe("no-cache");
  else if (!p.startsWith("/static/")) expect(h["cache-control"], p).toBe("no-store");
}

function expectNoInline(html, p) {
  const tags = html.match(/<[a-zA-Z][^>]*>/g) ?? [];
  expect(tags.filter((t) => /^<script\b/i.test(t) && !/\bsrc=/i.test(t)), `${p}: inline <script>`).toEqual([]);
  expect(tags.filter((t) => /\son[a-z]+\s*=/i.test(t)), `${p}: on*= handlers`).toEqual([]);
  expect(tags.filter((t) => /\sstyle\s*=/i.test(t)), `${p}: style= attributes`).toEqual([]);
  expect(html, `${p}: <style> blocks`).not.toMatch(/<style\b/i);
  expect(html, `${p}: javascript: URLs`).not.toMatch(/(href|src|action)\s*=\s*["']?\s*javascript:/i);
  for (const src of html.match(/<script[^>]*\bsrc="([^"]+)"/g) ?? []) expect(src, p).toMatch(/src="\/static\//);
}

test("every page, signed in and signed out, carries the headers and no inline script", async ({ owner, world }) => {
  const { cookie } = await ownerSecrets(owner);
  for (const session of [{ cookie: sessionCookieHeader(cookie) }, {}]) {
    for (const p of [...pages, ...others]) {
      const res = await request(world, { path: p, headers: session });
      expectHeaders(res, p);
      if ((res.headers["content-type"] ?? "").startsWith("text/html")) expectNoInline(res.body, p);
    }
  }
});

test("pages render in the browser with no CSP violation", async ({ owner }) => {
  // The owner fixture fails the test on any console error, which includes CSP reports.
  for (const p of pages) {
    const res = await owner.goto(p);
    expect(res.status(), p).toBe(200);
  }
  await owner.goto("/");
  // No framework: the page's own scripts are the only ones (decision "Zero-htmx frontend,
  // subsetted fonts, build-time compressed assets, and lean desktop bundle").
  await expect(owner.locator('meta[name="htmx-config"]')).toHaveCount(0);
  const scripts = await owner.evaluate(() => [...document.scripts].map((s) => new URL(s.src).pathname.split("/").pop()));
  expect(scripts.sort()).toEqual(["home-tip.js", "mixtape.js", "optimistic.js", "passkey.js"]);
  expect(await owner.evaluate(() => typeof window.htmx)).toBe("undefined");
  await shot(owner, "front page under the strict CSP");
});

test("the installable app's service worker caches nothing: every page still comes from the hub", async ({ owner }) => {
  await owner.goto("/");
  const reg = await owner.evaluate(async () => {
    const r = await navigator.serviceWorker.ready;
    return { scope: r.scope, script: r.active ? r.active.scriptURL : "" };
  });
  expect(new URL(reg.scope).pathname).toBe("/");
  expect(new URL(reg.script).pathname).toBe("/sw.js");
  for (const p of ["/settings", "/skills", "/memory", "/mcp"]) {
    const res = await owner.goto(p);
    expect(res.status(), p).toBe(200);
    expect(res.fromServiceWorker(), `${p} came from the service worker`).toBe(false);
  }
  const after = await owner.evaluate(async () => ({ controlled: Boolean(navigator.serviceWorker.controller), caches: await caches.keys() }));
  expect(after.controlled, "the worker controls the page").toBe(true);
  expect(after.caches, "nothing in CacheStorage").toEqual([]);
  const manifest = await owner.evaluate(async () => (await fetch("/static/manifest.webmanifest")).json());
  expect(manifest).toMatchObject({
    start_url: "/",
    scope: "/",
    display: "standalone",
    display_override: ["window-controls-overlay", "standalone"],
    theme_color: "#E8E6E0",
  });
});

test("another site can't frame the hub", async ({ owner, world }) => {
  // Attacker: a clickjacking page on another site, framing a signed-in page.
  const html = `<!doctype html><title>Frame</title><p>outside</p><iframe src="${world.url}/settings" width="600" height="400"></iframe>`;
  const site = http.createServer((_, res) => res.writeHead(200, { "content-type": "text/html" }).end(html));
  await new Promise((r) => site.listen(0, "127.0.0.1", r));
  const page = await owner.context().newPage();
  await page.goto(`http://127.0.0.1:${site.address().port}/`);
  await page.waitForTimeout(500);
  const frame = page.frames().find((f) => f !== page.mainFrame());
  const framed = await frame.evaluate(() => document.body?.innerText ?? "").catch(() => "");
  expect(framed).not.toMatch(/passkeys|cli tokens/i);
  test.info().annotations.push({ type: "frame url", description: frame.url() });
  expect(frame.url()).not.toBe(`${world.url}/settings`);
  await shot(page, "hub refused inside a frame");
  await page.close();
  site.close();
});

const IMMUTABLE = "public, max-age=31536000, immutable";

test("built-in files: versioned addresses are cached for good, plain ones revalidate", async ({ owner, world }) => {
  const { cookie } = await ownerSecrets(owner);
  const session = { cookie: sessionCookieHeader(cookie) };
  const page = (await request(world, { path: "/skills/private/deploy", headers: session })).body;
  const urls = [...new Set([...page.matchAll(/"(\/static\/[0-9a-f]{8}\/[^"#]+)/g)].map((m) => m[1]))];
  for (const name of ["mixtape.css", "optimistic.css", "mixtape.js", "passkey.js", "optimistic.js", "mark.svg", "icons.svg"]) {
    expect(urls.some((u) => u.endsWith(`/${name}`)), `${name} in ${urls}`).toBe(true);
  }
  for (const u of urls) {
    const res = await request(world, { path: u, headers: { "accept-encoding": "br, gzip" } });
    expect(res.status, u).toBe(200);
    expect(res.headers["cache-control"], u).toBe(IMMUTABLE);
    if (/\.(css|js)$/.test(u)) {
      expect(res.headers["content-encoding"], u).toBe("br");
      expect(res.headers.vary, u).toBe("Accept-Encoding");
    }
  }
  for (const p of ["/static/mixtape.css", "/static/mixtape.js", "/static/manifest.webmanifest", "/sw.js"]) {
    const first = await request(world, { path: p });
    expect(first.status, p).toBe(200);
    expect(first.headers["cache-control"], p).toBe("no-cache");
    const tag = first.headers.etag;
    expect(tag, p).toMatch(/^"[0-9a-f]{8}"$/);
    const again = await request(world, { path: p, headers: { "if-none-match": tag } });
    expect(again.status, p).toBe(304);
    expect(again.body, p).toBe("");
  }
  // In the browser the page's files come from those addresses, with no CSP violation.
  await owner.goto("/skills/private/deploy");
  const loaded = await owner.evaluate(() => performance.getEntriesByType("resource").map((r) => new URL(r.name).pathname));
  expect(loaded.some((u) => /^\/static\/[0-9a-f]{8}\/icons\.svg$/.test(u)), `sprite loaded: ${loaded}`).toBe(true);
  expect(await owner.locator(".toggle .agent-icon use").count()).toBeGreaterThan(0);
});

test("pages are compressed only for the hub's own pages, never with a secret or a stream", async ({ owner, world }) => {
  const { cookie } = await ownerSecrets(owner);
  const session = sessionCookieHeader(cookie);
  const enc = { "accept-encoding": "br, gzip", cookie: session };
  const same = await request(world, { path: "/skills", headers: { ...enc, "sec-fetch-site": "same-origin" } });
  // Dynamic answers are gzip only; built-in files above still come as Brotli.
  expect(same.headers["content-encoding"]).toBe("gzip");
  expect(same.headers["cache-control"]).toBe("no-store");
  const typed = await request(world, { path: "/skills", headers: { ...enc, "sec-fetch-site": "none" } });
  expect(typed.headers["content-encoding"]).toBe("gzip");
  for (const site of ["cross-site", "same-site"]) {
    // Attacker: another site (or a sibling service on another port) making the browser
    // fetch a signed-in page many times, to read the CSRF token from compressed sizes.
    const res = await request(world, { path: "/skills", headers: { ...enc, "sec-fetch-site": site } });
    expect(res.status, site).toBe(200);
    expect(res.headers["content-encoding"], site).toBeUndefined();
  }
  // A browser too old to send Sec-Fetch-Site, with the session: plain.
  const old = await request(world, { path: "/skills", headers: enc });
  expect(old.headers["content-encoding"]).toBeUndefined();
  // Streams, packs, builds, pairing and setup are never compressed, whoever asks.
  for (const p of ["/api/events", "/gateway/mixtape", "/api/source/knowledge/0000", "/install", "/install/mxtp", "/setup/0000", "/api/gateway/token", "/api/admin/pair-code"]) {
    const method = p.startsWith("/api/gateway") || p.startsWith("/api/admin") ? "POST" : "GET";
    const res = await request(world, { method, path: p, headers: { ...enc, "sec-fetch-site": "same-origin" } });
    expect(res.headers["content-encoding"], p).toBeUndefined();
  }

  // In the browser: an ordinary page comes compressed; the page showing a new pairing
  // code, and the one showing a new CLI token, don't.
  const plainRes = await owner.goto("/settings");
  expect((await plainRes.allHeaders())["content-encoding"]).toBe("gzip");
  await owner.goto("/machines");
  const [pair] = await Promise.all([
    owner.waitForResponse((r) => new URL(r.url()).pathname === "/machines/pair" && r.request().method() === "POST"),
    owner.locator("form.setting-row[action='/machines/pair']").getByRole("button", { name: "Add a machine" }).click(),
  ]);
  expect(pair.status()).toBe(200);
  expect((await pair.allHeaders())["content-encoding"], "the pairing code page").toBeUndefined();
  expect(await pair.text()).toMatch(/sh -s -- [0-9A-Z]{4}-[0-9A-Z]{6}/);

  await owner.goto("/settings#cli-tokens");
  const form = owner.locator("form[action='/settings/tokens']");
  await form.getByLabel("Name the CLI token").fill("headers-check");
  const [shown] = await Promise.all([
    owner.waitForResponse((r) => new URL(r.url()).pathname === "/settings" && r.request().method() === "GET" && r.request().isNavigationRequest()),
    form.getByRole("button", { name: "Create token" }).click(),
  ]);
  await expect(owner.locator("#cli-tokens [role=status]")).toContainText("Token for headers-check (shown once)");
  expect((await shown.allHeaders())["content-encoding"], "the page showing the new token").toBeUndefined();
  await shot(owner, "new CLI token shown on an uncompressed page");
});

test("the CSRF token is masked afresh in every answer, and each masked form is accepted", async ({ owner, world }) => {
  const { cookie } = await ownerSecrets(owner);
  const session = sessionCookieHeader(cookie);
  const meta = (html) => /<meta name="mixtape-csrf" content="([^"]+)"/.exec(html)[1];
  const a = meta((await request(world, { path: "/settings", headers: { cookie: session } })).body);
  const b = meta((await request(world, { path: "/settings", headers: { cookie: session } })).body);
  expect(a).not.toBe(b);
  // Every form on one page carries the same mask as its meta tag; none holds the raw token.
  const page = (await request(world, { path: "/skills", headers: { cookie: session } })).body;
  const fields = [...page.matchAll(/name="csrf" value="([^"]+)"/g)].map((m) => m[1]);
  expect(fields.length).toBeGreaterThan(1);
  expect(new Set(fields).size).toBe(1);
  expect(fields[0]).not.toBe(a);
  for (const token of [a, b, fields[0]]) {
    const res = await request(world, {
      method: "POST",
      path: "/auth/confirm/start",
      headers: { cookie: session, origin: world.url, "content-type": "application/json", "x-mixtape-csrf": token },
      body: JSON.stringify({ action: "enrol" }),
    });
    expect(res.status, `masked token ${token.slice(0, 8)}… accepted`).toBe(200);
  }
  const wrong = a.slice(0, 40) + (a[40] === "A" ? "B" : "A") + a.slice(41);
  const refused = await request(world, {
    method: "POST",
    path: "/auth/confirm/start",
    headers: { cookie: session, origin: world.url, "content-type": "application/json", "x-mixtape-csrf": wrong },
    body: JSON.stringify({ action: "enrol" }),
  });
  expect(refused.status).toBe(403);
});
