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
