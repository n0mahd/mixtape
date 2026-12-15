# Mixtape verification map

This directory is the maintained source for verifying every user-facing behavior of Mixtape. Read this index before driving the app, then open the matching feature file for the routes, user entry points, driving recipes, automated journeys, and gotchas.

`crates/mixtape-web/tests/suite/feature_map.rs` fails whenever the hub serves a route that no file here lists (as `` `METHOD /path` ``) or whenever a file lists a route the hub no longer serves.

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

- **Hard visual proof gate:** Unit tests and static code review **never** satisfy `$verify` for any user-visible surface. Any PR touching Hub UI, layout, CSS, Mixtape Desktop (`desktop/`), T3 Code Overlay (`t3_overlay/`), Herdr Desktop Overlay (`herdr_overlay.rs`), iOS (`ios/`), Public Site (`site/`), or Public Docs (`docs/`) MUST NOT be marked Ready, merged, or declared fixed until real-target PNG screenshots are captured and visually opened/inspected via `read_file` (see the Mandatory Surface Proof Matrix in `../SKILL.md`).
- Capture both the user action and the resulting state, not only the final screen.
- Hub UI proof includes an ARIA snapshot (`control-mixtape browser snapshot --aria --path ...`) and full-page PNG screenshots at desktop (`1366×900`) and phone (`390×844`) widths in **Light & Dark** with zero horizontal overflow (`horizontalOverflow: false`) and zero console/CSP errors, visually inspected via `read_file`.
- Desktop, T3 Overlay, Herdr Overlay & iOS proof requires real-target window/simulator PNGs (`grim -g` on Hyprland/Wayland, `screencapture` on macOS, `herdr-app shot` for Herdr, iOS Simulator/device screenshots for iOS) — plus `document.fonts.check('16px "Alfa Slab One"')` and zero-CORS/CSP-error checks inside `t3code://app` for T3 Overlay — all visually inspected via `read_file`.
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
- [Live Work Board](./board.md) — Multi-machine `/board` control plane, stacked Needs you deck, settled & actively-snoozed thread filtering (T-115), project/machine filters, sandboxed `html_render` previews & Lightbox, `Merged ≠ Done` workstreams, `/` Needs-you banner, T3 Overlay Home Work Board, iOS default Board tab, zero-terminal Desktop remote replies toggle (T-118), and `mxtp board` CLI.
- [Home](./home.md) — Masthead-free overview, Work Board Needs-you banner, 3-step Get started checklist, count tiles (conditional Subagents/Cookies/Artifacts), prioritized To review (`Sync`, `Flags & problems`, `Incoming & updates`), dismissible agent prompt tip, and styled Tactile Studio 404.
- [Skills](./skills.md) — Global/project/`All` skills list, T-106 per-machine controls (`Machines` disclosure + stale adopted-symlink pruning), T-108e remote outside skills/proposals & passkey-confirmed tool copies, T-107a/b `upsert_skill(automated: true)` & `propose_edit` staged diffs on `/proposals`, unified Agent & tool skills (`#built-in`), calm provenance tags, Move to Global, SHA-256-pinned flag Dismiss/Restore, filter, editor, extra files, duplicate/copy, and bulk actions.
- [Placements](./placements.md) — Per-agent skill switches (6 native switch-off harnesses), T-106 per-machine controls (`machines-off`/`machines-on`, Smart Hybrid `Machines` UI, stale adopted-symlink pruning), group switches, `Use in…` project scoping, Move to Global, and optimistic saves.
- [Skill updates & Add from GitHub](./updates.md) — GitHub update checks, Update all with opt-in conflict overwrite, inline Auto-update switches, T-111 held review-item pruning & 404 before signin, and Add from GitHub (subfolder/`SKILL.md` URLs, Select all/none).
- [Instructions](./instructions.md) — Global and project `AGENTS.md` / `CLAUDE.md` / `GEMINI.md` reading, editing, per-agent switches/Ignore, T-108d remote outside discovery & atomic `Import all`, T-107a/b Dreaming instruction pruning & `propose_edit` diffs on `/proposals`, T-113 Antigravity T3 isolated profile sync, flag Dismiss/Restore, and Claude alongside mode.
- [Memory](./memory.md) — Knowledge memory notes, host/kind filters, Dreaming (`/settings#dreaming` 3-way `Off`/`Suggest`/`On` scopes, `/memory#dreaming` read-only summary, `mxtp dream configure|status|run|maybe`), `/proposals` unified diffs & agent self-approval guard (T-107a/b), T-108d stray & remote outside import, flag Dismiss/Restore, editing, duplicate/copy, bulk delete, and machine proposals.
- [Hooks](./hooks.md) — Global and project hooks, carried scripts, T-108a remote direct import (`POST /import/remote-hook`), T-113 Antigravity T3 isolated profile sync, tool-hook override & `~/.local/bin` owner recognition, staged `propose_hook` review, hook repairs, and flag Dismiss/Restore.
- [Subagents](./subagents.md) — Cross-agent subagent definitions (Claude/Codex TOML/OpenCode/Grok), T-108c universal outside import & remote discovery, CLI (`mxtp subagents`), built-in MCP subagent tools, and slash commands.
- [Import & Tidy up](./import.md) — Universal import parity (T-108a–f) across skills, hooks, memory/stray notes, instructions, MCP, subagents, cookies discovery, and artifacts, T-107a agent self-approval guard on `bring_in`, plus `Leave it outside` (`[keep]`) and Tidy up duplicates.
- [MCP servers](./mcp.md) — Local, remote, and hub-run MCP server management, OAuth/Bearer auth, machine scoping, approvals, T-108b remote/keyed outside import, T-113 Antigravity T3 isolated profile reconciliation, live filter, Shared hub endpoint, and Secrets.
- [MCP gateway & keystore](./gateway.md) — `/gateway/{server}`, `/gateway/mixtape` (24 core / 35 total tools incl. `propose_edit` & `upsert_skill(automated: true)`), `/gateway/all`, `/mcp` Remote MCP OAuth 2.1 + PKCE, `mxtp mcp-stdio`/`mcp-proxy` (`Claude Desktop`/unified), enriched Chat Context, approvals (`resume`), Tools Explorer, response masking, and activity log.
- [Cookie sync](./cookies.md) — Vault-encrypted cross-machine browser cookie capture, allowlist/blocklist policy, T-108f zero-decryption browser discovery (`mxtp cookies discover` & `#signin-discovered`), passkey confirmation gates, and sink injection.
- [Artifacts](./artifacts.md) — Sandboxed HTML/Markdown publishing, guided upload UI & T-108f detail-page Upload new version, versions, comments, sharing, custom domains, `mxtp artifacts import`, and machine mirrors.
- [Access, passkeys & Settings](./access.md) — WebAuthn enrolment, sign-in (with inline Update #1 sync), shared verification window & `Lock now`, Settings → Dreaming 3-way scopes (`#dreaming`, T-107b), Desktop/iOS native passkeys & hand-offs, standalone `PasskeyOnly`, rate limits, localhost vs HTTPS cookie/HSTS rules, Connected apps, CLI tokens, and read-only mode.

### Sync, machines & harnesses
- [Sending updates & background sync](./send.md) — Delegated background sync, pause/resume, passkey-signed Send, check before sending, and SSE wake.
- [Machines](./machines.md) — Pairing, `mxtp machines add`, tracked machines, reports, faults vs notices, and unpairing.
- [Client (`mxtp`)](./mxtp.md) — Fetch, signature/tree verification, pure plan, atomic apply, daemon, wake, self-update, and CLI parity.
- [Local Mixtape (`mxtp ui`)](./local.md) — Machine-local localhost UI for dry-run, status, and local troubleshooting.
- [Real harnesses](./harnesses.md) — Offline verification against real installed agent binaries (Claude Code, Codex, OpenCode, Pi, Antigravity incl. T3 isolated profiles T-113, etc.).

### Desktop, Overlay, Site & Docs
- [Mixtape Desktop (`desktop/`)](./desktop.md) — Tauri v2 single-window shell, native `/_desktop/this-machine` Hub tab inside the single `"hub"` webview (Browser sign-ins, T-118 Work Board remote replies `#work-board`, T-119a/b in-app self-updater `#app-updates` + `[data-desktop-update-dot]` rail dot + unpaired `#app-updates-bar`, App themes, Herdr/T3 overlay toggles, `mixtape-passkey-helper`), 3-mode Hub Setup Wizard, local-Hub auto-pair/auto-heal, tray **Home**/**Reload**/updates & stuck-document recovery, chromeless keyboard navigation, `control.sock`, and real-display PNG proof.
- [T3 Code Overlay (`t3_overlay/`)](./t3-overlay.md) — Real T3 Code desktop app (`t3code://app`), 3 closed Shadow-DOM roots (T-114 compact top-left `MIXTAPE` brand button with `--mx-brand-max-w` clamping, **Home Work Board** stage with T-115 settled/snoozed filtering + sandboxed `/__mixtape__/board-preview/~{grant}/{file}` embeds/lightbox, docked pill + drawer), console/CORS/CSP cleanliness, `Alfa Slab One` webfont check, shared `overlay-core.js`/`overlay-session.json`, and Light & Dark PNG proof.
- [Herdr Desktop Overlay (`herdr_overlay.rs`)](./herdr-overlay.md) — Standalone GPUI `mods/mixtape-overlay/` mod (8 tabs), Mixtape Look (`mxtp themes apply herdr-desktop`) docked `Files | Changes | Mixtape` panel, shared `overlay-session.json`/`overlay-core.js`, and `herdr-app check`/`shot` Light & Dark PNG proof.
- [iOS Companion & Native Hub (`ios/`)](./ios.md) — 3-tab **Board → Hub → Safari Sync** layout (default Board tab), chromeless native iOS Hub `WKWebView` (`MixtapeIOS/1`), Secure Enclave Face ID/Touch ID passkeys, `SFSafariViewController` 1Password bootstrap, `mixtape://pair`/QR/manual pairing, and MV3 Safari Web Extension cookie sync.
- [Public site (`site/` — `mxtp.dev`)](./site.md) — Playwright desktop (`1440×900`) and phone (`390×844`) Light & Dark visual proof, `/download/`, `/install.sh`, and post-deploy HTTP verification.
- [Public docs (`docs/` — `docs.mxtp.dev`)](./docs.md) — `node docs/build.mjs --check`, `node docs/verify.mjs` (4 viewports, 9 PNGs), and `target/docs-verify/` visual PNG review.

### Cross-cutting quality & security
- [Security](./security.md) — Auth boundaries, CSRF, CSP, BREACH walls, sandbox walls, tree/symlink safety, and passkey trust invariants.
- [Visual](./visual.md) — Tactile Studio design tokens, left side banner, five-stripe palette, dark mode, phone layout, and baselines.
- [Accessibility](./accessibility.md) — Axe scans, keyboard navigation, ARIA roles, focus management, and reduced motion.
- [Performance](./performance.md) — Page latency, snapshot/tree pack caching, and live hub RSS checks.
