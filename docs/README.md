# Mixtape documentation site (`docs.mixtapeai.dev`)

Static documentation site for people and AI agents, served by Cloudflare Workers Static Assets (`wrangler.jsonc`, Worker `mixtape-docs`).

## Structure

- `docs/content/*.md` — Markdown source pages with YAML frontmatter (`title`, `nav_title`, `description`, `section`, `order`, optional `stripe`).
- `docs/assets/` — Stylesheet (`docs.css`, matching `documents/design.md`) and client script (`docs.js`, theme toggle, copy buttons, instant search, TOC scroll-spy).
- `docs/build.mjs` — Zero-dependency Node.js generator and verifier.
- `docs/public/` — Generated output deployed to `https://docs.mixtapeai.dev/` (HTML pages, raw `<slug>.md` files, `llms.txt`, `llms-full.txt`, `search-index.json`, `sitemap.xml`, `robots.txt`, shared fonts and marks copied from `site/public/`).

## Build and verify

```sh
node docs/build.mjs          # rebuild docs/public/
node docs/build.mjs --check  # verify internal links, MCP/CLI parity, and clean output
node docs/verify.mjs         # Playwright visual/layout checks across phone, tablet, desktop
```

`--check` runs in CI (`.github/workflows/ci.yml`) and fails when:

- any internal link or `#anchor` is broken,
- any MCP tool in `crates/mixtape-web/src/core_mcp/tools.json` or `artifact_tools.json` is missing from `docs/content/mcp-tools.md`,
- any CLI noun in `crates/mixtape-client/src/cli/mod.rs` is missing from `docs/content/cli.md`, or
- `docs/public/` is out of date with `docs/content/` and `docs/assets/`.

## Deploy

From `docs/`, with Cloudflare credentials configured:

```sh
cd docs && npx wrangler deploy
```
