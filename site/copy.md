# Mixtape landing page copy

Target: the public landing page at `https://mxtp.dev/` (the Worker `mixtape-site` in
`wrangler.jsonc` serves `mxtp.dev`, 301-redirects `www.mxtp.dev`, `mixtapeai.dev`, and
`www.mixtapeai.dev`, and passes `/assets/hero.mp4` straight through `env.ASSETS.fetch(request)`
so Cloudflare Workers Static Assets natively serves `video/mp4` with HTTP `206 Partial Content`
range requests). Brand spec: `documents/design.md`.

## Voice

Plain, short and confident. Say what Mixtape does in ordinary words a non-technical owner
would use: changes reach machines as "updates", never "releases". No hype words (*seamless,
supercharge, unlock, effortless, magic*), no exclamation marks. A light music nod is welcome
("on the tape", "record once, play everywhere") but at most one per section, and never in place
of saying what something does.

The retro style lives in the hero (emblem, `MIXTAPE` wordmark in Alfa Slab One, the red
tagline), the five scroll-linked cassette ribbons, and the rotating `mxtp hub` core in the
closing band. Everything else is calm Inter and IBM Plex Mono across dark (default) and light
themes (`site.js` zero-FOUC switcher). All caps only for the wordmark and the tagline.

---

## Metadata

- **Home title tag:** `Mixtape: one setup for every AI agent, on every machine`
- **Home meta description:** `One self-hosted git hub that syncs every AI agent's own files automatically across every machine.`
- **Sharing:** canonical and `og:url` `https://mxtp.dev/` (and `https://mxtp.dev/download/` on
  Download); `og:image` `https://mxtp.dev/logo-512.png` (512×512 emblem) with a `summary`
  Twitter card.

## 1. Hero (Act 1 · Record)

- **Header:** cassette mark + `MIXTAPE` wordmark (`/`) · links `Overview` (`/`), `Download` (`/download/`), `Docs` (`https://docs.mxtp.dev/`), theme toggle, `GitHub` (all visible on mobile and desktop).
- **Tagline:** `RECORD ONCE · PLAY EVERYWHERE`
- **Heading:** `One setup for every AI agent, on every machine.`
- **Subhead:** `One self-hosted git hub that syncs every agent's own files automatically.`
- **Buttons:** `Download` (`/download/`), `View on GitHub`
- **Trust strip:** `Self-hosted · Git-backed · Passkey-protected · Works offline`
- **Cassette & Option 1's five ribbon lanes** (colours from `documents/design.md`, fixed top-to-bottom order):
  1. **Skills & Instructions** (red) · `SKILL.md · AGENTS.md`
  2. **Memory** (orange) · `memory/`
  3. **Hooks** (amber) · `hooks/`
  4. **Tools & Sign-ins** (green) · `MCP · Cookies`
  5. **Agents** (cyan) · `workspaces · Board`
- **Plays on dock (above the fold):** Claude Code, Codex, Cursor, OpenCode, Copilot CLI,
  Antigravity, Pi, T3 Code, Conductor, Grok Build, Amp, Muse, Kiro, Herdr.

## 1b. Product walkthrough video (Act 1b · Walkthrough)

- **Stage:** explicit `16:9` matte-dark hardware bezel (`width="1920" height="1080"`, zero CLS; stays dark in both dark and light themes).
- **Media:** Hero Video v6 at `/assets/hero.mp4` (`0:40`, 1920×1080 @ 60fps H.264/AAC `+faststart`) with poster `/assets/hero-poster.png` (`Models change. Your setup stays. MIXTAPE mxtp.dev · Free & Open Source`).
- **Controls:** bottom-center `Play walkthrough (0:40)` overlay button positioned at `bottom: 11%` on desktop (compact `bottom: 9.5%` on narrow mobile viewports), sitting cleanly between the poster's `Free & Open Source` pill and the bottom neon soundwave. Clicking the poster or button hides the overlay, enables native controls, and plays inline with audio; ending restores a `Replay walkthrough (0:40)` overlay; `<noscript>` hides the custom overlay so native browser controls work without JavaScript.

## 2. How an update travels (Act 2 · Sync)

- **Eyebrow:** `how an update travels`
- **Heading:** `Record once, play everywhere`
- **Four beats:**
  - `01` **Edit:** `Change a skill, note, hook, or tool once in git on your hub.`
  - `02` **Auto-sync:** `Routine edits sync automatically; hooks and sign-ins ask for your passkey.`
  - `03` **Native files:** `Every machine writes each installed agent's own local config files.`
  - `04` **Bring work home:** `Machines send back memory, status, agent backups, and browser sessions.`
- **Interactive braided hub exhibit:** `Your hub` lists Option 1's five clickable lanes
  (`Skills & Instructions`, `Memory`, `Hooks`, `Tools & Sign-ins`, `Agents`) plus an `Auto-sync on`
  status bar (switching to a green `Passkey` badge for `Hooks` and `Tools & Sign-ins`) and
  `Trigger sync pulse`. Three twisting 5-colour braids carry signed updates down to `Laptop`,
  `Desktop`, and `Server` while `memory · backups · sessions` packets return upward.

