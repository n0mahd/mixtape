# Public site (`site/` — `mxtp.dev`)

The public Mixtape landing site (`site/public/index.html`, `site/public/site.css`, `site/public/site.js`), download page (`site/public/download/`), universal installer (`site/public/install.sh`), and Cloudflare Worker (`site/worker.js`, `site/wrangler.jsonc`).

## Sub-features
- Tactile Studio dual-theme landing page (`/`), download page (`/download/`, staying in artifact parity with `.github/workflows/release.yml` CLI & Desktop assets), shared `site.css` / `site.js`, and universal shell installer (`/install.sh`, supporting both `mxtp` CLI and Mixtape Desktop — `Mixtape.app` on macOS and Linux Desktop packages).
- Desktop (`1440×900`) and phone (`390×844`) responsive layouts in **both** Dark and Light themes with zero horizontal overflow.
- Cloudflare Worker (`site/worker.js`) security headers, content-type headers, canonical redirects, and live asset serving after deploy.

## How to get to it (user POV)
- Open `https://mxtp.dev/`, `https://mxtp.dev/download/`, or run `curl -fsSL https://mxtp.dev/install.sh | sh`.

## Real-target verification (mandatory gate)
Static HTML/CSS inspection NEVER satisfies `$verify` for `site/`. Before marking Ready or merging:

1. Check shell installer syntax and behavior: `sh -n site/public/install.sh` and `bash deploy/test-install.sh` (verifying `mxtp`, `Mixtape.app`, and Linux Desktop install paths without network mutation).
2. Serve `site/public/` locally on an ephemeral `127.0.0.1` port and drive it with headless Playwright (`e2e/`).
3. Capture full-page PNGs across **desktop (`1440×900`)** and **phone (`390×844`)** in **both Dark and Light themes** for every affected page (`/` and `/download/`), asserting zero console errors, zero page errors, and `horizontalOverflow: false`.
4. Open and visually inspect **every** captured PNG with `read_file` for layout integrity, contrast in both themes, legible webfonts, mobile nav wrap, `/download/` artifact parity, and zero clipped elements.
5. Stop the local static server strictly by its saved PID file.
6. **After deploy:** verify live HTTP status, redirects, headers, and body on `https://mxtp.dev/`, `https://mxtp.dev/download/`, and `https://mxtp.dev/install.sh` (e.g. `curl -sSI` + body spot-check).

## Gotchas
- Always check **both** Dark and Light themes explicitly (do not rely only on the default system scheme); contrast and border regressions often appear in only one theme.
- Check `/install.sh` with `sh -n site/public/install.sh` and confirm the live Worker serves plain text/shell without HTML wrapping after deploy.
