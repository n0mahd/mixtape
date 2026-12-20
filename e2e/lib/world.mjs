// A throwaway Mixtape: seeded git repos with local bare remotes, a hub on its own socket,
// and a proxy in front that adds the Tailscale identity the way `tailscale serve` does.
// Nothing here reads or writes the real home folder: every process gets HOME, XDG_* and
// GIT_CONFIG_GLOBAL inside the world.

import { spawn, execFileSync } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import net from "node:net";
import path from "node:path";
import { seed } from "./seed.mjs";

export const REPO = path.resolve(import.meta.dirname, "../..");
export const RUN_DIR = process.env.MIXTAPE_VERIFY_RUN ?? path.join(REPO, "target/verify/dev");
export const BIN = path.join(REPO, "target/debug");
export const OWNER = "owner@github";

/** Builds the pure-Go binary once per run (globalSetup), unless CI already prebuilt it. */
export function buildBinaries() {
  const mxtp = path.join(BIN, "mxtp");
  const hubLink = path.join(BIN, "mixtape-hub");
  if (process.env.MIXTAPE_SKIP_BUILD === "1") {
    if (!fs.existsSync(mxtp)) throw new Error(`MIXTAPE_SKIP_BUILD=1 but ${mxtp} is missing`);
    if (!fs.existsSync(hubLink)) fs.symlinkSync("mxtp", hubLink);
    return;
  }
  fs.mkdirSync(BIN, { recursive: true });
  execFileSync("go", ["build", "-trimpath", "-o", mxtp, "./cmd/mxtp"], {
    cwd: REPO,
    env: { ...process.env, CGO_ENABLED: "0" },
    stdio: "inherit",
  });
  fs.rmSync(hubLink, { force: true });
  fs.symlinkSync("mxtp", hubLink);
}

export function freePort() {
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
    await new Promise((r) => setTimeout(r, 15));
  }
}

