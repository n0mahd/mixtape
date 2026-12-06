#!/usr/bin/env node
// Visual, layout, and interactive verification for Mixtape Docs (docs/public/).
// Uses Playwright already installed in e2e/node_modules/@playwright/test.
//
// Checks every page across phone (360px, 390px), tablet (900px), and desktop (1440px):
//   - Zero console errors, uncaught page errors, or failed asset requests
//   - Zero horizontal overflow (scrollWidth <= innerWidth)
//   - Zero overlapping or clipped controls in the top transport bar
//   - Article sheet fits symmetrically inside the viewport
//   - Mobile navigation drawer, theme switch, and instant search work end to end
//   - Writes screenshots to target/docs-verify/ for visual inspection

import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const REPO_ROOT = path.resolve(__dirname, "..");
const PUBLIC_DIR = path.join(__dirname, "public");
const SHOT_DIR = path.join(REPO_ROOT, "target", "docs-verify");
const PW_PATH = path.join(REPO_ROOT, "e2e", "node_modules", "@playwright", "test", "index.mjs");

if (!fs.existsSync(PW_PATH)) {
  console.error(`Playwright not found at ${PW_PATH}. Run \`cd e2e && npm ci\` first.`);
  process.exit(1);
}

const { chromium } = await import(pathToFileURL(PW_PATH).href);

const MIME = {
  ".html": "text/html; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".js": "application/javascript; charset=utf-8",
  ".json": "application/json; charset=utf-8",
  ".md": "text/markdown; charset=utf-8",
  ".txt": "text/plain; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".woff2": "font/woff2",
  ".xml": "application/xml; charset=utf-8",
};

function startServer() {
  return new Promise((resolve) => {
    const server = http.createServer((req, res) => {
      const urlPath = decodeURIComponent((req.url || "/").split("?")[0]);
      let filePath = path.join(PUBLIC_DIR, urlPath);
      if (urlPath.endsWith("/") || (fs.existsSync(filePath) && fs.statSync(filePath).isDirectory())) {
        filePath = path.join(filePath, "index.html");
      }
      if (!filePath.startsWith(PUBLIC_DIR) || !fs.existsSync(filePath) || !fs.statSync(filePath).isFile()) {
        res.writeHead(404, { "Content-Type": "text/plain" });
        res.end("Not found");
        return;
      }
      const ext = path.extname(filePath);
      res.writeHead(200, { "Content-Type": MIME[ext] || "application/octet-stream" });
      fs.createReadStream(filePath).pipe(res);
    });
    server.listen(0, "127.0.0.1", () => {
      const { port } = server.address();
      resolve({ server, baseUrl: `http://127.0.0.1:${port}` });
    });
  });
}

function listRoutes() {
  const routes = ["/"];
  for (const entry of fs.readdirSync(PUBLIC_DIR, { withFileTypes: true })) {
    if (entry.isDirectory() && fs.existsSync(path.join(PUBLIC_DIR, entry.name, "index.html"))) {
      routes.push(`/${entry.name}/`);
    }
  }
  return routes.sort();
}

async function checkLayout(page, label) {
  const result = await page.evaluate(() => {
    const vw = window.innerWidth;
    const docSw = document.documentElement.scrollWidth;
    const bodySw = document.body.scrollWidth;
    const issues = [];

    if (docSw > vw) issues.push(`documentElement.scrollWidth (${docSw}) > innerWidth (${vw})`);
    if (bodySw > vw) issues.push(`body.scrollWidth (${bodySw}) > innerWidth (${vw})`);

    // Check every visible topbar child fits in viewport and none overlap
    const bar = document.querySelector(".topbar-inner");
    if (bar) {
      const items = Array.from(bar.children)
        .map((el) => {
          const style = getComputedStyle(el);
          const rect = el.getBoundingClientRect();
          return {
            tag: el.tagName + (el.className ? "." + String(el.className).trim().replace(/\s+/g, ".") : ""),
            hidden: style.display === "none" || style.visibility === "hidden" || rect.width === 0 || rect.height === 0,
            left: rect.left,
            right: rect.right,
            top: rect.top,
            bottom: rect.bottom,
          };
        })
        .filter((r) => !r.hidden);

      for (const it of items) {
        if (it.left < -1 || it.right > vw + 1) {
          issues.push(`topbar item ${it.tag} out of bounds [${it.left.toFixed(1)}, ${it.right.toFixed(1)}] for vw=${vw}`);
        }
      }
      for (let i = 0; i < items.length; i++) {
        for (let j = i + 1; j < items.length; j++) {
          const a = items[i], b = items[j];
          const overlapX = Math.min(a.right, b.right) - Math.max(a.left, b.left);
          const overlapY = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top);
          if (overlapX > 1 && overlapY > 1) {
            issues.push(`topbar overlap between ${a.tag} and ${b.tag} (${overlapX.toFixed(1)}px)`);
          }
        }
      }
    }

    // Check sheet fits inside viewport without clipping
    const sheet = document.querySelector(".sheet");
    if (sheet) {
      const r = sheet.getBoundingClientRect();
      if (r.left < -1 || r.right > vw + 1) {
        issues.push(`sheet out of bounds [${r.left.toFixed(1)}, ${r.right.toFixed(1)}] for vw=${vw}`);
      }
    }

    return issues;
  });

  if (result.length > 0) {
    throw new Error(`${label}: ${result.join("; ")}`);
  }
}

