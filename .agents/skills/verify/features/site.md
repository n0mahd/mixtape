# Public site (`site/` — `mxtp.dev`)

The public Mixtape landing site (`site/public/index.html`, `site/public/site.css`, `site/public/site.js`), download page (`site/public/download/`), universal installer (`site/public/install.sh`), and Cloudflare Worker (`site/worker.js`, `site/wrangler.jsonc`).

## Sub-features
- **Tactile Studio v2 landing page (`/`):** dual-theme landing page covering **Act 1 · Record** (`#top`, 14-agent "Plays on" dock), **Act 1b · Walkthrough** (`#walkthrough`, explicit `16:9` matte-dark video frame with Hero Video v7 `/assets/hero.mp4` + `/assets/hero-poster.png`, bottom-center `Play walkthrough (0:40)` / `Replay walkthrough (0:40)` overlay & `<noscript>` fallback), **Act 2 · Sync** (`#how`, interactive 5-lane braided hub, `#pk` status bar, `#sync-btn` pulse), **Act 3 · Showcase** (`#showcase`, 5-tab Subagents-free screenshot viewer: `Agents`, `Cookies`, `Board` with `Desktop`/`Mobile` toggle, `Skills`, `MCP & Hooks`, swapping light/dark assets via `mxtp-theme-change`), **Act 4 · Drift** (`#drift`, scroll-sweeping & clickable 5×3 matrix), and **Act 5 · Hub** (`#the-hub`) + `#end` rotating reel. Zero GitHub API fetch occurs on load.
- **Download page (`/download/`):** 4-tab OS switcher (`macOS`, `Linux`, `iPhone & iPad`, `Windows (WSL 2)`) with UA/arch detection, top-level `#universal-install` one-line installer card (`curl -fsSL https://mxtp.dev/install.sh | sh`, `[data-copy]`), 2×2 platform grid, 3-step setup strip, and two `<details>` disclosures (`#dev-checksums`, `#dev-source`).
- **Signed universal & hub installers (`site/public/install.sh`, `deploy/get.sh`, `deploy/install.sh`):** download `SHA256SUMS` + `SHA256SUMS.sig`, verify Ed25519 `PROTOCOL.sshsig` v1 signature via `ssh-keygen -Y verify` (namespace `mixtape-release`) against embedded primary/backup owner keys (`mixtape-release-primary-2026`, `mixtape-release-backup-2026`), enforce line-1 `# mixtape-release: <tag>` binding, and verify SHA-256 digests before installing. `site/public/install.sh` installs `mxtp` plus `Mixtape.app` (macOS) or `mixtape-desktop` (graphical Linux) unless `MIXTAPE_CLI_ONLY=1`, and **requires `mixtape-desktop-ui`** inside both macOS and Linux desktop archives (rejecting legacy archives lacking it).
- **Desktop (`1440×900`) and phone (`390×844`) responsive layouts** in **both** Dark and Light themes with zero horizontal overflow. Note: `site.js` always defaults to `"dark"` and ignores `prefers-color-scheme`; Light mode is selected via `#theme-toggle`, `?theme=light`, or `localStorage["mxtp-theme"] = "light"`.
- **Cloudflare Worker (`site/worker.js`, `site/wrangler.jsonc`):** `301` canonical redirects from non-`mxtp.dev` hosts (`www.mxtp.dev`, `mixtapeai.dev`, `www.mixtapeai.dev`) to `https://mxtp.dev`, plus `Content-Type`, `Cache-Control: public, max-age=300`, and `X-Content-Type-Options: nosniff` overrides on `/install.sh`, `/site.css`, and `/site.js` when status is `200`; HTML pages and `/assets/hero.mp4` (`video/mp4` + HTTP `206` range requests) pass through `env.ASSETS.fetch`.

## How to get to it (user POV)
- Open `https://mxtp.dev/`, `https://mxtp.dev/download/`, or run `curl -fsSL https://mxtp.dev/install.sh | sh`.

## Real-target verification (mandatory gate)
Static HTML/CSS inspection NEVER satisfies `$verify` for `site/`. Before marking Ready or merging:

1. Check shell installer syntax and behavior: `sh -n site/public/install.sh && sh -n deploy/get.sh && bash deploy/test-install.sh` (verifying Ed25519 SSHSIG primary/backup/tamper/tag-mismatch checks, `mixtape-desktop-ui` archive enforcement, `mxtp`, `Mixtape.app`, and Linux Desktop install paths without network mutation).
2. Serve `site/public/` locally on an ephemeral `127.0.0.1` port and drive it with headless Playwright (using Playwright from `e2e/node_modules`, waiting on `waitUntil: "load"` + `document.fonts.ready` rather than `networkidle` so `/assets/hero.mp4` streaming does not stall navigation).
3. Capture full-page PNGs across **desktop (`1440×900`)** and **phone (`390×844`)** in **both Dark and Light themes** (`?theme=dark` / `?theme=light` or clicking `#theme-toggle`) for every affected page (`/` and `/download/`), asserting zero console errors, zero page errors, all 3 webfonts loaded (`Inter`, `Alfa Slab One`, `IBM Plex Mono`), Act 1b video poster/overlay, Act 3 5 tabs + Board Desktop/Mobile toggle, `#universal-install`/`#dev-checksums`/`#dev-source`, and `horizontalOverflow: false`.
4. Open and visually inspect **every** captured PNG with `read_file` for layout integrity, contrast in both themes, legible webfonts, mobile nav wrap, `/download/` artifact parity, and zero clipped elements.
5. Stop the local static server strictly by its saved PID file.
6. **After deploy:** verify live HTTP `301` canonical redirects on `www.mxtp.dev`, `mixtapeai.dev`, and `www.mixtapeai.dev`, HTTP `200` + `Content-Type`/`Cache-Control: public, max-age=300`/`X-Content-Type-Options: nosniff` on `/install.sh`, `/site.css`, and `/site.js`, HTTP `200` on `/` and `/download/`, and HTTP `206 Partial Content` (`Content-Type: video/mp4`) with `Range: bytes=0-1` on `https://mxtp.dev/assets/hero.mp4`.

## Gaps
- No automated Playwright site spec or Cloudflare Worker test runs in CI yet (`scripts/check.sh --full` and manual `workflow_dispatch` `.github/workflows/ci.yml` run `deploy/test-install.sh` only); local static HTTP serving bypasses `site/worker.js` (use `wrangler dev` or post-deploy checks for Worker redirects/headers).
- `/download/` `#dev-checksums` currently omits direct links for `mixtape-desktop-linux-aarch64.tar.gz`, `mixtape-deploy.tar.gz`, and `SHA256SUMS.sig` verification instructions compared to `.github/workflows/release.yml`.

## Gotchas
- `site.js` ignores `prefers-color-scheme` and always defaults to `dark` (`emulateMedia({ colorScheme: "light" })` stays dark); always switch explicitly via `?theme=light`, `#theme-toggle`, or `localStorage["mxtp-theme"]`.
- Use `waitUntil: "load"` + `document.fonts.ready` (not `networkidle`) in local Playwright scripts against `site/public/` so `/assets/hero.mp4` media loading never hangs navigation.
- Check `/install.sh` with `sh -n site/public/install.sh` and confirm the live Worker serves plain text/shell without HTML wrapping after deploy.
