# Public site (`site/` — `mxtp.dev`)

The public Mixtape landing site (`site/public/index.html`), download page (`site/public/download/`), universal installer (`site/public/install.sh`), and Cloudflare Worker (`site/worker.js`, `site/wrangler.jsonc`).

## Sub-features
- Tactile Studio dual-theme landing page (`/`), download page (`/download/`), and universal shell installer (`/install.sh`).
- Desktop (`1440×900`) and phone (`390×844`) responsive layouts in **both** Dark and Light themes with zero horizontal overflow.
- Cloudflare Worker security/content-type headers and live asset serving after deploy.

## How to get to it (user POV)
- Open `https://mxtp.dev/`, `https://mxtp.dev/download/`, or run `curl -fsSL https://mxtp.dev/install.sh | sh`.

## Real-target verification (mandatory gate)
Static HTML/CSS inspection NEVER satisfies `$verify` for `site/`. Before marking Ready or merging:

1. Serve `site/public/` locally on an ephemeral `127.0.0.1` port and drive it with headless Playwright (`e2e/`).
2. Capture full-page PNGs across **desktop (`1440×900`)** and **phone (`390×844`)** in **both Dark and Light themes** for every affected page (`/` and `/download/`), asserting zero console errors, zero page errors, and `horizontalOverflow: false`.
3. Open and visually inspect **every** captured PNG with `read_file` for layout integrity, contrast in both themes, legible webfonts, mobile nav wrap, and zero clipped elements.
4. Stop the local static server strictly by its saved PID file.
5. **After deploy:** verify live HTTP status, headers, and body on `https://mxtp.dev/`, `https://mxtp.dev/download/`, and `https://mxtp.dev/install.sh` (e.g. `curl -sSI` + body spot-check).

## Gotchas
- Always check **both** Dark and Light themes explicitly (do not rely only on the default system scheme); contrast and border regressions often appear in only one theme.
- Check `/install.sh` with `sh -n site/public/install.sh` and confirm the live Worker serves plain text/shell without HTML wrapping after deploy.
