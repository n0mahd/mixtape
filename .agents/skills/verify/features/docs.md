# Public docs (`docs/` — `docs.mxtp.dev`)

User and agent documentation built from `docs/content/` into `docs/public/` (human HTML + agent `llms.txt` / `.md`) by `docs/build.mjs`, deployed via `docs/wrangler.jsonc` and `docs/worker.js` (`run_worker_first: true`, serving `docs.mxtp.dev` and 301-redirecting `docs.mixtapeai.dev` → `https://docs.mxtp.dev`).

## Sub-features
- Markdown source build and drift/coverage gate (`node docs/build.mjs` and `node docs/build.mjs --check` checking required `title`/`description`/`section` YAML frontmatter, internal links & `h2`/`h3` `#anchor` targets, MCP tool coverage across `tools.json`/`artifact_tools.json`/`subagent_tools.json`, CLI noun coverage, `SHARED_SITE_FILES` parity with `site/public/`, orphan files in `docs/public/`, and `docs/public/` freshness across all generated outputs: HTML pages, raw `.md` mirrors, content-hashed `docs.<hash>.css` / `docs.<hash>.js`, `llms.txt`, `llms-full.txt`, `search-index.json`, `sitemap.xml`, `robots.txt`, and `404.html`).
- Responsive layout, drawer, theme toggle, search (`"passkey"`), topbar overlap/clipping, `.sheet` viewport bounds, zero console/page/`HTTP >= 400` asset errors (pass 1), and overflow verification across all 19 routes × 4 viewports (`360px`, `390px`, `900px`, `1440px`) via `node docs/verify.mjs`, capturing **9 PNGs** in `target/docs-verify/` (`mobile-home-dark.png`, `mobile-home-light.png`, `mobile-drawer.png`, `mobile-search.png`, `mobile-cli-dark.png`, `mobile-mcp-tools-dark.png`, `tablet-home-dark.png`, `desktop-home-dark.png`, `desktop-home-light.png`; `360px` runs DOM/layout assertions only).

## How to get to it (user POV)
- Browse `https://docs.mxtp.dev/` on phone, tablet, or desktop, or fetch `https://docs.mxtp.dev/llms.txt` from an agent (`https://docs.mixtapeai.dev/` redirects `301` to `https://docs.mxtp.dev/`).

## Real-target verification (mandatory gate)
1. Always run `node docs/build.mjs --check` (rebuild first with `node docs/build.mjs` whenever `docs/content/`, `docs/assets/`, or shared files in `site/public/` changed).
2. Whenever layout, CSS, or script changes (or before deploying), ensure Playwright + Chromium are installed (`cd e2e && npm ci && npx playwright install chromium`), run `node docs/verify.mjs`, and open/visually inspect **all 9 PNGs** in `target/docs-verify/` via `read_file` (`390px` mobile dark/light/drawer/search/cli/mcp-tools, `900px` tablet dark, `1440px` desktop dark/light).
3. Deploy with `cd docs && npx wrangler deploy` (deploys Cloudflare Worker `mixtape-docs`). If `docs/worker.js` or `docs/wrangler.jsonc` changed, also verify `curl -sSI https://docs.mixtapeai.dev/` returns `301` to `https://docs.mxtp.dev/` after deploy (`verify.mjs` serves `docs/public/` directly over Node HTTP and bypasses `worker.js`).

## Gaps
- `docs/verify.mjs` does not exercise `.copy-btn`, `#copy-md-btn`, TOC scroll-spy, `/` or `Cmd/Ctrl+K` or `ArrowDown`/`ArrowUp`/`Enter` search shortcuts, backdrop click-to-close, desktop topbar theme toggle / `localStorage` reload persistence, `404.html`, raw `.md` / `llms*.txt` HTTP serving, or `docs/worker.js` redirects, and does not attach console/pageerror/HTTP-400 listeners during pass 2 (interactive mobile) or pass 3 (desktop light).

## Gotchas
- Run `node docs/build.mjs --check` locally before every merge/push (`.github/workflows/ci.yml` is manual `workflow_dispatch`-only, and its `docs` job runs only `node docs/build.mjs --check`, never `node docs/verify.mjs`); never edit `docs/public/` by hand without updating `docs/content/`, `docs/assets/`, or `site/public/` and rebuilding.
- `node docs/verify.mjs` resolves Playwright from `e2e/node_modules`; install `e2e/` dependencies first if running in a fresh checkout.
- Passing `node docs/verify.mjs` alone does not replace visually inspecting the 9 generated PNGs in `target/docs-verify/` with `read_file`.
