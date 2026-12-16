# Artifacts

Publish HTML and Markdown pages from the hub, keep every version, preview them sandboxed,
and share them (decision 0111). Off by default: `mixtape/artifacts.toml` in the knowledge
repo turns it on from Settings (`POST /settings/artifacts` or `mxtp settings artifacts on`); while off, `GET /artifacts` returns **200**
rendering `artifacts_off.html` ("Artifacts are off" with an **Open Settings** link when signed in, or **Sign in** + **Settings** links when signed out — no inline toggle button), while subroutes (`/artifacts/*`, `/a/*`) answer `404` and nothing is deleted.

## Routes
- `GET /artifacts`
- `GET /artifacts/domains`
- `POST /artifacts/domains`
- `POST /artifacts/domains/check`
- `POST /artifacts/domains/attach`
- `POST /artifacts/domains/remove`
- `POST /artifacts/upload/start`
- `PUT /artifacts/upload/blob/{sha}`
- `POST /artifacts/upload/finish`
- `POST /artifacts/upload/zip`
- `GET /artifacts/{slug}`
- `POST /artifacts/{slug}/promote`
- `POST /artifacts/{slug}/visibility`
- `POST /artifacts/{slug}/shares`
- `POST /artifacts/{slug}/shares/{id}/revoke`
- `POST /artifacts/{slug}/comments`
- `POST /artifacts/{slug}/comments/{id}/resolve`
- `POST /artifacts/{slug}/delete`
- `POST /artifacts/{slug}/restore`
- `GET /artifacts/{slug}/export.zip`
- `GET /a/{site}`
- `GET /a/{site}/`
- `GET /a/{site}/{*path}`
- `POST /settings/artifacts`
- `POST /settings/artifacts/public`
- `GET /api/artifacts/index`
- `GET /api/artifacts/blob/{sha}`
- `GET /api/artifacts/{slug}`
- `GET /api/artifacts/{slug}/v/{n}`
- `POST /api/artifacts/{slug}/publish/start`
- `PUT /api/artifacts/{slug}/draft/{id}/blob/{sha}`
- `POST /api/artifacts/{slug}/draft/{id}/finish`
- `POST /api/artifacts/{slug}/zip`
- `POST /api/artifacts/{slug}/promote`
- `GET /api/artifacts/{slug}/comments`
- `POST /api/artifacts/{slug}/comments`
- `GET /api/artifacts/{slug}/export.zip`
- `GET /api/admin/artifacts/domains`
- `POST /api/admin/artifacts/domains`
- `POST /api/admin/artifacts/domains/check`
- `POST /api/admin/artifacts/domains/attach`
- `POST /api/admin/artifacts/domains/remove`
- `POST /api/admin/artifacts/{slug}/visibility`
- `GET /api/admin/artifacts/{slug}/shares`
- `POST /api/admin/artifacts/{slug}/shares`
- `POST /api/admin/artifacts/{slug}/shares/{id}/revoke`
- `POST /api/admin/artifacts/{slug}/delete`
- `POST /api/admin/artifacts/{slug}/restore`
- `POST /api/admin/settings/artifacts`

## Sub-features
- **Switch & public serving** (Settings → Artifacts): on adds Artifacts to the nav after
  Machines (no stripe) and an unstriped Home tile (count + `"None yet"` / `"Private only"` / `"All public"` / `"<M> public"`); shows `Open Artifacts →`,
  Custom domains counts + `Manage domains →`, live Public serving setup (`POST
  /settings/artifacts/public`, loopback-only `>= 1024`, owner session + CSRF, persisted to
  `<state_dir>/artifacts/public.json` unless locked by `hub.toml`), and storage against
  the quota.
- **Publish & guided upload UI** (`/artifacts` & `/artifacts/{slug}`, T-108f):
  - `/artifacts` (signed in): guided upload controls (**Upload HTML / files**, **Upload folder**, drag-and-drop drop zone, and **Live** / **Preview** target selector, default Live) supporting a folder, single `.html`/`.md`, or `.zip`; when signed out (`!signed_in && can_sign_in`), renders a calm **Publish** section with a **Sign in to publish** CTA (`/signin?next=/artifacts`) and collapsible CLI disclosure (`mxtp artifacts import`).
  - `/artifacts/{slug}` (signed in): **Upload new version** button (`data-art-upload-toggle`) opening a collapsible `#art-upload-panel` bound to that artifact's slug/title with file/folder/drop-zone upload, optional `"What changed (optional)"` note, and **Live** / **Preview** toggle defaulting to **Preview** when `seen_by_others` (public or has live share links) and **Live** otherwise.
  - Files are hashed in the browser (SHA-256): start → only missing blobs are sent → finish. A `.zip` goes up whole (`POST /artifacts/upload/zip` with `?slug=&title=&message=&preview=1`) and is checked by the hub (no ZIP64, encryption, symlinks, duplicates or zip bombs). Secrets in any uploaded file (UTF-8 text directly, and binary files via printable ASCII runs `>= 16` bytes) refuse the publish.
