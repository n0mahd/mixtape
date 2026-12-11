// Helpers for the distribution journeys: Send, pairing, installing mxtp and reading
// what it wrote on a fake machine. Everything a machine runs gets that machine's HOME.

import { execFileSync, spawn } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { expect } from "@playwright/test";
import { BIN, git, machine, publishRealBuild, sandboxEnv } from "./world.mjs";
import { manualReview } from "./owner.mjs";

export { publishRealBuild };

/** The folder whose presence makes mxtp treat a harness as set up (Layout::marker). */
const MARKERS = {
  claude: ".claude",
  codex: ".codex",
  opencode: ".config/opencode",
  pi: ".pi/agent",
  antigravity: ".gemini/config",
  amp: ".config/amp",
  muse: ".config/muse",
  grok: ".grok",
  cursor: ".cursor",
  gemini: ".gemini/tmp",
  copilot: ".copilot",
  kiro: ".kiro",
};

/** Makes the harness folders exist on a machine, as if those agents were installed. */
export function installHarnesses(m, names = Object.keys(MARKERS)) {
  for (const n of names) fs.mkdirSync(path.join(m.home, MARKERS[n]), { recursive: true });
}

/** Writes a file on a machine (relative to its HOME). */
export function put(m, rel, text) {
  const file = path.join(m.home, rel);
  fs.mkdirSync(path.dirname(file), { recursive: true });
  fs.writeFileSync(file, text);
}

/**
 * Every file, folder and link under `dir`: path → content, `dir`, or `-> target`.
 * `skip` lists relative paths left out with everything under them.
 */
export function tree(dir, skip = []) {
  const out = {};
  const walk = (d) => {
    for (const e of fs.readdirSync(d, { withFileTypes: true })) {
      const p = path.join(d, e.name);
      const rel = path.relative(dir, p);
      if (skip.includes(rel)) continue;
      if (e.isSymbolicLink()) out[rel] = `-> ${fs.readlinkSync(p)}`;
      else if (e.isDirectory()) {
        out[rel] = "dir";
        walk(p);
      } else out[rel] = fs.readFileSync(p, "utf8");
    }
  };
  if (fs.existsSync(dir)) walk(dir);
  return out;
}

/** Commits files in a repo by hand, as the owner editing plain files would. */
export function commitFiles(world, dir, files, message) {
  for (const [rel, text] of Object.entries(files)) {
    const file = path.join(dir, rel);
    fs.mkdirSync(path.dirname(file), { recursive: true });
    fs.writeFileSync(file, text);
  }
  git(world, dir, "add", "-A");
  git(world, dir, "commit", "-q", "-m", message);
  return git(world, dir, "rev-parse", "HEAD");
}

/** The commit a bare remote's main points at. */
export const remoteHead = (world, name) => git(world, path.join(world.remotes, `${name}.git`), "rev-parse", "main");

// ---------------------------------------------------------------- the owner's side

/**
 * Presses "Add a machine" on the Machines page and returns the one command it shows and
 * that command's one-time code. Each call goes back to the page, so each gives a new code.
 */
export async function pairCode(owner) {
  await gotoPage(owner, "/machines");
  await owner.locator("form.setting-row[action='/machines/pair']").getByRole("button", { name: "Add a machine" }).click();
  const command = (await addMachineSection(owner).locator("pre.ink-block").textContent()).trim();
  const code = command.split(" ").pop();
  return { command, code };
}

/** The "Add a machine" section that holds the install command once the button is pressed. */
export const addMachineSection = (owner) =>
  owner.locator("section.section", { has: owner.getByRole("heading", { name: "Add a machine", level: 2 }) });

/** Navigates to `url`, retrying if `/ui/events` SSE reload interrupts the navigation. */
export async function gotoPage(owner, url) {
  const target = new URL(url, "http://mixtape.invalid");
  for (let attempt = 0; attempt < 3; attempt++) {
    try {
      await owner.goto(url, { waitUntil: "load", timeout: 20000 });
      await owner.waitForLoadState("load");
      const current = new URL(owner.url());
      if (current.pathname === target.pathname && current.search === target.search && current.hash === target.hash) {
        return;
      }
      if (attempt === 2) {
        throw new Error(`Expected navigation to ${url}, landed on ${owner.url()}`);
      }
    } catch (err) {
      if (attempt === 2 || !/interrupted by another navigation|ERR_ABORTED|Timeout/i.test(String(err))) throw err;
      await owner.waitForLoadState("load").catch(() => {});
    }
  }
}

/** How many updates Settings lists. */
export async function updateCount(owner) {
  await gotoPage(owner, "/settings");
  return Number(await owner.locator("#updates .section-head .count").textContent());
}

