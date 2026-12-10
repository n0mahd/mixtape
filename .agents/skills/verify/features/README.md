# Mixtape verification map

This directory is the maintained source for verifying every user-facing behavior of Mixtape. Read this index before driving the app, then open the matching feature file for the routes, user entry points, driving recipes, automated journeys, and gotchas.

`crates/mixtape-web/tests/feature_map.rs` fails whenever the hub serves a route that no file here lists (as `` `METHOD /path` ``) or whenever a file lists a route the hub no longer serves.

## Baseline preconditions

- Launch an isolated Mixtape world with `.agents/skills/verify/bin/control-mixtape launch --run-id <id>` (builds `target/debug/mxtp`, seeds disposable `Knowledge`, `Skills`, and `Projects/shop` repos with bare remotes, starts `mxtp hub` + Tailscale-identity proxy + Chromium with a CDP virtual WebAuthn passkey, and completes first-run passkey enrolment).
- Run `.agents/skills/verify/bin/control-mixtape doctor --run-id <id>` and require `ok: true` (exact `HEAD` build revision, live hub and daemon PIDs, 403 without Tailscale identity, 200 on core screens, isolated repos, 0 console/CSP errors).
- Each run lives under `target/verify/<id>/` with its own Unix socket and free port, so concurrent runs never share state or touch the owner's real home or live hub.
- Never drive a hub instance that was not started by this verification run (except the strictly read-only `journeys/live` check when `MIXTAPE_VERIFY_LIVE` is explicitly provided).

## Driving conventions

- Start interactive checks from the baseline state via `control-mixtape` (`browser`, `hub-cli`, `pair`, `mxtp`, `git`) or run the full automated Playwright journeys from `e2e/` (`npx playwright test journeys/<area>`).
- Prefer ARIA roles, accessible names, labels, and `data-*` attributes over CSS selectors or DOM coordinates.
- Treat every command in a feature recipe as literal; keep quoted names and flags unchanged.
- Verify side effects (git commits, bare remote pushes, `mxtp` files under `world/machines/<name>/`, HTTP status codes) — never trust a green toast or UI status alone.
- Run `control-mixtape cleanup --run-id <id>` after every run (including failed runs); cleanup stops only this run's PIDs and removes `world/`, preserving `target/verify/<id>/evidence/` and `hub.log`.

## Proof and skip reporting

- **Hard visual proof gate:** Unit tests and static code review **never** satisfy `$verify` for any user-visible surface. Any PR touching Hub UI, layout, CSS, Mixtape Desktop (`desktop/`), T3 Code Overlay (`t3_overlay/`), Public Site (`site/`), or Public Docs (`docs/`) MUST NOT be marked Ready, merged, or declared fixed until real-target PNG screenshots are captured and visually opened/inspected via `read_file` (see the Mandatory Surface Proof Matrix in `../SKILL.md`).
- Capture both the user action and the resulting state, not only the final screen.
- Hub UI proof includes an ARIA snapshot (`control-mixtape browser snapshot --aria --path ...`) and full-page PNG screenshots at desktop (`1366×900`) and phone (`390×844`) widths in **Light & Dark** with zero horizontal overflow (`horizontalOverflow: false`) and zero console/CSP errors, visually inspected via `read_file`.
- Desktop & T3 Overlay proof requires real-display window PNGs (`grim -g` on Hyprland/Wayland or `screencapture -l` on macOS) — plus zoomed seam crops for Desktop layout changes and `document.fonts.check` / zero-CORS-CSP-error checks inside `t3code://app` for Overlay — all visually inspected via `read_file`.
- Site & Docs proof requires Playwright screenshots (`1440×900` + `390×844` in Dark & Light for `site/`; `node docs/build.mjs --check` + `node docs/verify.mjs` for `docs/`) visually inspected via `read_file`.
- CLI proof (`control-mixtape mxtp ...` / `hub-cli ...`) includes the literal command, stdout, stderr, and exit code, plus real files/symlinks/permissions verified on disk.
- Mutation proof includes a read-only second view (reopening the item or reloading the list) plus the underlying git commit or machine file side effect.
- **Headless / no-display honesty:** If running on a headless machine with no active display and no reachable linked desktop host, report **`UNVERIFIED (no display)`** and leave the PR in **draft** — never claim visually verified. Never report a skipped or unreachable entry point as verified through another path; record the attempted command and unmet precondition in that feature's `Gotchas` or `Gaps`.

## Feature entry contract

Each feature file starts with an H1 title and a short user-facing summary, keeps `## Routes` for `feature_map.rs` parity (every hub route as `` `METHOD /path` `` matching `crates/mixtape-web/src/lib.rs`, `admin_api.rs`, `artifacts/pages.rs`, and `artifacts_api.rs`), and uses these core sections:

