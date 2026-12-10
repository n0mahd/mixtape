# Mixtape landing page copy

Target: the public landing page at `https://mxtp.dev/` (the Worker `mixtape-site` in
`wrangler.jsonc` serves `mxtp.dev` and 301-redirects `www.mxtp.dev`, `mixtapeai.dev`, and
`www.mixtapeai.dev`; the canonical URL is the bare domain). Brand spec: `documents/design.md`.

## Voice

Plain, short and confident. Say what Mixtape does in ordinary words a non-technical owner
would use: changes reach machines as "updates", never "releases". No hype words (*seamless,
supercharge, unlock, effortless, magic*), no exclamation marks. A light music nod is welcome
("on the tape", "record once, play everywhere") but at most one per section, and never in place
of saying what something does.

The retro style lives in the hero (emblem, `MIXTAPE` wordmark in Alfa Slab One, the red
tagline, faint scanlines), the five scroll-linked cassette ribbons, and the rotating `mxtp hub`
core in the footer. Everything else is calm Inter and IBM Plex Mono on a dark ground. All caps
only for the wordmark and the tagline.

---

## Metadata

- **Title tag:** `Mixtape: one setup for every AI agent, on every machine`
- **Meta description:** `Self-hosted git hub for your AI agents' skills, instructions, memory, hooks and MCP servers. Passkey-signed updates, written to each agent's own files.`
- **Sharing:** canonical and `og:url` `https://mxtp.dev/`; `og:image` `https://mxtp.dev/logo-512.png`
  (the emblem, 512×512) with a `summary` Twitter card.

## 1. Hero (Act 1 · Record)

- **Header:** cassette mark + `MIXTAPE` wordmark (`/`) · links `Download` (`/download/`), `Docs` (`https://docs.mxtp.dev/`), `GitHub` (all visible on mobile and desktop)
- **Tagline:** `RECORD ONCE · PLAY EVERYWHERE`
- **Heading:** `One setup for every AI agent, on every machine.`
- **Subhead:** `One git repo on your own hub, written into each agent's own files.`
- **Buttons:** `View on GitHub` (with the live star count), `Download` (`/download/`)
- **Trust strip:** `Self-hosted` · `Git-backed` · `Passkey-signed` · `Works offline`
- **Cassette & five ribbon lanes** (colours from `documents/design.md`, fixed top-to-bottom order):
  1. **Skills** (red) · `SKILL.md`
  2. **Instructions** (orange) · `AGENTS.md`
  3. **Memory** (amber) · `memory/`
  4. **Hooks** (green) · `hooks/`
  5. **MCP servers** (cyan) · `mcp.toml`
- **Plays on dock (above the fold):** Claude Code, Codex, Cursor, OpenCode, Gemini CLI, Copilot CLI,
  Antigravity, Pi, T3 Code, Conductor, Grok Build, Amp, Muse, Kiro, Herdr.

## 2. How an update travels (Act 2 · Hub sync)

- **Eyebrow:** `how an update travels`
- **Heading:** `Record once, play everywhere`
- **Lede:** `Edit on your hub, sign once, and sync every installed agent on every machine.`
- **Four beats:**
  - `01` **Edit:** `Pick a capability on your hub. Every save is a git commit.` (`git commit · staged on hub`)
  - `02` **Sign:** `One passkey tap approves the update before it leaves.` (`passkey signed · update #12`)
  - `03` **Sync:** `Each machine pulls it and writes every installed agent's own files.` (`Tailscale pull → native paths`)
  - `04` **Report:** `Machines report back and send new memory home.` (`3/3 in step · 0 faults`)
- **Interactive braided hub exhibit:** `Your hub` lists all five clickable capabilities (`Skills`,
  `Instructions`, `Memory`, `Hooks`, `MCP servers`) plus `Tap to sign` and `Trigger sync pulse`.
  Three twisting 5-colour braids carry signed capability packets out to `Laptop`, `Desktop`, and
  `Server` (with agent marks and `+ more` counts) while `status · memory` packets return upward.

## 3. Five capabilities, three machines (Act 3 · Drift)