/**
 * Gets every saved change into an update and waits until it is stored. Background sync
 * (decision 0108) sends saves on its own, with no tap: this waits for it to settle. While
 * sync is paused, or a new passkey list or mxtp build waits for the owner, Settings
 * offers Send update instead, and this presses it (one passkey tap).
 */
export async function sendNow(owner) {
  let state = "";
  await expect
    .poll(
      async () => {
        state = await syncState(owner);
        return state;
      },
      { timeout: 30000, intervals: [100, 200, 400] },
    )
    .not.toBe("busy");
  if (state !== "send") return;
  await gotoPage(owner, "/settings");
  const button = owner.locator("#updates [data-send-update] [data-action='send']");
  if (!(await button.count())) return;
  await button.click();
  // Sent (through "Check before sending" when hooks or passkeys changed), or nothing new.
  await Promise.race([
    owner.waitForURL(/flash=sent/),
    owner.locator("#updates").getByText(NOTHING_NEW).waitFor(),
  ]);
}

/**
 * Settings' view of background sync: "send" when it offers an owner-signed Send, "busy"
 * while a round runs or a change waits for one, else the sync key's state ("synced",
 * "held", "paused" or "off"). Inspects `/settings` via Playwright's cookie-sharing
 * APIRequestContext so polling never races with `/ui/events` SSE reloads in `mixtape.js`.
 */
async function syncState(owner) {
  const res = await owner.request.get("/settings");
  if (!res.ok()) return "busy";
  const html = await res.text();
  if (/\bdata-send-update\b/.test(html)) return "send";
  const state = html.match(/\bid="sync"[^>]*\bdata-sync="([^"]+)"/)?.[1] ?? "off";
  const sending = html.includes("Background sync is sending it.");
  return state === "syncing" || sending ? "busy" : state;
}

/** Pause sync in Settings: changes stay on the hub until Resume. */
export async function pauseSync(owner) {
  await gotoPage(owner, "/settings#sync");
  await owner.locator("#sync").getByRole("button", { name: "Pause sync" }).click();
  await owner.locator('#sync[data-sync="paused"]').waitFor();
}

/** Resume sync in Settings: one passkey tap. */
export async function resumeSync(owner) {
  await gotoPage(owner, "/settings#sync");
  await owner.locator("#sync").getByRole("button", { name: "Resume sync" }).click();
  await owner.locator('#sync[data-sync]:not([data-sync="paused"]):not([data-sync="off"])').waitFor();
}

/** What Send says when the machines already have everything (decision 0040's branch). */
const NOTHING_NEW = "Your machines already have everything.";

// ---------------------------------------------------------------- the machine's side

/** Creates a named CLI token in Settings → CLI tokens and returns `{ command, token }`. */
export async function createCliToken(owner, name) {
  await gotoPage(owner, "/settings#cli-tokens");
  const form = owner.locator("form[action='/settings/tokens']");
  await form.getByLabel("Name the CLI token").fill(name);
  await form.getByRole("button", { name: "Create token" }).click();
  await expect(owner.locator("#cli-tokens pre[data-token]")).toBeVisible();
  const command = (await owner.locator("#cli-tokens pre.ink-block").first().textContent()).trim();
  const token = (await owner.locator("#cli-tokens pre[data-token]").textContent()).trim();
  return { command, token };
}

/** `mixtape-hub keystore set <name>`, the key typed on standard input. */
export function storeKey(world, name, key) {
  return run(path.join(BIN, "mixtape-hub"), ["keystore", "set", name], {
    env: sandboxEnv(world.home, { ...world.env, MIXTAPE_HUB_CONFIG: world.config }),
    input: `${key}\n`,
  });
}

/** Confirms "Check before sending" and waits for the post-send redirect. */
export async function confirmReview(owner) {
  await owner.locator("section[data-pending] [data-action='send']").click();
  await owner.waitForURL((u) => u.searchParams.has("flash") || u.searchParams.has("sent"));
  manualReview(owner, false);
}

/**
 * Clicks Send update in Settings. With `look`, stops on "Check before sending" (asserting it
 * opened) so the caller can inspect it and call `confirmReview(owner)`. Otherwise confirms
 * any review page automatically.
 */
export async function sendWithReview(owner, { look = false } = {}) {
  manualReview(owner);
  try {
    await gotoPage(owner, "/settings");
    await owner.locator("#updates").getByRole("button", { name: "Send update" }).click();
    await owner.waitForURL((u) => u.pathname.startsWith("/send/review/") || u.searchParams.has("flash"));
    const onReview = new URL(owner.url()).pathname.startsWith("/send/review/");
    if (look) {
      expect(onReview, "the update is shown on Check before sending first").toBe(true);
      return;
    }
    if (onReview) await confirmReview(owner);
    else manualReview(owner, false);
  } catch (e) {
    manualReview(owner, false);
    throw e;
  }
}

