// Artifacts end to end (decision 0111), with nothing faked: a throwaway hub restarted with
// its public listener (`artifact_bind` on an ephemeral loopback port), a share address
// (`artifact_public_url`) and a DNS resolver (`artifact_dns_resolver`) that is a real UDP
// DNS server in this process, two real mixtaped machines (one publishes from the CLI, one
// keeps the read-only mirror), and the owner in a real Chromium with a virtual passkey.
//
// The uploaded page is a probe: its own script, running inside the preview's sandboxed
// iframe, tries to read cookies, reach into the hub page that frames it and fetch a hub
// page, then writes what happened into #probe-result and posts it to its parent. The
// journey reads that back out of the frame and holds the hub to all three refusals.
//
// The share host is 127.0.0.1 and the hub is localhost, so no hub cookie can ever reach
// the public listener; the share link is opened in a fresh browser context anyway.

import { execFileSync } from "node:child_process";
import dgram from "node:dgram";
import fs from "node:fs";
import http from "node:http";
import net from "node:net";
import path from "node:path";
import { devices } from "@playwright/test";
import { test, expect, shot, allowConsole, watchConsole, enrolFirstRun } from "../../lib/owner.mjs";
import { machine, startHub, stopHub } from "../../lib/world.mjs";
import { mixtaped, pairCode, installHarnesses, sendNow } from "../../lib/distribute.mjs";

const SLUG = "isolation-probe";
const TITLE = "Isolation probe";
const DOMAIN = "demo.example.test";
const PASSWORD = "correct-horse-battery-e2e";
const SHOTS = "/tmp/mixtape-artifacts-screenshots";
/** What a sandboxed frame's cross-origin fetch, the probe's, logs in the parent's console. */
const PROBE_NOISE = /CORS policy|Failed to fetch|net::ERR_FAILED/;

function freePort() {
  return new Promise((resolve, reject) => {
    const s = net.createServer();
    s.listen(0, "127.0.0.1", () => {
      const { port } = s.address();
      s.close(() => resolve(port));
    });
    s.on("error", reject);
  });
}

/**
 * The probe page. Each check records what really happened; the journey decides what
 * passes. `fetch` tries a hub page the frame's own origin would serve, with credentials.
 */
function probePage(version) {
  return `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>${TITLE} ${version}</title>
<style>body{font:16px/1.5 system-ui,sans-serif;margin:24px;color:#222;background:#fafaf7}pre{white-space:pre-wrap;word-break:break-all;background:#eee;padding:8px}</style></head>
<body><h1 id="version">${version}</h1><p>Every check below runs inside the preview.</p><pre id="probe-result">running</pre>
<script>
(async function () {
  var r = { version: ${JSON.stringify(version)}, origin: String(self.origin), framed: window.parent !== window };
  try { r.cookie = document.cookie === "" ? "empty" : "readable:" + document.cookie; } catch (e) { r.cookie = "threw:" + e.name; }
  try { r.parent = "readable:" + window.parent.document.title; } catch (e) { r.parent = "threw:" + e.name; }
  try {
    var res = await fetch("/settings", { credentials: "include" });
    var body = await res.text();
    r.fetch = "answered:" + res.status + (body.indexOf("mixtape-csrf") >= 0 ? ":hub-page" : "");
  } catch (e) { r.fetch = "threw:" + e.name; }
  document.getElementById("probe-result").textContent = JSON.stringify(r);
  try { window.parent.postMessage({ probe: r }, "*"); } catch (e) {}
})();
</script></body></html>
`;
}

const NOTES_V2 = "# Notes\n\nPublished from machine 1 with the CLI.\n";

const MULTI = "multi-file";
/** The colour styles.css gives #styled, as getComputedStyle reports it. */
const STYLED = "rgb(170, 51, 102)";
/**
 * A site of five files: the page, its stylesheet, its script (which fetches ./data.json and
 * runs the same isolation checks as the probe), an SVG image and the JSON. Each loads from
 * inside the sandbox's opaque origin, so each is a cross-site request from `null`.
 */
const MULTI_FILES = {
  "index.html": `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Multi-file</title>
<link rel="stylesheet" href="styles.css"></head>
<body><h1 id="styled">Styled by styles.css</h1><img id="badge" src="badge.svg" alt="badge"><pre id="probe-result">running</pre>
<script src="app.js"></script></body></html>
`,
  "styles.css": `#styled { color: ${STYLED}; }\nbody { font: 16px/1.5 system-ui, sans-serif; margin: 24px; }\n`,
  "app.js": `(async function () {
  var r = { script: "ran", origin: String(self.origin) };
  try { var d = await (await fetch("./data.json")).json(); r.data = d.word; } catch (e) { r.data = "threw:" + e.name; }
  try { r.cookie = document.cookie === "" ? "empty" : "readable:" + document.cookie; } catch (e) { r.cookie = "threw:" + e.name; }
  try { r.parent = window.parent === window ? "top" : "readable:" + window.parent.document.title; } catch (e) { r.parent = "threw:" + e.name; }
  try {
    var res = await fetch("/settings", { credentials: "include" });
    var body = await res.text();
    r.fetch = "answered:" + res.status + (body.indexOf("mixtape-csrf") >= 0 ? ":hub-page" : "");
  } catch (e) { r.fetch = "threw:" + e.name; }
  var img = document.getElementById("badge");
  if (!img.complete) await new Promise(function (ok) { img.onload = img.onerror = ok; });
  r.badge = img.naturalWidth;
  r.color = getComputedStyle(document.getElementById("styled")).color;
  document.getElementById("probe-result").textContent = JSON.stringify(r);
})();
`,
  "badge.svg": `<svg xmlns="http://www.w3.org/2000/svg" width="40" height="20" viewBox="0 0 40 20"><rect width="40" height="20" fill="#2a7"/></svg>\n`,
  "data.json": `{"word":"loaded from data.json"}\n`,
};

