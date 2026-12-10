// The System / Light / Dark switch, in the rail (and collapsible left drawer on phones,
// plus Settings on phones, documents/design.md): pressing one marks it
// pressed and sets data-theme on <html> (System removes it and follows the device), the
// choice survives a reload and other pages (localStorage mixtape.theme), and the page really
// changes colour: the ground is warm in light, near-black in dark.

import { test, expect, shot, openNav, closeNav } from "../../lib/owner.mjs";
import { settle, screensSeed } from "../../lib/screens.mjs";

test.use({ worldOptions: { purpose: "visual", seedWith: screensSeed } });

const STONE = "rgb(245, 242, 235)"; // --ground light, #F5F2EB
const GRAPHITE = "rgb(13, 12, 16)"; // --ground dark, #0D0C10

/** The switch's button inside the rail (visible directly on desktop, or in the open drawer on phones). */
const pick = (page, mode) => page.locator(`.rail [data-theme-pick="${mode.toLowerCase()}"]:visible`);
/** Opens the mobile drawer on phones so the rail's theme switch is interactive. */
const toSwitch = async (page) => {
  await openNav(page);
};
const ground = (page) => page.evaluate(() => getComputedStyle(document.body).backgroundColor);
const ink = (page) => page.evaluate(() => getComputedStyle(document.body).color);
// The owner's page is shared by every journey on this worker (the visual baselines among
// them): leave the device's own scheme in charge.
test.afterEach(async ({ owner }) => {
  await owner.evaluate(() => localStorage.removeItem("mixtape.theme"));
});

const pressed = async (page) => {
  const out = {};
  for (const mode of ["System", "Light", "Dark"])
    out[mode] = await page.locator(`.rail [data-theme-pick="${mode.toLowerCase()}"]`).getAttribute("aria-pressed");
  return out;
};

for (const device of ["light", "dark"]) {
  test(`System, Light and Dark each apply and are remembered (device in ${device})`, async ({ owner }) => {
    await owner.emulateMedia({ colorScheme: device });
    await owner.goto("/skills");
    await settle(owner);
    // A fresh browser follows the device.
    await expect(owner.locator("html")).not.toHaveAttribute("data-theme", /./);
    expect(await pressed(owner)).toEqual({ System: "true", Light: "false", Dark: "false" });
    expect(await ground(owner)).toBe(device === "dark" ? GRAPHITE : STONE);
    await shot(owner, `system on a ${device} device`);

    const other = device === "dark" ? "Light" : "Dark";
    await toSwitch(owner);
    const inkBefore = await ink(owner);
    await pick(owner, other).click();
    await expect(owner.locator("html")).toHaveAttribute("data-theme", other.toLowerCase());
    expect(await pressed(owner)).toEqual({ System: "false", Light: String(other === "Light"), Dark: String(other === "Dark") });
    expect(await ground(owner)).toBe(other === "Dark" ? GRAPHITE : STONE);
    expect(await ink(owner), "the text colour flips too").not.toBe(inkBefore);
    await shot(owner, `${other.toLowerCase()} picked on a ${device} device`);

    // Survives a reload and another page, before any click.
    await owner.reload();
    await expect(owner.locator("html")).toHaveAttribute("data-theme", other.toLowerCase());
    expect(await ground(owner)).toBe(other === "Dark" ? GRAPHITE : STONE);
    await owner.goto("/memory");
    await expect(owner.locator("html")).toHaveAttribute("data-theme", other.toLowerCase());
    expect(await pressed(owner)).toEqual({ System: "false", Light: String(other === "Light"), Dark: String(other === "Dark") });
    expect(await owner.evaluate(() => localStorage.getItem("mixtape.theme"))).toBe(other.toLowerCase());

    // Picking the device's own scheme explicitly sets it too.
    const same = device === "dark" ? "Dark" : "Light";
    await toSwitch(owner);
    await pick(owner, same).click();
    await expect(owner.locator("html")).toHaveAttribute("data-theme", same.toLowerCase());
    expect(await ground(owner)).toBe(device === "dark" ? GRAPHITE : STONE);

    // System hands it back to the device, also after a reload.
    await pick(owner, "System").click();
    await expect(owner.locator("html")).not.toHaveAttribute("data-theme", /./);
    expect(await pressed(owner)).toEqual({ System: "true", Light: "false", Dark: "false" });
    await owner.reload();
    await expect(owner.locator("html")).not.toHaveAttribute("data-theme", /./);
    expect(await ground(owner)).toBe(device === "dark" ? GRAPHITE : STONE);
    expect(await owner.evaluate(() => localStorage.getItem("mixtape.theme"))).toBe("system");
    await shot(owner, `back to system on a ${device} device`);
  });
}

test("the theme switch is reachable and named on every width", async ({ owner }, info) => {
  const widths = info.project.name === "phone" ? [390, 320] : [1280];
  const full = info.project.use.viewport;
  try {
    for (const width of widths) {
      await owner.setViewportSize({ width, height: 800 });
      await owner.goto("/");
      await toSwitch(owner);
      const group = owner.locator(".rail").getByRole("group", { name: "Appearance" });
      await expect(group).toBeVisible();
      for (const mode of ["System", "Light", "Dark"]) await expect(pick(owner, mode)).toBeVisible();
      await pick(owner, "Dark").click();
      expect(await ground(owner)).toBe(GRAPHITE);
      await shot(owner, `dark at ${width}px`);
      await pick(owner, "System").click();
      await closeNav(owner);
    }
  } finally {
    await owner.setViewportSize(full);
  }
});

// mixtape.css spells dark out twice: for a dark device (unless Light is picked) and for Dark
// picked. Both must give the same colours, or a page looks different by how dark was chosen.
test("Dark picked and a dark device give the same colours", async ({ owner }, info) => {
  test.skip(info.project.name === "phone", "the stylesheet is the same at every width");
  const tokens = (page) =>
    page.evaluate(() => {
      const css = getComputedStyle(document.documentElement);
      const out = {};
      for (const sheet of document.styleSheets)
        for (const rule of sheet.cssRules)
          if (rule.selectorText === ":root")
            for (const name of rule.style) if (name.startsWith("--")) out[name] = css.getPropertyValue(name).trim();
      return out;
    });
  await owner.emulateMedia({ colorScheme: "dark" });
  await owner.goto("/skills");
  const device = await tokens(owner);
  await owner.emulateMedia({ colorScheme: "light" });
  await pick(owner, "Dark").click();
  await expect(owner.locator("html")).toHaveAttribute("data-theme", "dark");
  const picked = await tokens(owner);
  expect(Object.keys(device).length).toBeGreaterThan(20);
  expect(picked).toEqual(device);
  expect(device["--ground"]).toBe("#0D0C10");
  // And Light picked on a dark device is the light theme.
  await owner.emulateMedia({ colorScheme: "light" });
  await pick(owner, "System").click();
  const light = await tokens(owner);
  await owner.emulateMedia({ colorScheme: "dark" });
  await pick(owner, "Light").click();
  expect(await tokens(owner)).toEqual(light);
  expect(light["--ground"]).toBe("#F5F2EB");
  await pick(owner, "System").click();
});