/**
 * Writes an executable atomically without this process ever holding it open for writing,
 * avoiding ETXTBSY and never clobbering a hard-linked file in place.
 */
export function writeExecutable(file, text) {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  const tmp = `${file}.tmp.${process.pid}.${Date.now()}`;
  execFileSync("sh", ["-c", 'cat > "$1" && chmod 755 "$1" && mv -f "$1" "$2"', "sh", tmp, file], { input: text });
}

/**
 * Fake machine tools in `<root>/fakebin`: `machine/systemctl` and `machine/loginctl` record
 * their arguments and do nothing (so no install can reach the real systemd user session),
 * and `ssh` runs its command locally as the machine named by the target, in that
 * machine's HOME under `<root>/machines/<host>`, with the shims first on PATH.
 */
export function writeFakeBin(root) {
  const bin = path.join(root, "fakebin");
  const shims = path.join(bin, "machine");
  for (const tool of ["systemctl", "loginctl"])
    writeExecutable(path.join(shims, tool), `#!/bin/sh\nprintf '%s\\n' "${tool} $*" >> "$HOME/.fake-${tool}.log"\nexit 0\n`);
  writeExecutable(
    path.join(bin, "ssh"),
    `#!/bin/sh
# Fake ssh: logs its arguments, then runs the last one as the machine after --.
printf '%s\\n' "$*" >> "${root}/ssh.log"
target=""; seen=""
for a; do
  if [ -n "$seen" ] && [ -z "$target" ]; then target="$a"; fi
  [ "$a" = "--" ] && seen=1
  cmd="$a"
done
host="\${target#*@}"
home="${root}/machines/$host"
[ -d "$home" ] || { echo "ssh: Could not resolve hostname $host: Name or service not known" >&2; exit 255; }
exec "${shims}/../run-as" "$host" "$home" "$cmd"
`,
  );
  // Runs a command as a machine: its HOME, its name (a private UTS namespace) and the shims.
  // `setsid` detaches from any controlling /dev/tty so the install script runs non-interactively
  // even when the hub itself was spawned under a PTY (as during SSH install journeys).
  writeExecutable(
    path.join(bin, "run-as"),
    `#!/bin/sh
host="$1"; home="$2"; cmd="$3"
exec setsid -w env -i PATH="${shims}:/usr/local/bin:/usr/bin:/bin" HOME="$home" USER=verify LANG=C.UTF-8 \\
  XDG_CONFIG_HOME="$home/.config" XDG_DATA_HOME="$home/.local/share" XDG_STATE_HOME="$home/.local/state" \\
  XDG_CACHE_HOME="$home/.cache" GIT_CONFIG_GLOBAL="$home/.gitconfig" GIT_CONFIG_NOSYSTEM=1 \\
  unshare -r -u sh -c 'hostname "$1" && exec sh -c "$2"' sh "$host" "$cmd"
`,
  );
  return { bin, shims, ssh: path.join(bin, "ssh"), runAs: path.join(bin, "run-as"), log: path.join(root, "ssh.log") };
}

/**
 * Runs a program without blocking: the proxy in front of the hub lives in this process,
 * so a synchronous child that talks to the hub (as `machine().mxtp` does) would wait
 * on a proxy that can't answer. Resolves to `{ code, out }` with stdout and stderr.
 */
export function run(program, args, { env, timeout = 90000, input } = {}) {
  return new Promise((resolve, reject) => {
    // detached: true starts a new session without a controlling /dev/tty, so the install
    // script's interactive prompt never hangs when Playwright itself runs under a PTY.
    const stdin = input === undefined ? "ignore" : "pipe";
    const child = spawn(program, args, { env, stdio: [stdin, "pipe", "pipe"], detached: true });
    if (input !== undefined) child.stdin.end(input);
    let out = "";
    child.stdout.on("data", (d) => (out += d));
    child.stderr.on("data", (d) => (out += d));
    const timer = setTimeout(() => {
      try {
        process.kill(-child.pid, "SIGKILL");
      } catch {
        child.kill("SIGKILL");
      }
    }, timeout);
    child.on("error", reject);
    child.on("close", (code) => {
      clearTimeout(timer);
      resolve({ code, out });
    });
  });
}

/** `mxtp ...args` as machine `m`; `path` puts extra folders first on its PATH. */
export function mxtp(m, args, { path: extra, input } = {}) {
  const env = sandboxEnv(m.home, extra ? { PATH: `${extra}:${process.env.PATH}` } : {});
  return run(path.join(BIN, "mxtp"), args, { env, input });
}