## 3. See it in action (Act 3 · Showcase)

- **Eyebrow:** `inside the hub`
- **Heading:** `See it in action`
- **Single-row 5-tab bar:** `Agents`, `Cookies`, `Board`, `Skills`, `MCP & Hooks` (scroll-safe single row on mobile).
- **Theme-synced Hub screenshots** (`1600×1000` light & dark pairs under `/assets/`, plus `Desktop` / `Mobile` toggle on `Board` using the `600×1298` mobile Work Board capture):
  - **Agents:** `Back up persistent OpenBot, GrokBot, Muse, and Dot workspaces to git — read-only by default.`
  - **Cookies:** `Share allowlisted browser sign-ins into an isolated sink. Agents never see cookies.`
  - **Board:** `Triage waiting decisions and reply from your desktop or phone.`
  - **Skills:** `One catalog of skills with per-agent toggles and GitHub import.`
  - **MCP & Hooks:** `Sandboxed MCP servers, encrypted keys, and passkey-reviewed hooks.`

## 4. Copies drift. One source doesn't. (Act 4 · Drift)

- **Heading:** `Copies drift. One source doesn't.` (no eyebrow above heading)
- **Interactive toggle:** `Without Mixtape` / `With Mixtape`, paired with scroll-linked beam sweep.
- **5×3 matrix** (Option 1's five lanes across `Laptop`, `Desktop`, `Server`):
  - **Without:** drifted/stale/missing copies, raw keys, no sign-in, unbacked/untracked agents · caption `Drifting copies, raw keys, and unbacked agents.`
  - **With:** `v4`, `synced`, `active`, `protected`, `backed up` across all 15 cells · caption `One source across every machine. Secrets stay on the hub.`

## 5. What is a Hub? (Act 5 · Hub)

- **Eyebrow:** `the hub`
- **Heading:** `What is a Hub?`
- **Lede:** `Any machine you already own that holds your git source of truth — every other machine syncs with it.`
- **Five ribbon-wired channels:**
  1. `01` **Any machine you own:** `Run it on a Mac, Linux box, or small server — over Tailscale or standalone HTTPS.`
  2. `02` **Automatic signed sync:** `Routine edits sync in the background; hooks, passkeys, and cookies ask for your passkey.`
  3. `03` **Secrets stay off your agents:** `API keys stay encrypted in the hub keystore; browser sign-ins stay inside a cookie-blind sink.`
  4. `04` **Desktop, overlays, and phone:** `Lightweight native desktop app, T3 Code & Herdr overlays, and mobile Work Board with Face ID.`
  5. `05` **Plain git, works offline:** `Every machine keeps native agent files locally — undo any change, anytime.`

## 6. Hub core and footer

- **Brand sign-off:** cassette mark, `MIXTAPE`, `RECORD ONCE · PLAY EVERYWHERE`,
  `One tape loop keeps every machine current while secrets never leave the hub.`
- **Rotating hub core:** `mxtp hub` · `commit · sign · sync`
- **Actions:** `Download` (`/download/`), `Docs` (`https://docs.mxtp.dev/`)
- **Footer:** `Open source under the MIT licence · Overview · Download · Docs · GitHub`

---

## 7. Download page (`/download/`)

Target: `https://mxtp.dev/download/` (`site/public/download/index.html`). Plain-English, consumer-friendly entry point following Tactile Studio in both dark and light themes (`site.js`). Shares the top header (`Overview`, `Download`, `Docs`, theme toggle, `GitHub`) and footer (`Overview · Download · Docs · GitHub`).

- **Hero:** `Mixtape for Mac & Linux.` (`Install Mixtape Desktop to start a private hub or pair another machine — no terminal required.`), interactive OS switcher (`macOS`, `Linux`, `iPhone & iPad`, `Windows (WSL 2)`) with auto-detected spotlight for direct `Mixtape.app` / `Mixtape Desktop` / `mxtp` downloads, plus the universal one-line installer (`curl -fsSL https://mxtp.dev/install.sh | sh`, served at `https://mxtp.dev/install.sh` as `text/plain`).
- **Every device in your setup:** balanced 4-card 2×2 grid (`macOS` Apple Silicon & Intel, `Linux` x86_64 & ARM64 desktop + static binary, `iPhone & iPad` Safari + Xcode source, `Windows (WSL 2)` honest WSL 2 status).
- **Three steps to sync every machine:** concise 3-step sequence (`1 Start a hub`, `2 Pair machines`, `3 Sync offline`).
- **Checksums & building from source:** collapsible `<details>` disclosures for release files & `SHA256SUMS` verification, and building from source with Go (`CGO_ENABLED=0 go build -o mxtp ./cmd/mxtp`).