/** Every file of the multi-file site did its part, and the sandbox still held. */
function expectMultiFileLoaded(r, where, framed) {
  expect(r.script, `${where}: app.js ran`).toBe("ran");
  expect(r.color, `${where}: styles.css applied`).toBe(STYLED);
  expect(r.data, `${where}: app.js fetched ./data.json`).toBe("loaded from data.json");
  expect(r.badge, `${where}: badge.svg loaded`).toBeGreaterThan(0);
  expect(r.origin, `${where}: an opaque origin`).toBe("null");
  expect(["empty", "threw:SecurityError"], `${where}: document.cookie ${r.cookie}`).toContain(r.cookie);
  expect(r.parent, `${where}: window.parent`).toBe(framed ? "threw:SecurityError" : "top");
  expect(r.fetch, `${where}: fetch('/settings')`).not.toContain("hub-page");
  expect(r.fetch, `${where}: fetch('/settings')`).toMatch(/^threw:/);
}

/**
 * A real DNS server on UDP 127.0.0.1: answers TXT questions from `txt` (name → values),
 * anything else it doesn't know with NXDOMAIN, and keeps every question it was asked.
 */
function startDns() {
  const txt = new Map();
  const asked = [];
  const sock = dgram.createSocket("udp4");
  sock.on("message", (msg, from) => {
    try {
      let pos = 12;
      const labels = [];
      while (msg[pos] !== 0) {
        const len = msg[pos];
        labels.push(msg.subarray(pos + 1, pos + 1 + len).toString("latin1"));
        pos += 1 + len;
      }
      const name = labels.join(".").toLowerCase();
      const type = msg.readUInt16BE(pos + 1);
      const questionEnd = pos + 5;
      asked.push({ name, type });
      const values = type === 16 ? (txt.get(name) ?? []) : [];
      const known = txt.has(name);
      const header = Buffer.alloc(12);
      msg.copy(header, 0, 0, 2); // the id
      header.writeUInt16BE(known ? 0x8180 : 0x8183, 2); // QR RD RA, NOERROR or NXDOMAIN
      header.writeUInt16BE(1, 4);
      header.writeUInt16BE(values.length, 6);
      const answers = values.map((v) => {
        const text = Buffer.from(v, "latin1");
        const rr = Buffer.alloc(12);
        rr.writeUInt16BE(0xc00c, 0); // the question's name
        rr.writeUInt16BE(16, 2); // TXT
        rr.writeUInt16BE(1, 4); // IN
        rr.writeUInt32BE(60, 6);
        rr.writeUInt16BE(text.length + 1, 10);
        return Buffer.concat([rr, Buffer.from([text.length]), text]);
      });
      sock.send(Buffer.concat([header, msg.subarray(12, questionEnd), ...answers]), from.port, from.address);
    } catch {
      // A question this stand-in can't read gets no answer, as a real server might.
    }
  });
  return new Promise((resolve) => {
    sock.bind(0, "127.0.0.1", () => resolve({ port: sock.address().port, txt, asked, close: () => sock.close() }));
  });
}

/** A GET to the public listener with a chosen Host header: status, headers, body. */
function publicGet(port, urlPath, host = `127.0.0.1:${port}`) {
  return new Promise((resolve, reject) => {
    const req = http.request({ host: "127.0.0.1", port, path: urlPath, method: "GET", headers: { host } }, (res) => {
      const chunks = [];
      res.on("data", (c) => chunks.push(c));
      res.on("end", () => resolve({ status: res.statusCode, headers: res.headers, body: Buffer.concat(chunks).toString("utf8") }));
    });
    req.on("error", reject);
    req.end();
  });
}

/** The nav's hrefs, in order. */
const navHrefs = (page) => page.locator(".rail .nav > li a").evaluateAll((as) => as.map((a) => a.getAttribute("href")));

/** The preview iframe on an artifact's Preview tab. */
const previewFrame = (page) => page.locator("[data-art-frame] iframe");

/** Waits for the probe in the preview iframe to finish and returns what it found. */
async function probeResult(page) {
  const out = page.frameLocator("[data-art-frame] iframe").locator("#probe-result");
  await expect(out).toHaveText(/^\{.*\}$/, { timeout: 15000 });
  return JSON.parse(await out.textContent());
}

/** A Versions-tab row by its version number. */
const versionRow = (page, n) =>
  page.locator("#versions .row", { has: page.locator(".row-name a", { hasText: new RegExp(`^v${n}$`) }) });

/** The file names inside a zip, from its central directory, as `unzip` reads them. */
function zipNames(file) {
  return execFileSync("unzip", ["-Z1", file], { encoding: "utf8" }).trim().split("\n").filter(Boolean).sort();
}

// One journey drives both widths itself (desktop and phone screenshots).
test.skip(({ isMobile }) => isMobile, "the desktop project's journey takes the phone screenshots too");
// The hub restarts with its artifact settings before the owner's first passkey is made.
test.use({ enrol: false });

