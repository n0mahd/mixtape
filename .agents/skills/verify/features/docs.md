# Public docs (`docs/` — `docs.mxtp.dev`)

User and agent documentation built from `docs/content/` into `docs/public/` (human HTML + agent `llms.txt` / `.md`) by `docs/build.mjs`, deployed via `docs/wrangler.jsonc`.

## Sub-features
- Markdown source build and drift/coverage gate (`node docs/build.mjs` and `node docs/build.mjs --check` checking internal links, MCP tool coverage, CLI noun coverage, and `docs/public/` freshness).
- Responsive layout, drawer, search, and overflow verification across phone, tablet, and desktop (`node docs/verify.mjs`, writing PNGs to `target/docs-verify/`).

## How to get to it (user POV)
- Browse `https://docs.mxtp.dev/` on phone, tablet, or desktop, or fetch `https://docs.mxtp.dev/llms.txt` from an agent.

## Real-target verification (mandatory gate)
1. Always run `node docs/build.mjs --check` (rebuild first with `node docs/build.mjs` if `docs/content/` or `docs/assets/` changed).
2. Whenever layout, CSS, or script changes (or before deploying), run `node docs/verify.mjs` and open/visually inspect **every** screenshot in `target/docs-verify/` via `read_file` across phone, tablet, and desktop viewports.

## Gotchas
- CI enforces `node docs/build.mjs --check` on every push; never edit `docs/public/` by hand without updating `docs/content/` or `docs/assets/` and rebuilding.
- Passing `node docs/verify.mjs` alone does not replace visually inspecting the generated PNGs in `target/docs-verify/` with `read_file`.
