// Background world supervisor for `control-mixtape`.
// Starts an isolated Mixtape world (seeded repos, `mxtp hub`, Tailscale-identity proxy,
// headless Chromium with a CDP virtual WebAuthn passkey) and serves a localhost-only
// control API for `control-mixtape` subcommands.

import { spawn, execFileSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import net from "node:net";
import path from "node:path";
import { createRequire } from "node:module";
import { pathToFileURL } from "node:url";

const REPO = path.resolve(import.meta.dirname, "../../../..");
const E2E_DIR = path.join(REPO, "e2e");
const BIN = path.join(REPO, "target/debug/mxtp");
const OWNER = "owner@github";

const require = createRequire(path.join(E2E_DIR, "package.json"));
const { chromium } = require("@playwright/test");
const { seed } = await import(pathToFileURL(path.join(E2E_DIR, "lib/seed.mjs")).href);

function parseArgs(argv) {
  const opts = {
    signedOut: false,
    readOnly: false,
    browser: "playwright",
    ardiaPort: Number(process.env.ARDIA_PORT ?? 9222),
  };
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    if (a === "--run-dir") opts.runDir = argv[++i];
    else if (a === "--run-id") opts.runId = argv[++i];
    else if (a === "--signed-out") opts.signedOut = true;
    else if (a === "--read-only") opts.readOnly = true;
    else if (a === "--browser") opts.browser = argv[++i];
    else if (a === "--ardia-port") opts.ardiaPort = Number(argv[++i]);
  }
  if (!opts.runDir || !opts.runId) {
    throw new Error("daemon requires --run-dir and --run-id");
  }
  if (opts.browser !== "playwright" && opts.browser !== "ardia") {
    throw new Error(`unsupported --browser "${opts.browser}" (expected playwright or ardia)`);
  }
  return opts;
}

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

async function waitFor(check, what, ms = 15000) {
  const end = Date.now() + ms;
  for (;;) {
    if (await check()) return;
    if (Date.now() > end) throw new Error(`timed out waiting for ${what}`);
    await new Promise((r) => setTimeout(r, 100));
  }
}

function sandboxEnv(home, extra = {}) {
  return {
    PATH: process.env.PATH,
    LANG: "C.UTF-8",
    HOME: home,
    XDG_CONFIG_HOME: path.join(home, ".config"),
    XDG_DATA_HOME: path.join(home, ".local/share"),
    XDG_STATE_HOME: path.join(home, ".local/state"),
    XDG_CACHE_HOME: path.join(home, ".cache"),
    GIT_CONFIG_GLOBAL: path.join(home, ".gitconfig"),
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_TERMINAL_PROMPT: "0",
    ...extra,
  };
}

function buildRev() {
  try {
    return execFileSync("git", ["rev-parse", "--short", "HEAD"], {
      cwd: REPO,
      encoding: "utf8",
    }).trim();
  } catch {
    return "unknown";
  }
}

function startProxy(world) {
  const server = http.createServer((req, res) => {
    const headers = { ...req.headers };
    delete headers["tailscale-user-login"];
    delete headers.connection;
    headers["tailscale-user-login"] = OWNER;
    const up = http.request(
      { socketPath: world.socket, agent: false, path: req.url, method: req.method, headers },
      (r) => {
        res.writeHead(r.statusCode, r.headers);
        r.pipe(res);
      },
    );
    // Destroy the upstream Unix-socket request when the browser aborts or navigates
    // away (e.g. closing an open `/ui/events` SSE stream) so hub stream slots never leak.
    res.on("close", () => {
      if (!res.writableEnded) up.destroy();
    });
    req.on("error", () => up.destroy());
    up.on("error", () => {
      if (!res.headersSent) res.writeHead(502, { "content-type": "text/plain" });
      res.end("hub unreachable");
    });
    req.pipe(up);
  });
  return new Promise((resolve) => server.listen(world.port, "127.0.0.1", () => resolve(server)));
}

