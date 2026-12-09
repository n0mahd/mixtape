// Local Mixtape (`mxtp ui`) on a fake machine: started as that machine's login, with
// `--print` so the address (and its secret) comes back on stdout instead of a browser
// being opened on the test runner's desktop.

import { spawn } from "node:child_process";
import http from "node:http";
import path from "node:path";
import { test } from "@playwright/test";
import { BIN, sandboxEnv } from "./world.mjs";

/** Starts Local Mixtape for machine `m`; resolves to `{ address, origin, port, stop }`. */
export function startLocal(m) {
  return new Promise((resolve, reject) => {
    const child = spawn(path.join(BIN, "mxtp"), ["ui", "--print"], {
      env: sandboxEnv(m.home, { XDG_RUNTIME_DIR: path.join(m.home, ".run") }),
      stdio: ["ignore", "pipe", "pipe"],
    });
    let out = "";
    const timer = setTimeout(() => reject(new Error(`mxtp ui didn't start: ${out}`)), 15000);
    child.stdout.on("data", (d) => {
      out += d;
      const found = out.match(/http:\/\/127\.0\.0\.1:(\d+)\/[0-9a-f]+\//);
      if (found) {
        clearTimeout(timer);
        const address = found[0];
        resolve({
          address,
          port: Number(found[1]),
          origin: `http://127.0.0.1:${found[1]}`,
          child,
          stop: () => new Promise((done) => {
            if (child.exitCode !== null) return done();
            child.on("close", done);
            child.kill("SIGINT");
          }),
        });
      }
    });
    child.stderr.on("data", (d) => (out += d));
    child.on("error", reject);
  });
}

/**
 * A raw request to Local Mixtape, as another program on the machine (or a page in the
 * person's browser, by the headers it sends) would make it.
 */
export function raw(port, { method = "GET", path: p = "/", headers = {}, body } = {}) {
  return new Promise((resolve, reject) => {
    const req = http.request({ host: "127.0.0.1", port, method, path: p, headers }, (res) => {
      let text = "";
      res.on("data", (d) => (text += d));
      res.on("end", () => resolve({ status: res.statusCode, headers: res.headers, text }));
    });
    req.on("error", reject);
    if (body) req.write(body);
    req.end();
  });
}

/**
 * A screenshot at the review widths the merge coordinator asks for: 1280 px on the
 * desktop project, 390 px on the phone project.
 */
export async function reviewShot(page, shot, label) {
  const phone = test.info().project.name === "phone";
  const size = page.viewportSize();
  await page.setViewportSize(phone ? { width: 390, height: 844 } : { width: 1280, height: 900 });
  // From the top, as a person first sees it: a full-page capture draws the fixed phone bar
  // wherever the page was scrolled to.
  await page.evaluate(() => window.scrollTo(0, 0));
  await shot(page, `${label} (${phone ? 390 : 1280} px)`);
  await page.setViewportSize(size);
}
