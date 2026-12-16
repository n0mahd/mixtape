# Public site (`site/` — `mxtp.dev`)

The public Mixtape landing site (`site/public/index.html`, `site/public/site.css`, `site/public/site.js`), download page (`site/public/download/`), universal installer (`site/public/install.sh`), and Cloudflare Worker (`site/worker.js`, `site/wrangler.jsonc`).

## Sub-features
- Tactile Studio dual-theme landing page (`/` — Act 2 interactive hub pulse/capability clicks, Act 3 scroll sweep, 5-channel Hub console), download page (`/download/` — 4-tab OS switcher with UA/arch detection, `[data-copy]` buttons, `<details>` disclosures for `#dev-terminal`, `#dev-checksums`, `#dev-source` staying in artifact parity with `.github/workflows/release.yml` CLI & Desktop assets), shared `site.css` / `site.js`, and universal shell installer (`/install.sh`, supporting both `mxtp` CLI and Mixtape Desktop — `Mixtape.app` on macOS and `mixtape-desktop-linux-<arch>.tar.gz` bundle incl. `mixtape-passkey-helper`, `mixtape.desktop`, and `icon-512.png` on graphical Linux sessions, skipping Desktop on headless Linux when neither `DISPLAY` nor `WAYLAND_DISPLAY` is set; override env vars: `MIXTAPE_CLI_ONLY=1`, `MIXTAPE_INSTALL_DIR`, `MIXTAPE_APP_DIR`, HTTPS-only `MIXTAPE_RELEASE_URL`).
- Desktop (`1440×900`) and phone (`390×844`) responsive layouts in **both** Dark and Light themes with zero horizontal overflow. Note: `site.js` always defaults to `"dark"` and ignores `prefers-color-scheme`; Light mode is selected via `#theme-toggle`, `?theme=light`, or `localStorage["mxtp-theme"] = "light"` (rewriting internal links with `?theme=` when `localStorage` is blocked, syncing across tabs via `storage`, and emitting `mxtp-theme-change` to re-theme the SVG tape layer).
- Cloudflare Worker (`site/worker.js`, `site/wrangler.jsonc`): `301` canonical redirects from `www.mxtp.dev`, `mixtapeai.dev`, and `www.mixtapeai.dev` to `https://mxtp.dev`, plus `Content-Type`, `Cache-Control: public, max-age=300`, and `X-Content-Type-Options: nosniff` overrides on `200` responses for `/install.sh`, `/site.css`, and `/site.js` (HTML pages and `304` responses pass through untouched).

## How to get to it (user POV)
- Open `https://mxtp.dev/`, `https://mxtp.dev/download/`, or run `curl -fsSL https://mxtp.dev/install.sh | sh`.

## Real-target verification (mandatory gate)
Static HTML/CSS inspection NEVER satisfies `$verify` for `site/`. Before marking Ready or merging:

1. Check shell installer syntax and behavior: `sh -n site/public/install.sh` and `bash deploy/test-install.sh` (verifying `mxtp`, `Mixtape.app`, and Linux Desktop install paths without network mutation). If shared icons or fonts in `site/public/` (`SHARED_SITE_FILES`) changed, also run `node docs/build.mjs --check` to confirm `docs/public/` parity.
2. Serve `site/public/` locally on an ephemeral `127.0.0.1` port and drive it with headless Playwright (using Playwright from `e2e/node_modules`; stub `https://api.github.com/repos/n0mahd/mixtape` when running offline/rate-limited so `fetch` does not trigger a spurious `Failed to load resource` console error).
3. Capture full-page PNGs across **desktop (`1440×900`)** and **phone (`390×844`)** in **both Dark and Light themes** (using `?theme=dark` / `?theme=light` or clicking `#theme-toggle`) for every affected page (`/` and `/download/`), asserting zero console errors, zero page errors, all 3 webfonts loaded (`Inter`, `Alfa Slab One`, `IBM Plex Mono`), and `horizontalOverflow: false`.
4. Open and visually inspect **every** captured PNG with `read_file` for layout integrity, contrast in both themes, legible webfonts, mobile nav wrap, `/download/` artifact parity, and zero clipped elements.
5. Stop the local static server strictly by its saved PID file.
6. **After deploy:** verify live HTTP `301` canonical redirects on `www.mxtp.dev`, `mixtapeai.dev`, and `www.mixtapeai.dev`, HTTP `200` & body on `https://mxtp.dev/` and `/download/`, and `Content-Type`/`Cache-Control: public, max-age=300`/`X-Content-Type-Options: nosniff` headers + body on `/install.sh`, `/site.css`, and `/site.js`.

## Gaps
- No automated Playwright site spec or Cloudflare Worker test exists yet (`.github/workflows/ci.yml` is manual `workflow_dispatch`-only and runs `deploy/test-install.sh` + `node docs/build.mjs --check` on demand); local static HTTP serving bypasses `site/worker.js` (use `wrangler dev` or post-deploy checks for Worker redirects/headers).
- `site/worker.js` sets no `Content-Security-Policy`, `X-Content-Type-Options`, `X-Frame-Options`, or `Referrer-Policy` headers on HTML pages (`/`, `/download/`) or non-listed static assets (and skips header overrides on `304` responses).

## Gotchas
- `site.js` ignores `prefers-color-scheme` and always defaults to `dark` (`emulateMedia({ colorScheme: "light" })` stays dark); it evaluates `localStorage["mxtp-theme"] || ?theme=`, so once `#theme-toggle` writes `localStorage`, `?theme=` is ignored in that browser context until storage is cleared.
- `site/worker.js` `301`-redirects every hostname `!== "mxtp.dev"` (including `localhost`/`127.0.0.1`); pass `Host: mxtp.dev` when testing assets under `wrangler dev`.
- `index.html` fetches `https://api.github.com/repos/n0mahd/mixtape` on load; stub it in offline or CI Playwright runs to avoid a `403`/network console error breaking `consoleErrors === 0`.
- Check `/install.sh` with `sh -n site/public/install.sh` and confirm the live Worker serves plain text/shell without HTML wrapping after deploy.