- **List**: filter All / Private / Public / Shared; Recently deleted with Restore (30 days).
- **Artifact page**: **Upload new version**, Open, Copy link, Export .zip, Delete; tabs Preview (sandboxed iframe `sandbox="allow-scripts allow-forms allow-downloads"` pointing at `/a/~<grant>/<site>/`, version picker, phone/tablet/desktop widths), Versions (Promote / Roll back, newest 50), Files (raw links), Comments (by version and optional file; **Add comment**, Resolve, Reopen), Sharing (Private/Public toggle, share links, plus inline **Add a custom domain for this artifact** and **Attach an existing domain** forms).
- **Preview** (`/a/[~<grant>/]<slug>[--v<n>]/…`): `Content-Security-Policy: sandbox allow-scripts
  allow-forms allow-popups allow-downloads; frame-ancestors 'self'` and never
  `allow-same-origin`; only the artifact viewer page and `/board` add `frame-src 'self'` to their hub CSP (and `/oauth/authorize` customizes `form-action`); every other hub page keeps the base CSP. A 12-hour HMAC preview grant (`/a/~<grant>/<site>/`) lets the opaque sandbox load its own subresources while refusing cross-site/hub subresource fetches (`403`) and failing closed (`403`) in standalone `PasskeyOnly` mode without session or grant (ungranted `/a/<site>/` without a session redirects to `/signin` via `require_login`). Hub `security_headers` omits HSTS on `http://localhost` and sends it on HTTPS.
- **Sharing**: Private / Public (Public needs the public listener via `hub.toml` `artifact_bind` or UI `public.json`; share links require both the public listener and a share-link address via `artifact_public_url` / UI `public_url`); share links with
  label, version (live or pinned), expiry and optional password. The URL is shown once on
  an uncompressed page; Revoke stops it at once.
- **Public listener** (`artifact_bind`): a separate router with none of the hub's routes
  and no cookies. Public artifacts on attached exact domains (including path-based `/<slug>[--v<n>]/` on `AllPublic` domains) and `<slug>[--v<n>].<base>`
  under a verified or active wildcard (`DomainStatus::serves()`); share links at `/s/<token>/` on `artifact_public_url`, with a
  password page (`POST` `/s/<token>/__unlock`) and a signed 12-hour path grant redirecting `303` to **`/s/<token>/~<grant>/`** (no
  cookie); 5 tries per link per 15 minutes. Serves `/.well-known/mixtape-artifacts/<challenge>` and `/.well-known/mixtape-artifacts/ask` (Caddy on-demand TLS).
- **Domains** (`/artifacts/domains`): inline **Turn on the public listener** (**Enable public listener**) setup when off (or collapsible **Public listener settings** when on), add (exact or `*.base`) → DNS records (TXT `_mixtape-challenge.<base>`) and proxy snippets (Caddy, cloudflared, Nginx, **Tailscale Funnel**) → **Check now** (TXT, then an HTTPS probe through the proxy) → status labels (`Waiting for DNS`, `Verified, not reaching this hub yet`, `Live`, `Check failed`); attach an exact domain to one artifact or every public one, plus collapsed **Advanced / CLI** disclosure.
- **API and CLI** (`/api/artifacts/*`, `mxtp artifacts …`): the CLI token acts as the
  owner; a paired machine's client token acts as an agent (unless `--as-owner` is passed from an interactive TTY; agents can publish, promote a private unshared artifact — promotion is refused whenever `seen_by_others` is true, i.e. public or has live share links — read manifests, blobs and comments, reply). An agent's publish to a public or
  shared artifact lands in preview. `/api/admin/artifacts/*` refuses a machine token
  (403). The index answers `304` to a matching `If-None-Match`; a blob is served only when
  a version of an artifact not deleted names it. `mxtp artifacts` verbs cover `publish` (and `import` alias),
  `list`, `show`, `versions`, `promote`, `rollback`, `pull`, `visibility`, `share`, `shares`, `unshare`, `comments`,
  `reply`, `delete`, `restore`, `export`, `domains`, and `nudge`; `mxtp settings artifacts
  on|off` flips the switch.
- **MCP tools** (`/gateway/mixtape` and Remote MCP `/mcp`, while on): `list_artifacts`, `read_artifact`,
  `read_artifact_file`, `publish_artifact`, `promote_artifact`, `list_artifact_comments`,
  `reply_artifact_comment` (under `mixtape:read` OAuth scope on `/mcp`, only the 4 read tools are exposed and the 3 write tools are denied). None changes visibility, share links, domains or deletes. Off,
  they're not listed and a call returns `"Artifacts is off on this hub; the owner can turn it on in Settings."` (audit log reason `"artifacts off"`).