1. `Sub-features` — user-visible behaviors, including error and edge states.
2. `How to get to it (user POV)` — every user entry point (UI navigation, CLI, MCP).
3. `Driving it with control-mixtape` / `Journeys` — preconditions, literal `control-mixtape` recipes and Playwright spec references (`e2e/journeys/...`), and observable proof.
4. `Gotchas` — traps, timing/cache rules, and failure modes that can waste or invalidate a run (plus `Gaps` for anything not yet covered by automated journeys).

## Features

### Hub web UI & library
- [Home](./home.md) — Get started onboarding, five-stripe count tiles, To review, and navigation rail.
- [Skills](./skills.md) — Global/project skills list, filter, `requires`, editor, extra files, create/delete/bulk actions.
- [Placements](./placements.md) — Per-agent skill switches, group switches, `Use in…` project scoping, optimistic saves.
- [Skill updates & Add from GitHub](./updates.md) — GitHub update checks, Update all, Auto-update, and Add from GitHub (subfolder/`SKILL.md` URLs, Select all/none).
- [Instructions](./instructions.md) — Global and project `AGENTS.md` / `CLAUDE.md` reading, editing, and Claude alongside mode.
- [Memory](./memory.md) — Knowledge memory notes, host/kind filters, editing, bulk delete, and machine proposals.
- [Hooks](./hooks.md) — Global and project hooks, carried scripts, hook repairs, and check-before-sending gates.
- [Subagents](./subagents.md) — Cross-agent subagent definitions and slash commands.
- [Import & Tidy up](./import.md) — Importing outside skills/hooks/notes/MCP servers and resolving duplicates.
- [MCP servers](./mcp.md) — Local, remote, and hub-run MCP server management and secrets.
- [MCP gateway & keystore](./gateway.md) — `/gateway/{server}`, `/gateway/mixtape`, `/gateway/all`, `mxtp mcp-proxy`, OAuth2, approvals, Tools Explorer, response masking, and activity log.
- [Cookie sync](./cookies.md) — Vault-encrypted cross-machine browser cookie capture, policy, and injection.
- [Artifacts](./artifacts.md) — Sandboxed HTML/Markdown publishing, versions, comments, sharing, custom domains, and machine mirrors.
- [Access, passkeys & Settings](./access.md) — WebAuthn enrolment, sign-in, confirm taps, desktop hand-off, CLI tokens, and read-only mode.

### Sync, machines & harnesses
- [Sending updates & background sync](./send.md) — Delegated background sync, pause/resume, passkey-signed Send, check before sending, and SSE wake.
- [Machines](./machines.md) — Pairing, `mxtp machines add`, tracked machines, reports, faults vs notices, and unpairing.
- [Client (`mxtp`)](./mxtp.md) — Fetch, signature/tree verification, pure plan, atomic apply, daemon, wake, self-update, and CLI parity.
- [Local Mixtape (`mxtp ui`)](./local.md) — Machine-local localhost UI for dry-run, status, and local troubleshooting.
- [Real harnesses](./harnesses.md) — Offline verification against real installed agent binaries (Claude Code, Codex, OpenCode, Pi, Antigravity, etc.).

### Desktop, Overlay, Site & Docs
- [Mixtape Desktop (`desktop/`)](./desktop.md) — Tauri v2 single-window shell, docked `"This machine"`, system tray, `control.sock`, close-to-tray reopen, and real-display PNG + seam-crop proof.
- [T3 Code Overlay (`t3_overlay/`)](./t3-overlay.md) — Real T3 Code desktop app (`t3code://app`), console/CORS/CSP cleanliness, real webfont loading, and docked pill + open drawer Light & Dark PNG proof.
- [Public site (`site/` — `mxtp.dev`)](./site.md) — Playwright desktop (`1440×900`) and phone (`390×844`) Light & Dark visual proof, `/download/`, `/install.sh`, and post-deploy HTTP verification.
- [Public docs (`docs/` — `docs.mxtp.dev`)](./docs.md) — `node docs/build.mjs --check`, `node docs/verify.mjs`, and `target/docs-verify/` visual PNG review.

### Cross-cutting quality & security
- [Security](./security.md) — Auth boundaries, CSRF, CSP, BREACH walls, sandbox walls, tree/symlink safety, and passkey trust invariants.
- [Visual](./visual.md) — Tactile Studio design tokens, left side banner, five-stripe palette, dark mode, phone layout, and baselines.
- [Accessibility](./accessibility.md) — Axe scans, keyboard navigation, ARIA roles, focus management, and reduced motion.
- [Performance](./performance.md) — Page latency, snapshot/tree pack caching, and live hub RSS checks.
