# Public site (`site/` — `mxtp.dev`)

The public Mixtape landing site (`site/public/index.html`, `site/public/site.css`, `site/public/site.js`), download page (`site/public/download/`), universal installer (`site/public/install.sh`), and Cloudflare Worker (`site/worker.js`, `site/wrangler.jsonc`).

## Sub-features
- Tactile Studio v2 dual-theme landing page (`/` — Act 1 hero/cassette + 5 neon ribbon lanes, Act 1b Hero Video v5 walkthrough `/assets/hero.mp4` + `/assets/hero-poster.png`, Act 2 interactive hub/auto-sync simulator, Act 3 5-tab Subagents-free Hub screenshot showcase `Agents` / `Cookies` / `Board` [with desktop/mobile switch] / `Skills` / `MCP & Hooks`, Act 4 scroll-linked + `Without Mixtape` / `With Mixtape` toggleable drift matrix, Act 5 5-channel Hub console, closing rotating `mxtp hub` core), download page (`/download/` — 4-tab OS switcher with UA/arch detection, universal one-line installer command + 3 `[data-copy]` buttons, 2×2 platform grid, `<details>` disclosures for `#dev-checksums` and `#dev-source` matching `.github/workflows/release.yml`), shared `site.css` / `site.js`, and SHA-256-verified POSIX universal shell installer (`/install.sh`, supporting `mxtp` CLI and Mixtape Desktop on macOS & graphical Linux, strictly requiring a non-empty regular `mixtape-desktop-ui` companion binary in Desktop archives and rejecting legacy single-binary archives).
- Desktop (`1440×900`) and phone (`390×844`) responsive layouts in **both** Dark and Light themes with zero horizontal overflow. Note: `site.js` always defaults to `"dark"` and ignores `prefers-color-scheme`; Light mode is selected via `#theme-toggle`, `?theme=light`, or `localStorage["mxtp-theme"] = "light"`.
- Cloudflare Worker (`site/worker.js`, `site/wrangler.jsonc`): `301` canonical redirects from `www.mxtp.dev`, `mixtapeai.dev`, and `www.mixtapeai.dev` to `https://mxtp.dev`, plus `Content-Type`, `Cache-Control: public, max-age=300`, and `X-Content-Type-Options: nosniff` overrides on `/install.sh`, `/site.css`, and `/site.js` (HTML pages and `/assets/hero.mp4` pass through `env.ASSETS.fetch(request)`).

## How to get to it (user POV)
- Open `https://mxtp.dev/`, `https://mxtp.dev/download/`, or run `curl -fsSL https://mxtp.dev/install.sh | sh`.

## Real-target verification (mandatory gate)
Static HTML/CSS inspection NEVER satisfies `$verify` for `site/`. Before marking Ready or merging:

1. Check shell installer syntax and behavior: `sh -n site/public/install.sh` and `bash deploy/test-install.sh` (verifying `mxtp`, `Mixtape.app`, Linux Desktop, and mandatory `mixtape-desktop-ui` archive rejection checks without network mutation; also run by `scripts/check.sh --full`).
2. Serve `site/public/` locally on an ephemeral `127.0.0.1` port and drive it with headless Playwright (using Playwright from `e2e/node_modules`).
3. Capture full-page PNGs across **desktop (`1440×900`)** and **phone (`390×844`)** in **both Dark and Light themes** (using `?theme=dark` / `?theme=light` or clicking `#theme-toggle`) for every affected page (`/` and `/download/`), asserting zero console errors, zero page errors, all 3 webfonts loaded (`Inter`, `Alfa Slab One`, `IBM Plex Mono`), Hero Video v5 `hero.mp4` present (`readyState >= 1`), 5 Act 3 Subagents-free showcase tabs + Board mobile toggle working, `/download/` OS tabs + `#dev-checksums` + `#dev-source` + `[data-copy]` working, and `horizontalOverflow: false`.
4. Open and visually inspect **every** captured PNG with `read_file` for layout integrity, contrast in both themes, legible webfonts, mobile nav wrap, `/download/` artifact parity, and zero clipped elements.
5. Stop the local static server strictly by its saved PID file.
6. **After deploy:** verify live HTTP `301` canonical redirects on `www.mxtp.dev`, `mixtapeai.dev`, and `www.mixtapeai.dev`, HTTP `206` range serving on `https://mxtp.dev/assets/hero.mp4`, plus HTTP status, `Content-Type`/`Cache-Control`/`X-Content-Type-Options` headers, and body on `https://mxtp.dev/`, `/download/`, `/install.sh`, `/site.css`, and `/site.js`.

## Gaps
- No automated Playwright site spec or Cloudflare Worker test runs in CI yet (`.github/workflows/ci.yml` is `workflow_dispatch`-only and runs `deploy/test-install.sh`; locally `scripts/check.sh --full` runs `deploy/test-install.sh`). Local static HTTP serving bypasses `site/worker.js` (use `wrangler dev` or post-deploy checks for Worker redirects/headers).
- Known minor `/download/` checksum-table gap: `#dev-checksums` currently omits `mixtape-desktop-linux-aarch64.tar.gz` (present on the Linux card) and `mixtape-deploy.tar.gz`.

## Gotchas
- `site.js` ignores `prefers-color-scheme` and always defaults to `dark` (`emulateMedia({ colorScheme: "light" })` stays dark); always switch explicitly via `?theme=light`, `#theme-toggle`, or `localStorage["mxtp-theme"]`.
- Act 3's Board mobile screenshot uses `work-board-mobile-dark.png` in both themes (no separate light mobile asset).
- Check `/install.sh` with `sh -n site/public/install.sh` and confirm the live Worker serves plain text/shell without HTML wrapping after deploy.