- **Machines** (while on): the built-in `mixtape-artifacts` skill and its `PostToolUse`
  hook (`mxtp artifacts nudge`: a hint after writing an `.html`/`.htm`/`.svg` outside
  a git work tree or in a temp folder; never blocks, always exits 0), and a read-only
  mirror of every artifact's live and preview version in
  `~/.local/share/mixtape/artifacts/<slug>/live` (and `preview`), synced after each pass
  applies. A pass the hub answers `304` writes nothing; files are 0444, folders 0555;
  anything the owner changed in a version that goes is kept under
  `~/.local/state/mixtape-client/replaced/<date>/`. `[artifacts] mirror = false` or
  `max_mb` in `client.toml` turns it off or caps it (newest kept). Off on the hub, the
  hook and skill are removed on the next pass.

## How to get to it (user POV)
- Left side banner → **Settings** → **Artifacts** switch (turns on `mixtape/artifacts.toml`).
- Once enabled: left side banner → **Artifacts** (unstriped, below Machines) or the unstriped **Artifacts** tile on Home.
- Terminal: `mxtp settings artifacts on|off`, `mxtp artifacts publish <dir> --slug <name> [--title <title>]`, `mxtp artifacts list`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`.agents/skills/verify/bin/control-mixtape launch --run-id artifacts-check`) and `.agents/skills/verify/bin/control-mixtape doctor --run-id artifacts-check` passed.

- **Confirm off-by-default screen & publish smoke test.** Run `.agents/skills/verify/bin/control-mixtape browser --run-id artifacts-check goto /artifacts` and `snapshot --path artifacts/off.aria.txt`. `GET /artifacts` answers **`200`** rendering `artifacts_off.html` ("Artifacts are off" with **Open Settings**), NOT `404` (only `/artifacts/*` subroutes answer `404` while off; when signed out in `PasskeyOnly` mode, `GET /artifacts` redirects `303` to `/signin?next=/artifacts`). Enable via `/settings#artifacts`, pair a machine (`pair --run-id artifacts-check laptop`), publish an absolute directory path (`mxtp --run-id artifacts-check laptop -- artifacts publish /abs/path/to/dir --slug smoke-site --title "Smoke Site"` — relative paths resolve against the machine's `HOME`), and inspect `/artifacts/smoke-site` in desktop light and phone dark.
- **Full end-to-end Artifacts verification.** Run `cd e2e && npx playwright test journeys/artifacts/artifacts.spec.mjs` to exercise enabling in Settings, single-HTML browser upload, CLI folder publish, `Export .zip`, sandboxed preview CSP (`sandbox` without `allow-same-origin`), versions/promote, comments, password-protected share links (`/s/<token>/~<grant>/`), custom domains, and client machine mirror.

## Journeys
`e2e/journeys/artifacts/artifacts.spec.mjs`:
- `artifacts: off by default, on in Settings, sandboxed preview, versions, comments, share link, domains, mirror`

## Evidence
Screenshots of Settings toggle, `/artifacts`, sandboxed preview (phone/tablet/desktop widths), versions, comments, share links, and domains; HTTP CSP header assertions on `/a/<slug>` (non-artifact route CSP is asserted in `crates/mixtape-web/tests/suite/artifacts.rs`); read-only mirror permissions (`0444`/`0555`) under `world/machines/<name>/.local/share/mixtape/artifacts/`.

## Gaps
- Real public DNS TXT propagation is mocked with a local UDP DNS stand-in in `artifacts.spec.mjs`, which does not mock the HTTPS probe (stopping at `Verified, not reaching this hub yet`) or call `/.well-known/mixtape-artifacts/ask` (tested in `crates/mixtape-web/tests/suite/artifacts.rs`).
- Browser `.zip`/folder upload, `/artifacts` list filters, Delete/Restore, `/artifacts/{slug}` **Upload new version** panel and inline Sharing domain forms, signed-out `/artifacts` **Sign in to publish** CTA, and live UI public-listener enable/rebind/disable are currently verified in Rust router tests (`crates/mixtape-web/tests/suite/artifacts.rs`) rather than Playwright.

## Gotchas
- Only the artifact viewer page and `/board` add `frame-src 'self'` to their hub CSP; `/a/<site>/*` must never include `allow-same-origin` in its sandbox CSP.
- While Artifacts is off, `GET /artifacts` answers **`200`** (`artifacts_off.html`, linking to **Open Settings** `/settings#artifacts` or **Sign in** under Tailscale; `PasskeyOnly` signed-out redirects `303` to `/signin?next=/artifacts`) while `/artifacts/*` subroutes and `/a/*` answer `404` without deleting stored versions on disk.