test("artifacts: off by default, on in Settings, sandboxed preview, versions, comments, share link, domains, mirror", async ({ owner, auth, world, browser }, info) => {
  test.setTimeout(420000);
  fs.rmSync(SHOTS, { recursive: true, force: true });
  fs.mkdirSync(SHOTS, { recursive: true });
  allowConsole(owner, PROBE_NOISE);

  const dns = await startDns();
  const pubPort = await freePort();
  const PUB = `http://127.0.0.1:${pubPort}`;
  const outputs = [];
  try {
    await test.step("the hub restarts with its public listener, share address and DNS stand-in", async () => {
      await stopHub(world);
      fs.appendFileSync(
        world.config,
        [`artifact_bind = "127.0.0.1:${pubPort}"`, `artifact_public_url = "${PUB}"`, `artifact_dns_resolver = "127.0.0.1:${dns.port}"`, ""].join("\n"),
      );
      await startHub(world);
      if ((await auth.credentials()).length === 0) {
        await enrolFirstRun(owner, world);
      } else {
        await owner.goto(`${world.url}/`);
        if (await owner.getByRole("link", { name: "Sign in to edit" }).isVisible()) {
          await owner.goto(`${world.url}/signin`);
          await owner.getByRole("button", { name: "Sign in with a passkey" }).click();
          await owner.waitForURL((u) => !u.pathname.startsWith("/signin"));
        }
      }
      expect((await auth.credentials()).length, "passkey present").toBeGreaterThanOrEqual(1);
    });

    const run = async (m, args) => {
      const r = await mixtaped(m, args);
      outputs.push(`${m.name}$ mixtaped ${args.join(" ")}\n${r.out}`);
      expect(r.code, `${m.name}: mixtaped ${args.join(" ")}\n${r.out}`).toBe(0);
      return r.out;
    };
    const maker = machine(world, "artifact-maker");
    const mirror = machine(world, "artifact-mirror");
    installHarnesses(mirror, ["claude"]);
    for (const m of [maker, mirror]) {
      const { code } = await pairCode(owner);
      await run(m, ["pair", world.url, code, "--machine", m.name]);
    }

    await test.step("off by default: no nav item, no Home tile, friendly off-state on /artifacts, subroutes/API 404", async () => {
      await owner.goto("/");
      expect(await navHrefs(owner)).not.toContain("/artifacts");
      await expect(owner.locator(".tiles a.tile[href='/artifacts']")).toHaveCount(0);
      await owner.goto("/artifacts");
      await expect(owner.getByRole("heading", { name: "Artifacts are off", level: 2 })).toBeVisible();
      await expect(owner.getByRole("link", { name: "Open Settings" })).toHaveAttribute("href", "/settings#artifacts");
      for (const p of ["/artifacts/domains", `/a/${SLUG}/`, "/api/artifacts/index"]) {
        expect((await owner.request.get(p)).status(), `${p} while off`).toBe(404);
      }
      expect((await publicGet(pubPort, "/")).status, "the public listener while off").toBe(404);
      await owner.goto("/settings#artifacts");
      const section = owner.locator("#artifacts");
      await expect(section.getByRole("switch", { name: /Artifacts/ })).toHaveAttribute("aria-checked", "false");
      await expect(section).toContainText(`127.0.0.1:${pubPort}`);
      await expect(section).toContainText(PUB);
      await shot(owner, "settings: artifacts off");
    });

    await test.step("on in Settings: nav item after the divider with no stripe, unstriped Home tile", async () => {
      await owner.goto("/settings#artifacts");
      await owner.locator("#artifacts").getByRole("switch", { name: /Artifacts/ }).click();
      await expect(owner.locator("#artifacts").getByRole("switch", { name: /Artifacts/ })).toHaveAttribute("aria-checked", "true");
      await owner.goto("/");
      const hrefs = await navHrefs(owner);
      const at = hrefs.indexOf("/artifacts");
      const items = owner.locator(".rail .nav > li");
      const sepAt = await items.evaluateAll((lis) => lis.findIndex((li) => li.classList.contains("nav-sep")));
      expect(sepAt, `nav: ${hrefs.join(" ")}`).toBeGreaterThanOrEqual(0);
      expect(at, `nav: ${hrefs.join(" ")}`).toBeGreaterThan(sepAt);
      expect(await owner.locator(".rail .nav > li.nav-sep").count(), "one divider").toBe(1);
      expect(await items.nth(at).locator(".stripe").getAttribute("class")).toBe("stripe");
      expect(await owner.locator(".rail .nav .stripe[class*='stripe-']").count(), "still five striped sections: Artifacts wears no stripe").toBe(5);
      const tile = owner.locator(".tiles a.tile[href='/artifacts']");
      await expect(tile).toHaveClass(/unstriped/);
      await expect(tile.locator(".stripe-bar")).toHaveCount(0);
      await expect(tile.locator(".label")).toHaveText("Artifacts");
      await expect(tile.locator(".count")).toHaveText("0");
      await expect(tile.locator(".detail")).toHaveText("None yet");
      await shot(owner, "home with the artifacts tile");
      // The switch travels to the machines in the signed update.
      await sendNow(owner);
    });

    await test.step("upload through the page's file picker: hashed in the browser, published", async () => {
      await owner.goto("/artifacts");
      await expect(owner.locator("#list .empty")).toHaveText(/Nothing published yet/);
      await owner.locator("[data-art-files]").setInputFiles({ name: "probe.html", mimeType: "text/html", buffer: Buffer.from(probePage("v1")) });
      const sheet = owner.locator("[data-art-sheet]");
      await expect(sheet).toBeVisible();
      await expect(sheet.locator("[name=slug]")).toHaveValue("probe");
      await expect(sheet.locator("[data-art-summary]")).toHaveText(/^1 file, \d+ KB\.$/);
      await sheet.locator("[name=title]").fill(TITLE);
      await sheet.locator("[name=slug]").fill(SLUG);
      await sheet.locator("[name=message]").fill("First upload from the browser");
      await shot(owner, "publish sheet");
      const blob = owner.waitForResponse((r) => r.url().includes("/artifacts/upload/blob/") && r.request().method() === "PUT");
      await sheet.getByRole("button", { name: "Publish" }).click();
      expect((await blob).ok(), "the one new file was sent").toBe(true);
      await owner.waitForURL((u) => u.pathname === `/artifacts/${SLUG}` && u.searchParams.get("flash") === "published");
      await expect(owner.locator(".flash")).toHaveText("Published.");
    });

    await test.step("the preview runs the probe in a sandbox: no cookies, no parent, no hub fetch", async () => {
      expect((await owner.context().cookies()).length, "the hub session has cookies to steal").toBeGreaterThan(0);
      const frame = previewFrame(owner);
      const sandbox = await frame.getAttribute("sandbox");
      expect(sandbox).toContain("allow-scripts");
      expect(sandbox).not.toContain("allow-same-origin");
      // The frame goes straight to an address with a grant for this one site.
      await expect(frame).toHaveAttribute("src", new RegExp(`^/a/~[A-Za-z0-9_-]+/${SLUG}/$`));
      const r = await probeResult(owner);
      expect(r.version).toBe("v1");
      expect(r.framed).toBe(true);
      expect(r.origin, "an opaque origin").toBe("null");
      expect(["empty", "threw:SecurityError"], `document.cookie: ${r.cookie}`).toContain(r.cookie);
      expect(r.parent, "window.parent.document").toBe("threw:SecurityError");
      expect(r.fetch, "fetch('/settings')").toMatch(/^threw:/);

      // The same results reach the parent by postMessage, from the opaque origin.
      const posted = await owner.evaluate(
        () =>
          new Promise((resolve) => {
            addEventListener("message", (e) => e.data && e.data.probe && resolve({ origin: e.origin, probe: e.data.probe }), { once: false });
            const f = document.querySelector("[data-art-frame] iframe");
            f.src = f.getAttribute("src");
          }),
      );
      expect(posted.origin).toBe("null");
      expect(posted.probe.parent).toBe("threw:SecurityError");
      expect(posted.probe.fetch).toMatch(/^threw:/);

      // The preview's own answer carries the sandbox too, without allow-same-origin.
      const res = await owner.request.get(`/a/${SLUG}/`);
      const csp = res.headers()["content-security-policy"];
      expect(csp).toContain("sandbox allow-scripts");
      expect(csp).not.toContain("allow-same-origin");
      // And the artifact page alone may frame it.
      const page = await owner.request.get(`/artifacts/${SLUG}`);
      expect(page.headers()["content-security-policy"]).toContain("frame-src 'self'");
      await shot(owner, "preview: probe results");
    });

    await test.step("preview widths: phone, tablet, desktop", async () => {
      const widths = owner.getByRole("group", { name: "Preview width" });
      const frameBox = owner.locator("[data-art-frame]");
      const width = async () => Math.round((await previewFrame(owner).boundingBox()).width);
      const full = await width();
      // The frame eases to each width (a 0.2s transition), so each is waited for.
      for (const [label, key, want] of [
        ["Phone", "phone", 390],
        ["Tablet", "tablet", Math.min(820, full)],
        ["Desktop", "desktop", full],
      ]) {
        await widths.getByRole("button", { name: label }).click();
        await expect(frameBox).toHaveAttribute("data-width", key);
        await expect(widths.getByRole("button", { name: label })).toHaveAttribute("aria-pressed", "true");
        await expect.poll(width, { message: `${label} width` }).toBe(want);
      }
      expect(full, "the desktop width is wider than a tablet's").toBeGreaterThan(820);
    });

    await test.step("machine 1 publishes v2 with the CLI: only the new blob goes up", async () => {
      const dir = path.join(world.root, "probe-v2");
      fs.mkdirSync(dir, { recursive: true });
      fs.writeFileSync(path.join(dir, "index.html"), probePage("v2"));
      fs.writeFileSync(path.join(dir, "notes.md"), NOTES_V2);
      const out = await run(maker, ["artifacts", "publish", dir, "--slug", SLUG, "--message", "Second version from machine 1"]);
      expect(out).toContain(`Published ${SLUG} v2 (live)`);
      expect(out).toContain(`${world.url}/a/${SLUG}--v2/`);
      expect(out).toContain(`Live: ${world.url}/a/${SLUG}/`);
      const live = await owner.request.get(`/a/${SLUG}/`);
      expect(await live.text()).toContain('<h1 id="version">v2</h1>');
    });

    await test.step("the version picker shows any version in the sandbox", async () => {
      await owner.goto(`/artifacts/${SLUG}`);
      expect((await probeResult(owner)).version).toBe("v2");
      const picker = owner.locator("#art-version");
      await expect(picker.locator("option")).toHaveText(["v2 · live", "v1"]);
      await picker.selectOption("1");
      await owner.waitForURL((u) => u.searchParams.get("v") === "1");
      await expect(previewFrame(owner)).toHaveAttribute("src", new RegExp(`^/a/~[A-Za-z0-9_-]+/${SLUG}--v1/$`));
      const r = await probeResult(owner);
      expect(r.version).toBe("v1");
      expect(r.parent).toBe("threw:SecurityError");
      expect(r.fetch).toMatch(/^threw:/);
    });

    await test.step("Versions: roll back to v1 and promote v2 again, served at once", async () => {
      await owner.goto(`/artifacts/${SLUG}?tab=versions`);
      await expect(owner.locator("#versions .section-head .count")).toHaveText("2");
      await expect(versionRow(owner, 2).locator(".row-flag")).toHaveText("Live");
      await expect(versionRow(owner, 2)).toContainText("Second version from machine 1");
      await expect(versionRow(owner, 2)).toContainText("2 files");
      await expect(versionRow(owner, 1)).toContainText("First upload from the browser");
      await expect(versionRow(owner, 2).getByRole("button")).toHaveCount(0);
      await shot(owner, "versions: v2 live");

      await versionRow(owner, 1).getByRole("button", { name: "Roll back" }).click();
      await owner.waitForURL(/flash=promoted/);
      await expect(owner.locator(".flash")).toHaveText("That version is live now.");
      await expect(versionRow(owner, 1).locator(".row-flag")).toHaveText("Live");
      const rolled = await owner.request.get(`/a/${SLUG}/`);
      expect(await rolled.text(), "the live address serves v1 at once").toContain('<h1 id="version">v1</h1>');
      expect((await owner.request.get(`/a/${SLUG}/notes.md`)).status(), "v1 has no notes.md").toBe(404);

      await versionRow(owner, 2).getByRole("button", { name: "Promote" }).click();
      await owner.waitForURL(/flash=promoted/);
      await expect(versionRow(owner, 2).locator(".row-flag")).toHaveText("Live");
      expect(await (await owner.request.get(`/a/${SLUG}/`)).text()).toContain('<h1 id="version">v2</h1>');
      // Markdown is served rendered, and as written with ?raw.
      expect(await (await owner.request.get(`/a/${SLUG}/notes.md`)).text()).toContain("<h1>Notes</h1>");
      expect(await (await owner.request.get(`/a/${SLUG}/notes.md?raw`)).text()).toBe(NOTES_V2);
    });

    await test.step("Comments: the owner comments on v2, machine 1 replies and resolves it", async () => {
      await owner.goto(`/artifacts/${SLUG}?tab=comments`);
      await expect(owner.locator("#comments .empty")).toHaveText("No comments yet.");
      const form = owner.locator("form[action$='/comments']");
      await form.locator("select[name=version]").selectOption("2");
      await form.locator("input[name=path]").fill("index.html");
      await form.locator("textarea[name=body]").fill("The heading should name the version.");
      await form.getByRole("button", { name: "Add comment" }).click();
      await owner.waitForURL(/flash=comment/);
      await expect(owner.locator("#comments .rows")).toContainText("The heading should name the version.");
      await expect(owner.locator("#comments .rows")).toContainText("v2 · index.html");

      const listed = JSON.parse(await run(maker, ["artifacts", "comments", SLUG, "--json"]));
      expect(listed.comments).toHaveLength(1);
      const c = listed.comments[0];
      expect(c.version).toBe(2);
      expect(c.path).toBe("index.html");
      expect(c.resolved).toBe(false);
      // Machine 1 acts as an agent: it may reply, never resolve.
      expect(await run(maker, ["artifacts", "reply", SLUG, c.id, "It does now, in v2."])).toContain(`Answered ${c.id} on ${SLUG}.`);
      const refused = await mixtaped(maker, ["artifacts", "reply", SLUG, c.id, "--resolve"]);
      expect(refused.code, refused.out).not.toBe(0);
      expect(refused.out).toContain("Agents can't resolve comments");

      // The owner resolves it from a workstation's CLI, with a CLI token made in Settings.
      await owner.goto("/settings#cli-tokens");
      const tokenForm = owner.locator("form[action='/settings/tokens']");
      await tokenForm.getByLabel("Name the CLI token").fill("workstation");
      await tokenForm.getByRole("button", { name: "Create token" }).click();
      await expect(owner.locator("#cli-tokens [role=status]")).toContainText("Token for workstation (shown once)");
      const login = (await owner.locator("#cli-tokens pre.ink-block").first().textContent()).trim();
      const cliToken = (await owner.locator("#cli-tokens pre[data-token]").textContent()).trim();
      const workstation = machine(world, "owner-workstation");
      const saved = await mixtaped(workstation, login.split(" ").slice(1), { input: `${cliToken}\n` });
      expect(saved.code, saved.out).toBe(0);
      expect(await run(workstation, ["artifacts", "reply", SLUG, c.id, "--resolve"])).toContain(`Answered ${c.id} on ${SLUG}.`);
      const after = JSON.parse(await run(maker, ["artifacts", "comments", SLUG, "--json"]));
      expect(after.comments.find((x) => x.id === c.id).resolved).toBe(true);
      const reply = after.comments.find((x) => x.reply_to === c.id);
      expect(reply?.body).toBe("It does now, in v2.");
      expect(await run(maker, ["artifacts", "comments", SLUG, "--unresolved"])).not.toContain("The heading should name the version.");

      await owner.goto(`/artifacts/${SLUG}?tab=comments`);
      const row = owner.locator("#comments .row", { hasText: "The heading should name the version." });
      await expect(row).toHaveClass(/art-resolved/);
      await expect(row.getByRole("button", { name: "Reopen" })).toBeVisible();
      await expect(owner.locator("#comments .rows")).toContainText("It does now, in v2.");
      await shot(owner, "comments: replied and resolved");
    });

    await test.step("Export .zip downloads a real zip of the shown version", async () => {
      await owner.goto(`/artifacts/${SLUG}`);
      const download = owner.waitForEvent("download");
      await owner.getByRole("link", { name: "Export .zip" }).click();
      const dl = await download;
      const file = path.join(world.root, "export.zip");
      await dl.saveAs(file);
      const bytes = fs.readFileSync(file);
      expect(bytes.subarray(0, 4).toString("latin1"), "a local file header").toBe("PK\u0003\u0004");
      expect(zipNames(file)).toEqual(["index.html", "notes.md"]);
      expect(execFileSync("unzip", ["-p", file, "index.html"], { encoding: "utf8" })).toBe(probePage("v2"));
      execFileSync("unzip", ["-tq", file]);
      const v1 = await owner.request.get(`/artifacts/${SLUG}/export.zip?v=1`);
      const v1File = path.join(world.root, "export-v1.zip");
      fs.writeFileSync(v1File, await v1.body());
      expect(zipNames(v1File)).toEqual(["index.html"]);
    });

    await test.step("the public listener holds none of the hub, on any host", async () => {
      for (const host of [`127.0.0.1:${pubPort}`, `localhost:${pubPort}`, DOMAIN]) {
        for (const p of ["/", "/settings", "/artifacts", `/artifacts/${SLUG}`, `/a/${SLUG}/`, "/api/artifacts/index", "/gateway/mixtape", "/signin"]) {
          const r = await publicGet(pubPort, p, host);
          expect(r.status, `${host}${p}`).toBe(404);
          expect(r.headers["set-cookie"], `${host}${p} sets no cookie`).toBeUndefined();
          expect(r.body).not.toContain("mixtape-csrf");
        }
      }
    });

    let shareUrl = "";
    let grantUrl = "";
    await test.step("Sharing: a password link, shown once", async () => {
      await owner.goto(`/artifacts/${SLUG}?tab=sharing`);
      const form = owner.locator("form[action$='/shares']");
      await form.locator("input[name=label]").fill("Design review");
      await form.locator("select[name=expires]").selectOption("never");
      await form.locator("input[name=password]").fill(PASSWORD);
      await form.getByRole("button", { name: "Create link" }).click();
      const token = owner.locator("#links pre[data-token]");
      await expect(token).toBeVisible();
      shareUrl = (await token.textContent()).trim();
      expect(shareUrl).toMatch(new RegExp(`^${PUB.replace(/[.]/g, "\\.")}/s/[^/]+/$`));
      await expect(owner.locator("#links .rows")).toContainText("Design review");
      await expect(owner.locator("#links .rows")).toContainText("Working · live version · never expires · password");
      await shot(owner, "sharing: the new link, shown once");
      await owner.goto(`/artifacts/${SLUG}?tab=sharing`);
      await expect(owner.locator("#links pre[data-token]"), "the link is never shown again").toHaveCount(0);
      expect(await owner.content()).not.toContain(shareUrl);
    });

    await test.step("a stranger's clean browser: password page, wrong refused, right one opens it, no cookies", async () => {
      const stranger = await browser.newContext();
      try {
        const page = await stranger.newPage();
        const setCookies = [];
        page.on("response", (r) => {
          if (r.headers()["set-cookie"]) setCookies.push(r.url());
        });
        const first = await page.goto(shareUrl);
        expect(first.status()).toBe(200);
        await expect(page.getByRole("heading", { name: "Password needed" })).toBeVisible();
        await page.getByLabel("Password").fill("not-the-password");
        await page.getByRole("button", { name: "Open" }).click();
        await expect(page.getByRole("alert")).toHaveText("That password isn't right.");
        await page.getByLabel("Password").fill(PASSWORD);
        await page.getByRole("button", { name: "Open" }).click();
        await page.waitForURL((u) => /^\/s\/[^/]+\/~[^/]+\/$/.test(u.pathname));
        grantUrl = page.url();
        expect(grantUrl.startsWith(shareUrl + "~")).toBe(true);
        await expect(page.locator("#version")).toHaveText("v2");
        await expect(page.locator("#probe-result")).toHaveText(/^\{.*\}$/, { timeout: 15000 });
        const r = JSON.parse(await page.locator("#probe-result").textContent());
        expect(r.origin, "the shared page runs in an opaque origin too").toBe("null");
        expect(["empty", "threw:SecurityError"]).toContain(r.cookie);
        expect(r.fetch, "the share host has no hub pages to fetch").not.toContain("hub-page");
        const served = await page.request.get(grantUrl);
        expect(served.headers()["content-security-policy"]).toContain("sandbox");
        expect(served.headers()["content-security-policy"]).not.toContain("allow-same-origin");
        expect(await stranger.cookies(), "no cookie was ever set").toEqual([]);
        expect(setCookies).toEqual([]);
        // The grant works on its own, and the notes file under it too.
        expect(await (await page.request.get(grantUrl + "notes.md?raw")).text()).toBe(NOTES_V2);
        const file = path.join(SHOTS, "share-link-unlocked.png");
        await page.screenshot({ path: file, fullPage: true });
        await info.attach("share link unlocked", { path: file, contentType: "image/png" });
      } finally {
        await stranger.close();
      }
    });

    await test.step("Revoke stops the link and its grant at once", async () => {
      await owner.goto(`/artifacts/${SLUG}?tab=sharing`);
      const row = owner.locator("#links .row", { hasText: "Design review" });
      await row.getByRole("button", { name: "Revoke" }).click();
      await owner.waitForURL(/flash=revoked/);
      await expect(owner.locator(".flash")).toHaveText("Link revoked. It stopped working at once.");
      await expect(owner.locator("#links .row", { hasText: "Design review" })).toContainText("Revoked");
      const u = new URL(shareUrl);
      const g = new URL(grantUrl);
      for (const p of [u.pathname, g.pathname, g.pathname + "notes.md"]) {
        const r = await publicGet(pubPort, p);
        expect([403, 404], `${p} after revoke`).toContain(r.status);
        expect(r.body).not.toContain("v2");
      }
      const stranger = await browser.newContext();
      try {
        const page = await stranger.newPage();
        expect((await page.goto(shareUrl)).status()).toBe(404);
        expect((await page.goto(grantUrl)).status()).toBe(404);
      } finally {
        await stranger.close();
      }
    });

    await test.step("a multi-file artifact loads its CSS, script, SVG and JSON in the preview and on a share link", async () => {
      const dir = path.join(world.root, "multi-file");
      fs.mkdirSync(dir, { recursive: true });
      for (const [name, text] of Object.entries(MULTI_FILES)) fs.writeFileSync(path.join(dir, name), text);
      const out = await run(maker, ["artifacts", "publish", dir, "--slug", MULTI, "--title", "Multi-file", "--message", "Five files"]);
      expect(out).toContain(`Published ${MULTI} v1 (live)`);

      // In the hub's preview frame: each file loads into the sandbox.
      const loaded = [];
      const watch = (r) => {
        if (r.url().includes(`/${MULTI}/`)) loaded.push(`${r.status()} ${new URL(r.url()).pathname.split("/").pop()}`);
      };
      owner.on("response", watch);
      await owner.goto(`/artifacts/${MULTI}`);
      const r = await probeResult(owner);
      owner.off("response", watch);
      expectMultiFileLoaded(r, "preview", true);
      for (const f of ["styles.css", "app.js", "badge.svg", "data.json"]) {
        expect(loaded, `preview: ${f} answered 200`).toContain(`200 ${f}`);
      }
      // A hub page may not pull the artifact's script in as its own: refused without a grant.
      // Chromium logs that refusal, sometimes naming the URL, sometimes only the 403.
      allowConsole(owner, new RegExp(`/a/${MULTI}/app\\.js`), /Failed to load resource: .*status of 403/);
      const asScript = await owner.evaluate(
        (u) =>
          new Promise((done) => {
            const s = document.createElement("script");
            s.src = u;
            s.onload = () => done("loaded");
            s.onerror = () => done("refused");
            document.head.append(s);
          }),
        `/a/${MULTI}/app.js`,
      );
      expect(asScript, "a hub page's <script src=/a/…>").toBe("refused");
      await shot(owner, "preview: multi-file artifact");

      // On a share link, in a stranger's clean browser: the same files, the same sandbox.
      await owner.goto(`/artifacts/${MULTI}?tab=sharing`);
      const form = owner.locator("form[action$='/shares']");
      await form.locator("input[name=label]").fill("Multi-file review");
      await form.locator("select[name=expires]").selectOption("never");
      await form.getByRole("button", { name: "Create link" }).click();
      const multiUrl = (await owner.locator("#links pre[data-token]").textContent()).trim();
      const stranger = await browser.newContext();
      try {
        const page = await stranger.newPage();
        const shared = [];
        page.on("response", (x) => shared.push(`${x.status()} ${new URL(x.url()).pathname.split("/").pop()}`));
        expect((await page.goto(multiUrl)).status()).toBe(200);
        await expect(page.locator("#probe-result")).toHaveText(/^\{.*\}$/, { timeout: 15000 });
        expectMultiFileLoaded(JSON.parse(await page.locator("#probe-result").textContent()), "share link", false);
        for (const f of ["styles.css", "app.js", "badge.svg", "data.json"]) {
          expect(shared, `share link: ${f} answered 200`).toContain(`200 ${f}`);
        }
        const css = await page.request.get(multiUrl + "styles.css");
        expect(css.headers()["cross-origin-resource-policy"]).toBe("cross-origin");
        expect(css.headers()["cache-control"]).toBe("private, no-store");
        expect(await stranger.cookies(), "no cookie was ever set").toEqual([]);
        const file = path.join(SHOTS, "share-link-multi-file.png");
        await page.screenshot({ path: file, fullPage: true });
        await info.attach("share link multi-file", { path: file, contentType: "image/png" });
      } finally {
        await stranger.close();
      }
    });

    await test.step("Domains: add, TXT from the in-test DNS server, check → verified, proxy snippets", async () => {
      await owner.goto(`/artifacts`);
      await owner.getByRole("link", { name: "Domains" }).click();
      await owner.waitForURL((u) => u.pathname === "/artifacts/domains");
      const add = owner.locator("#add form");
      await add.locator("input[name=name]").fill(DOMAIN);
      await add.locator("select[name=target]").selectOption(SLUG);
      await add.getByRole("button", { name: "Add" }).click();
      await owner.waitForURL((u) => u.searchParams.get("flash") === "added");
      const section = owner.locator(`section.art-domain`, { has: owner.locator("h2", { hasText: DOMAIN }) });
      await expect(section.locator(".section-head .count")).toHaveText("Waiting for DNS");
      await expect(section).toContainText(`Serves ${SLUG}`);
      const txtRow = section.locator("table.ledger-table tbody tr", { has: owner.locator("td", { hasText: /^TXT$/ }) });
      const name = (await txtRow.locator("td").nth(1).textContent()).trim();
      const value = (await txtRow.locator("td").nth(2).textContent()).trim();
      expect(name).toBe(`_mixtape-challenge.${DOMAIN}`);
      expect(value).toMatch(/^mixtape-verify=[0-9a-f]{32}$/);

      // The proxy snippets, each aimed at the listener and copyable.
      const snippets = section.locator("details.art-snippet");
      await expect(snippets.locator("summary")).toHaveText(["Caddy", "cloudflared", "Nginx", "Tailscale Funnel"]);
      for (let i = 0; i < 4; i++) {
        const sn = snippets.nth(i);
        await sn.locator("summary").click();
        await expect(sn.locator("pre.ink-block")).toBeVisible();
        await expect(sn.getByRole("button", { name: "Copy" })).toBeVisible();
      }
      await expect(snippets.nth(0).locator("pre")).toContainText(`reverse_proxy 127.0.0.1:${pubPort}`);
      await expect(snippets.nth(1).locator("pre")).toContainText(`hostname: "${DOMAIN}"`);
      await expect(snippets.nth(2).locator("pre")).toContainText(`server_name ${DOMAIN};`);
      await expect(snippets.nth(3).locator("pre")).toContainText(`tailscale funnel --bg ${pubPort}`);
      await shot(owner, "domains: waiting for DNS, snippets");

      // Checked before the record exists: still waiting, and the stand-in was asked.
      await section.getByRole("button", { name: "Check now" }).click();
      await owner.waitForURL((u) => u.searchParams.get("flash") === "checked");
      await expect(owner.locator(".flash")).toHaveText("Checked: Waiting for DNS.");
      expect(dns.asked.some((q) => q.name === name && q.type === 16), "the hub asked the stand-in for the TXT record").toBe(true);

      dns.txt.set(name, [value]);
      await owner.locator(`section.art-domain`, { has: owner.locator("h2", { hasText: DOMAIN }) }).getByRole("button", { name: "Check now" }).click();
      await owner.waitForURL((u) => u.searchParams.get("flash") === "checked");
      await expect(owner.locator(".flash")).toHaveText("Checked: Verified, not reaching this hub yet.");
      const after = owner.locator(`section.art-domain`, { has: owner.locator("h2", { hasText: DOMAIN }) });
      await expect(after.locator(".section-head .count")).toHaveText("Verified, not reaching this hub yet");
      await expect(after.locator(".row-desc").first()).toContainText("checked");
      // The listener answers the domain's own challenge, as the HTTPS probe would ask it.
      const challenge = value.split("=")[1];
      const wk = await publicGet(pubPort, `/.well-known/mixtape-artifacts/${challenge}`, DOMAIN);
      expect(wk.status).toBe(200);
      expect(wk.body).toBe(challenge);
      await shot(owner, "domains: verified");
    });

    await test.step("machine 2's pass mirrors the live version read-only, with the built-in skill and hook", async () => {
      const out = await run(mirror, ["run"]);
      const root = path.join(mirror.home, ".local/share/mixtape/artifacts", SLUG, "live");
      const index = path.join(root, "index.html");
      expect(fs.existsSync(index), `${index}\n${out}`).toBe(true);
      expect(fs.readFileSync(index, "utf8")).toBe(probePage("v2"));
      expect(fs.readFileSync(path.join(root, "notes.md"), "utf8")).toBe(NOTES_V2);
      expect(fs.statSync(index).mode & 0o777, "files are 0444").toBe(0o444);
      expect(fs.statSync(root).mode & 0o777, "folders are 0555").toBe(0o555);

      const skill = path.join(mirror.home, ".claude/skills/mixtape-artifacts/SKILL.md");
      expect(fs.existsSync(skill), "the built-in skill reached Claude Code").toBe(true);
      expect(fs.readFileSync(skill, "utf8")).toContain("mixtape-artifacts");
      const settings = JSON.parse(fs.readFileSync(path.join(mirror.home, ".claude/settings.json"), "utf8"));
      const post = (settings.hooks?.PostToolUse ?? []).filter((h) => h.hooks?.some((x) => /builtin-hooks\/artifacts\/run\.sh/.test(x.command ?? "")));
      expect(post, JSON.stringify(settings.hooks ?? {}, null, 2)).toHaveLength(1);
      expect(post[0].matcher).toBe("Write|Edit|MultiEdit");
      const wrapper = path.join(mirror.home, ".local/share/mixtape/builtin-hooks/artifacts/run.sh");
      expect(fs.readFileSync(wrapper, "utf8")).toMatch(/^#!\/bin\/sh\nexec ".*mixtaped" artifacts nudge\n$/);

      // A second pass with nothing new writes nothing.
      const before = fs.statSync(index).mtimeMs;
      await run(mirror, ["run"]);
      expect(fs.statSync(index).mtimeMs).toBe(before);
    });

    await test.step("screenshots: desktop and phone, light and dark", async () => {
      const desktopSize = owner.viewportSize();
      await owner.setViewportSize({ width: 1440, height: 900 });
      const phone = await browser.newContext({
        ...devices["Pixel 7"],
        baseURL: world.url,
        viewport: { width: 390, height: 844 },
        storageState: await owner.context().storageState(),
      });
      try {
        const phonePage = await phone.newPage();
        const phoneProblems = watchConsole(phonePage);
        const views = [
          ["artifacts", "/artifacts", null],
          ["artifact-preview", `/artifacts/${SLUG}`, "preview"],
          ["artifact-versions", `/artifacts/${SLUG}?tab=versions`, null],
          ["domains", `/artifacts/domains`, null],
          ["home", "/", null],
        ];
        for (const [label, page] of [
          ["desktop", owner],
          ["phone", phonePage],
        ]) {
          for (const scheme of ["light", "dark"]) {
            await page.emulateMedia({ colorScheme: scheme });
            for (const [name, url, wait] of views) {
              await page.goto(url);
              await page.evaluate(() => document.fonts.ready);
              if (wait === "preview") await probeResult(page);
              const file = path.join(SHOTS, `${name}-${label}-${scheme}.png`);
              await page.screenshot({ path: file, fullPage: true });
              await info.attach(`${name} ${label} ${scheme}`, { path: file, contentType: "image/png" });
              const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
              expect(overflow, `${name} ${label} ${scheme}: horizontal overflow`).toBeLessThanOrEqual(0);
            }
          }
          await page.emulateMedia({ colorScheme: null });
        }
        expect(phoneProblems.filter((p) => !PROBE_NOISE.test(p)), "no console errors on the phone").toEqual([]);
      } finally {
        await phone.close();
        await owner.setViewportSize(desktopSize);
      }
    });
  } finally {
    dns.close();
    fs.writeFileSync(path.join(world.root, "artifacts-mixtaped.log"), outputs.join("\n\n"));
  }
});
