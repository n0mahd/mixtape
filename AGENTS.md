# Mixtape: agent instructions

Orient first: scan `documents/architecture.md`'s "Start here" table to locate the owning
module and read only the relevant sections of `documents/strategy.md` (what must not break,
where it is heading, the debt) before changing anything. Name the module that owns the
change before you edit. If a
change moves a package, a boundary or an invariant, update both pages in the same commit;
`go test ./internal/core/...` fails when they name a package or path that isn't there.
Decisions live in `documents/decisions.md`; add an entry when you make one, headed
`## 00XX · <date> · <title>` while other branches are open: the number is assigned at
merge, so two branches never claim the same one.

- Pure-Go workspace (`go.mod` + `desktop/go.mod`). Run `bash scripts/check.sh` (`--fast`
  default, `--go`, `--touched <pkg...>`, or `--full`) before finishing; see `REVIEW.md`
  (pinned from `origin/main`) for the PR review rubric, and enable local pre-commit checks
  with `git config core.hooksPath .githooks`.
- Commits use the repo's n0mahd identity. Never commit real names, emails, hostnames
  or secrets: this repo is public (`github.com/n0mahd/mixtape`, MIT).
- Mixtape never patches a harness (Claude Code, Codex, OpenCode, Pi, Antigravity, Amp, Muse,
  Grok Build, Cursor, Copilot CLI, Kiro, T3). It only writes each harness's own
  config files, and only the entries it manages.
- Secrets (MCP API keys, tokens) never go in git. They live in the hub's keystore.
- Major or net-new UI flows: prototype first, matching the approved design direction (a quiet working
  interface, with the cassette emblem and slab wordmark kept for the brand and Home; see
  `documents/design.md`). Straightforward UX polish and bug fixes ship directly.
- **Real-instance side-by-side visual verification:** Whenever a host has a real local Mixtape
  instance (`~/.local/state/mixtape-hub` and `~/Knowledge`), verify UI, layout, CSS, Desktop,
  and overlay changes against a disposable read-only non-secret snapshot of that real instance
  (never mutating live state and never committing private data), captured side-by-side against
  the reference Web Hub at both realistic laptop (`1280×760`) and narrow responsive (`720×760`)
  viewports — never relying solely on empty synthetic fixtures.
- **CLI-first foundation, zero-terminal UI parity:** Keep capabilities scriptable and CLI-first
  under the hood (`mxtp ...`), and always assume the end user is not comfortable opening a
  terminal or editing config files by hand. Every user-facing feature, setup step, recovery flow,
  or error remediation must ship a button or guided UI flow in Mixtape Hub and/or Mixtape Desktop
  alongside any CLI command (tuck CLI commands and `.toml` details into collapsible Advanced / CLI
  disclosures rather than making them the primary path).
- User & agent documentation (`docs/`, published at `https://docs.mxtp.dev/`) and the
  built-in `mixtape` agent skill (`BuiltinMixtapeSkillMD` in `internal/client/builtins.go`):
  always keep both maintained and up to date in the same commit as any change that affects
  setup/install steps, hub UI workflows, background sync, security/trust rules,
  configuration options (`hub.toml`, `client.toml`, `mcp.toml`, `hook.toml`), supported
  harnesses, `mxtp`/`mxtp hub` CLI commands, or built-in MCP server tools. Edit
  the source Markdown in `docs/content/`, rebuild `docs/public/` with `node docs/build.mjs`,
  verify with `node docs/build.mjs --check` (which checks internal links, MCP tool
  coverage, CLI noun coverage, and that `docs/public/` is fresh; checked locally by
  `scripts/check.sh` and in manual `workflow_dispatch` CI workflows), and keep
  `BuiltinMixtapeSkillMD` concise (`<= 90` lines, checked by `go test ./internal/client/...`).
  After any docs layout, CSS, or script change (or before publishing), also run
  `node docs/verify.mjs` (Playwright layout, overflow, drawer/search checks across phone,
  tablet, and desktop) and visually inspect the screenshots in `target/docs-verify/`.
  Deploy docs from `docs/` with `npx wrangler deploy`.
