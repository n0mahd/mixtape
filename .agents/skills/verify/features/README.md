# Mixtape verification map

This directory is the maintained source for verifying every user-facing behavior of Mixtape. Read this index before driving the app, then open the matching feature file for the routes, user entry points, driving recipes, automated journeys, and gotchas.

Route parity between `## Routes` entries (`` `METHOD /path` ``) in this directory and the handlers registered in `internal/web/server.go` and `internal/hubapi/router.go` is audited during `/maintain-verification-skill` runs (there is no Go `feature_map` test enforcing it automatically yet).

## Baseline preconditions

- Launch an isolated Mixtape world with `.agents/skills/verify/bin/control-mixtape launch --run-id <id>` (builds `target/debug/mxtp`, seeds disposable `Knowledge`, `Skills`, and `Projects/shop` repos with bare remotes, starts `mxtp hub` + Tailscale-identity proxy + Chromium with a CDP virtual WebAuthn passkey, and completes first-run passkey enrolment).
- Run `.agents/skills/verify/bin/control-mixtape doctor --run-id <id>` and require `ok: true` (exact `HEAD` build revision, live hub and daemon PIDs, 403 without Tailscale identity, 200 on core screens, isolated repos, 0 console/CSP errors).
- Each run lives under `target/verify/<id>/` with its own Unix socket and free port, so concurrent runs never share state or touch the owner's real home or live hub.
- Never drive a hub instance that was not started by this verification run (except the strictly read-only `journeys/live` check when `MIXTAPE_LIVE_URL` or `MIXTAPE_VERIFY_LIVE` is explicitly provided).

## Driving conventions

- Start interactive checks from the baseline state via `control-mixtape` (`browser`, `hub-cli`, `pair`, `mxtp`, `git`) or run the full automated Playwright journeys from `e2e/` (`npx playwright test journeys/<area>`).
- Prefer ARIA roles, accessible names, labels, and `data-*` attributes over CSS selectors or DOM coordinates.
- Treat every command in a feature recipe as literal; keep quoted names and flags unchanged.
- Verify side effects (git commits, bare remote pushes, `mxtp` files under `world/machines/<name>/`, HTTP status codes) — never trust a green toast or UI status alone.
- Run `control-mixtape cleanup --run-id <id>` after every run (including failed runs); cleanup stops only this run's PIDs and removes `world/`, preserving `target/verify/<id>/evidence/` and `hub.log`.

## Proof and skip reporting

- **Hard visual proof gate:** Unit tests and static code review **never** satisfy `$verify` for any user-visible surface. Any PR touching Hub UI, layout, CSS, Mixtape Desktop (`desktop/`), T3 Code Overlay (`internal/overlay/`), Herdr Desktop Overlay (`internal/overlay/herdr.go`), iOS (`ios/`), Public Site (`site/`), or Public Docs (`docs/`) MUST NOT be marked Ready, merged, or declared fixed until real-target PNG screenshots are captured and visually opened/inspected via `read_file` (see the Mandatory Surface Proof Matrix in `../SKILL.md`).
- Capture both the user action and the resulting state, not only the final screen.
- Hub UI proof includes an ARIA snapshot (`control-mixtape browser snapshot --aria --path ...`) and full-page PNG screenshots at desktop (`1366×900`) and phone (`390×844`) widths in **Light & Dark** with zero horizontal overflow (`horizontalOverflow: false`) and zero console/CSP errors, visually inspected via `read_file`.
- Desktop, T3 Overlay, Herdr Overlay & iOS proof requires real-target window/simulator PNGs (`grim -g` on Hyprland/Wayland, `screencapture` on macOS, `herdr-app shot` for Herdr, iOS Simulator/device screenshots for iOS) — plus `document.fonts.check('16px "Alfa Slab One"')` and zero-CORS/CSP-error checks inside `t3code://app` for T3 Overlay — all visually inspected via `read_file`.
- Site & Docs proof requires Playwright screenshots (`1440×900` + `390×844` in Dark & Light for `site/`; `node docs/build.mjs --check` + `node docs/verify.mjs` for `docs/`) visually inspected via `read_file`.
- CLI proof (`control-mixtape mxtp ...` / `hub-cli ...`) includes the literal command, stdout, stderr, and exit code, plus real files/symlinks/permissions verified on disk.
- Mutation proof includes a read-only second view (reopening the item or reloading the list) plus the underlying git commit or machine file side effect.
- **Headless / no-display honesty:** If running on a headless machine with no active display and no reachable linked desktop host, report **`UNVERIFIED (no display)`** and leave the PR in **draft** — never claim visually verified. Never report a skipped or unreachable entry point as verified through another path; record the attempted command and unmet precondition in that feature's `Gotchas` or `Gaps`.

