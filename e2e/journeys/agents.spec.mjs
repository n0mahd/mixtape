// Persistent Agent Workspaces (/agents, /agents/{slug}, grouped Scope Picker on
// /instructions & /memory — Phase 1C Read-Only Backup & Visibility):
// Exercises empty /agents state, guided Connect Agent form, real paired-machine
// POST /api/agents/sync with Markdown XSS sanitization, populated /agents list,
// /agents/{slug} detail & file browsing, grouped <optgroup> scope picker on
// /instructions & /memory (?scope=global, ?scope=project:shop, ?scope=agent:<slug>),
// Disconnect confirmation, strict CSP (0 console/page/CSP errors), 0 horizontal
// overflow across Desktop (1440x900) and Phone (390x844) in Light & Dark themes.

import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import zlib from "node:zlib";
import { test, expect } from "../lib/owner.mjs";
import { noSideScroll } from "../lib/day.mjs";
import { pairCode } from "../lib/distribute.mjs";
import { git, machine } from "../lib/world.mjs";

const REPO_ROOT = path.resolve(import.meta.dirname, "../..");
const PROOF_DIR = process.env.MIXTAPE_PROOF_DIR || path.join(REPO_ROOT, "target", "verify", "agents-proof");
const CAPTURE_PROOF = process.env.MIXTAPE_CAPTURE_AGENTS_PROOF === "1";

function readClientToken(homeDir) {
  const toml = fs.readFileSync(path.join(homeDir, ".config/mixtape/client.toml"), "utf8");
  const match = toml.match(/^token\s*=\s*"([^"]+)"/m);
  if (!match) throw new Error(`missing client token in ${homeDir}`);
  return match[1];
}

async function setTheme(page, mode) {
  await page.emulateMedia({ colorScheme: mode });
  await page.evaluate(async (m) => {
    document.documentElement.setAttribute("data-theme", m);
    document.querySelectorAll("[data-theme-pick]").forEach((b) => {
      b.setAttribute("aria-pressed", b.getAttribute("data-theme-pick") === m ? "true" : "false");
    });
    try {
      localStorage.setItem("mixtape.theme", m);
    } catch {}
    void document.documentElement.offsetHeight;
    void getComputedStyle(document.body).color;
    await new Promise((r) => setTimeout(r, 60));
    await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
  }, mode);
}

async function checkViewAndCapture(page, projectName, name) {
  const origVP = page.viewportSize() || { width: 1440, height: 900 };
  if (CAPTURE_PROOF && projectName === "desktop") {
    fs.mkdirSync(PROOF_DIR, { recursive: true });
    await page.emulateMedia({ reducedMotion: "reduce" });
    const viewports = [
      { key: "desktop", width: 1440, height: 900 },
      { key: "phone", width: 390, height: 844 },
    ];
    for (const vp of viewports) {
      await page.setViewportSize({ width: vp.width, height: vp.height });
      await page.evaluate(() => window.scrollTo(0, 0));
      for (const theme of ["light", "dark"]) {
        await setTheme(page, theme);
        await noSideScroll(page);
        const out = path.join(PROOF_DIR, `${name}-${vp.key}-${theme}.png`);
        await page.screenshot({ path: out, fullPage: true });
      }
    }
    await page.emulateMedia({ reducedMotion: "no-preference" });
    await page.setViewportSize(origVP);
    await setTheme(page, "light");
    return;
  }
  for (const theme of ["light", "dark"]) {
    await setTheme(page, theme);
    await noSideScroll(page);
  }
  await setTheme(page, "light");
}

