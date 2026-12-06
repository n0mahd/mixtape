---
name: mixtape-artifacts
description: Publish HTML pages, reports, diagrams and small static sites you make to the user's Mixtape hub as Artifacts, and give the user the hub link instead of a local file path. Use whenever you write an .html, .htm or .svg file meant for the user to look at, or they ask to share, publish or preview a page.
---

# Mixtape Artifacts

The user's Mixtape hub hosts pages you make as **Artifacts**: versioned, private by
default, viewable from any of their devices. A local file path is useless on their phone;
a hub link is not. When you make a page for the user to look at, publish it and give
them the link.

## When to publish

- A report, dashboard, diagram, prototype, slide page or small site the user will view
- The user asks to share, publish, preview or "put it somewhere I can open"
- Not for files that belong in the project's own source tree

## How

CLI (any shell on a paired machine):

    mixtaped artifacts publish <dir-or-file> --slug <slug> [--title "..."] [--message "..."]

- A folder becomes the site; `index.html` is its front page. A single `.html`, `.md` or
  `.zip` works too. `.git`, `.DS_Store` and `__MACOSX` are skipped.
- Only changed files upload. It prints the preview link, the live link and the version.

MCP (the `mixtape` server): `publish_artifact` with `slug`, `files`
(`[{path, content}]`, base64 with `encoding: "base64"` for binary), optional `title`,
`message`, `base_version` + `delete_paths` to change only some files of a version.

## Rules for pages

- Use **relative URLs** (`css/site.css`, `./img/a.png`), never `/abs` or `file://`. Every
  version is served under its own path.
- Put everything the page needs in the upload; no local paths, no secrets. A publish
  holding a key or token is refused.
- Slugs are lowercase letters, digits and `-`.

## The loop

1. Publish, then give the user the link it printed.
2. Read their feedback: `mixtaped artifacts comments <slug>` or `list_artifact_comments`.
3. Change the files and publish again to the same slug: a new version. Reply to the
   comment you addressed (`mixtaped artifacts reply` or `reply_artifact_comment`).
4. `promote` a preview version to live when the user says it is ready.

You can publish and promote **private** artifacts. Who can see an artifact, share links,
domains and deleting are the user's: point them to the hub's Artifacts page. A publish
to an artifact others can see lands as a preview for the user to promote.

A read-only copy of every live and preview version is on each paired machine under
`~/.local/share/mixtape/artifacts/<slug>/live`. Read it; never edit it.
