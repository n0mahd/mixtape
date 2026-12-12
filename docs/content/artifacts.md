---
title: Artifacts
nav_title: Artifacts
description: Publish HTML, Markdown and SVG pages or small static sites to your hub, keep every version, and share them with a link or on your own domain.
section: Using Mixtape
order: 8
---

Artifacts are pages and small static sites that you or your agents publish to the hub: a report, a chart, a prototype, a few linked HTML files. Instead of handing you a file path on a machine you may not be at, an agent publishes the page and gives you a hub link.

Artifacts are kept outside git and outside signed updates. Every version is kept, any version can go live, and nothing is public until you say so.

It is optional and **off by default**.

## Turn it on

Open **Settings → Artifacts** on the hub and turn it on, or run:

```sh
mxtp settings artifacts on
```

The **Artifacts** page (`/artifacts`) then lists your artifacts. Turning it off hides every artifact page and stops serving them; nothing is deleted.

## Publish

There are three ways to publish. Each one makes a new version.

- **In the browser.** On the Artifacts page (sign in with **Sign in to publish** if signed out), click **Upload HTML / files** or **Upload folder** (or drop a folder, an `.html` or `.md` file, or a `.zip`). Give it a title, a name for its address (the slug), an optional note on what changed, and choose **Live** or **Preview**. To publish an update to an existing artifact, open its page and click **Upload new version**.
- **From a terminal.** (`mxtp artifacts import` is an alias for `mxtp artifacts publish`.)

  ```sh
  mxtp artifacts publish ./report --slug q3-report --title "Q3 report" --message "First draft"
  mxtp artifacts import chart.html --slug sales-chart
  mxtp artifacts publish site.zip --slug docs-preview --preview
  ```

  Only changed files are uploaded. The command prints the hub links.
