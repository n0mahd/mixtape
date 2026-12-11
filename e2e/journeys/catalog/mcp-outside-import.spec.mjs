// Universal MCP Outside Import Parity (T-108b):
// - Zero-secret remote mcp_outside discovery (calm machine pills, URL query/userinfo stripped,
//   secret env/header key names only, never raw secrets in clients.json or HTML).
// - 1-click Import for keyless local & remote MCP servers (stdio + HTTP/SSE remote URLs).
// - Keyed hub-local Claude Code (~/.claude.json) import via /mcp/bring-in/key into encrypted
//   Hub keystore without editing ~/.claude.json, with clear manual cleanup guidance.
// - Guided "Import config & add key" for remote keyed MCP servers landing on #key-<name>.
// - "Leave it outside" records mcp: keys in placements.toml [keep] and hides the row.

import fs from "node:fs";
import path from "node:path";
import { test, expect, withContext } from "../../lib/owner.mjs";
import { machine } from "../../lib/world.mjs";
import { atHead } from "../../lib/catalog.mjs";
import { write } from "../../lib/library.mjs";
import { installHarnesses, mxtp, pairMachine, sendNow } from "../../lib/distribute.mjs";

const FAKE = "ghp_000000000000000000000000000000000000";

test.use({
  worldOptions: {
    tag: "mcp-outside-import",
    seedWith: (world) => {
      // Hub-local keyless remote HTTPS server in Cursor + keyed server in ~/.claude.json.
      write(
        path.join(world.home, ".cursor/mcp.json"),
        JSON.stringify(
          {
            mcpServers: {
              "cursor-docs": {
                type: "http",
                url: "https://docs.example.com/mcp",
              },
            },
          },
          null,
          2,
        ) + "\n",
      );
      write(
        path.join(world.home, ".claude.json"),
        JSON.stringify(
          {
            mcpServers: {
              "claude-gh": {
                command: "gh-mcp",
                env: { GITHUB_TOKEN: FAKE },
              },
            },
          },
          null,
          2,
        ) + "\n",
      );
    },
  },
});
test.describe.configure({ mode: "serial" });

let remote;

test("seeds paired remote machine with keyless stdio, keyless URL, keyed URL, and dismissible MCP servers", async ({
  owner,
  world,
}) => {
  await sendNow(owner);

  remote = machine(world, "workstation");
  installHarnesses(remote, ["claude"]);
  await pairMachine(owner, world, remote);

  write(
    path.join(remote.home, ".claude.json"),
    JSON.stringify(
      {
        mcpServers: {
          "remote-docs": {
            type: "http",
            url: "https://mcp.example.com/mcp",
          },
          "remote-local": {
            command: path.join(remote.home, "bin/local-mcp"),
            args: ["--stdio"],
          },
          "remote-linear": {
            type: "http",
            url: `https://linear.example.com/mcp?api_key=${FAKE}`,
            headers: { Authorization: `Bearer ${FAKE}` },
          },
          "dismiss-srv": {
            command: "dismiss-mcp",
          },
        },
      },
      null,
      2,
    ) + "\n",
  );

  const run = await mxtp(remote, ["run"]);
  expect(run.code, run.err).toBe(0);

  // Raw secrets must never enter clients.json.
  const clientsJson = fs.readFileSync(path.join(world.state, "clients.json"), "utf8");
  expect(clientsJson).not.toContain(FAKE);
  expect(clientsJson).toContain("remote-linear");
  expect(clientsJson).toContain("https://linear.example.com/mcp");
});

