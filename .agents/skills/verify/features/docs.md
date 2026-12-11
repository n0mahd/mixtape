# Public docs (`docs/` — `docs.mxtp.dev`)

User and agent documentation built from `docs/content/` into `docs/public/` (human HTML + agent `llms.txt` / `.md`) by `docs/build.mjs`, deployed via `docs/wrangler.jsonc`.

## Sub-features
- Markdown source build and drift/coverage gate (`node docs/build.mjs` and `node docs/build.mjs --check` checking internal links, MCP tool coverage, CLI noun coverage, `SHARED_SITE_FILES` parity with `site/`, and `docs/public/` freshness across all generated outputs: HTML pages, raw `.md` mirrors, `llms.txt`, `llms-full.txt`, `search-index.json`, `sitemap.xml`, `robots.txt`, and `404.html`).
- Responsive layout, drawer, search, and overflow verification across 4 viewports (`360px`, `390px`, `900px`, `1440px`) via `node docs/verify.mjs`, capturing **9 PNGs** in `target/docs-verify/`.

## How to get to it (user POV)
- Browse `https://docs.mxtp.dev/` on phone, tablet, or desktop, or fetch `https://docs.mxtp.dev/llms.txt` from an agent.

## Real-target verification (mandatory gate)
1. Always run `node docs/build.mjs --check` (rebuild first with `node docs/build.mjs` if `docs/content/` or `docs/assets/` changed).
2. Whenever layout, CSS, or script changes (or before deploying), ensure Playwright + Chromium are installed (`cd e2e && npm ci && npx playwright install chromium`), run `node docs/verify.mjs`, and open/visually inspect **all 9 PNGs** in `target/docs-verify/` via `read_file` across `360` / `390` / `900` / `1440` widths.

## Gotchas
- CI enforces `node docs/build.mjs --check` on every push; never edit `docs/public/` by hand without updating `docs/content/` or `docs/assets/` and rebuilding.
- `node docs/verify.mjs` resolves Playwright from `e2e/node_modules`; install `e2e/` dependencies first if running in a fresh checkout.
- Passing `node docs/verify.mjs` alone does not replace visually inspecting the 9 generated PNGs in `target/docs-verify/` with `read_file`.