/** Environment for any process that belongs to `home`. */
export function sandboxEnv(home, extra = {}) {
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

export function git(world, dir, ...args) {
  return execFileSync("git", args, {
    cwd: dir,
    env: sandboxEnv(world.home),
    encoding: "utf8",
  }).trim();
}

/**
 * Starts a world. `name` labels its folder under the run directory, which survives
 * cleanup as evidence. Options: `login` (identity the proxy adds; null sends none),
 * `tailscaledUid` (the `serve_uid` the hub believes; default this user, as the proxy runs),
 * `firstRunMinutes`, `readOnly` (no public_url), `seedWith` (extra seeding callback),
 * `env` (extra environment for the hub and `hubCli`: an object, or a function of the world,
 * such as a PATH with a fake `ssh` first).
 */
export async function createWorld(name, opts = {}) {
  const root = path.join(RUN_DIR, "worlds", `${name}-${process.pid}-${Date.now()}`);
  const home = path.join(root, "home");
  fs.mkdirSync(home, { recursive: true });
  fs.writeFileSync(
    path.join(home, ".gitconfig"),
    "[user]\n\tname = Mixtape Verify\n\temail = verify@example.invalid\n[init]\n\tdefaultBranch = main\n",
  );
  const world = {
    name,
    root,
    home,
    knowledge: path.join(home, "Knowledge"),
    publicSkills: path.join(home, "Skills"),
    projectsDir: path.join(home, "Projects"),
    remotes: path.join(root, "remotes"),
    state: path.join(home, ".local/state/mixtape-hub"),
    procs: [],
    servers: [],
    // Per-path answers the proxy gives instead of the hub's (see `overrideResponse`).
    overrides: new Map(),
    login: opts.login === undefined ? OWNER : opts.login,
  };
  seed(world, RUN_DIR);
  if (opts.seedWith) opts.seedWith(world);
  // Decision 0041: no pairing codes without a build to hand out, so a world has one, as an
  // owner who followed the hub guide would. `noBuild` starts without.
  if (!opts.noBuild) publishDebugBuild(world);
  world.env = typeof opts.env === "function" ? await opts.env(world) : (opts.env ?? {});

  // Unix socket paths are limited to 108 bytes, so the socket lives in a short folder.
  const runtime = fs.mkdtempSync(path.join(process.env.XDG_RUNTIME_DIR ?? "/tmp", "av-"));
  fs.chmodSync(runtime, 0o700);
  world.runtime = runtime;
  world.socket = path.join(runtime, "hub.sock");
  world.port = await freePort();
  world.url = `http://localhost:${world.port}`;
  world.config = path.join(root, "hub.toml");
  const lines = [
    `allowed_logins = ["${OWNER}"]`,
    `knowledge = "~/Knowledge"`,
    `public_skills = "~/Skills"`,
    `projects_dir = "~/Projects"`,
    `machines = ["laptop"]`,
    `socket = "${world.socket}"`,
    `hub_name = "verify-hub"`,
    `first_run_minutes = ${opts.firstRunMinutes ?? 30}`,
  ];
  if (!opts.readOnly) lines.push(`public_url = "${world.url}"`);
  // The hub believes the login only on connections from tailscaled's user (root, by
  // default). The proxy standing in for it runs as this user, so the world names this
  // user; `tailscaledUid: null` keeps the hub's default, which the proxy can't meet.
  const tailscaled = opts.tailscaledUid === undefined ? process.getuid() : opts.tailscaledUid;
  if (tailscaled !== null) lines.push(`serve_uid = ${tailscaled}`);
  fs.writeFileSync(world.config, lines.join("\n") + "\n");

  world.hubLog = path.join(root, "hub.log");
  await startHub(world);
  world.servers.push(await startProxy(world));
  return world;
}

function distBuildTarget(world) {
  const arch = { x64: "x86_64", arm64: "aarch64" }[process.arch] ?? process.arch;
  const dist = path.join(world.state, "dist");
  // The hub keeps its state closed to others (0700); create it that way before it does.
  fs.mkdirSync(dist, { recursive: true, mode: 0o700 });
  const file = path.join(dist, `mxtp-linux-${arch}`);
  fs.rmSync(file, { force: true });
  return { arch, file };
}

/**
 * Puts a tiny executable wrapper that execs the debug mxtp where the hub hands builds
 * out (`<state>/dist/`). Avoids copying and SHA-256 hashing a 200+ MiB debug binary on
 * every world start and Send; install journeys call `publishRealBuild` to test the full binary.
 */
export function publishDebugBuild(world) {
  const { arch, file } = distBuildTarget(world);
  fs.writeFileSync(file, `#!/bin/sh\nexec "${path.join(BIN, "mxtp")}" "$@"\n`, { mode: 0o755 });
  return { arch, file };
}

/** Hard-links (or copies) the real debug mxtp binary into `<state>/dist/`. */
export function publishRealBuild(world) {
  const { arch, file } = distBuildTarget(world);
  const src = path.join(BIN, "mxtp");
  try {
    fs.linkSync(src, file);
  } catch {
    fs.copyFileSync(src, file);
  }
  return { arch, file };
}

/** Starts (or restarts) the hub process for `world`. */
export async function startHub(world) {
  // A stopped hub leaves its socket file behind; waiting for it would pass at once.
  fs.rmSync(world.socket, { force: true });
  const log = fs.openSync(world.hubLog, "a");
  const hub = spawn(path.join(BIN, "mxtp"), ["hub"], {
    env: sandboxEnv(world.home, {
      ...world.env,
      MIXTAPE_HUB_CONFIG: world.config,
    }),
    stdio: ["ignore", log, log],
  });
  world.hub = hub;
  world.procs.push(hub);
  // So an aborted run's hub can be stopped by PID, never by name.
  fs.writeFileSync(path.join(world.root, "hub.pid"), `${hub.pid}\n`);
  let exited = null;
  hub.on("exit", (code) => (exited = code));
  await waitFor(
    () => {
      if (exited !== null)
        throw new Error(`mixtape-hub exited (${exited}):\n${fs.readFileSync(world.hubLog, "utf8")}`);
      return fs.existsSync(world.socket);
    },
    "the hub socket",
  );
}

/** Stops the hub only (for "hub is down" journeys). */
export async function stopHub(world) {
  const hub = world.hub;
  if (!hub || hub.exitCode !== null) return;
  await new Promise((resolve) => {
    hub.once("exit", resolve);
    hub.kill("SIGTERM");
  });
}

function startProxy(world) {
  const server = http.createServer((req, res) => {
    const override = world.overrides.get(req.url);
    if (override) return override(req, res);
    const headers = { ...req.headers };
    // tailscale serve replaces any identity the client sent with the real one.
    delete headers["tailscale-user-login"];
    delete headers.connection;
    if (world.login) headers["tailscale-user-login"] = world.login;
    const chunks = [];
    req.on("error", () => res.destroy());
    req.on("data", (c) => chunks.push(c));
    req.on("end", () => {
      const body = chunks.length ? Buffer.concat(chunks) : null;
      if (body) {
        delete headers["transfer-encoding"];
        headers["content-length"] = String(body.length);
      }
      // Fresh Unix socket per request (`agent: false`) + single atomic write of headers
      // and body prevents Node keep-alive pooling and hyper's early-401 close from
      // racing `req.pipe(up)` into spurious EPIPE -> 502 errors.
      const up = http.request(
        { socketPath: world.socket, agent: false, path: req.url, method: req.method, headers },
        (r) => {
          res.writeHead(r.statusCode, r.headers);
          r.pipe(res);
        },
      );
      res.on("close", () => {
        if (!res.writableEnded) up.destroy();
      });
      up.on("error", () => {
        if (!res.headersSent) res.writeHead(502, { "content-type": "text/plain" });
        res.end("hub unreachable");
      });
      if (body) up.end(body);
      else up.end();
    });
  });
  return new Promise((resolve) => server.listen(world.port, "127.0.0.1", () => resolve(server)));
}

/**
 * Plays someone between a machine and the hub: while active, the proxy answers requests
 * for exactly `urlPath` with `answer(req, res)` instead of passing them to the hub. Every
 * other path still reaches the hub. Returns a function that puts the honest path back.
 */
export function overrideResponse(world, urlPath, answer) {
  world.overrides.set(urlPath, answer);
  return () => world.overrides.delete(urlPath);
}

/** A raw request straight to the hub socket, bypassing the proxy (no identity added). */
export function rawRequest(world, { method = "GET", path: p = "/", headers = {}, body } = {}) {
  return new Promise((resolve, reject) => {
    const req = http.request({ socketPath: world.socket, path: p, method, headers }, (res) => {
      let data = "";
      res.on("data", (c) => (data += c));
      res.on("end", () => resolve({ status: res.statusCode, headers: res.headers, body: data }));
    });
    req.on("error", reject);
    if (body) req.write(body);
    req.end();
  });
}

/** Runs a `mxtp hub` subcommand (setup, pair-code, token) as the hub's user. */
export function hubCli(world, ...args) {
  return execFileSync(path.join(BIN, "mxtp"), ["hub", ...args], {
    env: sandboxEnv(world.home, { ...world.env, MIXTAPE_HUB_CONFIG: world.config }),
    encoding: "utf8",
  });
}

/** A client machine: its own fake HOME, where mxtp runs and harness folders live. */
export function machine(world, name) {
  const home = path.join(world.root, "machines", name);
  fs.mkdirSync(home, { recursive: true });
  fs.writeFileSync(
    path.join(home, ".gitconfig"),
    "[user]\n\tname = Mixtape Verify\n\temail = verify@example.invalid\n",
  );
  const m = {
    name,
    home,
    // Async on purpose: mxtp talks to the hub through the proxy in this process, so a
    // synchronous child would deadlock it.
    mxtp(...args) {
      return new Promise((resolve, reject) => {
        const child = spawn(path.join(BIN, "mxtp"), args, {
          env: sandboxEnv(home),
          stdio: ["ignore", "pipe", "pipe"],
        });
        let out = "";
        child.stdout.on("data", (d) => (out += d));
        child.stderr.on("data", (d) => (out += d));
        const timer = setTimeout(() => child.kill("SIGKILL"), 90000);
        child.on("error", reject);
        child.on("close", (code) => {
          clearTimeout(timer);
          resolve({ code, out });
        });
      });
    },
    read: (rel) => fs.readFileSync(path.join(home, rel), "utf8"),
    exists: (rel) => fs.existsSync(path.join(home, rel)),
    link: (rel) => {
      try {
        return fs.readlinkSync(path.join(home, rel));
      } catch {
        return null;
      }
    },
  };
  return m;
}

/** Kills what this world started. Keeps every file: they are the evidence. */
export async function destroyWorld(world) {
  if (!world) return;
  for (const s of world.servers) await new Promise((r) => s.close(r));
  for (const p of world.procs) {
    if (p.exitCode === null) {
      await new Promise((resolve) => {
        p.once("exit", resolve);
        p.kill("SIGTERM");
        setTimeout(() => p.kill("SIGKILL"), 3000).unref();
      });
    }
  }
  fs.rmSync(world.runtime, { recursive: true, force: true });
}