## Feature entry contract

Each feature file starts with an H1 title and a short user-facing summary, keeps `## Routes` for route-map parity (every hub route as `` `METHOD /path` `` matching `internal/web/server.go`, `internal/hubapi/admin_api.go`, `internal/web/artifacts_handlers.go`, and `internal/hubapi/artifacts_api.go`), and uses these core sections:

1. `Sub-features` — user-visible behaviors, including error and edge states.
2. `How to get to it (user POV)` — every user entry point (UI navigation, CLI, MCP).
3. `Driving it with control-mixtape` / `Journeys` — preconditions, literal `control-mixtape` recipes and Playwright spec references (`e2e/journeys/...`), and observable proof.
4. `Gotchas` — traps, timing/cache rules, and failure modes that can waste or invalidate a run (plus `Gaps` for anything not yet covered by automated journeys).

## Features

### Hub web UI & library
- [Live Work Board](./board.md) — Multi-machine `/board` control plane, lazy-hydrated Needs you deck & reader sheets, Quote & Cite (`t3-citation://v1/...`), project/machine filters, sandboxed `html_render` previews & Lightbox, `Shipped & live` / `Your recent replies` Done tabs, `/` Needs-you banner, `?embed=1` T3 Overlay Home Work Board, iOS default Board tab, opt-in remote replies with 9-tier native-first T3 CLI discovery, and `mxtp board` CLI.
- [Home](./home.md) — Masthead-free overview (`ui.ProjectHome`), Work Board Needs-you banner, 3-step Get started checklist, 5 core tiles (`Skills`, `Instructions`, `Memory`, `Hooks`, `MCP`) plus conditional `Agents`/`Cookies`/`Artifacts`, prioritized To review (`Sync`, `Flags & problems`, `Incoming & updates`), dismissible agent prompt tip, and styled Tactile Studio 404.
- [Skills](./skills.md) — `Your skills` (`#global`) vs `Imported from GitHub` (`#github`) provenance packs with quiet pack cues, auto-collapse (`>=6` clean packs), pack `More` menu & `Remove group…` / `Remove selected` bulk remove, compact clickable agent logo chips, per-machine controls (`#machines`), remote outside skills/proposals, `#built-in`, Move to Global, SHA-256-pinned flag Dismiss/Restore, filter, editor, extra files, and duplicate/copy.
- [Placements](./placements.md) — Compact clickable agent logo chips (`ul.toggles.agent-chips`, `All Agents` + harnesses), 5 native switch-off harnesses, per-machine controls (`machines-off`/`machines-on`, `#machines` disclosure), flat-section `All on`/`All off` & pack `More` menu toggles, `Use in…` project scoping, Move to Global, and optimistic saves.
- [Skill updates & Add from GitHub](./updates.md) — GitHub update checks, Update all with opt-in conflict overwrite, inline Auto-update switches, held review items, Hub self-updater (`/updates/*` & `#rail-update`), and Add from GitHub (subfolder/`SKILL.md` URLs, Select all/none).
- [Instructions](./instructions.md) — Global, project, and read-only `agent:<slug>` instruction views, reading/editing, per-agent switches, remote outside discovery & atomic `Import all`, flag Dismiss/Restore, and Claude alongside mode.
- [Memory](./memory.md) — Knowledge memory notes & read-only `agent:<slug>` scope, host/kind filters, Memory Dreaming (primary controls in Settings → `#dreaming`, compact summary bar on `/memory#dreaming`, `mxtp dream`), stray & remote outside import, auto-superseded same-machine proposals, flag Dismiss/Restore, editing, duplicate/copy, and bulk delete.
- [Hooks](./hooks.md) — Global and project Standard & Custom (code) hooks, carried scripts, neutral clean catalog rows (no summary explainer/dots), remote direct import (`POST /import/remote-hook`), top-of-drawer proposal actions & Myers context diff with payload caps, hook repairs, and flag Dismiss/Restore.
- [Agent Workspaces](./agents.md) — External agent workspace backups (`<knowledge>/workspaces/<slug>/`) across OpenBot, GrokBot, Muse, and OpenAI Dot (`backup_agent_workspace` MCP), live `display_name` sync, opt-in two-way sync (`mode = "two-way"` + `allow_push = true`), `POST /api/agents/sync`, `/api/admin/agents*` + `mxtp agents` CLI parity, and Core MCP tools.
- [Routines & Scheduled Tasks](./routines.md) — Global & agent routine backups (`<knowledge>/routines/<slug>/` + `workspaces/<agent>/routines/*.md`), opt-in Hub toggle (`/settings#t3-routines`, `mixtape/routines.toml`), WAL-gated T3 Code `statev2.sqlite` collector, backup-only `POST /api/routines/sync`, `/api/admin/routines*` + `mxtp routines` CLI parity, and read-only Core MCP tools (`list_routines`, `read_routine`).
- [Import & Tidy up](./import.md) — Universal import parity across skills, hooks, memory/stray notes, instructions, MCP, cookies discovery, and artifacts, plus `Leave it outside` (`[keep]`) and Tidy up duplicates.
- [MCP servers](./mcp.md) — Local, remote, and hub-run MCP server management, OAuth/Bearer auth, machine scoping, approvals, remote/keyed outside import, live filter, Shared hub endpoint, and Secrets.
- [MCP gateway & keystore](./gateway.md) — `/gateway/{server}`, `/gateway/mixtape` (43 Core MCP tools: 26 read-only, 17 write), `/gateway/all`, `/mcp` Remote MCP OAuth 2.1 + PKCE, `mxtp mcp-stdio`/`mcp-proxy`, approvals (`resume`), Tools Explorer, response masking, and activity log.
- [Cookie sync](./cookies.md) — Vault-encrypted cross-machine browser cookie capture, shared Web/Desktop `ProjectCookies` projection & inline Allow/Block website bar, allowlist/blocklist policy, zero-decryption browser discovery (`mxtp cookies discover` & `#signin-discovered`), `mxtp cookies browser-mcp`, passkey confirmation gates, and sink injection.
- [Artifacts](./artifacts.md) — Sandboxed HTML/Markdown publishing, guided upload UI & detail-page Upload new version, versions, comments, sharing, custom domains, `mxtp artifacts import`, and machine mirrors.
- [Access, passkeys & Settings](./access.md) — WebAuthn enrolment, sign-in, shared verification window & `Lock now`, printable one-time passkey recovery codes (`/auth/recovery*`), live runtime outbound tunnel / Remote access (`/settings/tunnel*`), Settings Dreaming controls & Features popover, Desktop/iOS native passkeys, standalone `PasskeyOnly`, `/api/ui/*`, Connected apps, CLI tokens, and read-only mode.