test("Agent Workspaces Phase 1C: empty, connect, sync, detail browsing, grouped scopes, disconnect & visual proof", async ({
  owner,
  world,
}, testInfo) => {
  const projectName = testInfo.project.name;
  const cspViolations = [];
  owner.on("console", (msg) => {
    const txt = msg.text();
    if (/content security policy/i.test(txt)) cspViolations.push(txt);
  });

  // 1. Navigate to /agents via left rail (opening mobile drawer on phone) and verify empty state.
  await owner.goto("/");
  if (projectName === "phone") {
    await owner.locator(".rail-toggle").click();
  }
  const railAgents = owner.locator('#nav-rail a[href="/agents"]');
  await expect(railAgents).toBeVisible();
  await railAgents.click();
  await expect(owner).toHaveURL(/\/agents$/);

  await expect(owner.locator("#agents-empty")).toBeVisible();
  await expect(owner.getByText("No persistent agents connected yet")).toBeVisible();
  await expect(owner.locator("#routines")).toHaveCount(0);
  await expect(owner.locator(".agent-top-actions a", { hasText: "Routines" })).toHaveCount(0);
  await checkViewAndCapture(owner, projectName, "01-agents-empty");

  // 2. Open guided Connect Agent form and connect an OpenBot workspace.
  await owner.locator("[data-agent-connect-cta]").first().click();
  await expect(owner.locator("#connect-agent")).toBeVisible();
  await expect(owner.getByText("Backup only (read-only)").first()).toBeVisible();

  await owner.locator('#connect-agent input[name="display_name"]').fill("OpenBot · Ops");
  await owner.locator('#connect-agent input[name="slug"]').fill("openbot-ops");
  await owner.locator('#connect-agent input[name="endpoint"]').fill("https://openbot.example.test/mcp");
  await owner.locator('#connect-agent input[name="machine"]').fill("workstation");
  await owner.locator('#connect-agent input[name="secret_key"]').fill("openbot-ops-key");

  // Collapsible Advanced / CLI disclosure expands cleanly.
  const cliDetails = owner.locator("#connect-agent details.cli-disclosure");
  await cliDetails.locator("summary").click();
  await expect(cliDetails).toContainText("mxtp agents sync");
  await expect(cliDetails).toContainText("[[agents]]");

  await checkViewAndCapture(owner, projectName, "02-agents-connect-form");

  await owner.locator('#connect-agent button[type="submit"]').click();
  await expect(owner).toHaveURL(/\/agents\/openbot-ops\?connected=1/);
  await expect(owner.getByRole("heading", { name: "OpenBot · Ops" })).toBeVisible();
  await expect(owner.getByText("Synced backup (read-only)").first()).toBeVisible();

  // 3. Pair a real machine and push a real agent backup via POST /api/agents/sync.
  const m = machine(world, "workstation");
  const { code } = await pairCode(owner);
  const pairRes = await m.mxtp("pair", world.url, code, "--machine", "workstation");
  expect(pairRes.code, pairRes.out).toBe(0);
  const token = readClientToken(m.home);

  const syncRes = await fetch(`${world.url}/api/agents/sync`, {
    method: "POST",
    headers: {
      Authorization: `Bearer ${token}`,
      "Content-Type": "application/json",
    },
    body: JSON.stringify({
      slug: "openbot-ops",
      snapshot: {
        provider: "openbot",
        external_id: "openbot-ops-01",
        complete_inventory: true,
        files: [
          {
            rel_path: "INSTRUCTIONS.md",
            kind: "instruction",
            content:
              "# OpenBot · Ops Instructions\n\n- Triage alerts in `#ops-alerts` within 60 seconds.\n- Always link the matching runbook.\n\n<script>window.__xss = 1;</script>\n",
          },
          {
            rel_path: "SOUL.md",
            kind: "meta",
            content: "# Soul\n\nCalm, concise, and factual under incident load.\n",
          },
          {
            rel_path: "IDENTITY.md",
            kind: "meta",
            content: "# Identity\n\nPersistent studio operations assistant.\n",
          },
          {
            rel_path: "MEMORY.md",
            kind: "meta",
            content: "# Core Memory\n\nDeploy freeze starts Fridays at 16:00 UTC.\n",
          },
          {
            rel_path: "memory/oncall-escalation.md",
            kind: "memory",
            content: "# Escalation Rules\n\nPage secondary on-call if Sev-1 is unacknowledged after 5 minutes.\n",
          },
          {
            rel_path: "skills.md",
            kind: "skills",
            content: "# Built-in Skills\n\n- `ops-triage`\n- `runbook-lookup`\n",
          },
          {
            rel_path: "mcp.md",
            kind: "meta",
            content: "# MCP Inventory\n\n- `metrics-prom` (credentials redacted)\n",
          },
        ],
      },
    }),
  });
  expect(syncRes.status, await syncRes.clone().text()).toBe(200);
  const syncJSON = await syncRes.json();
  expect(syncJSON.ok).toBe(true);
  expect(syncJSON.written).toBe(7);

  // 4. Verify populated /agents list in Light & Dark across Desktop & Phone (zero carved-out Routines card/button).
  await owner.goto("/agents");
  await expect(owner.locator("#agents-list")).toBeVisible();
  await expect(owner.locator("#routines")).toHaveCount(0);
  await expect(owner.locator(".agent-top-actions a", { hasText: "Routines" })).toHaveCount(0);
  await expect(owner.getByText("OpenBot · Ops")).toBeVisible();
  await expect(owner.getByText("Backup (read-only)")).toBeVisible();
  await expect(owner.locator(".agent-sync-synced").first()).toContainText("Synced");
  await checkViewAndCapture(owner, projectName, "03-agents-populated");

  // 5. Open /agents/openbot-ops, verify sanitized Markdown & file browsing.
  await owner.locator('#agents-list a.agent-row[href="/agents/openbot-ops"]').click();
  await expect(owner).toHaveURL(/\/agents\/openbot-ops$/);
  await expect(owner.locator(".agent-prose").first()).toContainText("Triage alerts");
  expect(await owner.evaluate(() => Boolean(window.__xss))).toBe(false);
  await checkViewAndCapture(owner, projectName, "04-agent-detail");

  await owner.locator(".agent-file-list a", { hasText: "SOUL.md" }).click();
  await expect(owner).toHaveURL(/file=SOUL\.md/);
  await expect(owner.locator(".agent-prose").first()).toContainText("Calm, concise, and factual");

  await owner.locator(".agent-file-list a", { hasText: "memory/oncall-escalation.md" }).click();
  await expect(owner).toHaveURL(/file=memory%2Foncall-escalation\.md/);
  await expect(owner.locator(".agent-prose").first()).toContainText("Page secondary on-call");

  // 6. Grouped Scope Picker on /instructions: Global, Projects, Agents.
  await owner.goto("/instructions");
  await expect(owner.locator('#scope-pick optgroup[label="Global"]')).toHaveCount(1);
  await expect(owner.locator('#scope-pick optgroup[label="Projects"]')).toHaveCount(1);
  await expect(owner.locator('#scope-pick optgroup[label="Agents"]')).toHaveCount(1);

  await owner.selectOption("#scope-pick", "agent:openbot-ops");
  await expect(owner).toHaveURL(/\/instructions\?scope=agent%3Aopenbot-ops/);
  await expect(owner.locator(".agent-scope-banner")).toContainText("OpenBot · Ops");
  await expect(owner.locator(".agent-scope-banner")).toContainText("Synced backup (read-only)");
  await expect(owner.locator(".agent-prose").first()).toContainText("Triage alerts");
  await checkViewAndCapture(owner, projectName, "05-instructions-agent-scope");

  // Backward compat: ?scope=project:shop still works cleanly.
  await owner.goto("/instructions?scope=project:shop");
  await expect(owner.getByRole("heading", { name: "This project" })).toBeVisible();

  // 7. Grouped Scope Picker on /memory: select agent:openbot-ops.
  await owner.goto("/memory");
  await expect(owner.locator('#scope-pick optgroup[label="Agents"]')).toHaveCount(1);
  await owner.selectOption("#scope-pick", "agent:openbot-ops");
  await expect(owner).toHaveURL(/\/memory\?scope=agent%3Aopenbot-ops/);
  await expect(owner.locator(".agent-scope-banner")).toContainText("OpenBot · Ops");
  await expect(owner.locator("#agent-memory-notes")).toContainText("Deploy freeze starts Fridays");
  await expect(owner.locator("#agent-memory-notes")).toContainText("memory/oncall-escalation.md");
  await checkViewAndCapture(owner, projectName, "06-memory-agent-scope");

  // 8. Disconnect from /agents/openbot-ops and verify empty state returns.
  await owner.goto("/agents/openbot-ops");
  await owner.locator("details.confirm-remove summary").click();
  await owner.getByRole("button", { name: "Confirm disconnect OpenBot · Ops" }).click();
  await expect(owner).toHaveURL(/\/agents\?removed=openbot-ops/);
  await expect(owner.locator("#agents-empty")).toBeVisible();

  expect(cspViolations, "zero CSP violations").toEqual([]);
});

function startMockRemoteAgentServer(expectedToken) {
  const pushedRequests = [];
  const files = new Map([
    [
      "INSTRUCTIONS.md",
      {
        rel_path: "INSTRUCTIONS.md",
        kind: "instruction",
        content: "# Remote Grok\n\nFollow release checklists carefully.\n",
        remote_rev: "rev-1",
      },
    ],
    [
      "memory/release-notes.md",
      {
        rel_path: "memory/release-notes.md",
        kind: "memory",
        content: "# Release Notes\n\nAlways tag releases cleanly.\n",
        remote_rev: "rev-1",
      },
    ],
    [
      "routines/nightly-check.md",
      {
        rel_path: "routines/nightly-check.md",
        kind: "routine",
        content: "# Nightly Check\n\nSchedule: 0 2 * * *\n\nVerify nightly health.\n",
        remote_rev: "rev-1",
      },
    ],
    [
      "skills.md",
      {
        rel_path: "skills.md",
        kind: "skills",
        content: "# Skills\n\n- `release-check`\n",
        remote_rev: "rev-1",
      },
    ],
    [
      "mcp-servers.md",
      {
        rel_path: "mcp-servers.md",
        kind: "mcp",
        content: "# MCP Servers\n\n- `ci-status` (credentials redacted)\n",
        remote_rev: "rev-1",
      },
    ],
  ]);

  const server = http.createServer((req, res) => {
    if (req.headers.authorization !== `Bearer ${expectedToken}`) {
      res.writeHead(401, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ error: "unauthorized" }));
      return;
    }
    if (req.method === "GET" && req.url === "/v1/agents") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(
        JSON.stringify({
          agents: [
            {
              id: "remote-grok-1",
              display_name: "Remote Grok",
              provider: "grokbot",
              role: "Release assistant",
              notes_count: 1,
              skills_count: 1,
              routines_count: 1,
              mcp_count: 1,
              can_push: true,
            },
          ],
        }),
      );
      return;
    }
    if (req.method === "GET" && req.url === "/v1/agents/remote-grok-1/snapshot") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(
        JSON.stringify({
          provider: "grokbot",
          external_id: "remote-grok-1",
          complete_inventory: true,
          files: Array.from(files.values()),
        }),
      );
      return;
    }
    if (req.method === "PUT" && req.url === "/v1/agents/remote-grok-1/files") {
      let body = "";
      req.on("data", (chunk) => {
        body += chunk;
      });
      req.on("end", () => {
        const parsed = JSON.parse(body || "{}");
        pushedRequests.push(parsed);
        for (const f of parsed.files || []) {
          files.set(f.rel_path, {
            rel_path: f.rel_path,
            kind: f.rel_path === "INSTRUCTIONS.md" ? "instruction" : "memory",
            content: f.content,
            remote_rev: `rev-${pushedRequests.length + 1}`,
          });
        }
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ ok: true }));
      });
      return;
    }
    res.writeHead(404, { "Content-Type": "application/json" });
    res.end(JSON.stringify({ error: "not found" }));
  });

  return new Promise((resolve, reject) => {
    server.listen(0, "127.0.0.1", () => {
      const addr = server.address();
      resolve({
        url: `http://127.0.0.1:${addr.port}`,
        pushedRequests,
        close: () => new Promise((r) => server.close(r)),
      });
    });
    server.on("error", reject);
  });
}

