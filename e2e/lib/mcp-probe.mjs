// Real-agent checks of the MCP formats mxtp writes (decision 0055), offline.
// Run: `node e2e/lib/mcp-probe.mjs`. Prints one JSON result per check and exits non-zero
// when one fails.
//
// Each check gets a throwaway HOME under $XDG_RUNTIME_DIR with every XDG_* variable,
// GIT_CONFIG_GLOBAL and the working folder inside it, no API key, and no network
// (`unshare -rn`) except Claude Code, which gets a dead API address. Binaries are found
// with `mise which` under the real HOME, which only reads. Nothing touches the real home's
// configs. Every child is killed through its process group, never by name.
//
// 1. Claude Code loads Mixtape's plugin from ~/.claude/skills/mixtape-mcp with version
//    "1.0.0", and names its tool mcp__plugin_mixtape-mcp_<server>__<tool>.
// 2. Codex lists Mixtape's [mcp_servers.*] tables, and what its own rewrite (`codex mcp add`)
//    does to them. On 0.172.0 it drops the `# mixtape:<name>` header comments (and any key it
//    doesn't know) but keeps command, args and env exactly, so mxtp's record
//    (`~/.local/state/mixtape-client/codex-mcp.json`) still recognises them: the check passes
//    when the content survives, and reports whether the comments did.
// 3. Pi and Antigravity list Mixtape's server with the extra "mixtape:mcpServers" key in the
//    file, and keep the key when they write the file themselves (`<cli> mcp add`).