### Sync, machines & harnesses
- [Sending updates & background sync](./send.md) — Delegated background sync, pause/resume, passkey-signed Send (`sign_count` hardening), `/api/ui/send/review/{id}` & native Desktop Send Update review modal (`Sign & Send`), check before sending, and SSE wake.
- [Machines](./machines.md) — Pairing, `mxtp machines add`, tracked machines, reports, faults vs notices, and unpairing.
- [Client (`mxtp`)](./mxtp.md) — Fetch, signature/tree verification, embedded Ed25519 `PROTOCOL.sshsig` v1 public-release verification, `only-projects` managed symlinks, Linux `.desktop` dedup, pure plan, atomic apply, daemon, wake, self-update, and CLI parity.
- [Local Mixtape (`mxtp ui`)](./local.md) — Machine-local localhost UI for dry-run, status, and local troubleshooting.
- [Real harnesses](./harnesses.md) — Offline verification against real installed agent binaries (11 agent harnesses + 3 hosts, 39 golden fixtures).

### Desktop, Overlay, Site & Docs
- [Mixtape Desktop (`desktop/`)](./desktop.md) — Two-process Pure-Go Gio native desktop app (`mixtape-desktop` resident daemon + disposable `mixtape-desktop-ui` Gio child; zero WebKit/GTK3/`WKWebView`), 13 rail routes + `/routines`, native in-app passkey client & 1-click enrol, native Send Update review modal (`Sign & Send`), `ScrollList` Wayland HiDPI scroll, filter auto-expand, inline Cookies bar, `/_desktop/this-machine`, 3-mode Hub Setup Wizard, `control.sock`, and `verify-desktop` side-by-side real-binary PNG proof.
- [T3 Code Overlay (`internal/overlay/`)](./t3-overlay.md) — Real T3 Code desktop app (`t3code://app`), 3 closed Shadow-DOM roots (top-left tape-only `16×16` cassette Home icon, shared `/__mixtape__/board?embed=1` iframe proxying live Hub `/board?embed=1` via `/__mixtape__/hub-board/*` with local fallback, remote Hub links & `mixtape-board:insets`, collision-free responsive pill `full`/`compact`/`micro` + 6-tab drawer), console/CORS/CSP cleanliness, `Alfa Slab One` webfont check, shared `overlay-core.js`/`overlay-session.json`, and Light & Dark PNG proof.
- [Herdr Desktop Overlay (`internal/overlay/herdr.go`)](./herdr-overlay.md) — Standalone GPUI `mods/mixtape-overlay/` mod (up to 7 tabs; Subagents retired), Mixtape Look (`mxtp themes apply herdr-desktop`) docked `Files | Changes | Mixtape` panel, shared `overlay-session.json`/`overlay-core.js`, and `herdr-app check`/`shot` Light & Dark PNG proof.
- [iOS Companion & Native Hub (`ios/`)](./ios.md) — 3-tab **Board → Hub → Safari Sync** layout (default Board tab), chromeless native iOS Hub `WKWebView` (`MixtapeIOS/1`), Secure Enclave Face ID/Touch ID passkeys, `SFSafariViewController` 1Password bootstrap, `mixtape://pair`/QR/manual pairing, and MV3 Safari Web Extension cookie sync.
- [Public site (`site/` — `mxtp.dev`)](./site.md) — Tactile Studio v2 landing page (Hero Video v7, 5-tab Showcase), `/download/` (`#universal-install`, `#dev-checksums`, `#dev-source`), SSHSIG-verified `/install.sh` (requiring `mixtape-desktop-ui`), Playwright desktop (`1440×900`) & phone (`390×844`) Light & Dark proof, and post-deploy HTTP verification.
- [Public docs (`docs/` — `docs.mxtp.dev`)](./docs.md) — `node docs/build.mjs --check` (21 pages, 59 generated files, MCP/CLI parity), `node docs/verify.mjs` (21 routes × 4 viewports, 9 PNGs), and `target/docs-verify/` visual PNG review.

### Cross-cutting quality & security
- [Security](./security.md) — Auth boundaries, CSRF, CSP, BREACH walls, sandbox walls, tree/symlink safety, `PROTOCOL.sshsig` v1 Ed25519 public-release verification, one-time recovery codes, live outbound tunnel guards, `sign_count` hardening, Desktop Gio IPC/keychain, and passkey trust invariants.
- [Visual](./visual.md) — Shared `tokens.json` Tactile Studio design tokens, tight rail & bottom-right toasts, compact `.agent-chip` toggles, neutral clean catalog rows, inline `/cookies` bar, dark mode, phone layout, and 66×2 baselines.
- [Accessibility](./accessibility.md) — Axe scans, keyboard navigation, ARIA roles, focus management, mobile drawer reflow, and reduced motion.
- [Performance](./performance.md) — Page latency, snapshot/tree pack caching, frontend zero-leak & SSE idle backoff, `live.spec.mjs` 14-route sweep + SSE idle watch, Pure-Go Gio RAM & Wayland ANR budgets, and live hub RSS checks.