test("Agent Workspaces Phase 2 (Flows 1A–4): discovery import, direct sign-in, tabbed inspector, migration & undo, two-way push & conflicts", async ({
  owner,
  world,
}, testInfo) => {
  const projectName = testInfo.project.name;
  const cspViolations = [];
  owner.on("console", (msg) => {
    const txt = msg.text();
    if (/content security policy/i.test(txt)) cspViolations.push(txt);
  });

  const remoteToken = "mxtp_remote_e2e_tok_" + "AbCdEf1234567890XyZw";
  const mockRemote = await startMockRemoteAgentServer(remoteToken);
  try {
    // Pair a real machine and post a heartbeat with discovered agents (Flow 1A).
    const m = machine(world, "workstation");
    const { code } = await pairCode(owner);
    const pairRes = await m.mxtp("pair", world.url, code, "--machine", "workstation");
    expect(pairRes.code, pairRes.out).toBe(0);
    const machineToken = readClientToken(m.home);

    const hbRes = await fetch(`${world.url}/api/report`, {
      method: "POST",
      headers: {
        Authorization: `Bearer ${machineToken}`,
        "Content-Type": "application/json",
      },
      body: JSON.stringify({
        at: Math.floor(Date.now() / 1000),
        harnesses: [],
        problems: [],
        agents_discovered: [
          {
            provider: "grokbot",
            external_id: "grok-disc-1",
            display_name: "Grok Ops",
            suggested_slug: "grok-ops",
            role: "Ops helper",
            machine: "workstation",
            notes_count: 4,
            skills_count: 2,
            routines_count: 1,
            mcp_count: 1,
            can_push: true,
          },
        ],
      }),
    });
    expect(hbRes.status, await hbRes.clone().text()).toBe(204);

    // ------------------------------------------------------------------
    // Flow 1A: Discovery Card expand + checkbox import + Open <Agent> banner
    // ------------------------------------------------------------------
    await owner.goto("/agents");
    const discCard = owner.locator("[data-discovery-card]").first();
    await expect(discCard).toBeVisible();
    await expect(discCard).toContainText("Found GrokBot on");
    await expect(discCard).toContainText("workstation");

    await discCard.locator("summary").click();
    await expect(discCard.locator("[data-discover-check]")).toBeChecked();
    await discCard.locator("[data-discover-import]").click();

    await expect(owner).toHaveURL(/\/agents\?imported=1&first=grok-ops/);
    await expect(owner.locator(".agent-import-banner")).toContainText("Imported Grok Ops");
    await expect(owner.locator(".agent-import-banner a", { hasText: "Open Grok Ops" })).toBeVisible();

    // ------------------------------------------------------------------
    // Flow 1B: Direct Platform Sign-In 3-step modal probe & import (zero token echo)
    // ------------------------------------------------------------------
    await owner.locator("[data-open-signin]").first().click();
    const signInModal = owner.locator("[data-signin-modal]");
    await expect(signInModal).toBeVisible();
    await signInModal.locator('[data-signin-platform="grokbot"]').click();
    await signInModal.locator("#signin-modal-url").fill(mockRemote.url);
    await signInModal.locator("#signin-modal-token").fill(remoteToken);
    await signInModal.locator("[data-signin-continue]").click();

    await expect(signInModal).toContainText("Which agents do you want to import?");
    await expect(signInModal).toContainText("Remote Grok");
    expect(await owner.content()).not.toContain(remoteToken);

    await signInModal.getByRole("button", { name: /Import selected \(1\)/ }).click();
    await expect(owner).toHaveURL(/\/agents\?imported=1&first=remote-grok/);
    await expect(owner.locator(".agent-import-banner")).toContainText("Imported Remote Grok");
    expect(await owner.content()).not.toContain(remoteToken);

    // ------------------------------------------------------------------
    // Flow 2: Tabbed /agents/remote-grok inspector, BodyWithheld, self-contained Routines tab
    // ------------------------------------------------------------------
    const fakeSecret = "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8";
    const secretFileRel = "workspaces/remote-grok/memory/leaked-secret.md";
    const secretFileAbs = path.join(world.knowledge, secretFileRel);
    fs.mkdirSync(path.dirname(secretFileAbs), { recursive: true });
    fs.writeFileSync(secretFileAbs, `# Secret Note\n\ntoken = "${fakeSecret}"\n`, "utf8");
    git(world, world.knowledge, "add", secretFileRel);
    git(world, world.knowledge, "commit", "-m", "Add secret-bearing note for BodyWithheld E2E check");

    await owner.locator(".agent-import-banner a", { hasText: "Open Remote Grok" }).click();
    await expect(owner).toHaveURL(/\/agents\/remote-grok$/);
    await expect(owner.locator(".agent-prose")).toContainText("Follow release checklists carefully.");
    await expect(owner.locator(".agent-deck-right a", { hasText: "Routines" })).toHaveCount(0);

    // Memory tab: shows normal note AND withholds secret file without leaking secret bytes.
    await owner.locator(".agent-tabs a", { hasText: "Memory" }).click();
    await expect(owner).toHaveURL(/tab=memory/);
    await expect(owner.locator(".agent-main-col")).toContainText("memory/release-notes.md");
    await expect(owner.locator(".agent-main-col")).toContainText("File withheld:");
    expect(await owner.content()).not.toContain(fakeSecret);

    // Skills, Routines (click row to inspect inline inside /agents/remote-grok), MCP, Files tabs.
    await owner.locator(".agent-tabs a", { hasText: "Skills" }).click();
    await expect(owner.locator(".agent-main-col")).toContainText("release-check");

    await owner.locator(".agent-tabs a", { hasText: "Routines" }).click();
    await expect(owner).toHaveURL(/\/agents\/remote-grok\?tab=routines/);
    await expect(owner.locator(".agent-main-col")).toContainText("nightly-check");
    await checkViewAndCapture(owner, projectName, "07a-agent-detail-routines-tab");
    await owner.locator(".agent-main-col a.agent-tab-row", { hasText: "nightly-check" }).click();
    await expect(owner).toHaveURL(/\/agents\/remote-grok\?file=routines%2Fnightly-check\.md/);
    await expect(owner.locator(".agent-prose")).toContainText("Verify nightly health.");

    await owner.locator(".agent-tabs a", { hasText: "MCP" }).click();
    await expect(owner.locator(".agent-main-col")).toContainText("ci-status");

    await owner.locator(".agent-tabs a", { hasText: "Files" }).click();
    await expect(owner.locator(".agent-prose")).toContainText("Follow release checklists carefully.");

    // Quiet T3 Code task backup toggle lives in /settings#t3-routines (no standalone rail item, no agent routine aggregation in /routines).
    await owner.goto("/settings#t3-routines");
    const t3Sec = owner.locator("#t3-routines");
    await expect(t3Sec).toBeVisible();
    await expect(t3Sec.getByRole("switch", { name: /Back up T3 tasks/ })).toHaveAttribute("aria-checked", "false");
    await expect(t3Sec.locator('a[href="/routines"]')).toHaveCount(0);
    await checkViewAndCapture(owner, projectName, "07b-settings-t3-routines");
    await t3Sec.getByRole("switch", { name: /Back up T3 tasks/ }).click();
    await expect(owner).toHaveURL(/\/settings\?t3_backup=true#t3-routines/);
    await expect(owner.locator("#t3-routines").getByRole("switch", { name: /Back up T3 tasks/ })).toHaveAttribute("aria-checked", "true");
    const openTasksLink = owner.locator('#t3-routines a[href="/routines"]');
    await expect(openTasksLink).toBeVisible();
    await openTasksLink.click();
    await expect(owner).toHaveURL(/\/routines$/);
    await expect(owner.locator("#agent-routines")).toHaveCount(0);
    await expect(owner.locator("main")).not.toContainText("nightly-check");
    await owner.goto("/settings#t3-routines");
    await owner.locator("#t3-routines").getByRole("switch", { name: /Back up T3 tasks/ }).click();
    await expect(owner).toHaveURL(/\/settings\?t3_backup=false#t3-routines/);

    // Remove the synthetic secret file before Flow 3 migration so migration proceeds cleanly.
    git(world, world.knowledge, "rm", secretFileRel);
    git(world, world.knowledge, "commit", "-m", "Remove test secret file before migration");

    // ------------------------------------------------------------------
    // Flow 3: 3-step Migration Wizard, live preview toggles, zip download & Undo
    // ------------------------------------------------------------------
    await owner.goto("/agents/remote-grok");
    await owner.locator("[data-open-migrate]").first().click();
    const migModal = owner.locator("[data-migrate-modal]");
    await expect(migModal).toBeVisible();

    await migModal.locator('[data-migrate-dest="muse"]').click();
    await migModal.getByRole("button", { name: "Next: Choose what to carry over" }).click();

    const compatSummary = migModal.locator(".compat-summary");
    await expect(compatSummary).toContainText(/files ·/);
    const beforeSummary = await compatSummary.textContent();
    await migModal.locator(".compat-checks-grid input[type='checkbox']").nth(2).uncheck();
    await expect(compatSummary).not.toHaveText(beforeSummary || "");
    await migModal.locator(".compat-checks-grid input[type='checkbox']").nth(2).check();
    await expect(compatSummary).toHaveText(beforeSummary || "");

    await migModal.getByRole("button", { name: "Next: Review & migrate" }).click();
    const zipLink = migModal.locator('a[download="remote-grok-bundle.zip"]');
    await expect(zipLink).toBeVisible();
    const zipHref = await zipLink.getAttribute("href");
    const zipResp = await owner.request.get(zipHref);
    expect(zipResp.status()).toBe(200);
    expect(zipResp.headers()["content-type"]).toContain("application/zip");
    const zipBuf = await zipResp.body();
    expect(zipBuf.subarray(0, 4).equals(Buffer.from([0x50, 0x4b, 0x03, 0x04]))).toBe(true);

    await migModal.getByRole("button", { name: "Migrate agent" }).click();
    await expect(migModal).toContainText("Remote Grok migrated to Muse");
    await migModal.getByRole("button", { name: "Undo migration" }).click();
    await expect(owner).toHaveURL(/\/agents\/remote-grok\?undone=1/);
    await expect(owner.locator(".flash")).toContainText("Migration undone");

    // ------------------------------------------------------------------
    // Flow 4: Opt-in Two-Way mode switch, PlanHash-bound Push modal & Conflicts
    // ------------------------------------------------------------------
    await expect(owner.locator("[data-agent-mode-pill]")).toContainText("Backup (read-only)");
    await owner.locator("details.agent-twoway-optin summary").click();
    await owner.getByRole("button", { name: "Confirm two-way sync" }).click();
    await expect(owner).toHaveURL(/\/agents\/remote-grok\?mode_updated=two-way/);
    await expect(owner.locator("[data-agent-mode-pill]")).toContainText("Two-way sync");
    await checkViewAndCapture(owner, projectName, "07-agent-twoway-enabled");

    // Edit local INSTRUCTIONS.md in Knowledge git so there is a real change to push.
    const instrRel = "workspaces/remote-grok/INSTRUCTIONS.md";
    fs.writeFileSync(
      path.join(world.knowledge, instrRel),
      "# Remote Grok\n\nFollow release checklists carefully and verify staging.\n",
      "utf8",
    );
    git(world, world.knowledge, "add", instrRel);
    git(world, world.knowledge, "commit", "-m", "Edit remote-grok instructions for two-way push");

    await owner.goto("/agents/remote-grok");
    await owner.locator("[data-open-push-modal]").click();
    const pushModal = owner.locator("[data-push-modal]");
    await expect(pushModal).toBeVisible();
    await expect(pushModal.locator("[data-push-plan-hash]")).toBeVisible();
    await expect(pushModal).toContainText("INSTRUCTIONS.md");
    await expect(pushModal.locator("[data-push-confirm]")).toBeEnabled();
    await checkViewAndCapture(owner, projectName, "08-agent-push-modal");

    await pushModal.locator("[data-push-confirm]").click();
    await expect(pushModal).toContainText("Push completed");
    expect(mockRemote.pushedRequests.length).toBe(1);
    expect(mockRemote.pushedRequests[0].files[0].rel_path).toBe("INSTRUCTIONS.md");
    expect(mockRemote.pushedRequests[0].files[0].content).toContain("verify staging");
    await pushModal.getByRole("button", { name: "Done" }).click();
    await expect(owner).toHaveURL(/\/agents\/remote-grok\?pushed=1/);

    // Seed two open conflicts (one normal + one local-delete guard) and resolve both via UI.
    const stateFile = path.join(world.state, "agents", "remote-grok.json");
    const syncState = JSON.parse(fs.readFileSync(stateFile, "utf8"));
    syncState.conflicts = [
      {
        rel_path: "INSTRUCTIONS.md",
        base_sha256: "0000000000000000000000000000000000000000000000000000000000000001",
        local_sha256: "0000000000000000000000000000000000000000000000000000000000000002",
        remote_sha256: "0000000000000000000000000000000000000000000000000000000000000003",
        reason: "both local and remote changed since last sync",
      },
      {
        rel_path: "memory/deleted-local.md",
        base_sha256: "0000000000000000000000000000000000000000000000000000000000000004",
        local_sha256: "",
        remote_sha256: "0000000000000000000000000000000000000000000000000000000000000005",
        reason: "file was deleted locally while remote is still present",
      },
    ];
    fs.writeFileSync(stateFile, JSON.stringify(syncState, null, 2) + "\n", { mode: 0o600 });

    await owner.goto("/agents/remote-grok");
    const conflictsPanel = owner.locator("#agent-conflicts");
    await expect(conflictsPanel).toBeVisible();
    await expect(conflictsPanel).toContainText("Open sync conflicts");
    await expect(conflictsPanel).toContainText("Deleted in Mixtape");
    await expect(owner.locator("[data-open-push-modal]")).toBeDisabled();
    await checkViewAndCapture(owner, projectName, "09-agent-conflicts");

    // Local-delete row has Keep Mixtape disabled; resolve with Keep Remote.
    const deletedRow = conflictsPanel.locator(".agent-conflict-row", { hasText: "memory/deleted-local.md" });
    await expect(deletedRow.getByRole("button", { name: "Keep Mixtape" })).toBeDisabled();
    await deletedRow.getByRole("button", { name: "Keep Remote" }).click();
    await expect(owner).toHaveURL(/conflict_resolved=1/);

    // Standard conflict row resolves cleanly with Keep Mixtape.
    const instrRow = owner.locator("#agent-conflicts .agent-conflict-row", { hasText: "INSTRUCTIONS.md" });
    await instrRow.getByRole("button", { name: "Keep Mixtape" }).click();
    await expect(owner).toHaveURL(/conflict_resolved=1/);
    await expect(owner.locator("#agent-conflicts")).toHaveCount(0);
    await expect(owner.locator("[data-open-push-modal]")).toBeEnabled();

    expect(cspViolations, "zero CSP violations").toEqual([]);
  } finally {
    await mockRemote.close();
  }
});

function makeValidPNG(width, height, rgbFn) {
  const crcTable = new Uint32Array(256);
  for (let n = 0; n < 256; n++) {
    let c = n;
    for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
    crcTable[n] = c >>> 0;
  }
  function crc32(buf) {
    let c = 0xffffffff;
    for (let i = 0; i < buf.length; i++) c = crcTable[(c ^ buf[i]) & 0xff] ^ (c >>> 8);
    return (c ^ 0xffffffff) >>> 0;
  }
  function chunk(type, data) {
    const typeBuf = Buffer.from(type, "ascii");
    const len = Buffer.alloc(4);
    len.writeUInt32BE(data.length, 0);
    const crc = Buffer.alloc(4);
    crc.writeUInt32BE(crc32(Buffer.concat([typeBuf, data])), 0);
    return Buffer.concat([len, typeBuf, data, crc]);
  }
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(width, 0);
  ihdr.writeUInt32BE(height, 4);
  ihdr[8] = 8; // bit depth
  ihdr[9] = 2; // RGB
  const rawRows = [];
  for (let y = 0; y < height; y++) {
    const row = Buffer.alloc(1 + width * 3);
    row[0] = 0;
    for (let x = 0; x < width; x++) {
      const [r, g, b] = rgbFn(x, y);
      row[1 + x * 3] = r;
      row[2 + x * 3] = g;
      row[3 + x * 3] = b;
    }
    rawRows.push(row);
  }
  const idat = zlib.deflateSync(Buffer.concat(rawRows));
  return Buffer.concat([
    Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
    chunk("IHDR", ihdr),
    chunk("IDAT", idat),
    chunk("IEND", Buffer.alloc(0)),
  ]);
}

test("Agent Workspaces T-151b: per-agent avatars, distinct provider logos & accurate 6 MCP servers", async ({
  owner,
  world,
}, testInfo) => {
  const projectName = testInfo.project.name;
  const cspViolations = [];
  owner.on("console", (msg) => {
    const txt = msg.text();
    if (/content security policy/i.test(txt)) cspViolations.push(txt);
  });

  const sixRowMCP = [
    "# MCP Servers",
    "",
    "_Read-only metadata inventory. Credentials (`headers_json`, `env_json`) are never read or backed up._",
    "",
    "| Name | Transport | Endpoint / Command | Enabled | Status |",
    "|---|---|---|---|---|",
    "| github | http | https://mcp.example.test/github | true | connected |",
    "| linear | http | https://mcp.example.test/linear | true | connected |",
    "| postgres | stdio | mcp-postgres | true | connected |",
    "| slack | http | https://mcp.example.test/slack | false | paused |",
    "| sentry | http | https://mcp.example.test/sentry | true | connected |",
    "| figma | http | https://mcp.example.test/figma | true | connected |",
    "",
  ].join("\n");

  const customPNG = makeValidPNG(36, 36, (x, y) => {
    const dx = x - 18;
    const dy = y - 18;
    const dist = Math.sqrt(dx * dx + dy * dy);
    if (dist < 10) return [245, 240, 232];
    if (dist < 13) return [26, 111, 130];
    return [24, 62, 78];
  });

  const workspaces = [
    {
      slug: "openbot-espresso",
      toml: [
        'provider = "openbot"',
        'mode = "backup"',
        'display_name = "OpenBot · Espresso"',
        'machine = "workstation"',
        'avatar_color = "#8b5e3c"',
        'avatar_variant = "v-11223344"',
        "",
      ].join("\n"),
      files: {
        "INSTRUCTIONS.md": "# OpenBot · Espresso\n\nPrimary studio operations agent.\n",
        "mcp-servers.md": sixRowMCP,
      },
    },
    {
      slug: "openbot-silver",
      toml: [
        'provider = "openbot"',
        'mode = "backup"',
        'display_name = "OpenBot · Silver"',
        'machine = "workstation"',
        'avatar_color = "#a3a3a3"',
        'avatar_variant = "v-55667788"',
        "",
      ].join("\n"),
      files: {
        "INSTRUCTIONS.md": "# OpenBot · Silver\n\nQuiet overnight triage assistant.\n",
      },
    },
    {
      slug: "openbot-custom",
      toml: [
        'provider = "openbot"',
        'mode = "backup"',
        'display_name = "OpenBot · Custom PNG"',
        'machine = "workstation"',
        'avatar_file = "avatar.png"',
        "",
      ].join("\n"),
      files: {
        "INSTRUCTIONS.md": "# OpenBot · Custom PNG\n\nCustom raster avatar workspace.\n",
        "avatar.png": customPNG,
      },
    },
    {
      slug: "grok-workflow",
      toml: [
        'provider = "grokbot"',
        'mode = "backup"',
        'display_name = "GrokBot · Workflow"',
        'machine = "workstation"',
        "",
      ].join("\n"),
      files: {
        "INSTRUCTIONS.md": "# GrokBot · Workflow\n\nRelease verification agent.\n",
      },
    },
    {
      slug: "muse-studio",
      toml: [
        'provider = "muse"',
        'mode = "backup"',
        'display_name = "Muse · Research"',
        'machine = "workstation"',
        "",
      ].join("\n"),
      files: {
        "INSTRUCTIONS.md": "# Muse · Research\n\nEditorial research workspace.\n",
      },
    },
  ];

  for (const ws of workspaces) {
    const dir = path.join(world.knowledge, "workspaces", ws.slug);
    fs.mkdirSync(dir, { recursive: true });
    fs.writeFileSync(path.join(dir, "workspace.toml"), ws.toml, "utf8");
    for (const [rel, content] of Object.entries(ws.files)) {
      const dst = path.join(dir, rel);
      fs.mkdirSync(path.dirname(dst), { recursive: true });
      fs.writeFileSync(dst, content);
    }
  }
  git(world, world.knowledge, "add", "workspaces");
  git(world, world.knowledge, "commit", "-m", "Seed T-151b avatar, provider logo, and 6-row MCP table workspaces");

  // Pair machine & report a discovered Muse agent so discovery card shows distinct provider logo too.
  const m = machine(world, "workstation");
  const { code } = await pairCode(owner);
  const pairRes = await m.mxtp("pair", world.url, code, "--machine", "workstation");
  expect(pairRes.code, pairRes.out).toBe(0);
  const machineToken = readClientToken(m.home);

  const hbRes = await fetch(`${world.url}/api/report`, {
    method: "POST",
    headers: {
      Authorization: `Bearer ${machineToken}`,
      "Content-Type": "application/json",
    },
    body: JSON.stringify({
      at: Math.floor(Date.now() / 1000),
      harnesses: [],
      problems: [],
      agents_discovered: [
        {
          provider: "muse",
          external_id: "muse-disc-1",
          display_name: "Muse Notes",
          suggested_slug: "muse-notes",
          role: "Research helper",
          machine: "workstation",
          notes_count: 5,
          skills_count: 2,
          routines_count: 1,
          mcp_count: 2,
        },
      ],
    }),
  });
  expect(hbRes.status, await hbRes.clone().text()).toBe(204);

  // Sync openbot-espresso via POST /api/agents/sync so Hub invalidates its snapshot synchronously
  // and exercises real avatar_color / avatar_variant + 6-row MCP table ingestion end to end.
  const syncRes = await fetch(`${world.url}/api/agents/sync`, {
    method: "POST",
    headers: {
      Authorization: `Bearer ${machineToken}`,
      "Content-Type": "application/json",
    },
    body: JSON.stringify({
      slug: "openbot-espresso",
      snapshot: {
        provider: "openbot",
        external_id: "openbot-espresso-01",
        avatar_color: "#8b5e3c",
        avatar_variant: "v-11223344",
        complete_inventory: true,
        files: [
          {
            rel_path: "INSTRUCTIONS.md",
            kind: "instruction",
            content: "# OpenBot · Espresso\n\nPrimary studio operations agent.\n",
          },
          {
            rel_path: "mcp-servers.md",
            kind: "mcp",
            content: sixRowMCP,
          },
        ],
      },
    }),
  });
  expect(syncRes.status, await syncRes.clone().text()).toBe(200);

  // 1. Verify /agents list: avatars load cleanly, 6 MCP servers accurate, distinct provider logos.
  await owner.goto("/agents");
  await expect(owner.locator("#agents-list")).toBeVisible();
  await expect(owner.locator("#agents-list")).toContainText("6 MCP servers");

  const avatarImgs = owner.locator("#agents-list img.agent-avatar-img");
  await expect(avatarImgs).toHaveCount(3);
  for (let i = 0; i < 3; i++) {
    const ok = await avatarImgs.nth(i).evaluate((img) => img.complete && img.naturalWidth > 0);
    expect(ok, `avatar img ${i} should render cleanly`).toBe(true);
  }

  // Verify HTTP headers directly on authenticated avatar endpoint.
  const svgResp = await owner.request.get("/agents/openbot-espresso/avatar");
  expect(svgResp.status()).toBe(200);
  expect(svgResp.headers()["content-type"]).toContain("image/svg+xml");
  expect(svgResp.headers()["content-security-policy"]).toBe("default-src 'none'; sandbox");
  expect(svgResp.headers()["x-content-type-options"]).toBe("nosniff");
  expect(svgResp.headers()["cache-control"]).toBe("private, max-age=300");

  const pngResp = await owner.request.get("/agents/openbot-custom/avatar");
  expect(pngResp.status()).toBe(200);
  expect(pngResp.headers()["content-type"]).toBe("image/png");
  expect(pngResp.headers()["x-content-type-options"]).toBe("nosniff");
  expect(pngResp.headers()["cache-control"]).toBe("private, max-age=300");

  const missResp = await owner.request.get("/agents/grok-workflow/avatar");
  expect(missResp.status()).toBe(404);

  // Verify distinct provider logos on fallback rows.
  const grokSVG = await owner.locator('#agents-list a.agent-row[href="/agents/grok-workflow"] .agent-row-icon svg').innerHTML();
  const museSVG = await owner.locator('#agents-list a.agent-row[href="/agents/muse-studio"] .agent-row-icon svg').innerHTML();
  expect(grokSVG).not.toBe(museSVG);

  await checkViewAndCapture(owner, projectName, "t151b-01-agents-list");

  // 2. Verify Sign-in modal renders 3 distinct original provider logos for OpenBot, GrokBot, Muse.
  await owner.locator("[data-open-signin]").first().click();
  const signInModal = owner.locator("[data-signin-modal]");
  await expect(signInModal).toBeVisible();
  const openbotModalSVG = await signInModal.locator('[data-signin-platform="openbot"] svg').innerHTML();
  const grokbotModalSVG = await signInModal.locator('[data-signin-platform="grokbot"] svg').innerHTML();
  const museModalSVG = await signInModal.locator('[data-signin-platform="muse"] svg').innerHTML();
  expect(new Set([openbotModalSVG, grokbotModalSVG, museModalSVG]).size).toBe(3);

  await checkViewAndCapture(owner, projectName, "t151b-02-signin-modal");
  await signInModal.locator("[data-modal-close]").click();

  // 3. Open /agents/openbot-espresso and verify header avatar & accurate 6 MCP servers.
  await owner.locator('#agents-list a.agent-row[href="/agents/openbot-espresso"]').click();
  await expect(owner).toHaveURL(/\/agents\/openbot-espresso$/);
  const headerAvatar = owner.locator(".masthead .agent-detail-avatar img.agent-avatar-img");
  await expect(headerAvatar).toBeVisible();
  expect(await headerAvatar.evaluate((img) => img.complete && img.naturalWidth > 0)).toBe(true);
  await expect(owner.locator(".agent-deck")).toContainText("6 MCP servers");
  await expect(owner.locator(".agent-tabs a", { hasText: "MCP" })).toContainText("6");

  await checkViewAndCapture(owner, projectName, "t151b-03-agent-detail-avatar");

  expect(cspViolations, "zero CSP violations").toEqual([]);
});

test("Agent Workspaces T-152b: local OpenBot two-way opt-in UI & per-agent Mixtape skills picker", async ({
  owner,
  world,
}, testInfo) => {
  const projectName = testInfo.project.name;
  const cspViolations = [];
  owner.on("console", (msg) => {
    const txt = msg.text();
    if (/content security policy/i.test(txt)) cspViolations.push(txt);
  });

  // Seed global Mixtape skills in Knowledge repo so the per-agent Skills picker has rich options.
  const catalogSkills = [
    {
      slug: "daily-brief",
      description: "Summarize calendar conflicts and high-priority threads each morning.",
    },
    {
      slug: "incident-triage",
      description: "Correlate alerts with runbooks and draft crisp status updates.",
    },
    {
      slug: "release-notes",
      description: "Compile customer-facing release changelogs from merged commits.",
    },
  ];
  for (const sk of catalogSkills) {
    const dir = path.join(world.knowledge, "skills", sk.slug);
    fs.mkdirSync(dir, { recursive: true });
    fs.writeFileSync(
      path.join(dir, "SKILL.md"),
      `---\nname: ${sk.slug}\ndescription: ${sk.description}\n---\n\n# ${sk.slug}\n\n${sk.description}\n`,
      "utf8",
    );
  }

  // Seed a local OpenBot workspace (no remote endpoint) with 1 pre-linked skill + backed-up skills.md.
  const wsDir = path.join(world.knowledge, "workspaces", "openbot-local");
  fs.mkdirSync(wsDir, { recursive: true });
  fs.writeFileSync(
    path.join(wsDir, "workspace.toml"),
    [
      'provider = "openbot"',
      'mode = "backup"',
      'display_name = "OpenBot · Local Studio"',
      'machine = "workstation"',
      'avatar_color = "#1a6f82"',
      'avatar_variant = "v-t152b001"',
      'skills = ["daily-brief"]',
      "",
    ].join("\n"),
    "utf8",
  );
  fs.writeFileSync(
    path.join(wsDir, "INSTRUCTIONS.md"),
    "# OpenBot · Local Studio\n\nKeep studio operations calm and verify every release.\n",
    "utf8",
  );
  fs.writeFileSync(
    path.join(wsDir, "skills.md"),
    "# Backed-up OpenBot Skills\n\n- `openbot-calendar-sync` — Native OpenBot skill\n- `openbot-status-digest` — Native OpenBot skill\n",
    "utf8",
  );
  git(world, world.knowledge, "add", "skills", "workspaces/openbot-local");
  git(world, world.knowledge, "commit", "-m", "Seed T-152b local OpenBot workspace and global skills");

  // Pair a machine and sync openbot-local via POST /api/agents/sync so the Hub synchronously
  // invalidates its snapshot cache and ingests the local OpenBot workspace cleanly.
  const m = machine(world, "workstation");
  const { code } = await pairCode(owner);
  const pairRes = await m.mxtp("pair", world.url, code, "--machine", "workstation");
  expect(pairRes.code, pairRes.out).toBe(0);
  const machineToken = readClientToken(m.home);

  const syncRes = await fetch(`${world.url}/api/agents/sync`, {
    method: "POST",
    headers: {
      Authorization: `Bearer ${machineToken}`,
      "Content-Type": "application/json",
    },
    body: JSON.stringify({
      slug: "openbot-local",
      snapshot: {
        provider: "openbot",
        external_id: "openbot-local-01",
        avatar_color: "#1a6f82",
        avatar_variant: "v-t152b001",
        complete_inventory: true,
        files: [
          {
            rel_path: "INSTRUCTIONS.md",
            kind: "instruction",
            content: "# OpenBot · Local Studio\n\nKeep studio operations calm and verify every release.\n",
          },
          {
            rel_path: "skills.md",
            kind: "skills",
            content:
              "# Backed-up OpenBot Skills\n\n- `openbot-calendar-sync` — Native OpenBot skill\n- `openbot-status-digest` — Native OpenBot skill\n",
          },
        ],
      },
    }),
  });
  expect(syncRes.status, await syncRes.clone().text()).toBe(200);

  // 1. Open local OpenBot detail page: shows Enable two-way sync opt-in with calm OpenBot-specific copy.
  await owner.goto("/agents/openbot-local");
  await expect(owner.getByRole("heading", { level: 1, name: "OpenBot · Local Studio" })).toBeVisible();
  await expect(owner.locator("[data-agent-mode-pill]")).toContainText("Backup (read-only)");

  const optInDetails = owner.locator("details.agent-twoway-optin");
  await expect(optInDetails).toBeVisible();
  await optInDetails.locator("summary").click();
  await expect(optInDetails).toContainText("INSTRUCTIONS.md");
  await expect(optInDetails).toContainText(".claude/skills/");
  await expect(optInDetails).toContainText(".agents/skills/");
  await expect(optInDetails).toContainText(".mixtape-managed.json");
  await expect(optInDetails).toContainText("openbot.db");
  await checkViewAndCapture(owner, projectName, "t152b-01-openbot-twoway-optin");

  // 2. Confirm opt-in two-way sync on local OpenBot -> shows Review changes, Switch to backup, & Advanced: client.toml.
  await optInDetails.getByRole("button", { name: "Confirm two-way sync" }).click();
  await expect(owner).toHaveURL(/\/agents\/openbot-local\?mode_updated=two-way/);
  await expect(owner.locator(".flash")).toContainText("Two-way sync enabled. Review changes before sending whenever you're ready.");
  await expect(owner.locator("[data-agent-mode-pill]")).toContainText("Two-way sync");
  const reviewBtn = owner.locator("[data-open-push-modal]");
  await expect(reviewBtn).toBeVisible();
  await expect(reviewBtn).toHaveText("Review changes");
  await expect(owner.getByRole("button", { name: "Switch to backup" })).toBeVisible();
  const clientTomlDetails = owner.locator("#agent-sync-controls details.cli-disclosure");
  await expect(clientTomlDetails).toBeVisible();
  await clientTomlDetails.locator("summary").click();
  await expect(clientTomlDetails).toContainText("allow_push = true");
  await expect(clientTomlDetails).toContainText("~/.openbot");

  // Open push modal and verify plain-English "Review & send changes" modal title and "Nothing to send" button.
  await reviewBtn.click();
  const pushModal = owner.locator("[data-push-modal]");
  await expect(pushModal).toBeVisible();
  await expect(pushModal.locator("#push-modal-title")).toHaveText("Review & send changes");
  await expect(pushModal.locator("[data-push-confirm]")).toHaveText("Nothing to send");
  await pushModal.locator("[data-modal-close]").click();
  await expect(pushModal).toBeHidden();

  // 3. Open ?tab=skills, verify Mixtape skills picker above skills.md, toggle checkboxes, save, and verify persisted state.
  await owner.locator(".agent-tabs a", { hasText: "Skills" }).click();
  await expect(owner).toHaveURL(/\/agents\/openbot-local\?tab=skills/);

  const picker = owner.locator("#agent-skills-picker");
  await expect(picker).toBeVisible();
  await expect(picker).toContainText("OpenBot-managed and hand-created skills are never overwritten");
  await expect(picker.locator('input[name="skill"][value="daily-brief"]')).toBeChecked();
  await expect(picker.locator('input[name="skill"][value="incident-triage"]')).not.toBeChecked();
  await expect(picker.locator('input[name="skill"][value="release-notes"]')).not.toBeChecked();

  // Select incident-triage and release-notes alongside daily-brief and save.
  await picker.locator('input[name="skill"][value="incident-triage"]').check();
  await picker.locator('input[name="skill"][value="release-notes"]').check();
  await picker.getByRole("button", { name: "Save skills" }).click();

  await expect(owner).toHaveURL(/\/agents\/openbot-local\?tab=skills&skills_saved=1/);
  await expect(owner.locator(".flash")).toContainText("Updated synced skills for OpenBot · Local Studio.");
  await expect(owner.locator('#agent-skills-picker input[name="skill"][value="daily-brief"]')).toBeChecked();
  await expect(owner.locator('#agent-skills-picker input[name="skill"][value="incident-triage"]')).toBeChecked();
  await expect(owner.locator('#agent-skills-picker input[name="skill"][value="release-notes"]')).toBeChecked();
  await expect(owner.locator(".agent-main-col")).toContainText("openbot-calendar-sync");

  await checkViewAndCapture(owner, projectName, "t152b-02-agent-skills-picker");

  expect(cspViolations, "zero CSP violations").toEqual([]);
});

test("Agent Workspaces T-153: faithful OpenBot Bloub avatars, mobile scrolled tab bar framing & plain-English copy", async ({
  owner,
  world,
}, testInfo) => {
  const projectName = testInfo.project.name;
  const cspViolations = [];
  owner.on("console", (msg) => {
    const txt = msg.text();
    if (/content security policy/i.test(txt)) cspViolations.push(txt);
  });

  const workspaces = [
    {
      slug: "alfred",
      toml: [
        'provider = "openbot"',
        'mode = "two-way"',
        'display_name = "Alfred"',
        'machine = "workstation"',
        'avatar_color = "#a3a3a3"',
        'avatar_variant = "bloub-squircle-heureux-plush"',
        "",
      ].join("\n"),
      files: {
        "INSTRUCTIONS.md": "# Alfred\n\nQuiet studio butler keeping schedules and briefs tidy.\n",
        "memory/preferences.md": "# Preferences\n\nConcise morning summaries before 08:30.\n",
        "routines/morning-brief.md": "# Morning Brief\n\nSchedule: 0 8 * * 1-5\n\nSummarize open tasks.\n",
        "skills.md": "# Skills\n\n- `daily-brief`\n",
        "mcp-servers.md": "# MCP Servers\n\n| Name | Transport | Endpoint / Command | Enabled | Status |\n|---|---|---|---|---|\n| github | http | https://mcp.example.test/github | true | connected |\n| calendar | http | https://mcp.example.test/cal | true | connected |\n",
      },
    },
    {
      slug: "durin",
      toml: [
        'provider = "openbot"',
        'mode = "backup"',
        'display_name = "Durin"',
        'machine = "workstation"',
        'avatar_color = "#8b5e3c"',
        'avatar_variant = "bloub-hexagone-surpris-plush"',
        "",
      ].join("\n"),
      files: {
        "INSTRUCTIONS.md": "# Durin\n\nDeep-forge infrastructure and release guardian.\n",
        "memory/infra.md": "# Infrastructure Notes\n\nAlways verify checksums before deploy.\n",
        "routines/nightly-audit.md": "# Nightly Audit\n\nSchedule: 0 3 * * *\n\nCheck cluster drift.\n",
        "skills.md": "# Skills\n\n- `release-check`\n",
        "mcp-servers.md": "# MCP Servers\n\n| Name | Transport | Endpoint / Command | Enabled | Status |\n|---|---|---|---|---|\n| prometheus | http | https://mcp.example.test/prom | true | connected |\n",
      },
    },
  ];

  for (const ws of workspaces) {
    const dir = path.join(world.knowledge, "workspaces", ws.slug);
    fs.mkdirSync(dir, { recursive: true });
    fs.writeFileSync(path.join(dir, "workspace.toml"), ws.toml, "utf8");
    for (const [rel, content] of Object.entries(ws.files)) {
      const dst = path.join(dir, rel);
      fs.mkdirSync(path.dirname(dst), { recursive: true });
      fs.writeFileSync(dst, content, "utf8");
    }
  }
  git(world, world.knowledge, "add", "workspaces");
  git(world, world.knowledge, "commit", "-m", "Seed T-153 Alfred and Durin OpenBot Bloub workspaces");

  // Sync via paired machine so Hub snapshot cache picks up the newly seeded workspaces immediately.
  const m = machine(world, "workstation");
  const { code } = await pairCode(owner);
  const pairRes = await m.mxtp("pair", world.url, code, "--machine", "workstation");
  expect(pairRes.code, pairRes.out).toBe(0);
  const machineToken = readClientToken(m.home);

  for (const item of [
    { slug: "alfred", color: "#a3a3a3", variant: "bloub-squircle-heureux-plush", instr: "# Alfred\n\nQuiet studio butler keeping schedules and briefs tidy.\n" },
    { slug: "durin", color: "#8b5e3c", variant: "bloub-hexagone-surpris-plush", instr: "# Durin\n\nDeep-forge infrastructure and release guardian.\n" },
  ]) {
    const syncRes = await fetch(`${world.url}/api/agents/sync`, {
      method: "POST",
      headers: { Authorization: `Bearer ${machineToken}`, "Content-Type": "application/json" },
      body: JSON.stringify({
        slug: item.slug,
        snapshot: {
          provider: "openbot",
          external_id: `ext-${item.slug}`,
          avatar_color: item.color,
          avatar_variant: item.variant,
          complete_inventory: false,
          files: [{ rel_path: "INSTRUCTIONS.md", kind: "instruction", content: item.instr }],
        },
      }),
    });
    expect(syncRes.status, await syncRes.clone().text()).toBe(200);
  }

  // 1. Verify /agents list renders both Alfred & Durin with .has-bloub-avatar framing & real Bloub SVGs.
  await owner.goto("/agents");
  await expect(owner.locator('#agents-list a.agent-row[href="/agents/alfred"] .agent-row-icon.has-bloub-avatar')).toBeVisible();
  await expect(owner.locator('#agents-list a.agent-row[href="/agents/durin"] .agent-row-icon.has-bloub-avatar')).toBeVisible();
  for (const slug of ["alfred", "durin"]) {
    const img = owner.locator(`#agents-list a.agent-row[href="/agents/${slug}"] img.agent-avatar-img`);
    expect(await img.evaluate((el) => el.complete && el.naturalWidth > 0)).toBe(true);
    const resp = await owner.request.get(`/agents/${slug}/avatar`);
    expect(resp.status()).toBe(200);
    expect(resp.headers()["content-security-policy"]).toBe("default-src 'none'; sandbox");
    const svgText = await resp.text();
    expect(svgText).toContain('viewBox="-158 -158 316 316"');
    expect(svgText).toContain('radialGradient id="body"');
  }

  if (CAPTURE_PROOF && projectName === "desktop") {
    fs.mkdirSync(PROOF_DIR, { recursive: true });
    await owner.setViewportSize({ width: 1440, height: 900 });
    await setTheme(owner, "dark");
    await noSideScroll(owner);
    await owner.screenshot({ path: path.join(PROOF_DIR, "t153-agents-list-desktop-dark.png"), fullPage: true });
    await setTheme(owner, "light");
    await owner.screenshot({ path: path.join(PROOF_DIR, "t153-agents-list-desktop-light.png"), fullPage: true });
  }

  // 2. Verify Alfred detail page: Bloub header avatar, Review changes button, Review & send changes modal,
  //    and mobile 390x844 scrolled .tabs-scroll > .segmented enclosing MCP & Files cleanly.
  await owner.goto("/agents/alfred");
  await expect(owner.locator(".masthead .agent-detail-avatar.has-bloub-avatar img.agent-avatar-img")).toBeVisible();
  await expect(owner.locator("[data-open-push-modal]")).toHaveText("Review changes");
  await owner.locator("[data-open-push-modal]").click();
  await expect(owner.locator("#push-modal-title")).toHaveText("Review & send changes");
  await owner.locator("[data-push-modal] [data-modal-close]").click();

  // Verify Durin detail page & enable two-way sync to check the exact flash banner copy.
  await owner.goto("/agents/durin");
  await expect(owner.locator(".masthead .agent-detail-avatar.has-bloub-avatar img.agent-avatar-img")).toBeVisible();
  await owner.locator("details.agent-twoway-optin summary").click();
  await owner.getByRole("button", { name: "Confirm two-way sync" }).click();
  await expect(owner).toHaveURL(/\/agents\/durin\?mode_updated=two-way/);
  await expect(owner.locator(".flash")).toContainText("Two-way sync enabled. Review changes before sending whenever you're ready.");
  await expect(owner.locator("[data-open-push-modal]")).toHaveText("Review changes");

  // 3. Mobile 390x844 horizontal tab-scroll border containment check on both Alfred & Durin.
  const origVP = owner.viewportSize() || { width: 1440, height: 900 };
  await owner.setViewportSize({ width: 390, height: 844 });
  for (const slug of ["alfred", "durin"]) {
    await owner.goto(`/agents/${slug}`);
    const geom = await owner.evaluate(() => {
      const scroller = document.querySelector(".tabs-scroll");
      const seg = document.querySelector(".tabs-scroll > .segmented");
      const tabs = Array.from(document.querySelectorAll(".tabs-scroll > .segmented .seg-tab"));
      if (!scroller || !seg || tabs.length < 6) return null;
      scroller.scrollLeft = scroller.scrollWidth;
      const segRect = seg.getBoundingClientRect();
      const mcpTab = tabs.find((t) => t.textContent && t.textContent.includes("MCP"));
      const filesTab = tabs.find((t) => t.textContent && t.textContent.includes("Files"));
      const mcpRect = mcpTab.getBoundingClientRect();
      const filesRect = filesTab.getBoundingClientRect();
      return {
        segLeft: segRect.left,
        segRight: segRect.right,
        mcpLeft: mcpRect.left,
        mcpRight: mcpRect.right,
        filesLeft: filesRect.left,
        filesRight: filesRect.right,
        scrollLeft: scroller.scrollLeft,
      };
    });
    expect(geom).not.toBeNull();
    expect(geom.mcpLeft, `${slug} MCP left inside segmented`).toBeGreaterThanOrEqual(geom.segLeft - 0.5);
    expect(geom.mcpRight, `${slug} MCP right inside segmented`).toBeLessThanOrEqual(geom.segRight + 0.5);
    expect(geom.filesLeft, `${slug} Files left inside segmented`).toBeGreaterThanOrEqual(geom.segLeft - 0.5);
    expect(geom.filesRight, `${slug} Files right inside segmented`).toBeLessThanOrEqual(geom.segRight + 0.5);

    if (CAPTURE_PROOF && projectName === "desktop") {
      await setTheme(owner, "dark");
      await owner.evaluate(() => {
        const scroller = document.querySelector(".tabs-scroll");
        if (scroller) scroller.scrollLeft = scroller.scrollWidth;
      });
      await noSideScroll(owner);
      await owner.screenshot({ path: path.join(PROOF_DIR, `t153-${slug}-phone-dark-scrolled.png`), fullPage: false });

      await setTheme(owner, "light");
      await owner.evaluate(() => {
        const scroller = document.querySelector(".tabs-scroll");
        if (scroller) scroller.scrollLeft = scroller.scrollWidth;
      });
      await noSideScroll(owner);
      await owner.screenshot({ path: path.join(PROOF_DIR, `t153-${slug}-phone-light-scrolled.png`), fullPage: false });
    }
  }

  if (CAPTURE_PROOF && projectName === "desktop") {
    await owner.setViewportSize({ width: 1440, height: 900 });
    for (const slug of ["alfred", "durin"]) {
      await owner.goto(`/agents/${slug}`);
      await setTheme(owner, "dark");
      await noSideScroll(owner);
      await owner.screenshot({ path: path.join(PROOF_DIR, `t153-${slug}-desktop-dark.png`), fullPage: false });
    }
  }

  await owner.setViewportSize(origVP);
  await setTheme(owner, "light");
  expect(cspViolations, "zero CSP violations").toEqual([]);
});
