// Managing machines from a workstation: a CLI token made in Settings (or with
// `mixtape-hub token`), saved with `mixtaped login` (the token on stdin), then `mixtaped machines list/track/remove/add`
// and `mixtaped pair-code`. Revoking the token locks the CLI out.

import fs from "node:fs";
import path from "node:path";
import { test, expect, shot } from "../../lib/owner.mjs";
import { machine } from "../../lib/world.mjs";
import { mixtaped, hubCommand, pairMachine, publishBuild, writeFakeBin } from "../../lib/distribute.mjs";

test.use({ worldOptions: { tag: "cli" } });

test("a CLI token from Settings drives mixtaped machines and pair-code", async ({ owner, world }) => {
  const ws = machine(world, "workstation");
  await owner.goto("/settings#cli-tokens");
  const form = owner.locator("form[action='/settings/tokens']");
  await form.getByLabel("Name the CLI token").fill("workstation");
  await form.getByRole("button", { name: "Create token" }).click();
  await expect(owner.locator("#cli-tokens [role=status]")).toContainText("Token for workstation (shown once)");
  const command = (await owner.locator("#cli-tokens pre.ink-block").first().textContent()).trim();
  expect(command).toBe(`mxtp login ${world.url}`);
  const token = (await owner.locator("#cli-tokens pre[data-token]").textContent()).trim();
  await shot(owner, "cli token created");
  await owner.goto("/settings");
  await expect(owner.locator("#cli-tokens pre.ink-block"), "the token shows once").toHaveCount(0);
  await expect(owner.locator("#cli-tokens .rows")).toContainText("workstation");

  const auth = await mixtaped(ws, command.split(" ").slice(1), { input: `${token}\n` });
  expect(auth.code, auth.out).toBe(0);
  expect(auth.out).toContain(`Saved CLI token for ${world.url} (hub: verify-hub`);
  expect(fs.statSync(path.join(ws.home, ".config/mixtape/cli.toml")).mode & 0o777).toBe(0o600);

  // A paired machine shows in the list with its status.
  const laptop = machine(world, "laptop");
  await pairMachine(owner, world, laptop);
  let list = await mixtaped(ws, ["machines", "list"]);
  expect(list.code, list.out).toBe(0);
  expect(list.out).toContain("verify-hub  [hub]");
  expect(list.out).toMatch(/laptop {2}\(1 paired\)\n {2}unknown {2}id=\S+ {2}hasn't applied an update/);

  const track = await mixtaped(ws, ["machines", "track", "nas"]);
  expect(track.out).toContain("Added nas to the hub's machine list.");
  list = await mixtaped(ws, ["machines"]);
  expect(list.out).toContain("nas  (not paired yet)");
  await owner.goto("/machines");
  await expect(owner.getByRole("heading", { name: "nas", exact: true })).toBeVisible();
  await shot(owner, "nas tracked from the CLI");

  const removed = await mixtaped(ws, ["machines", "remove", "nas"]);
  expect(removed.out).toContain("Removed nas from the hub's machine list.");
  const id = list.out.match(/id=(\S+)/)[1];
  const unpaired = await mixtaped(ws, ["machines", "remove", id]);
  expect(unpaired.out).toContain(`Unpaired 1 client(s) matching ${id}.`);
  expect((await mixtaped(laptop, ["run"])).out).toContain("this login isn't paired with");
  const missing = await mixtaped(ws, ["machines", "remove", "nowhere"]);
  expect(missing.code).not.toBe(0);
  expect(missing.out).toContain('No machine or paired client named \\"nowhere\\"'.replaceAll("\\", ""));

  const code = await mixtaped(ws, ["pair-code"]);
  expect(code.code, code.out).toBe(0);
  const install = code.out.match(/curl -fsSL \S+\/install \| sh -s -- (\S+)/);
  expect(install, code.out).not.toBeNull();
  const fresh = machine(world, "from-cli");
  expect((await mixtaped(fresh, ["pair", world.url, install[1], "--machine", "from-cli"])).code).toBe(0);

  // Revoking the token in Settings locks the CLI out.
  await owner.goto("/settings#cli-tokens");
  await owner.locator("#cli-tokens summary", { hasText: "Revoke" }).click();
  await owner.getByRole("button", { name: "Confirm revoke workstation" }).click();
  await expect(owner.locator(".flash")).toHaveText("CLI token revoked.");
  await shot(owner, "cli token revoked");
  const locked = await mixtaped(ws, ["machines", "list"]);
  expect(locked.code).not.toBe(0);
  expect(locked.out).toContain("Invalid or missing CLI token");
});

test("mixtaped machines add installs over the workstation's own ssh", async ({ world, owner }) => {
  publishBuild(world);
  const fake = writeFakeBin(world.root);
  const ws = machine(world, "workstation2");
  const made = await hubCommand(world, "token", "workstation2");
  expect(made.code, made.out).toBe(0);
  const login = made.out.match(/mixtaped login \S+/)[0];
  const token = made.out.match(/Token:\s+(\S+)/)[1];
  expect(made.out).not.toMatch(/mixtaped (auth|login) \S+ \S+/);
  expect((await mixtaped(ws, login.split(" ").slice(1), { input: token })).code).toBe(0);

  const target = machine(world, "workbench");
  const add = await mixtaped(ws, ["machines", "add", "verify@workbench"], { path: fake.bin });
  test.info().attach("mixtaped machines add", { body: add.out });
  expect(add.code, add.out).toBe(0);
  expect(add.out).toContain("Installed and paired on verify@workbench.");
  // Never `curl | sh` on the far side: a failed download must fail the install.
  expect(fs.readFileSync(fake.log, "utf8")).toContain(
    `-o ConnectTimeout=10 -o StrictHostKeyChecking=accept-new -- verify@workbench sh -c 't=$(mktemp) || exit 1; curl -fsSL "$1/install" -o "$t" && sh "$t" "$2"; s=$?; rm -f "$t"; exit $s' sh '${world.url}' '`,
  );
  expect(target.read(".config/mixtape/client.toml")).toContain('machine = "workbench"');
  const list = await mixtaped(ws, ["machines", "list"]);
  expect(list.out).toContain("workbench  (1 paired)");

  const bad = await mixtaped(ws, ["machines", "add", "-oProxyCommand=x"], { path: fake.bin });
  expect(bad.code).not.toBe(0);
  expect(bad.out).toContain("isn't an SSH address");

  await owner.goto("/machines");
  await expect(owner.getByRole("heading", { name: "workbench", exact: true })).toBeVisible();
});

test("the admin API refuses calls without a CLI token", async ({ world }) => {
  const ws = machine(world, "stranger");
  fs.mkdirSync(path.join(ws.home, ".config/mixtape"), { recursive: true });
  fs.writeFileSync(path.join(ws.home, ".config/mixtape/cli.toml"), `hub = "${world.url}"\ntoken = "${"0".repeat(64)}"\n`);
  const r = await mixtaped(ws, ["machines", "list"]);
  expect(r.code).not.toBe(0);
  expect(r.out).toContain("Invalid or missing CLI token");
  const none = await mixtaped(machine(world, "nobody"), ["pair-code"]);
  expect(none.out).toContain("Create a CLI token in Settings → CLI tokens");
  for (const [method, p] of [["GET", "/api/admin/machines"], ["POST", "/api/admin/pair-code"], ["DELETE", "/api/admin/machines/laptop"]]) {
    const res = await fetch(`${world.url}${p}`, { method });
    expect(res.status, `${method} ${p}`).toBe(401);
  }
});
