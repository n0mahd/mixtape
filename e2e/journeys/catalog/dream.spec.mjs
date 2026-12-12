// Dreaming: Settings → Dreaming 3-way scopes (Off / Suggest / On), /memory summary link bar,
// progressive-enhancement autosave, persistence across reload, and Knowledge git commit.

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";

test.describe.configure({ mode: "serial" });

test("Settings -> Dreaming 3-way scopes persist across reload and reflect on /memory", async ({ owner, world }) => {
  // 1. /memory renders a crisp summary bar linking straight to /settings#dreaming.
  await owner.goto("/memory");
  const memBar = owner.locator("#dreaming");
  await expect(memBar).toBeVisible();
  await expect(memBar).toContainText("Dreaming");
  await expect(memBar).toContainText("Off");
  const settingsLink = memBar.getByRole("link", { name: /Configure in Settings/ });
  await expect(settingsLink).toHaveAttribute("href", "/settings#dreaming");
  await shot(owner, "memory dreaming summary off");

  // 2. Following the link lands on Settings -> Dreaming.
  await settingsLink.click();
  await expect(owner).toHaveURL(/\/settings#dreaming$/);
  const dreaming = owner.locator("#dreaming");
  await expect(dreaming).toBeVisible();
  const toggle = dreaming.getByRole("switch", { name: /Dreaming/ });
  await expect(toggle).toHaveAttribute("aria-checked", "false");

  // 3. Turning Dreaming On reveals the three 3-way segmented controls with defaults.
  await Promise.all([
    owner.waitForNavigation({ waitUntil: "load" }),
    toggle.click(),
  ]);
  await expect(owner.locator("#dreaming").getByRole("switch", { name: /Dreaming/ })).toHaveAttribute(
    "aria-checked",
    "true",
  );
  await expect(owner.locator('input[name="scope_memory"][value="on"]')).toBeChecked();
  await expect(owner.locator('input[name="scope_instructions"][value="suggest"]')).toBeChecked();
  await expect(owner.locator('input[name="scope_skills"][value="suggest"]')).toBeChecked();
  await expect(owner.locator("#dreaming")).toContainText("Skills with scripts always go to Proposals.");
  await shot(owner, "settings dreaming defaults");

  // 4. Changing scopes via the 3-way segmented controls autosaves and persists across reload.
  const status = owner.locator("#dreaming [data-dream-status]");
  await owner.locator('label.dream-seg-opt:has(input[name="scope_memory"][value="suggest"])').click();
  await expect(status).toHaveText(/Saved|Synced/);
  await owner.locator('label.dream-seg-opt:has(input[name="scope_instructions"][value="on"])').click();
  await expect(status).toHaveText(/Saved|Synced/);
  await owner.locator('label.dream-seg-opt:has(input[name="scope_skills"][value="off"])').click();
  await expect(status).toHaveText(/Saved|Synced/);

  // Explicit Save also succeeds cleanly and reloads /settings#dreaming.
  await Promise.all([
    owner.waitForNavigation({ waitUntil: "load" }),
    owner.locator("#dreaming form.dream-form").getByRole("button", { name: "Save", exact: true }).click(),
  ]);
  await owner.reload({ waitUntil: "load" });
  await expect(owner.locator('input[name="scope_memory"][value="suggest"]')).toBeChecked();
  await expect(owner.locator('input[name="scope_instructions"][value="on"]')).toBeChecked();
  await expect(owner.locator('input[name="scope_skills"][value="off"]')).toBeChecked();
  await shot(owner, "settings dreaming custom scopes");

  // Underlying mixtape/dream.toml in Knowledge holds the saved scopes.
  const tomlText = fs.readFileSync(path.join(world.knowledge, "mixtape/dream.toml"), "utf8");
  expect(tomlText).toContain('memory = "suggest"');
  expect(tomlText).toContain('instructions = "on"');
  expect(tomlText).toContain('skills = "off"');

  // 5. /memory summary bar reflects the active scopes and links back to Settings.
  await owner.goto("/memory");
  await expect(owner.locator("#dreaming")).toContainText("Memory: Suggest · Instructions: On · Skills: Off");
  await expect(owner.locator("#dreaming").getByRole("link", { name: /Manage in Settings/ })).toHaveAttribute(
    "href",
    "/settings#dreaming",
  );
  await shot(owner, "memory dreaming summary on");

  // 6. Setting all 3 scopes to Off surfaces the paused notice; turning Dreaming Off is 1-click.
  await owner.goto("/settings");
  await owner.locator('label.dream-seg-opt:has(input[name="scope_memory"][value="off"])').click();
  await owner.locator('label.dream-seg-opt:has(input[name="scope_instructions"][value="off"])').click();
  await expect(owner.locator("#dreaming [data-dream-all-off]")).toBeVisible();
  await expect(owner.locator("#dreaming [data-dream-status]")).toHaveText(/Saved|Synced/);

  await Promise.all([
    owner.waitForNavigation({ waitUntil: "load" }),
    owner.locator("#dreaming").getByRole("switch", { name: /Dreaming/ }).click(),
  ]);
  await expect(owner.locator("#dreaming").getByRole("switch", { name: /Dreaming/ })).toHaveAttribute(
    "aria-checked",
    "false",
  );
});