test("signed out shows remote outside MCP servers with calm machine pills and Sign in to import", async ({
  browser,
  world,
}, info) => {
  await withContext(browser, { ...info.project.use, baseURL: world.url }, async ({ page }) => {
    await page.goto("/mcp#outside-mixtape");
    const outside = page.locator("#outside-mixtape");
    const html = await page.content();
    expect(html).not.toContain(FAKE);
    // Hub-local servers stay hidden when signed out.
    expect(html).not.toContain("cursor-docs");

    const remoteDocs = outside.locator('[data-key="remote/workstation/claude-code/remote-docs"]');
    await expect(remoteDocs).toHaveCount(1);
    await expect(remoteDocs.locator(".badge-muted", { hasText: "workstation" })).toHaveCount(1);
    await remoteDocs.locator(":scope > summary").click();
    const signIn = remoteDocs.getByRole("link", { name: "Sign in to import" });
    await expect(signIn).toBeVisible();
    await expect(signIn).toHaveAttribute("href", "/signin?next=/mcp%23outside-mixtape");
  });
});

test("signed in: 1-click local & remote URL/stdio import, keyed Claude Code import without editing ~/.claude.json, guided remote key flow, and Leave it outside", async ({
  owner,
  world,
}) => {
  await owner.goto("/mcp#outside-mixtape");
  const outside = owner.locator("#outside-mixtape");
  expect(await owner.content()).not.toContain(FAKE);

  // Optional visual proof capture at Desktop (1280x800) and Phone (390x844) in Light & Dark.
  if (process.env.MIXTAPE_VISUAL_OUT) {
    fs.mkdirSync(process.env.MIXTAPE_VISUAL_OUT, { recursive: true });
    await outside.locator('[data-key="claude-code/claude-gh"] > summary').click();
    await outside.locator('[data-key="remote/workstation/claude-code/remote-docs"] > summary').click();
    await outside.locator('[data-key="remote/workstation/claude-code/remote-linear"] > summary').click();
    for (const vp of [
      { name: "desktop", width: 1280, height: 800 },
      { name: "phone", width: 390, height: 844 },
    ]) {
      await owner.setViewportSize({ width: vp.width, height: vp.height });
      for (const theme of ["light", "dark"]) {
        await owner.emulateMedia({ colorScheme: theme });
        await owner.evaluate((t) => {
          document.documentElement.dataset.theme = t;
          try {
            localStorage.setItem("mixtape-theme", t);
          } catch {}
          window.scrollTo(0, 0);
        }, theme);
        await owner.waitForTimeout(120);
        const overflow = await owner.evaluate(
          () => document.documentElement.scrollWidth > document.documentElement.clientWidth,
        );
        expect(overflow, `${vp.name}-${theme} horizontal overflow`).toBe(false);
        await owner.screenshot({
          path: path.join(process.env.MIXTAPE_VISUAL_OUT, `mcp-${vp.name}-${theme}.png`),
          fullPage: true,
        });
      }
    }
    await owner.setViewportSize({ width: 1366, height: 900 });
    await owner.emulateMedia({ colorScheme: "light" });
    await owner.evaluate(() => {
      document.documentElement.dataset.theme = "light";
    });
    await outside.locator('[data-key="claude-code/claude-gh"] > summary').click();
    await outside.locator('[data-key="remote/workstation/claude-code/remote-docs"] > summary').click();
    await outside.locator('[data-key="remote/workstation/claude-code/remote-linear"] > summary').click();
  }

  // 1. 1-click import of local keyless remote URL (Cursor).
  const cursorRow = outside.locator('[data-key="cursor/cursor-docs"]');
  await cursorRow.locator(":scope > summary").click();
  await Promise.all([
    owner.waitForURL((u) => u.pathname === "/mcp" && u.hash === "#server-cursor-docs"),
    cursorRow.getByRole("button", { name: "Import cursor-docs" }).click(),
  ]);
  const toml1 = atHead(world, world.knowledge, "mcp.toml");
  expect(toml1).toContain("[servers.cursor-docs]");
  expect(toml1).toContain('kind = "remote"');
  expect(toml1).toContain('url = "https://docs.example.com/mcp"');

  // 2. 1-click import of remote keyless HTTPS URL (workstation).
  const remoteDocs = outside.locator('[data-key="remote/workstation/claude-code/remote-docs"]');
  await remoteDocs.locator(":scope > summary").click();
  await Promise.all([
    owner.waitForURL((u) => u.pathname === "/mcp" && u.hash === "#server-remote-docs"),
    remoteDocs.getByRole("button", { name: "Import remote-docs from workstation" }).click(),
  ]);
  const toml2 = atHead(world, world.knowledge, "mcp.toml");
  expect(toml2).toContain("[servers.remote-docs]");
  expect(toml2).toContain('url = "https://mcp.example.com/mcp"');

  // 3. 1-click import of remote keyless stdio (defaults to Only on workstation).
  const remoteLocal = outside.locator('[data-key="remote/workstation/claude-code/remote-local"]');
  await remoteLocal.locator(":scope > summary").click();
  await Promise.all([
    owner.waitForURL((u) => u.pathname === "/mcp" && u.hash === "#server-remote-local"),
    remoteLocal.getByRole("button", { name: "Import remote-local from workstation" }).click(),
  ]);
  const toml3 = atHead(world, world.knowledge, "mcp.toml");
  expect(toml3).toContain("[servers.remote-local]");
  expect(toml3).toContain('command = "~/bin/local-mcp"');
  expect(toml3).toContain('machines = ["workstation"]');

  // 4. Guided "Import config & add key" for remote keyed HTTPS URL -> lands on #key-remote-linear.
  const remoteLinear = outside.locator('[data-key="remote/workstation/claude-code/remote-linear"]');
  await remoteLinear.locator(":scope > summary").click();
  await expect(remoteLinear).toContainText("Authorization");
  await Promise.all([
    owner.waitForURL((u) => u.pathname === "/mcp" && u.searchParams.get("key") === "need"),
    remoteLinear
      .getByRole("button", { name: "Import config for remote-linear from workstation and add key" })
      .click(),
  ]);
  await expect(owner.locator("#keys")).toContainText("remote-linear");
  const toml4 = atHead(world, world.knowledge, "mcp.toml");
  expect(toml4).toContain("[servers.remote-linear]");
  expect(toml4).toContain('key = "remote-linear"');
  expect(toml4).not.toContain(FAKE);

  // 5. Keyed hub-local Claude Code server imports into keystore without modifying ~/.claude.json.
  const claudeBefore = fs.readFileSync(path.join(world.home, ".claude.json"), "utf8");
  const claudeRow = outside.locator('[data-key="claude-code/claude-gh"]');
  await claudeRow.locator(":scope > summary").click();
  await expect(claudeRow).toContainText("Mixtape never edits ~/.claude.json");
  await claudeRow.getByRole("link", { name: "Import claude-gh with its key" }).click();
  await owner.waitForURL((u) => u.pathname === "/mcp/bring-in/key");
  await expect(owner.locator(".confirm")).toContainText("Mixtape never edits ~/.claude.json");
  await Promise.all([
    owner.waitForURL((u) => u.pathname === "/mcp" && u.hash === "#server-claude-gh"),
    owner.getByRole("button", { name: "Move the key" }).click(),
  ]);
  const toml5 = atHead(world, world.knowledge, "mcp.toml");
  expect(toml5).toContain("[servers.claude-gh]");
  expect(toml5).toContain('GITHUB_TOKEN = "{secret:claude-gh}"');
  expect(toml5).not.toContain(FAKE);
  expect(fs.readFileSync(path.join(world.home, ".claude.json"), "utf8")).toBe(claudeBefore);

  // 6. "Leave it outside" hides dismiss-srv and persists in placements.toml [keep].
  const dismissRow = outside.locator('[data-key="remote/workstation/claude-code/dismiss-srv"]');
  await dismissRow.locator(":scope > summary").click();
  await Promise.all([
    owner.waitForURL((u) => u.pathname === "/mcp" && u.searchParams.has("done")),
    dismissRow.getByRole("button", { name: "Leave it outside" }).click(),
  ]);
  await expect(outside.locator('[data-key="remote/workstation/claude-code/dismiss-srv"]')).toHaveCount(0);
  const placements = atHead(world, world.knowledge, "mixtape/placements.toml");
  expect(placements).toContain("mcp:workstation:claude-code:~/.claude.json#dismiss-srv");
});
