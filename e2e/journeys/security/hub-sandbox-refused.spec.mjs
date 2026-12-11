// A hub that can't wall off its servers runs none (decision "Hub-run servers run walled
// off"). This hub finds no bubblewrap, so a hub server in a signed
// update is never started, and the MCP page marks it "Not started" (an agent's call gets
// the same words: crates/mixtape-gateway/tests/sandbox.rs). Also the MCP page's Outside
// Mixtape notes, in their short form.
// Screenshots at 1280 and 390 wide, light and dark.

import fs from "node:fs";
import path from "node:path";

import { test, expect } from "../../lib/owner.mjs";
import { REPO } from "../../lib/world.mjs";
import { commitFiles, sendWithReview } from "../../lib/distribute.mjs";
import { multiViewShots } from "../../lib/screens.mjs";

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

test("without bubblewrap a hub server is never started, and the MCP page says so", async ({ owner, world }) => {
  expect(fs.readFileSync(world.hubLog, "utf8")).toMatch(/hub-run MCP servers won't start: bubblewrap \(bwrap\) isn't installed where the hub looks/);
  const script = path.join(REPO, "e2e/lib/walled-server.mjs");
  commitFiles(
    world,
    world.knowledge,
    { "mcp.toml": `version = 1\n[servers.probe]\nkind = "hub"\ndescription = "A hub server"\ncommand = "node"\nargs = ["${script}", "${world.root}"]\n` },
    "A hub server",
  );
  await sendWithReview(owner);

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
  await expect(outside).toContainText("Mixtape never edits ~/.claude.json.");
  await expect(outside).toContainText("claude mcp remove github -s user");
  await outside.locator('[data-key="codex/docs"] > summary').click();
  await expect(outside).toContainText("Goes to every agent in your next signed update; this copy stays.");
  expect(await owner.content()).not.toContain(FAKE);
  await multiViewShots(owner, "mcp hub server not started");

  // Nothing of it ever started: not even its folder was made.
  expect(fs.existsSync(path.join(world.state, "mcp-servers/probe"))).toBe(false);
});