fs.mkdirSync(SHOT_DIR, { recursive: true });
const { server, baseUrl } = await startServer();
const browser = await chromium.launch();
const failures = [];

try {
  const routes = listRoutes();
  const viewports = [
    { name: "phone-sm", width: 360, height: 780, scheme: "dark" },
    { name: "phone", width: 390, height: 844, scheme: "dark" },
    { name: "tablet", width: 900, height: 1024, scheme: "dark" },
    { name: "desktop", width: 1440, height: 900, scheme: "dark" },
  ];

  // 1. Check EVERY route across all 4 viewports
  for (const vp of viewports) {
    const context = await browser.newContext({
      viewport: { width: vp.width, height: vp.height },
      colorScheme: vp.scheme,
    });
    const page = await context.newPage();
    const errs = [];
    page.on("console", (m) => { if (m.type() === "error") errs.push(`console: ${m.text()}`); });
    page.on("pageerror", (e) => errs.push(`pageerror: ${e.message}`));
    page.on("response", (r) => { if (r.status() >= 400) errs.push(`HTTP ${r.status()} ${r.url()}`); });

    for (const route of routes) {
      await page.goto(`${baseUrl}${route}`, { waitUntil: "load" });
      await page.evaluate(() => document.fonts.ready);
      try {
        await checkLayout(page, `${vp.name} ${route}`);
      } catch (e) {
        failures.push(e.message);
      }
      if (vp.name === "phone" && route === "/") {
        await page.screenshot({ path: path.join(SHOT_DIR, "mobile-home-dark.png") });
      } else if (vp.name === "phone" && route === "/cli/") {
        await page.screenshot({ path: path.join(SHOT_DIR, "mobile-cli-dark.png") });
      } else if (vp.name === "phone" && route === "/mcp-tools/") {
        await page.screenshot({ path: path.join(SHOT_DIR, "mobile-mcp-tools-dark.png") });
      } else if (vp.name === "tablet" && route === "/") {
        await page.screenshot({ path: path.join(SHOT_DIR, "tablet-home-dark.png") });
      } else if (vp.name === "desktop" && route === "/") {
        await page.screenshot({ path: path.join(SHOT_DIR, "desktop-home-dark.png") });
      }
    }

    if (errs.length > 0) {
      failures.push(`${vp.name}: ${errs.join(" | ")}`);
    }
    await context.close();
  }

  // 2. Interactive mobile flow (drawer, theme switch, search) + light mode screenshots
  {
    const context = await browser.newContext({
      viewport: { width: 390, height: 844 },
      colorScheme: "dark",
    });
    const page = await context.newPage();
    await page.goto(`${baseUrl}/`, { waitUntil: "networkidle" });
    await page.evaluate(() => document.fonts.ready);

    // Open mobile drawer
    await page.click("#menu-btn");
    await page.waitForTimeout(220);
    const drawerOpen = await page.evaluate(() => document.getElementById("sidebar")?.classList.contains("open"));
    if (!drawerOpen) failures.push("mobile: drawer did not open");
    await page.screenshot({ path: path.join(SHOT_DIR, "mobile-drawer.png") });

    // Switch to light mode from inside mobile drawer
    await page.click('#sidebar [data-theme-set="light"]');
    const theme = await page.evaluate(() => document.documentElement.getAttribute("data-theme"));
    if (theme !== "light") failures.push(`mobile: expected data-theme=light, got ${theme}`);

    // Close drawer and capture light mode home
    await page.click("#drawer-close");
    await page.waitForTimeout(220);
    await checkLayout(page, "phone-light /");
    await page.screenshot({ path: path.join(SHOT_DIR, "mobile-home-light.png") });

    // Open search, query "passkey", confirm results
    await page.click("[data-search-open]");
    await page.fill("#search-input", "passkey");
    await page.waitForSelector("#search-results .search-result");
    const count = await page.locator("#search-results .search-result").count();
    if (count < 1) failures.push("mobile: search returned no results for 'passkey'");
    await page.screenshot({ path: path.join(SHOT_DIR, "mobile-search.png") });
    await page.keyboard.press("Escape");
    await context.close();
  }

  // 3. Desktop light mode screenshot
  {
    const context = await browser.newContext({
      viewport: { width: 1440, height: 900 },
      colorScheme: "light",
    });
    const page = await context.newPage();
    await page.goto(`${baseUrl}/`, { waitUntil: "networkidle" });
    await page.evaluate(() => document.fonts.ready);
    await checkLayout(page, "desktop-light /");
    await page.screenshot({ path: path.join(SHOT_DIR, "desktop-home-light.png") });
    await context.close();
  }

  if (failures.length > 0) {
    console.error("Docs visual/layout verification FAILED:");
    for (const f of failures) console.error(`  - ${f}`);
    process.exitCode = 1;
  } else {
    console.log(
      `Docs visual/layout verification passed: ${routes.length} routes x ${viewports.length} viewports + interactive drawer/theme/search. Screenshots in target/docs-verify/.`
    );
  }
} finally {
  await browser.close();
  server.close();
}