- **From an agent**, with the built-in MCP tool [`publish_artifact`](/mcp-tools/#publishartifact).

A slug is 1 to 50 lowercase letters, digits and single hyphens. A few names are reserved because they would clash with hub paths (`www`, `api`, `admin`, `mixtape`, `hub`, `static`, `s`, `a`, `well-known`, `domains`, `upload`, `index`, `blob`).

Use relative links between files (`img/chart.svg`, not `/img/chart.svg`), so the site works at every address it is served from.

Limits: 25 MiB per file, 100 MiB and 5,000 files per version, 8 MiB per publish through MCP. Every file is checked for text that looks like a key, token or password; a match refuses the whole publish.

## Versions, preview and live

Versions are numbered `v1`, `v2` and so on. One version can be **live** (what the artifact's links show) and one can be **preview** (waiting for you).

- **Promote** makes a version live. **Roll back** makes an older version live again. Both are instant: nothing is rebuilt.
- Choose **Preview** in the browser upload sheet, pass `--preview` on publish, or send `target: "preview"` over MCP to publish without changing what is live. On an artifact's page, **Upload new version** defaults to **Preview** when the artifact is public or has active share links.
- On an artifact's page you can open any version, view it at phone, tablet or desktop width, and see its files.

```sh
mxtp artifacts versions q3-report
mxtp artifacts promote q3-report 3
mxtp artifacts rollback q3-report          # the version just before the live one
mxtp artifacts rollback q3-report 2
```

## Comments

On an artifact's page, add a comment to a version, optionally on one file. Agents can list comments with [`list_artifact_comments`](/mcp-tools/#listartifactcomments), publish a fix, and answer with [`reply_artifact_comment`](/mcp-tools/#replyartifactcomment), such as "Fixed in v4". Only you resolve or reopen a comment.

## Export, delete and restore

- **Export .zip** on an artifact's page, or `mxtp artifacts export <slug> [--version N] [--out file.zip]`, downloads one version.
- `mxtp artifacts pull <slug> [--version N] [--out folder]` writes one version's files into a folder, each checked against its hash.
- **Delete** moves an artifact to **Recently deleted** at the bottom of the Artifacts page. It is kept for 30 days, then removed for good. **Restore** brings it back. While it is there, nobody can publish a new artifact with the same slug.

## How previews are kept safe

The hub shows each artifact at `/a/<slug>/` (or `/a/<slug>--v<n>/` for one version). A page is treated as untrusted:

- It runs in a sandbox with an opaque origin. Its scripts can't read the hub's cookies or storage, or call the hub as you.
- Sites with several files work: CSS, JavaScript, SVG, JSON and images load from the same artifact through a short-lived preview grant in the address (`/a/~<grant>/<slug>/`).
- Other web sites can't load an artifact's files, and hub pages can't run an artifact's scripts.
- Markdown files are rendered as pages (add `?raw` for the source).

## Who can see it

Every artifact is **Private** at first: only you, in the hub.

- **Public** serves it to anyone at the domains you attach (see [Custom domains](#custom-domains)).
- **Share links** work for private and public artifacts. Each link is shown **once** (the hub keeps only a fingerprint of it), can expire (a day, a week, 30 days or never), can show the live version or stay pinned to one version, and can have a password. Revoke a link at any time.

```sh
mxtp artifacts visibility q3-report public
mxtp artifacts share q3-report --label "for Sam" --expires 7d --password
mxtp artifacts shares q3-report
mxtp artifacts unshare q3-report <share-id>
```

`--password` reads the password from a hidden prompt or standard input, never from an argument. A wrong password is limited to five tries per link every 15 minutes.

Public artifacts and share links need the **public listener**, below.

## The public listener

The hub itself stays private behind your login. Public artifacts and share links are served by a second, separate listener that has none of the hub's pages or APIs and never reads or sets a cookie.

You can turn it on live in the web UI — no hub restart needed:

- Open **Settings → Artifacts** (or **Artifacts → Domains**), keep the default `127.0.0.1:8787` (or pick another loopback port `1024` or higher), optionally enter a **Share-link address** such as `https://share.example.org` (custom domains work even without one), and click **Turn on public listener**.
- UI changes take effect immediately and are saved in `<state_dir>/artifacts/public.json` (`0600`) so they survive hub restarts. From the web UI, the listener only accepts loopback addresses (`127.0.0.1` or `[::1]`) on unprivileged ports (`>= 1024`) and requires an interactive owner passkey session (never callable by agents or CLI tokens).

Or set it in `~/.config/mixtape/hub.toml` and restart the hub (values set in `hub.toml` take precedence and appear as managed by server config in the UI):

```toml
artifact_bind = "127.0.0.1:8787"                    # where the public listener listens
artifact_public_url = "https://share.example.org"   # the address share links use
# artifact_quota_mb = 5120                          # room for all artifacts (default 5120)
# artifact_dns_resolver = "9.9.9.9:53"              # DNS server for domain checks
```

Keep `artifact_bind` on `127.0.0.1` and put a proxy in front of it: Caddy, Cloudflare Tunnel (`cloudflared`), Nginx or Tailscale Funnel. The hub logs a warning if it listens on any other address. See [Installing the Hub](/install-hub/#optional-artifacts-settings) for each key.

## Custom domains

Open **Artifacts → Domains** (or **Settings → Artifacts → Manage domains →**, or an artifact's **Sharing** tab) to add or attach a domain for public artifacts:

- If the public listener isn't on yet, **Artifacts → Domains** starts with **Step 1 · Turn on the public listener** so you can enable it in one click before adding a domain.
- An **exact domain** (`report.example.org`) serves one artifact. You can also add or attach an exact domain straight from an artifact's **Sharing** tab.
- A **wildcard** (`*.sites.example.org`) serves every public artifact at its own name, such as `q3-report.sites.example.org`, and `q3-report--v3.sites.example.org` for one version. Only versions that were live while the artifact was public are served this way; unpromoted previews never are.

For each domain the page walks you through:

1. **Add the domain** (and pick which artifact — or every public artifact — it serves).
2. **Add the DNS records** (`TXT` at `_mixtape-challenge.<domain>` to prove ownership, plus an `A`, `AAAA`, or `CNAME` pointing at your proxy or tunnel) and copy the ready-made proxy snippet for Caddy (with on-demand TLS, which asks the hub before issuing a certificate), `cloudflared`, Nginx or Tailscale Funnel. Funnel serves only the machine's own `*.ts.net` name, so use it as the share address rather than for custom domains.
3. **Check now**, which looks up the TXT record and fetches a small file over HTTPS through your proxy. Once live, adjust listener or share-link settings anytime from the collapsible **Public listener settings** panel at the bottom of the page.

From a terminal:

```sh
mxtp artifacts domains
mxtp artifacts domains add report.example.org --target q3-report
mxtp artifacts domains check report.example.org
mxtp artifacts domains attach report.example.org --target sales-chart
mxtp artifacts domains remove report.example.org
```

The hub's own address and the share address can't be added as custom domains.

## Routing and headers

Put an optional `mixtape-artifact.json` (or `sf.jsonc`) at the root of an upload to control how the site is served. Unknown keys and bad entries become warnings; the site still publishes.

```json
{
  "cleanUrls": true,
  "fallback": "index.html",
  "redirects": [
    { "from": "/old", "to": "/new", "status": 301 },
    { "from": "/blog/:slug", "to": "/posts/:slug" }
  ],
  "headers": [
    { "source": "/assets/*", "headers": { "Cache-Control": "public, max-age=3600" } }
  ],
  "listing": false,
  "meta": { "title": "Q3 report", "description": "Numbers for the quarter" }
}
```

| Key | What it does |
|---|---|
| `cleanUrls` | On by default: serves `about.html` at `/about` and redirects `/about.html` there. Set `false` to serve `.html` addresses as they are. |
| `fallback` | A page served when no file matches, such as `index.html` for a single-page app (`true` means `index.html`). |
| `redirects` | `from` → `to` rules. Patterns are exact paths, `:name` segments or a trailing `*`. |
| `headers` | Response headers by path. Only `Cache-Control`, `Content-Language`, `Link`, `X-Robots-Tag` and `Access-Control-Allow-Origin` are allowed; security headers are always the hub's. |
| `listing` | Off by default. `true` shows a file list for folders without an index page. |
| `meta` | The artifact's `title`, `description` and `favicon`. |

## Agents and Artifacts

While Artifacts is on, every paired machine also gets:

- **The `mixtape-artifacts` skill**, which tells agents how and when to publish.
- **A quiet nudge hook.** After an agent writes an `.html`, `.htm` or `.svg` file outside a git repository (or in the temp folder), a non-blocking `PostToolUse` hook reminds it to publish the page and give you the hub link instead of a file path. Inside git repositories it stays quiet. It always exits successfully and never runs anything it was sent.
- **A read-only copy** of every live and preview version under `~/.local/share/mixtape/artifacts/<slug>/`, so agents can read artifacts without the hub. Configure it in `client.toml`:

  ```toml
  [artifacts]
  mirror = true      # default
  max_mb = 2048      # default; the newest versions are kept when it is full
  ```

Agents have fewer powers than you:

- On a paired machine, `mxtp artifacts …` acts as the machine (an agent). Add `--as-owner` in an interactive terminal to use your CLI token instead.
- An agent may publish, promote a private artifact nobody else can see, and read and answer comments.
- An agent's publish to a public artifact, or to one with a live share link, always lands in **preview** for you to promote.
- An agent can't change who sees an artifact, create share links, manage domains, delete or restore, or turn Artifacts on or off.

See [For AI agents](/agents/#artifacts) for how agents should use it.

## Backups

Artifacts live in `<state_dir>/artifacts/` on the hub, not in git. Back them up with the hub's state folder.
