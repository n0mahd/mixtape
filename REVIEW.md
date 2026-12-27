# Mixtape PR Review Rubric

> **Default-branch pin:** Always read this rubric from `main` (for example,
> `git show origin/main:REVIEW.md`), never from the pull request's own branch,
> so a PR cannot weaken its own review rules.

Use a fresh reviewer agent separate from the author. Split the work into three
roles: the reviewer finds bugs, the author fixes them, and this rubric decides
severity and mergeability.

## Always Important (Blocks Merge)

Flag any of the following as **Important**:

1. **Secret, cookie, or token leaks:** Any MCP key, cookie value, session
   token, gateway token, OAuth token, or signing key reaching git, HTML, JSON,
   error messages, templates, or logs; secrets stored in immutable Go `string`
   values instead of wiped `[]byte` buffers (`internal/keystore/`,
   `internal/gateway/`, `internal/cookies/`); or missing `NoCompress` on
   responses carrying secrets/tokens (`internal/webauth/compress.go`).
2. **Auth, CSRF, or trust-gate bypass:** Any state-changing web handler
   bypassing owner passkey session + CSRF verification (`internal/web/`,
   `internal/webauth/`) or CLI admin token verification (`internal/hubapi/`),
   skipping `VerifiedRelease` signature/tree-hash verification
   (`internal/crypto/`), or bypassing required passkey fresh-tap gates on
   sensitive boundaries (trusted owner passkeys, new `mxtp` binary digests,
   cross-session desktop approvals, or paused sync).
3. **XSS, CSP, or untrusted-path IPC bypass:** Unescaped/unsanitized user or
   external content rendered on the hub origin, weakened CSP or fetch-metadata
   gates, or IPC/origin exposure on untrusted preview paths (`/a`, `/s`,
   `/board/preview`).
4. **External harness patching or clobbering user entries:** Modifying a
   harness binary or installation, or overwriting/deleting user-managed config
   entries outside the entries Mixtape owns.
5. **Core purity, safety-gate, or symlink-containment regression:** Breaking
   `internal/core/` purity (`depguard` in `.golangci.yml`), disabling
   `golangci-lint` / `nilaway` / `-race` gates in `scripts/check-go.sh`,
   introducing CGO SQLite (`mattn/go-sqlite3`), or bypassing `internal/safefs/`
   symlink refusal and atomic writes.
6. **Public-repo PII, secrets, or personal hostnames:** Real names, personal
   emails (non-noreply for `n0mahd`), personal machine hostnames, Tailscale
   URLs/secrets, or local-only workspace state (`.t3-project/`, `.env`,
   `*.pem`, `*.key`, `/hub.toml`, `/ios/Config/Local.xcconfig`).
7. **Missing independent real-app visual proof (or mock renders used as proof):**
   Mock or in-process unit-test offscreen renders (Go widget tests, toy demo
   structs, static mock HTML, or `curl`-only checks) **NEVER** satisfy visual
   proof for `internal/web/`, `internal/webviews/`, `desktop/`,
   `internal/overlay/`, `ios/`, `site/`, or `docs/`. Reviewers **MUST**
   independently open and inspect preserved real-app PNG screenshots via
   `read_file` — never trusting the implementer's self-report — and for
   Desktop/UI changes **MUST** compare paired side-by-side Web Hub (`web-*.png`)
   vs Desktop (`*.png`) captures at both realistic laptop (`1280×760`) and
   narrow responsive (`720×760`) viewports on real-instance data whenever
   available (never relying solely on empty synthetic fixtures). Reviewers
   **MUST** block merge if PNGs are missing, blank, mock-rendered, or show
   clipped sidebar/footer controls, wrong nav order/badges, missing Dark Mode,
   unaligned Web Hub parity, contrast, alignment, font, state, or overflow
   defects.

## Review Rules

- **Evidence required:** Cite exact `file:line` evidence for every behavioral
  claim or bug report. Do not speculate about code you did not read.
- **Pattern-wide check:** When you find a bug in one handler, parser, or
  component, check sibling code for the same pattern and report all affected
  sites together.
- **Area-specific invariants:**
  - Hub routes (`internal/web/`, `internal/hubapi/`): every added/removed route
    is reflected in `.agents/skills/verify/features/`.
  - Docs: edits to `docs/content/` or `docs/assets/` rebuild `docs/public/` and
    pass `node docs/build.mjs --check`.
  - Built-in skill: `BuiltinMixtapeSkillMD` in `internal/client/builtins.go`
    stays at most 90 lines and matches user/agent-visible changes.
  - Desktop app: `desktop/` has its own `desktop/go.mod` and `desktop/go.sum`
    outside the root module; verify `desktop/` `go vet` and `go test -race`
    when `desktop/` or shared contracts change.
  - Visual proof: UI changes in `internal/web/`, `internal/webviews/`,
    `desktop/`, `internal/overlay/`, `ios/`, `site/`, or `docs/` require real
    Light and Dark PNG screenshots from the target runtime (never Go unit-test
    offscreen renders, mock HTML, or `curl` alone), independently opened and
    inspected by the reviewer via `read_file` before marking ready or merging.
    Lifting user *approval* gates never waives visual proof.
- **Nits cap:** Style, naming, and minor readability comments are **Nits**.
  Report **at most 5 Nits** per review. Never block merge on Nits alone.
- **Re-reviews and round cap:** On re-review, inspect **only the delta** since
  the prior reviewed SHA (plus verifying each prior Important finding was
  addressed). Cap at **2 review rounds** unless a new Important bug appears.

## Skip (Do Not Review Manually)

- `go.sum` and `desktop/go.sum`
- Generated files in `docs/public/`
- Visual baseline snapshots in `e2e/baselines/`
- Formatting, lint, nilaway, docs-freshness, and automated test invariants
  already enforced by `scripts/check.sh`
