# Mixtape verification map

This directory is the maintained source for verifying every user-facing behavior of Mixtape. Read this index before driving the app, then open the matching feature file for the routes, user entry points, driving recipes, automated journeys, and gotchas.

Keep every Hub web and API route listed under `## Routes` (as `` `METHOD /path` ``) aligned with `internal/web/server.go` and `internal/hubapi/router.go` whenever routes are added, changed, or removed (verified during `/maintain-verification-skill` passes).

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
- [Live Work Board](./board.md) — Multi-machine `/board` control plane, stacked Needs you deck (lazy `?need=` / `?reader=` hydration), settled & actively-snoozed thread filtering, project/machine filters, sandboxed `html_render` previews & Lightbox, `Ready to deploy` / `Working now` / `Up next` / `Shipped & live` workstreams, `/` Needs-you banner, T3 Overlay Home Work Board, iOS default Board tab, opt-in remote replies (`#work-board`), 5 Core MCP tools, and `mxtp board` CLI.
- [Home](./home.md) — Masthead-free overview, Work Board Needs-you banner, 3-step Get started checklist, count tiles (5 core tiles + conditional Agents/Subagents/Cookies/Artifacts), prioritized To review (`Sync`, `Flags & problems`, `Incoming & updates`), dismissible agent prompt tip, persistent bottom-left `#rail-update` popover, and styled Tactile Studio 404.
- [Skills](./skills.md) — Global/project/`All` skills list, T-106 per-machine controls (`Machines` disclosure + stale adopted-symlink pruning), T-108e remote outside skills/proposals & passkey-confirmed tool copies, Agent & tool skills (`#built-in`), Move to Global, SHA-256-pinned flag Dismiss/Restore, filter, editor, extra files, duplicate/copy, and bulk actions.
- [Placements](./placements.md) — Per-agent skill switches (native switch-off harnesses), T-106 per-machine controls (`machines-off`/`machines-on`, Smart Hybrid `Machines` UI, stale adopted-symlink pruning), group switches, `Use in…` project scoping, Move to Global, and optimistic saves.
- [Skill updates & Add from GitHub](./updates.md) — GitHub update checks, Update all with opt-in conflict overwrite, signed-out `/skills/updates` single-encoded `next=` links (#249), inline Auto-update switches, Add from GitHub (subfolder/`SKILL.md` URLs, Select all/none), and Hub & `dist/` self-updater (`/updates/*`, `#rail-update`, `#updates`).
- [Instructions](./instructions.md) — Global and project `AGENTS.md` / `CLAUDE.md` reading, editing, read-only `agent:<slug>` backup scope, per-agent switches, T-108d remote outside discovery & atomic `Import all`, T-107a/b Dreaming instruction pruning & `propose_edit` diffs, flag Dismiss/Restore, and Claude alongside mode.
- [Memory](./memory.md) — Knowledge memory notes, host/kind filters, read-only `agent:<slug>` backup scope, Dreaming (`/settings#dreaming` 3-way `Off`/`Suggest`/`On` scopes, compact `/memory#dreaming` summary, `mxtp dream configure|status|run|maybe`), `/proposals` unified diffs & agent self-approval guard, T-108d stray & remote outside import, flag Dismiss/Restore, editing, duplicate/copy, and bulk delete.
- [Hooks](./hooks.md) — Global and project hooks, **Standard** single-event & **Custom (code)** multi-event (`mode = "custom"`, `events = [...]`, `MIXTAPE_HOOK_EVENT`, T-145a/b) hooks, carried scripts, T-108a remote direct import (`POST /import/remote-hook`), tool-hook override & `~/.local/bin` owner recognition, staged `propose_hook` review, hook repairs, and flag Dismiss/Restore.
- [Subagents](./subagents.md) — Cross-agent subagent definitions (Claude/Codex TOML/OpenCode/Grok), T-108c universal outside import & remote discovery, CLI (`mxtp subagents`), built-in MCP subagent tools, and slash commands.
- [Agent Workspaces](./agents.md) — Persistent external agent workspaces (`openbot`, `grokbot`, `muse`) under `<knowledge>/workspaces/<slug>/`, pure-Go OpenBot SQLite+WAL discovery & auto-heal (T-149/T-151a), embedded agent routines (`?tab=routines`, T-148/T-150), per-agent raster/SVG avatars, provider logos & Markdown-table MCP counts (#259), opt-in dual-consent two-way push (incl. local OpenBot `INSTRUCTIONS.md`-only push) & per-agent Mixtape skills picker / native skill sync (T-152a/b), remote sign-in/migration/bundles, offline Desktop `localui` parity, `mxtp agents` CLI, and 4 read-only Core MCP tools.
- [Routines & Scheduled Tasks](./routines.md) — Nested agent routines (`/agents/{slug}?tab=routines`, zero standalone left-rail entry, T-148/T-150) plus opt-in T3 Code scheduled task & manual routine backups (`<knowledge>/routines/<slug>/`, toggle at `/settings#t3-routines` and `/routines`, read-only `statev2.sqlite` collector, `0644` `gate.sh`, offline Desktop `localui`, `mxtp routines` CLI, and `list_routines`/`read_routine` Core MCP tools).
- [Import & Tidy up](./import.md) — Universal import parity (T-108a–f) across skills, hooks, memory/stray notes, instructions, MCP, subagents, cookies discovery, and artifacts, plus `Leave it outside` (`[keep]`) and Tidy up duplicates.
- [MCP servers](./mcp.md) — Local, remote, and hub-run MCP server management, OAuth/Bearer auth, machine scoping, approvals, T-108b remote/keyed outside import, `server/discover` silence & audit `DurationMs` (#247), T-147b cookie-blind browser MCP (`mxtp cookies browser-mcp`), live filter, Shared hub endpoint, and Secrets.
- [MCP gateway & keystore](./gateway.md) — `/gateway/{server}`, `/gateway/mixtape` (**46** Core MCP tools: 30 base + 5 board + 7 gated artifacts + 4 gated subagents), `/gateway/all`, `/mcp` Remote MCP OAuth 2.1 + PKCE, `mxtp mcp-stdio`/`mcp-proxy` (`Claude Desktop`/unified), enriched Chat Context, approvals (`resume`), Tools Explorer, response masking, `server/discover` & `DurationMs` audit logging (#247), and activity log.
- [Cookie sync](./cookies.md) — Vault-encrypted cross-machine browser cookie capture, allowlist/blocklist policy, T-108f zero-decryption browser discovery (`mxtp cookies discover` & `#signin-discovered`), T-147b/c Ardia & headless sink launcher (`mxtp cookies launch --headless`), cookie-blind zero-JS browser MCP (`mxtp cookies browser-mcp`), calm headless sink status/copy on `/cookies`, passkey confirmation gates, and sink injection.
- [Artifacts](./artifacts.md) — Sandboxed HTML/Markdown publishing, guided upload UI & detail-page Upload new version, versions, comments, sharing, custom domains, `mxtp artifacts import`, and machine mirrors.
- [Access, passkeys & Settings](./access.md) — WebAuthn enrolment, sign-in (with inline Update #1 sync), shared verification window & `Lock now`, Settings `#dreaming` 3-way scopes, `#t3-routines` T3 task backup toggle (T-150), `#updates` Hub self-updater & bottom-left `#rail-update` popover (T-121a/b), Desktop/iOS native passkeys & hand-offs, standalone `PasskeyOnly`, rate limits, localhost vs HTTPS cookie/HSTS rules, Connected apps, CLI tokens, and read-only mode.

### Sync, machines & harnesses
- [Sending updates & background sync](./send.md) — Delegated background sync, pause/resume, passkey-signed Send, check before sending, SSE wake (`/api/events`), and UI live refresh (`/ui/events`).
- [Machines](./machines.md) — Pairing, `mxtp machines add`, tracked machines, `/install.sh`, `/api/builds*`, reports, faults vs notices, and unpairing.
- [Client (`mxtp`)](./mxtp.md) — Fetch, signature/tree verification, pure plan, atomic apply, daemon, wake, self-update, offline `--help` (#247), and full CLI parity (`agents`, `routines`, `cookies browser-mcp`, `dream`, `board`, etc.).
- [Local Mixtape (`mxtp ui`) & Desktop `localui`](./local.md) — Machine-local `mxtp ui` localhost UI for dry-run/status/troubleshooting plus offline Mixtape Desktop `localui` read-only synced views (Agents, nested Routines, avatars, per-agent skills, sandboxed artifacts).
- [Real harnesses](./harnesses.md) — Offline verification against real installed agent binaries (11 local-folder harnesses + 3 hosts: T3 Code, Herdr, Claude Desktop; retired Gemini CLI; custom code-backed hooks T-145a/b).

### Desktop, Overlay, Site & Docs
- [Mixtape Desktop (`desktop/`)](./desktop.md) — two-process Go desktop app (`mixtape-desktop` daemon + ephemeral `mixtape-desktop-ui` WebView child exiting `0` on close), local-first offline `localui` + paired Hub webview, native `/_desktop/this-machine` Hub tab (`#work-board`, `#app-updates`, `#rail-update`, App themes, Herdr/T3 overlay toggles), 3-mode Hub Setup Wizard, local-Hub auto-pair/auto-heal, tray **Home**/**Reload**/updates, chromeless keyboard navigation, `control.sock`, and real-display PNG proof.
- [T3 Code Overlay (`internal/overlay/`)](./t3-overlay.md) — Real T3 Code desktop app (`t3code://app`), 3 closed Shadow-DOM roots (top-left `MIXTAPE` brand button, **Home Work Board** stage + sandboxed `/__mixtape__/board-preview/~{grant}/{file}` embeds/lightbox, docked pill + drawer), console/CORS/CSP cleanliness, `Alfa Slab One` webfont check, shared `overlay-core.js`/`overlay-session.json`, and Light & Dark PNG proof.
- [Herdr Desktop Overlay (`internal/overlay/herdr.go`)](./herdr-overlay.md) — Standalone GPUI `mods/mixtape-overlay/` mod (8 tabs), Mixtape Look (`mxtp themes apply herdr-desktop`) docked `Files | Changes | Mixtape` panel, shared `overlay-session.json`/`overlay-core.js`, and `herdr-app check`/`shot` Light & Dark PNG proof.
- [iOS Companion & Native Hub (`ios/`)](./ios.md) — 3-tab **Board → Hub → Safari Sync** layout (default Board tab), chromeless native iOS Hub `WKWebView` (`MixtapeIOS/1`), Secure Enclave Face ID/Touch ID passkeys, `SFSafariViewController` 1Password bootstrap, `mixtape://pair`/QR/manual pairing, and MV3 Safari Web Extension cookie sync.
- [Public site (`site/` — `mxtp.dev`)](./site.md) — Playwright desktop (`1440×900`) and phone (`390×844`) Light & Dark visual proof, `/download/`, `/install.sh`, and post-deploy HTTP verification.
- [Public docs (`docs/` — `docs.mxtp.dev`)](./docs.md) — `node docs/build.mjs --check` (21 pages, `core_mcp_schema.go` & `AdminNouns` parity), `node docs/verify.mjs` (4 viewports, 9 PNGs), and `target/docs-verify/` visual PNG review.

### Cross-cutting quality & security
- [Security](./security.md) — Auth boundaries, CSRF, CSP, BREACH walls, sandbox walls, tree/symlink safety, custom hooks, cookie-blind browser MCP, OpenBot SSRF/avatar validation, and passkey trust invariants.
- [Visual](./visual.md) — Tactile Studio design tokens, left side banner (incl. `Agents`, unclipped `#rail-update-pop`), five-stripe palette, dark mode, phone layout (incl. mobile skill-row alignment), PJAX navigation, and 75-file baselines.
- [Accessibility](./accessibility.md) — Axe scans, keyboard navigation, ARIA roles (incl. Board/Agents/update dialogs), focus management, and reduced motion.
- [Performance](./performance.md) — Big-store page latency, HTML micro-cache & `/board` lazy hydration, PJAX navigation/prefetch, snapshot/tree pack caching, live 15-route dogfood suite, and live hub RSS checks.
