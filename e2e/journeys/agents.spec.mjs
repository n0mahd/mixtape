// Persistent Agent Workspaces (/agents, /agents/{slug}, grouped Scope Picker on
// /instructions & /memory — Phase 1C Read-Only Backup & Visibility):
// Exercises empty /agents state, guided Connect Agent form, real paired-machine
// POST /api/agents/sync with Markdown XSS sanitization, populated /agents list,
// /agents/{slug} detail & file browsing, grouped <optgroup> scope picker on
// /instructions & /memory (?scope=global, ?scope=project:shop, ?scope=agent:<slug>),
// Disconnect confirmation, strict CSP (0 console/page/CSP errors), 0 horizontal
// overflow across Desktop (1440x900) and Phone (390x844) in Light & Dark themes.

import fs from "node:fs";
import path from "node:path";
import { test, expect } from "../lib/owner.mjs";
import { noSideScroll } from "../lib/day.mjs";
import { pairCode } from "../lib/distribute.mjs";
import { machine } from "../lib/world.mjs";

const REPO_ROOT = path.resolve(import.meta.dirname, "../..");
const PROOF_DIR = path.join(REPO_ROOT, "target", "verify", "agents-proof");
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
  await checkViewAndCapture(owner, projectName, "01-agents-empty");

  // 2. Open guided Connect Agent form and connect an OpenBot workspace.
  await owner.locator("[data-agent-connect-cta]").click();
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

  // 4. Verify populated /agents list in Light & Dark across Desktop & Phone.
  await owner.goto("/agents");
  await expect(owner.locator("#agents-list")).toBeVisible();
  await expect(owner.getByText("OpenBot · Ops")).toBeVisible();
  await expect(owner.getByText("Backup (read-only)")).toBeVisible();
  await expect(owner.locator(".agent-sync-synced").first()).toContainText("Synced");
  await checkViewAndCapture(owner, projectName, "03-agents-populated");

  // 5. Open /agents/openbot-ops, verify sanitized Markdown & file browsing.
  await owner.locator('#agents-list a[href="/agents/openbot-ops"]').click();
  await expect(owner).toHaveURL(/\/agents\/openbot-ops$/);
  await expect(owner.locator(".agent-prose")).toContainText("Triage alerts");
  expect(await owner.evaluate(() => Boolean(window.__xss))).toBe(false);
  await checkViewAndCapture(owner, projectName, "04-agent-detail");

  await owner.locator(".agent-file-list a", { hasText: "SOUL.md" }).click();
  await expect(owner).toHaveURL(/file=SOUL\.md/);
  await expect(owner.locator(".agent-prose")).toContainText("Calm, concise, and factual");

  await owner.locator(".agent-file-list a", { hasText: "memory/oncall-escalation.md" }).click();
  await expect(owner).toHaveURL(/file=memory%2Foncall-escalation\.md/);
  await expect(owner.locator(".agent-prose")).toContainText("Page secondary on-call");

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