function resolveLocator(page, params) {
  let loc;
  if (params.role) {
    const roleOpts = {};
    if (params.name !== undefined) roleOpts.name = params.name;
    if (params.exact) roleOpts.exact = true;
    loc = page.getByRole(params.role, roleOpts);
  } else if (params.label) {
    loc = page.getByLabel(params.label, { exact: Boolean(params.exact) });
  } else if (params.placeholder) {
    loc = page.getByPlaceholder(params.placeholder, { exact: Boolean(params.exact) });
  } else if (params.text) {
    loc = page.getByText(params.text, { exact: Boolean(params.exact) });
  } else if (params.selector) {
    loc = page.locator(params.selector);
  } else {
    throw new Error("provide --role, --label, --placeholder, --text, or --selector");
  }
  if (params.nth !== undefined) loc = loc.nth(Number(params.nth));
  return loc;
}

async function readJsonBody(req) {
  let data = "";
  for await (const chunk of req) data += chunk;
  return data ? JSON.parse(data) : {};
}

async function main() {
  const opts = parseArgs(process.argv.slice(2));
  const runDir = path.resolve(opts.runDir);
  const worldRoot = path.join(runDir, "world");
  const evidenceDir = path.join(runDir, "evidence");
  const home = path.join(worldRoot, "home");
  fs.mkdirSync(home, { recursive: true });
  fs.mkdirSync(evidenceDir, { recursive: true });
  fs.writeFileSync(
    path.join(home, ".gitconfig"),
    "[user]\n\tname = Mixtape Verify\n\temail = verify@example.invalid\n[init]\n\tdefaultBranch = main\n",
  );

  const world = {
    name: opts.runId,
    root: worldRoot,
    home,
    knowledge: path.join(home, "Knowledge"),
    publicSkills: path.join(home, "Skills"),
    projectsDir: path.join(home, "Projects"),
    remotes: path.join(worldRoot, "remotes"),
    state: path.join(home, ".local/state/mixtape-hub"),
  };
  seed(world);

  const arch = { x64: "x86_64", arm64: "aarch64" }[process.arch] ?? process.arch;
  const dist = path.join(world.state, "dist");
  fs.mkdirSync(dist, { recursive: true, mode: 0o700 });
  fs.copyFileSync(BIN, path.join(dist, `mxtp-linux-${arch}`));

  const runtime = fs.mkdtempSync(path.join(process.env.XDG_RUNTIME_DIR ?? "/tmp", "mxtp-v-"));
  fs.chmodSync(runtime, 0o700);
  world.runtime = runtime;
  world.socket = path.join(runtime, "hub.sock");
  world.port = await freePort();
  world.url = `http://localhost:${world.port}`;
  world.config = path.join(worldRoot, "hub.toml");
  const hubLog = path.join(runDir, "hub.log");

  const configLines = [
    `allowed_logins = ["${OWNER}"]`,
    `knowledge = "~/Knowledge"`,
    `public_skills = "~/Skills"`,
    `projects_dir = "~/Projects"`,
    `machines = ["laptop"]`,
    `socket = "${world.socket}"`,
    `hub_name = "verify-hub"`,
    `first_run_minutes = 30`,
    `serve_uid = ${process.getuid()}`,
  ];
  if (!opts.readOnly) configLines.push(`public_url = "${world.url}"`);
  fs.writeFileSync(world.config, `${configLines.join("\n")}\n`);

  const logFd = fs.openSync(hubLog, "a");
  const hub = spawn(BIN, ["hub"], {
    env: sandboxEnv(home, {
      MIXTAPE_HUB_CONFIG: world.config,
    }),
    stdio: ["ignore", logFd, logFd],
  });
  let hubExited = null;
  hub.on("exit", (code) => (hubExited = code));
  fs.writeFileSync(path.join(runDir, "hub.pid"), `${hub.pid}\n`);
  fs.writeFileSync(path.join(runDir, "daemon.pid"), `${process.pid}\n`);

  await waitFor(() => {
    if (hubExited !== null) {
      throw new Error(`mxtp hub exited (${hubExited}):\n${fs.readFileSync(hubLog, "utf8")}`);
    }
    return fs.existsSync(world.socket);
  }, "hub socket");

  const proxy = await startProxy(world);

  // Wait until HTTP / actually responds 200 (not merely socket bound).
  await waitFor(async () => {
    try {
      const res = await fetch(`${world.url}/`);
      return res.status === 200;
    } catch {
      return false;
    }
  }, "hub HTTP 200");

  let browser;
  let ownsBrowser = true;
  if (opts.browser === "ardia") {
    browser = await chromium.connectOverCDP(`http://127.0.0.1:${opts.ardiaPort}`);
    ownsBrowser = false;
  } else {
    const launchOpts = { headless: true };
    if (process.env.MIXTAPE_VERIFY_CHROMIUM) {
      launchOpts.executablePath = process.env.MIXTAPE_VERIFY_CHROMIUM;
    }
    browser = await chromium.launch(launchOpts);
  }
  const context = await browser.newContext({
    baseURL: world.url,
    viewport: { width: 1366, height: 900 },
  });
  const page = await context.newPage();
  const errors = [];
  page.on("console", (m) => {
    if (m.type() === "error") errors.push(`console: ${m.text()}`);
  });
  page.on("pageerror", (e) => errors.push(`pageerror: ${e.message}`));

  const cdp = await context.newCDPSession(page);
  await cdp.send("WebAuthn.enable", { enableUI: false });
  await cdp.send("WebAuthn.addVirtualAuthenticator", {
    options: {
      protocol: "ctap2",
      transport: "internal",
      hasResidentKey: true,
      hasUserVerification: true,
      isUserVerified: true,
      automaticPresenceSimulation: true,
    },
  });

  let signedIn = false;
  if (!opts.signedOut && !opts.readOnly) {
    await page.goto(`${world.url}/signin`, { waitUntil: "networkidle" });
    await page.getByPlaceholder(/Laptop, phone/).fill("Verify passkey");
    await page.getByRole("button", { name: "Create passkey" }).click();
    await page.waitForURL((u) => !u.pathname.startsWith("/signin"), { timeout: 15000 });
    await page.goto(`${world.url}/`, { waitUntil: "networkidle" });
    signedIn = true;
  } else {
    await page.goto(`${world.url}/`, { waitUntil: "networkidle" });
  }

  const controlToken = crypto.randomBytes(24).toString("hex");
  const controlPort = await freePort();
  let shuttingDown = false;

  async function shutdown() {
    if (shuttingDown) return;
    shuttingDown = true;
    try {
      await context.close();
    } catch {}
    if (ownsBrowser) {
      try {
        await browser.close();
      } catch {}
    }
    await new Promise((r) => proxy.close(r));
    if (hub.exitCode === null) {
      await new Promise((resolve) => {
        hub.once("exit", resolve);
        hub.kill("SIGTERM");
        setTimeout(() => hub.kill("SIGKILL"), 3000).unref();
      });
    }
    fs.rmSync(runtime, { recursive: true, force: true });
    process.exit(0);
  }

  process.on("SIGTERM", shutdown);
  process.on("SIGINT", shutdown);

  const control = http.createServer(async (req, res) => {
    const send = (code, obj) => {
      res.writeHead(code, { "content-type": "application/json" });
      res.end(JSON.stringify(obj));
    };
    if (req.headers["x-control-token"] !== controlToken) {
      return send(403, { error: "unauthorized" });
    }
    try {
      const body = req.method === "POST" ? await readJsonBody(req) : {};
      if (req.url === "/health") {
        return send(200, {
          ok: hub.exitCode === null,
          runId: opts.runId,
          url: world.url,
          hubPid: hub.pid,
          daemonPid: process.pid,
          signedIn,
          currentUrl: page.url(),
          errors: [...errors],
        });
      }
      if (req.url === "/shutdown") {
        send(200, { ok: true });
        setTimeout(() => shutdown(), 20);
        return;
      }
      if (req.url === "/browser/goto") {
        const target = body.target.startsWith("http") ? body.target : `${world.url}${body.target}`;
        const resp = await page.goto(target, { waitUntil: "networkidle" });
        return send(200, {
          status: resp ? resp.status() : null,
          url: page.url(),
          title: await page.title(),
          errors: [...errors],
        });
      }
      if (req.url === "/browser/click") {
        const loc = resolveLocator(page, body);
        const timeout = body.timeout ?? 10000;
        if (body.waitNav) {
          const prevUrl = page.url();
          const loadWait = page.waitForEvent("load", { timeout });
          const pjaxWait = page.waitForURL((u) => u.href !== prevUrl, { timeout });
          // Prevent unhandled rejection from whichever branch loses the race.
          loadWait.catch(() => {});
          pjaxWait.catch(() => {});
          await Promise.all([
            Promise.race([loadWait, pjaxWait]),
            loc.click({ timeout }),
          ]);
          await page.waitForLoadState("networkidle", { timeout }).catch(() => {});
        } else {
          await loc.click({ timeout });
          await page.waitForLoadState("networkidle", { timeout }).catch(() => {});
        }
        return send(200, { url: page.url(), title: await page.title(), errors: [...errors] });
      }
      if (req.url === "/browser/fill") {
        const loc = resolveLocator(page, body);
        await loc.fill(body.value ?? "", { timeout: body.timeout ?? 10000 });
        return send(200, { ok: true, url: page.url() });
      }
      if (req.url === "/browser/select") {
        const loc = resolveLocator(page, body);
        const chosen = await loc.selectOption(body.value, { timeout: body.timeout ?? 10000 });
        return send(200, { ok: true, chosen, url: page.url() });
      }
      if (req.url === "/browser/check" || req.url === "/browser/uncheck") {
        const loc = resolveLocator(page, body);
        if (req.url.endsWith("/check")) await loc.check({ timeout: body.timeout ?? 10000 });
        else await loc.uncheck({ timeout: body.timeout ?? 10000 });
        return send(200, { ok: true, url: page.url() });
      }
      if (req.url === "/browser/wait") {
        const timeout = body.timeout ?? 10000;
        if (body.url) {
          await page.waitForURL((u) => u.href.includes(body.url), { timeout });
        } else {
          const loc = resolveLocator(page, body);
          await loc.waitFor({ state: "visible", timeout });
        }
        return send(200, { ok: true, url: page.url() });
      }
      if (req.url === "/browser/snapshot") {
        const target = body.selector ? page.locator(body.selector).first() : page.locator("body");
        const aria = await target.ariaSnapshot();
        if (body.path) {
          fs.mkdirSync(path.dirname(body.path), { recursive: true });
          fs.writeFileSync(body.path, `${aria}\n`);
        }
        return send(200, { url: page.url(), path: body.path ?? null, aria });
      }
      if (req.url === "/browser/screenshot") {
        const VIEWPORTS = {
          phone: { width: 390, height: 844 },
          desktop: { width: 1366, height: 900 },
        };
        if (typeof body.path !== "string" || body.path.length === 0) {
          return send(400, { error: "missing --path" });
        }
        if (
          body.viewport !== undefined &&
          (typeof body.viewport !== "string" || !Object.hasOwn(VIEWPORTS, body.viewport))
        ) {
          return send(400, {
            error: `invalid --viewport "${body.viewport}" (expected desktop or phone)`,
          });
        }
        if (
          body.theme !== undefined &&
          (typeof body.theme !== "string" || !["light", "dark", "system"].includes(body.theme))
        ) {
          return send(400, {
            error: `invalid --theme "${body.theme}" (expected light, dark, or system)`,
          });
        }

        const prevViewport = body.viewport !== undefined ? page.viewportSize() : null;
        let viewportChanged = false;
        let prevThemeState = null;
        let overflow;
        let succeeded = false;
        try {
          if (body.viewport !== undefined) {
            await page.setViewportSize(VIEWPORTS[body.viewport]);
            viewportChanged = true;
          }
          if (body.theme !== undefined) {
            prevThemeState = await page.evaluate((next) => {
              const root = document.documentElement;
              const hadTheme = root.getAttribute("data-theme");
              const buttons = Array.from(document.querySelectorAll("[data-theme-pick]"));
              const prevPressed = buttons.map((b) => b.getAttribute("aria-pressed"));
              if (next === "system") root.removeAttribute("data-theme");
              else root.setAttribute("data-theme", next);
              for (const b of buttons) {
                b.setAttribute(
                  "aria-pressed",
                  b.getAttribute("data-theme-pick") === next ? "true" : "false",
                );
              }
              return { hadTheme, prevPressed };
            }, body.theme);
          }
          fs.mkdirSync(path.dirname(body.path), { recursive: true });
          await page.screenshot({
            path: body.path,
            fullPage: body.fullPage !== false,
            animations: "disabled",
          });
          overflow = await page.evaluate(
            () => document.documentElement.scrollWidth > document.documentElement.clientWidth,
          );
          succeeded = true;
        } finally {
          let restoreErr = null;
          if (prevThemeState !== null) {
            try {
              await page.evaluate(({ hadTheme, prevPressed }) => {
                const root = document.documentElement;
                if (hadTheme === null) root.removeAttribute("data-theme");
                else root.setAttribute("data-theme", hadTheme);
                const buttons = Array.from(document.querySelectorAll("[data-theme-pick]"));
                const activeMode =
                  hadTheme === "light" || hadTheme === "dark" ? hadTheme : "system";
                buttons.forEach((b, idx) => {
                  if (idx < prevPressed.length) {
                    if (prevPressed[idx] === null) b.removeAttribute("aria-pressed");
                    else b.setAttribute("aria-pressed", prevPressed[idx]);
                  } else {
                    b.setAttribute(
                      "aria-pressed",
                      b.getAttribute("data-theme-pick") === activeMode ? "true" : "false",
                    );
                  }
                });
              }, prevThemeState);
            } catch (err) {
              restoreErr = err;
            }
          }
          if (viewportChanged && prevViewport) {
            try {
              await page.setViewportSize(prevViewport);
            } catch (err) {
              if (!restoreErr) restoreErr = err;
            }
          }
          if (succeeded && restoreErr) throw restoreErr;
        }
        return send(200, {
          url: page.url(),
          path: body.path,
          viewport: body.viewport ?? "current",
          theme: body.theme ?? "current",
          horizontalOverflow: overflow,
          errors: [...errors],
        });
      }
      if (req.url === "/browser/text") {
        const loc = body.selector ? page.locator(body.selector).first() : page.locator("main, #main").first();
        const text = await loc.innerText({ timeout: body.timeout ?? 10000 });
        return send(200, { url: page.url(), text });
      }
      if (req.url === "/browser/errors") {
        const out = [...errors];
        if (body.clear) errors.length = 0;
        return send(200, { errors: out });
      }
      return send(404, { error: `unknown endpoint ${req.url}` });
    } catch (err) {
      return send(500, { error: err?.message ?? String(err) });
    }
  });

  await new Promise((resolve) => control.listen(controlPort, "127.0.0.1", resolve));

  const state = {
    ready: true,
    runId: opts.runId,
    runDir,
    worldRoot,
    evidenceDir,
    home,
    knowledge: world.knowledge,
    publicSkills: world.publicSkills,
    projectsDir: world.projectsDir,
    hubConfig: world.config,
    hubLog,
    socket: world.socket,
    runtime,
    url: world.url,
    port: world.port,
    controlPort,
    controlToken,
    hubPid: hub.pid,
    daemonPid: process.pid,
    bin: BIN,
    buildRev: buildRev(),
    browser: opts.browser,
    ardiaPort: opts.browser === "ardia" ? opts.ardiaPort : null,
    signedIn,
    readOnly: opts.readOnly,
    startedAt: new Date().toISOString(),
  };
  const statePath = path.join(runDir, "state.json");
  fs.writeFileSync(statePath, `${JSON.stringify(state, null, 2)}\n`, { mode: 0o600 });
}

main().catch((err) => {
  process.stderr.write(`${err?.stack ?? err}\n`);
  process.exit(1);
});
