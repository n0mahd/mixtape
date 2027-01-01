# Public docs (`docs/` — `docs.mxtp.dev`)

User and agent documentation built from `docs/content/` into `docs/public/` (human HTML + agent `llms.txt` / `.md`) by `docs/build.mjs`, deployed via `docs/wrangler.jsonc` and `docs/worker.js` (`run_worker_first: true`, serving `docs.mxtp.dev` and 301-redirecting any other hostname such as `docs.mixtapeai.dev` → `https://docs.mxtp.dev` while preserving path and query).

## Sub-features
- Markdown source build and drift/coverage gate (`node docs/build.mjs` and `node docs/build.mjs --check` checking internal links, MCP tool coverage across `internal/hubapi/core_mcp_schema.go`, CLI noun coverage across `AdminNouns` in `internal/client/admin.go`, `SHARED_SITE_FILES` parity with `site/public/`, and `docs/public/` freshness across all **21 pages / 59 generated files**: HTML pages, raw `.md` mirrors, content-hashed `docs.<hash>.css` / `docs.<hash>.js`, 9 shared site assets, `llms.txt`, `llms-full.txt`, `search-index.json`, `sitemap.xml`, `robots.txt`, and `404.html`).
- Responsive layout, drawer, theme toggle, search (`"passkey"`), and overflow verification across all **21 routes × 4 viewports** (`360px`, `390px`, `900px`, `1440px`) via `node docs/verify.mjs`, capturing **9 PNGs** in `target/docs-verify/` (`390px`: 6 PNGs, `900px`: 1 PNG, `1440px`: 2 PNGs; `360px` runs DOM/layout assertions only).

## How to get to it (user POV)
- Browse `https://docs.mxtp.dev/` on phone, tablet, or desktop, or fetch `https://docs.mxtp.dev/llms.txt` from an agent (`https://docs.mixtapeai.dev/` redirects `301` to `https://docs.mxtp.dev/`).

## Real-target verification (mandatory gate)
1. Always run `node docs/build.mjs --check` (rebuild first with `node docs/build.mjs` whenever `docs/content/`, `docs/assets/`, or shared files in `site/public/` changed).
2. Whenever layout, CSS, or script changes (or before deploying), ensure Playwright + Chromium are installed (`cd e2e && npm ci && npx playwright install chromium`), run `node docs/verify.mjs`, and open/visually inspect **all 9 PNGs** in `target/docs-verify/` via `read_file` (`390px` mobile dark/light/drawer/search/cli/mcp-tools, `900px` tablet dark, `1440px` desktop dark/light).
3. If `docs/worker.js` or `docs/wrangler.jsonc` changed, also verify `curl -sSI https://docs.mixtapeai.dev/` returns `301` to `https://docs.mxtp.dev/` after deploy (`verify.mjs` serves `docs/public/` directly over Node HTTP and bypasses `worker.js`).

## Gaps
- `docs/verify.mjs` does not exercise `.copy-btn`, `#copy-md-btn`, TOC scroll-spy, `/` or `Cmd/Ctrl+K` search shortcuts, keyboard search arrow/Enter navigation, `404.html`, raw `.md` / `llms*.txt` HTTP serving, or `docs/worker.js` redirects; its interactive Sections 2 and 3 also do not attach console/pageerror/response listeners (only Section 1 does).
- `verifyCodeParity()` in `docs/build.mjs` currently scans `internal/hubapi/core_mcp_schema.go` (38 tools) and does not yet scan the 5 board MCP tools declared in `internal/hubapi/core_mcp_board.go` (all 5 are currently documented in `docs/content/mcp-tools.md`).

## Gotchas
- `scripts/check.sh` (`--fast`, `--touched`, `--full`; not `--go`) and manual `workflow_dispatch` `.github/workflows/ci.yml` enforce `node docs/build.mjs --check`; never edit `docs/public/` by hand without updating `docs/content/`, `docs/assets/`, or `site/public/` and rebuilding.
- `node docs/verify.mjs` resolves Playwright from `e2e/node_modules`; install `e2e/` dependencies first if running in a fresh checkout.
- Passing `node docs/verify.mjs` alone does not replace visually inspecting the 9 generated PNGs in `target/docs-verify/` with `read_file`.
