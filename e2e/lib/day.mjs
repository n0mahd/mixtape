// Helpers for the day-in-the-life journeys (journeys/day-in-the-life): counting passkey
// taps, reading what the hub served a machine, the Machines page's rows for one machine,
// and the checks every screen in those journeys gets.

import fs from "node:fs";
import path from "node:path";
import { expect } from "@playwright/test";
import { decodeRelease, servedRelease } from "./security.mjs";

/** How many times the owner's passkey has signed anything (the authenticator's counter). */
export const taps = async (auth) => (await auth.credentials())[0].signCount;

/** The page never scrolls sideways (phone width included). */
export async function noSideScroll(page) {
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth),
    "no horizontal scroll",
  ).toBeLessThanOrEqual(0);
}

/** One machine's ledger on the Machines page. */
export const ledgerOf = (page, name) =>
  page.locator("section.ledger", { has: page.getByRole("heading", { name, exact: true }) });

/** The paired client's row in a machine's ledger (one OS account per machine here). */
export const clientRow = (page, name) => ledgerOf(page, name).locator(".client-row");

/**
 * The update the hub serves machine `m` right now, decoded: its number, whether the
 * owner's passkey or the hub's 24-hour delegation signed it, and its manifest.
 */
export async function served(world, m) {
  const real = await servedRelease(world, m);
  if (!real) return null;
  return {
    number: real.number,
    by: real.signature ? "passkey" : real.delegated ? "delegation" : "nobody",
    manifest: decodeRelease(real).manifest,
  };
}

/** Every file under `dir` (relative paths), following no links. */
export function filesUnder(dir) {
  const out = [];
  const walk = (d) => {
    for (const e of fs.readdirSync(d, { withFileTypes: true })) {
      const p = path.join(d, e.name);
      if (e.isDirectory()) walk(p);
      else if (e.isFile()) out.push(path.relative(dir, p));
    }
  };
  if (fs.existsSync(dir)) walk(dir);
  return out.sort();
}

/** Makes a read-only file in one of mxtp's copies writable, as an owner would to edit it. */
export function makeWritable(file) {
  fs.chmodSync(path.dirname(file), 0o755);
  fs.chmodSync(file, 0o644);
}