import { spawn, execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";

const RUNTIME = process.env.XDG_RUNTIME_DIR ?? "/tmp";

function which(bin) {
  for (const [cmd, args] of [["mise", ["which", bin]], ["which", [bin]]]) {
    try {
      const p = execFileSync(cmd, args, { encoding: "utf8", stdio: ["ignore", "pipe", "ignore"], timeout: 20000 }).trim();
      if (p && !p.includes("/mise/shims/") && fs.existsSync(p)) return p;
    } catch {}
  }
  return null;
}

/** A fresh home with its own XDG folders and a working folder that isn't a repo. */
function freshHome(label) {
  const root = fs.mkdtempSync(path.join(RUNTIME, `av-mcp-${label}-`));
  const home = path.join(root, "home");
  const cwd = path.join(root, "work");
  fs.mkdirSync(home, { recursive: true });
  fs.mkdirSync(cwd, { recursive: true });
  return { root, home, cwd };
}

function env(home, bins, extra = {}) {
  return {
    PATH: `${bins}:/usr/bin:/bin`,
    LANG: "C.UTF-8",
    TERM: "dumb",
    NO_COLOR: "1",
    HOME: home,
    XDG_CONFIG_HOME: path.join(home, ".config"),
    XDG_DATA_HOME: path.join(home, ".local/share"),
    XDG_STATE_HOME: path.join(home, ".local/state"),
    XDG_CACHE_HOME: path.join(home, ".cache"),
    XDG_RUNTIME_DIR: path.join(home, ".runtime"),
    GIT_CONFIG_GLOBAL: path.join(home, ".gitconfig"),
    GIT_CONFIG_NOSYSTEM: "1",
    ...extra,
  };
}

function run(argv, { home, cwd, bins, extra, net = false, timeout = 60000 }) {
  const full = net ? argv : ["unshare", "-rn", "sh", "-c", 'ip link set lo up 2>/dev/null; exec "$@"', "sh", ...argv];
  return new Promise((resolve) => {
    fs.mkdirSync(path.join(home, ".runtime"), { recursive: true, mode: 0o700 });
    const child = spawn(full[0], full.slice(1), { cwd, env: env(home, bins, extra), stdio: ["ignore", "pipe", "pipe"], detached: true });
    let out = "";
    let err = "";
    const timer = setTimeout(() => {
      try {
        process.kill(-child.pid, "SIGKILL");
      } catch {}
    }, timeout);
    child.stdout.on("data", (d) => (out += d));
    child.stderr.on("data", (d) => (err += d));
    child.on("close", (code) => {
      clearTimeout(timer);
      try {
        process.kill(-child.pid, "SIGKILL");
      } catch {}
      resolve({ code, out, err });
    });
  });
}

/** A one-tool MCP server on stdio, enough for an agent to list its tools. */
const FAKE_SERVER = `
const rl = require("readline").createInterface({ input: process.stdin });
const send = (m) => process.stdout.write(JSON.stringify(m) + "\\n");
rl.on("line", (line) => {
  let m; try { m = JSON.parse(line); } catch { return; }
  if (m.id === undefined) return;
  if (m.method === "initialize") send({ jsonrpc: "2.0", id: m.id, result: { protocolVersion: m.params?.protocolVersion ?? "2025-06-18", capabilities: { tools: {} }, serverInfo: { name: "probe", version: "1.0.0" } } });
  else if (m.method === "tools/list") send({ jsonrpc: "2.0", id: m.id, result: { tools: [{ name: "ping", description: "Answers pong", inputSchema: { type: "object", properties: {} } }] } });
  else send({ jsonrpc: "2.0", id: m.id, result: {} });
});
`;

function linkBins(root, names) {
  const dir = path.join(root, "bin");
  fs.mkdirSync(dir, { recursive: true });
  for (const n of names) {
    const real = which(n);
    if (!real) return null;
    fs.symlinkSync(real, path.join(dir, n));
  }
  return dir;
}

function write(file, text) {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  fs.writeFileSync(file, text);
}

async function claude() {
  const w = freshHome("claude");
  const bins = linkBins(w.root, ["claude", "node"]);
  if (!bins) return { check: "claude-plugin", skipped: "claude or node isn't installed" };
  const server = path.join(w.root, "server.js");
  write(server, FAKE_SERVER);
  const dir = path.join(w.home, ".claude/skills/mixtape-mcp");
  // Exactly what mixtape_harness::mcp::claude_plugin writes.
  write(path.join(dir, ".claude-plugin/plugin.json"), JSON.stringify({ name: "mixtape-mcp", description: "MCP servers from Mixtape", version: "1.0.0" }, null, 2) + "\n");
  write(path.join(dir, ".mcp.json"), JSON.stringify({ mcpServers: { probe: { type: "stdio", command: path.join(bins, "node"), args: [server] } } }, null, 2) + "\n");
  const r = await run(["claude", "-p", "/context", "--output-format", "stream-json", "--verbose"], {
    ...w,
    bins,
    net: true,
    extra: { ANTHROPIC_BASE_URL: "http://127.0.0.1:9", ANTHROPIC_API_KEY: "sk-ant-dummy" },
  });
  const init = r.out
    .split("\n")
    .map((l) => {
      try {
        return JSON.parse(l);
      } catch {
        return null;
      }
    })
    .find((l) => l?.subtype === "init") ?? {};
  const servers = init.mcp_servers ?? [];
  const tools = (init.tools ?? []).filter((t) => t.startsWith("mcp__"));
  const plugins = init.plugins ?? [];
  const ok = servers.some((s) => s.name?.includes("probe") && s.status === "connected") && tools.includes("mcp__plugin_mixtape-mcp_probe__ping");
  return { check: "claude-plugin", ok, servers, tools, plugins, version: init.claude_code_version, stderr: r.err.slice(0, 400), root: w.root };
}

async function codex() {
  const w = freshHome("codex");
  const bins = linkBins(w.root, ["codex"]);
  if (!bins) return { check: "codex-markers", skipped: "codex isn't installed" };
  const config = path.join(w.home, ".codex/config.toml");
  // As mixtape_harness::mcp::codex writes it (golden file tests/fixtures/mcp/codex).
  write(config, '# mine\nmodel = "m"\n\n[mcp_servers.probe] # mixtape:probe\ncommand = "/bin/true"\nargs = ["mcp"]\n\n[mcp_servers.probe.env] # mixtape:probe\nLEVEL = "info"\n');
  const add = await run(["codex", "mcp", "add", "other", "--", "/bin/true"], { ...w, bins });
  const after = fs.readFileSync(config, "utf8");
  const list = await run(["codex", "mcp", "list", "--json"], { ...w, bins });
  const commentsKept = after.includes("[mcp_servers.probe] # mixtape:probe") && after.includes("[mcp_servers.probe.env] # mixtape:probe");
  const contentKept = after.includes('[mcp_servers.probe]\ncommand = "/bin/true"\nargs = ["mcp"]') && after.includes('LEVEL = "info"');
  const listed = list.out.includes('"probe"');
  return { check: "codex-markers", ok: add.code === 0 && contentKept && listed && after.includes("[mcp_servers.other]"), commentsKept, contentKept, listed, after, addOut: (add.out + add.err).slice(0, 400), version: (await run(["codex", "--version"], { ...w, bins })).out.trim(), root: w.root };
}

async function jsonAgent(check, bin, rel, listArgs, addArgs) {
  const w = freshHome(check);
  const bins = linkBins(w.root, [bin]);
  if (!bins) return { check, skipped: `${bin} isn't installed` };
  const file = path.join(w.home, rel);
  // As mixtape_harness::mcp::json writes it (golden files tests/fixtures/mcp/pi, antigravity).
  write(file, JSON.stringify({ mcpServers: { probe: { command: "/bin/true", args: ["mcp"] } }, "mixtape:mcpServers": ["probe"] }, null, 2) + "\n");
  const list = await run([bin, ...listArgs], { ...w, bins });
  const add = await run([bin, ...addArgs], { ...w, bins });
  const after = fs.existsSync(file) ? fs.readFileSync(file, "utf8") : "";
  let doc = {};
  try {
    doc = JSON.parse(after);
  } catch {}
  const listed = (list.out + list.err).includes("probe");
  const keptKey = JSON.stringify(doc["mixtape:mcpServers"]) === '["probe"]';
  const both = !!doc.mcpServers?.probe && !!doc.mcpServers?.other;
  // `pi mcp list` exits non-zero when a server fails to start (/bin/true does), so its exit
  // code isn't the check: that the server is listed is.
  return { check, ok: listed && keptKey && both, listed, keptKey, both, listOut: (list.out + list.err).slice(0, 600), addOut: (add.out + add.err).slice(0, 400), after, version: (await run([bin, "--version"], { ...w, bins })).out.trim().slice(0, 80), root: w.root };
}

const results = [
  await claude(),
  await codex(),
  await jsonAgent("pi-extra-key", "pi", ".pi/agent/mcp.json", ["mcp", "list"], ["mcp", "add", "other", "--", "/bin/true"]),
  await jsonAgent("antigravity-extra-key", "agy", ".gemini/config/mcp_config.json", ["mcp", "list"], ["mcp", "add", "other", "/bin/true"]),
];
for (const r of results) console.log(JSON.stringify(r, null, 2));
process.exit(results.every((r) => r.ok || r.skipped) ? 0 : 1);
