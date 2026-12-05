// A hub that can't wall off its servers runs none (decision "Hub-run servers run walled
// off"). This hub finds no bubblewrap, so a hub server in a signed
// update is never started, and the MCP page marks it "Not started" (an agent's call gets
// the same words: crates/mixtape-gateway/tests/sandbox.rs). Also the MCP page's Outside
// Mixtape notes, in their short form.
// Screenshots at 1280 and 390 wide, light and dark.

import fs from "node:fs";
import path from "node:path";

import { test, expect, shot, manualReview } from "../../lib/owner.mjs";
import { REPO } from "../../lib/world.mjs";
import { commitFiles } from "../../lib/distribute.mjs";

// The hub looks for bubblewrap only where root alone can change it; pointed at a place with
// none, it finds none, as on a hub without the package.
test.use({ worldOptions: { label: "hub-sandbox-refused", env: (w) => ({ MIXTAPE_HUB_BWRAP: path.join(w.root, "no-bubblewrap/bwrap") }) } });
// Check before sending is the owner-signed Send's page: start with sync paused (decision 0108).
test.use({ sync: false });
test.describe.configure({ mode: "serial" });
test.beforeEach(({}, info) => test.skip(info.project.name !== "desktop", "one run covers every width"));

const REFUSAL = "Not started: this hub can't isolate servers (install bubblewrap)";
/** Made up, shaped like a GitHub token; not a real credential. */
const FAKE = "ghp_000000000000000000000000000000000000";
const VIEWS = [
  [1280, "light"],
  [1280, "dark"],
  [390, "light"],
  [390, "dark"],
];

/** One screenshot per width and scheme, then back to the project's own size and light. */
async function shots(page, label) {
  const before = page.viewportSize();
  for (const [width, scheme] of VIEWS) {
    await page.setViewportSize({ width, height: 900 });
    await page.emulateMedia({ colorScheme: scheme });
    await page.mouse.move(0, 0);
    await page.waitForTimeout(300);
    await page.evaluate(() => document.fonts.ready);
    const scroll = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    expect(scroll, `${label} at ${width}px scrolls sideways`).toBeLessThanOrEqual(0);
    await shot(page, `${label} ${width} ${scheme}`);
  }
  await page.emulateMedia({ colorScheme: "light" });
  await page.setViewportSize(before);
}

test("without bubblewrap a hub server is never started, and the MCP page says so", async ({ owner, world }) => {
  expect(fs.readFileSync(world.hubLog, "utf8")).toMatch(/hub-run MCP servers won't start: bubblewrap \(bwrap\) isn't installed where the hub looks/);
  const script = path.join(REPO, "e2e/lib/walled-server.mjs");
  commitFiles(
    world,
    world.knowledge,
    { "mcp.toml": `version = 1\n[servers.probe]\nkind = "hub"\ndescription = "A hub server"\ncommand = "node"\nargs = ["${script}", "${world.root}"]\n` },
    "A hub server",
  );
  manualReview(owner);
  await owner.goto("/settings");
  await owner.locator("#updates").getByRole("button", { name: "Send update" }).click();
  await owner.waitForURL(/\/send\/review\//);
  await owner.locator("section[data-pending] [data-action='send']").click();
  await owner.waitForURL((u) => u.searchParams.has("flash") || u.searchParams.has("sent"));
  manualReview(owner, false);

  // The hub's own agents have servers of their own, for the Outside Mixtape notes.
  fs.writeFileSync(
    path.join(world.home, ".claude.json"),
    JSON.stringify({ mcpServers: { github: { command: "gh-mcp", env: { GITHUB_TOKEN: FAKE } } } }),
  );
  fs.mkdirSync(path.join(world.home, ".codex"), { recursive: true });
  fs.writeFileSync(path.join(world.home, ".codex/config.toml"), `[mcp_servers.docs]\ncommand = "docs-mcp"\nargs = ["--stdio"]\n`);

  await owner.goto("/mcp");
  const flag = owner.locator("#server-probe .row-flag-icon");
  await expect(flag).toHaveAttribute("title", REFUSAL);
  await expect(flag).toHaveAttribute("aria-label", REFUSAL);
  const outside = owner.locator("#outside-mixtape");
  await outside.locator('[data-key="claude-code/github"] > summary').click();
  await expect(outside).toContainText("Mixtape never edits ~/.claude.json. Run `claude mcp remove`, then add it here with its key.");
  await outside.locator('[data-key="codex/docs"] > summary').click();
  await expect(outside).toContainText("Goes to every agent in your next signed update; this copy stays.");
  expect(await owner.content()).not.toContain(FAKE);
  await shots(owner, "mcp hub server not started");

  // Nothing of it ever started: not even its folder was made.
  expect(fs.existsSync(path.join(world.state, "mcp-servers/probe"))).toBe(false);
});