/** Runs a shell command as machine `m` (its HOME, its hostname, systemctl shimmed). */
export const runAsMachine = (fake, m, command) => run(fake.runAs, [m.name, m.home, command]);

/** `mixtape-hub ...args` as the hub's user, with the world's extra environment. */
export const hubCommand = (world, ...args) =>
  run(path.join(BIN, "mixtape-hub"), args, {
    env: sandboxEnv(world.home, { ...world.env, MIXTAPE_HUB_CONFIG: world.config }),
    timeout: 240000,
  });

/** Pairs machine `m` with a fresh code from the Machines page. */
export async function pairMachine(owner, world, m) {
  const { code } = await pairCode(owner);
  const r = await mxtp(m, ["pair", world.url, code, "--machine", m.name]);
  expect(r.code, r.out).toBe(0);
  return r;
}

/** A machine's harness files: everything but mxtp's own copies and state. */
export const harnessFiles = (m) => tree(m.home, [".local/share/mixtape", ".local/state/mixtape-client"]);

/** The local copy of a source on a machine. */
export const copy = (m, rel) => path.join(m.home, ".local/share/mixtape/sources", rel);

// ---------------------------------------------------------------- gateway & skill placement checks

const SKILL_READ_DIRS = {
  "claude-code": [".claude/skills"],
  codex: [".agents/skills", ".codex/skills"],
  "open-code": [".config/opencode/skills", ".claude/skills", ".agents/skills"],
  pi: [".pi/agent/skills", ".agents/skills"],
};

/** Whether `agent` has switched skill `name` off in its own settings on machine `m`. */
function switchedOff(m, agent, name) {
  const read = (rel) => (m.exists(rel) ? m.read(rel) : "");
  switch (agent) {
    case "claude-code":
      return JSON.parse(read(".claude/settings.json") || "{}").skillOverrides?.[name] === "off";
    case "codex":
      return new RegExp(`\\[\\[skills\\.config\\]\\][^\\[]*${name}/SKILL\\.md[^\\[]*enabled = false`).test(read(".codex/config.toml"));
    case "open-code":
      return new RegExp(`"${name}": "deny"`).test(read(".config/opencode/opencode.jsonc"));
    case "pi":
      return (JSON.parse(read(".pi/agent/settings.json") || "{}").skills ?? []).some((s) => s.startsWith("-") && s.includes(`${name}/SKILL.md`));
    default:
      return false;
  }
}

/** Whether `agent` would load skill `name` from its home folders on machine `m`. */
export const seesSkill = (m, agent, name) => SKILL_READ_DIRS[agent].some((d) => m.exists(`${d}/${name}/SKILL.md`)) && !switchedOff(m, agent, name);

export const rpc = (id, method, params) => JSON.stringify({ jsonrpc: "2.0", id, method, ...(params ? { params } : {}) });

/** Stand-in HTTP MCP server recording each call's Authorization, method and tool name. */
export function upstreamMcp({ textFor = (name) => `called ${name}` } = {}) {
  const seen = [];
  const server = http.createServer((req, res) => {
    let body = "";
    req.on("data", (c) => (body += c));
    req.on("end", () => {
      const msg = JSON.parse(body);
      seen.push({ auth: req.headers.authorization ?? "", method: msg.method, name: msg.params?.name });
      const result =
        msg.method === "tools/list"
          ? { tools: [{ name: "search", inputSchema: { type: "object" } }, { name: "delete", inputSchema: { type: "object" } }] }
          : { content: [{ type: "text", text: textFor(msg.params?.name) }] };
      res.setHeader("content-type", "application/json");
      res.end(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result }));
    });
  });
  return new Promise((resolve) => server.listen(0, "127.0.0.1", () => resolve({ server, seen, port: server.address().port })));
}

/** Pairs machine `name` via `mixtape-hub pair-code` and fetches its gateway token. */
export async function pairWithGatewayToken(world, name, { issueGateway = true } = {}) {
  const code = await hubCommand(world, "pair-code");
  expect(code.code, code.out).toBe(0);
  const match = code.out.match(/sh -s -- (\S+)/);
  if (!match) throw new Error(`no pairing code in:\n${code.out}`);
  const m = machine(world, name);
  const paired = await mxtp(m, ["pair", world.url, match[1], "--machine", name]);
  expect(paired.code, paired.out).toBe(0);
  const client = m.read(".config/mixtape/client.toml").match(/token = "([0-9a-f]{64})"/)[1];
  if (!issueGateway) return { m, client };
  const issued = await fetch(`${world.url}/api/gateway/token`, { method: "POST", headers: { authorization: `Bearer ${client}` } });
  expect(issued.status).toBe(200);
  const { token, url } = await issued.json();
  return { m, client, token, url };
}
