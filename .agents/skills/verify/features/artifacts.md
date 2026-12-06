# Artifacts

Publish HTML and Markdown pages from the hub, keep every version, preview them sandboxed,
and share them (decision 0111). Off by default: `mixtape/artifacts.toml` in the knowledge
repo turns it on from Settings; off, every route here answers 404 and nothing is deleted.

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

## Sub-features
- **Switch** (Settings → Artifacts): on adds Artifacts to the nav after Machines (no
  stripe) and an unstriped Home tile ("N · M public"); shows the public listener, the
  share address and storage against the quota.
- **Publish** (`/artifacts` drop zone): a folder (drag or picker), one `.html`/`.md`, or a
  `.zip`. Files are hashed in the browser (SHA-256); start → only missing blobs are sent
  → finish. A `.zip` goes up whole and is checked by the hub (no ZIP64, encryption,
  symlinks, duplicates or zip bombs). Secrets in any text file refuse the publish.
- **List**: filter All / Private / Public / Shared; Recently deleted with Restore (30 days).
- **Artifact page**: Open, Copy link, Export .zip, Delete; tabs Preview (sandboxed iframe,
  version picker, phone/tablet/desktop widths), Versions (Promote / Roll back), Files (raw
  links), Comments (by version and optional file; Add, Resolve, Reopen), Sharing.
- **Preview** (`/a/<slug>[--v<n>]/…`): `Content-Security-Policy: sandbox allow-scripts
  allow-forms allow-popups allow-downloads; frame-ancestors 'self'` and never
  `allow-same-origin`; only the artifact page's CSP adds `frame-src 'self'`. Every other
  hub page keeps its CSP exactly. Cross-site fetches are refused (fetch metadata).
- **Sharing**: Private / Public (Public and links need `artifact_bind`); share links with
  label, version (live or pinned), expiry and optional password. The URL is shown once on
  an uncompressed page; Revoke stops it at once.
- **Public listener** (`artifact_bind`): a separate router with none of the hub's routes
  and no cookies. Public artifacts on attached exact domains and `<slug>[--v<n>].<base>`
  under an active wildcard; share links at `/s/<token>/` on `artifact_public_url`, with a
  password page and a signed 12-hour path grant (no cookie); 5 tries per link per 15
  minutes. `/.well-known/mixtape-artifacts/ask` answers Caddy's on-demand TLS.
- **Domains** (`/artifacts/domains`): add (exact or `*.base`) → DNS records (TXT
  `_mixtape-challenge.<base>`) and proxy snippets (Caddy, cloudflared, Nginx, Funnel) →
  Check (TXT, then an HTTPS probe through the proxy) → Active; attach an exact domain to
  one artifact or every public one.