- **Eyebrow:** `five capabilities · three machines`
- **Heading:** `Copies drift. One source doesn't.`
- **Lede:** `Skills, instructions, memory, hooks and MCP servers across three machines.`
- **5×3 matrix** (rows: Skills `SKILL.md`, Instructions `AGENTS.md`, Memory `memory/`, Hooks `hooks/`,
  MCP servers `mcp.toml`; columns: `Laptop`, `Desktop`, `Server`; sweeps from drifted to synced on scroll):
  - **Without:** mixed versions, stale/edited files, split/empty memory, missing hooks, raw keys on disk · caption `Drifting copies, missing scripts and raw keys on disk.`
  - **With:** `v4`, `synced`, `active`, `gateway` across all 15 cells · caption `One source, current everywhere. Keys stay in the hub keystore.`

## 4. What is a Hub? (Act 4 · Hub)

- **Eyebrow:** `the hub`
- **Heading:** `What is a Hub?`
- **Lede:** `Whichever machine you pick to hold your source of truth and run your shared MCP servers. No cloud account — every other machine syncs with it.`
- **Five ribbon-wired channels:**
  1. `01` **Any machine you pick:** `Run it on a home box, desktop, or small VPS. Always private on your own network.`
  2. `02` **One source of truth:** `Keeps your skills, rules, memory, and hooks in one git repo you can edit or undo anytime.`
  3. `03` **Approved by you:** `Every update waits for a quick passkey tap before leaving the hub.`
  4. `04` **Syncs every machine:** `Laptops, desktops, and servers pull updates automatically — and keep working offline.`
  5. `05` **Holds your MCPs:** `Runs shared MCP servers on the hub and keeps their API keys locked away, never in git.`
- **Optional extras line** (under the lede, muted, no ribbon or stripe of its own):
  `Optional on the hub, off until you turn them on: Cookies carries browser sign-ins to your agent machines, site by site, and Artifacts publishes the pages your agents make, with every version kept.`
  (`Cookies` links to `https://docs.mxtp.dev/cookies/`, `Artifacts` to `https://docs.mxtp.dev/artifacts/`.)

## 5. Hub core and footer

- **Brand sign-off:** cassette mark, `MIXTAPE`, `RECORD ONCE · PLAY EVERYWHERE`,
  `One tape loop keeps every machine current while keys never leave the hub.`
- **Rotating hub core:** `mxtp hub` · `commit · sign · sync`
- **Footer:** `Open source under the MIT licence · Home · Download · Docs · GitHub`

---

## 6. Download page (`/download/`)

Target: `https://mxtp.dev/download/` (`site/public/download/index.html`). Plain-English, consumer-friendly entry point following Tactile Studio in both light and dark themes (`prefers-color-scheme`). Uses `mxtp` exclusively in technical disclosures; never legacy binary names. Shares the same top header (`MIXTAPE` → `/`, `Download`, `Docs`, `GitHub` visible on mobile and desktop) and footer (`Home · Download · Docs · GitHub`).

- **Hero:** `One package for Mac & Linux.` with a prominent universal one-line installer (`curl -fsSL https://mxtp.dev/install.sh | sh`, served at `https://mxtp.dev/install.sh` as `text/plain`), an interactive OS switcher (`macOS`, `Linux`, `iPhone & iPad`, `Windows (WSL 2)`) that auto-detects the visitor's OS and CPU for direct binary downloads, degrades cleanly with no JavaScript, and sits above a 4-platform reassurance strip.
- **Every device in your setup:** balanced 4-card 2×2 grid (`macOS` Apple Silicon/Intel, `Linux` x86_64/ARM64 explaining the single package runs both `mxtp hub init` and `mxtp pair`, `iPhone & iPad` Safari web + Xcode source, `Windows (WSL 2)` honest WSL 2 status) plus a quiet note on browser PWA / `desktop/` tray app source.
- **How your devices stay in sync:** 3-step sequence (Start one private hub → Pair your other computers → Work anywhere, even offline).
- **Terminal install, checksums & source:** collapsible `<details>` disclosures for the universal installer (`mxtp.dev/install.sh`) and legacy guided Tailscale hub bootstrap (`deploy/get.sh`), full `mxtp` release file & `SHA256SUMS` table, and building from source with Rust.
