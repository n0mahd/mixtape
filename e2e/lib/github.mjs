// A stand-in for GitHub's API, so "Check for updates" runs in the real hub binary without
// reaching the network. The hub asks https://api.github.com through the proxy in
// HTTPS_PROXY, which is this stand-in: it answers CONNECT only for api.github.com:443,
// with a certificate from a throwaway CA the hub trusts through SSL_CERT_FILE, and refuses
// every other host (each refusal is recorded, so a journey can assert there were none).
// Behind it, each "GitHub repository" is a real git repo in the world, served through the
// tree and blob endpoints the hub reads, so SHAs are exactly what GitHub would give.
//
// Use: `worldOptions: { env: githubEnv }` (sets the hub's environment before it starts),
// then `const gh = await serveGitHub(world, { "acme/skills": dir })` in the journey and
// `await gh.close()` at its end.

import { execFileSync } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import https from "node:https";
import path from "node:path";
import { RUN_DIR, freePort, sandboxEnv } from "./world.mjs";

const HOST = "api.github.com";

/** A CA and a certificate for api.github.com signed by it, cached once per run. */
function makeCertificates() {
  const dir = path.join(RUN_DIR, "_github_certs");
  const leaf = path.join(dir, "leaf.pem");
  if (fs.existsSync(leaf)) {
    return { ca: path.join(dir, "ca.pem"), key: path.join(dir, "leaf.key"), cert: leaf };
  }
  const tmp = `${dir}.tmp-${process.pid}-${Date.now()}`;
  fs.mkdirSync(tmp, { recursive: true });
  const ssl = (...args) => execFileSync("openssl", args, { cwd: tmp, stdio: "pipe" });
  ssl("req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes", "-keyout", "ca.key", "-out", "ca.pem", "-days", "2",
    "-subj", "/CN=Mixtape verify stand-in CA",
    "-addext", "basicConstraints=critical,CA:TRUE", "-addext", "keyUsage=critical,keyCertSign,cRLSign");
  ssl("req", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes", "-keyout", "leaf.key", "-out", "leaf.csr", "-subj", `/CN=${HOST}`);
  fs.writeFileSync(
    path.join(tmp, "leaf.ext"),
    `basicConstraints=CA:FALSE\nkeyUsage=critical,digitalSignature,keyEncipherment\nextendedKeyUsage=serverAuth\nsubjectAltName=DNS:${HOST}\n`,
  );
  ssl("x509", "-req", "-in", "leaf.csr", "-CA", "ca.pem", "-CAkey", "ca.key", "-CAcreateserial", "-out", "leaf.pem",
    "-days", "2", "-extfile", "leaf.ext");
  try {
    fs.renameSync(tmp, dir);
  } catch {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
  return { ca: path.join(dir, "ca.pem"), key: path.join(dir, "leaf.key"), cert: leaf };
}

/**
 * A `worldOptions.env` callback: makes the certificates, picks the stand-in's port and
 * returns the hub's extra environment. Nothing listens until `serveGitHub`, so until then
 * a check finds GitHub unreachable, as it would offline.
 */
export async function githubEnv(world) {
  const certs = makeCertificates();
  const port = await freePort();
  world.github = { ...certs, port };
  const proxy = `http://127.0.0.1:${port}`;
  return { HTTPS_PROXY: proxy, https_proxy: proxy, SSL_CERT_FILE: certs.ca };
}

function gitIn(world, dir, args, encoding = "utf8") {
  return execFileSync("git", args, { cwd: dir, env: sandboxEnv(world.home), encoding, stdio: ["ignore", "pipe", "pipe"] });
}

/** GitHub's recursive tree listing of `treeish` in `dir`, or null if git doesn't have it. */
function treeListing(world, dir, treeish) {
  let sha;
  try {
    sha = gitIn(world, dir, ["rev-parse", "--verify", "--quiet", `${treeish}^{tree}`]).trim();
  } catch {
    return null;
  }
  const tree = gitIn(world, dir, ["ls-tree", "-r", "-t", "-l", sha])
    .split("\n")
    .filter(Boolean)
    .map((line) => {
      const [meta, p] = line.split("\t");
      const [mode, type, objSha, size] = meta.trim().split(/\s+/);
      const entry = { path: p, mode, type, sha: objSha };
      if (type === "blob") entry.size = Number(size);
      return entry;
    });
  return { sha, truncated: false, tree };
}

function blob(world, dir, sha) {
  try {
    if (gitIn(world, dir, ["cat-file", "-t", sha]).trim() !== "blob") return null;
  } catch {
    return null;
  }
  const bytes = gitIn(world, dir, ["cat-file", "blob", sha], "buffer");
  return { sha, size: bytes.length, encoding: "base64", content: bytes.toString("base64") };
}

/**
 * Starts the stand-in on the port `githubEnv` picked. `repos` maps `owner/repo` to a git
 * repo whose HEAD is that repository's default branch. Returns { hits, refused, close }:
 * every API request (`/repos/...` path and query) and every refused proxy target.
 */
export async function serveGitHub(world, repos) {
  if (!world.github) throw new Error("the world needs worldOptions.env = githubEnv");
  const hits = [];
  const refused = [];
  const api = https.createServer(
    { key: fs.readFileSync(world.github.key), cert: fs.readFileSync(world.github.cert) },
    (req, res) => {
      const url = new URL(req.url, `https://${HOST}`);
      hits.push(url.pathname + url.search);
      const send = (status, body) => {
        res.writeHead(status, { "content-type": "application/json; charset=utf-8" });
        res.end(JSON.stringify(body));
      };
      const m = url.pathname.match(/^\/repos\/([^/]+\/[^/]+)\/git\/(trees|blobs)\/([^/]+)$/);
      const dir = m && repos[m[1]];
      if (req.method !== "GET" || !dir) return send(404, { message: "Not Found" });
      const body = m[2] === "trees" ? treeListing(world, dir, m[3]) : blob(world, dir, m[3]);
      return body ? send(200, body) : send(404, { message: "Not Found" });
    },
  );
  const proxy = http.createServer((req, res) => {
    // A plain (non-CONNECT) proxy request: nothing the hub should make.
    refused.push(req.url);
    res.writeHead(403).end();
  });
  // Every socket, so close() can end kept-alive tunnels (the hub's client reuses them).
  const sockets = new Set();
  proxy.on("connection", (socket) => {
    sockets.add(socket);
    socket.on("close", () => sockets.delete(socket));
  });
  proxy.on("connect", (req, socket) => {
    if (req.url !== `${HOST}:443`) {
      refused.push(req.url);
      socket.end("HTTP/1.1 403 Forbidden\r\n\r\n");
      return;
    }
    socket.write("HTTP/1.1 200 Connection Established\r\n\r\n");
    api.emit("connection", socket);
  });
  await new Promise((resolve, reject) => {
    proxy.once("error", reject);
    proxy.listen(world.github.port, "127.0.0.1", resolve);
  });
  return {
    hits,
    refused,
    close: () =>
      new Promise((resolve) => {
        for (const socket of sockets) socket.destroy();
        proxy.close(() => resolve());
      }),
  };
}

/** Writes a file, marking `.sh` files executable (0755). */
export function writeSkillFile(file, text) {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  fs.writeFileSync(file, text);
  if (file.endsWith(".sh")) fs.chmodSync(file, 0o755);
}

/** Builds a git repo under `world.root/upstream/<name>`, one commit per version object. */
export function seedUpstreamRepo(world, name, versions) {
  const dir = path.join(world.root, "upstream", name);
  fs.mkdirSync(dir, { recursive: true });
  gitIn(world, dir, ["init", "-q", "-b", "main"]);
  const commits = [];
  versions.forEach((files, i) => {
    for (const [rel, text] of Object.entries(files)) writeSkillFile(path.join(dir, rel), text);
    gitIn(world, dir, ["add", "-A"]);
    gitIn(world, dir, ["commit", "-q", "-m", `v${i + 1}`]);
    commits.push(gitIn(world, dir, ["rev-parse", "HEAD"]).trim());
  });
  return { dir, commits };
}

/** Builds a v3 `.skill-lock.json` record for skill `name` pinned at `commit` in `upstreamDir`. */
export function skillLockRecord(world, upstreamDir, commit, name, source = "acme/skills") {
  return {
    source,
    sourceType: "github",
    sourceUrl: `https://github.com/${source}.git`,
    skillPath: `skills/${name}/SKILL.md`,
    skillFolderHash: gitIn(world, upstreamDir, ["rev-parse", `${commit}:skills/${name}`]).trim(),
    installedAt: "2026-01-01T00:00:00.000Z",
    updatedAt: "2026-01-01T00:00:00.000Z",
  };
}
