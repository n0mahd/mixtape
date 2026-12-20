#!/usr/bin/env node
// Build and verify the Mixtape documentation site (https://docs.mxtp.dev/).
// Zero external dependencies: uses only Node.js built-ins.
//
// Usage:
//   node docs/build.mjs          Build docs/public/ from docs/content/ and docs/assets/
//   node docs/build.mjs --check  Verify internal links, code parity (MCP tools & CLI nouns),
//                                and that docs/public/ is up to date (exits non-zero on drift)

import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const REPO_ROOT = path.resolve(__dirname, "..");
const CONTENT_DIR = path.join(__dirname, "content");
const ASSETS_DIR = path.join(__dirname, "assets");
const SITE_PUBLIC = path.join(REPO_ROOT, "site", "public");
const OUT_DIR = path.join(__dirname, "public");

const BASE_URL = "https://docs.mxtp.dev";
const SITE_URL = "https://mxtp.dev";
const GITHUB_URL = "https://github.com/n0mahd/mixtape";

const SECTION_ORDER = [
  "Start here",
  "Using Mixtape",
  "For AI agents",
  "Reference",
];

const SHARED_SITE_FILES = [
  "favicon.png",
  "apple-touch-icon.png",
  "logo-512.png",
  "mark.svg",
  "emblem.svg",
  "fonts/inter.woff2",
  "fonts/alfa-slab-one.woff2",
  "fonts/ibm-plex-mono-400.woff2",
  "fonts/LICENSES.md",
];

const CHECK_MODE = process.argv.includes("--check");

function escapeHtml(str) {
  return str
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;");
}

function escapeAttr(str) {
  return escapeHtml(str).replace(/'/g, "&#39;");
}

function slugify(text) {
  return text
    .toLowerCase()
    .replace(/`([^`]+)`/g, "$1")
    .replace(/<[^>]+>/g, "")
    .replace(/&[a-z0-9#]+;/gi, "")
    .replace(/[^a-z0-9\s-]/g, "")
    .trim()
    .replace(/\s+/g, "-")
    .replace(/-+/g, "-");
}

function parseFrontmatter(raw, filename) {
  const match = raw.match(/^---\r?\n([\s\S]*?)\r?\n---\r?\n?([\s\S]*)$/);
  if (!match) {
    throw new Error(`${filename}: missing YAML frontmatter (--- ... ---)`);
  }
  const meta = {};
  for (const line of match[1].split(/\r?\n/)) {
    if (!line.trim() || line.trim().startsWith("#")) continue;
    const idx = line.indexOf(":");
    if (idx === -1) continue;
    const key = line.slice(0, idx).trim();
    let val = line.slice(idx + 1).trim();
    if (
      (val.startsWith('"') && val.endsWith('"')) ||
      (val.startsWith("'") && val.endsWith("'"))
    ) {
      val = val.slice(1, -1);
    }
    meta[key] = val;
  }
  if (!meta.title || !meta.description || !meta.section) {
    throw new Error(
      `${filename}: frontmatter requires title, description, and section`
    );
  }
  return {
    meta: {
      title: meta.title,
      navTitle: meta.nav_title || meta.title,
      description: meta.description,
      section: meta.section,
      order: Number(meta.order ?? 99),
      stripe: meta.stripe || "",
    },
    body: match[2].trim(),
  };
}

function renderInline(text) {
  // Protect inline code spans first so markdown characters inside code aren't touched.
  const codeSpans = [];
  let s = text.replace(/`([^`]+)`/g, (_, code) => {
    const idx = codeSpans.length;
    codeSpans.push(`<code>${escapeHtml(code)}</code>`);
    return `\u0000CODE${idx}\u0000`;
  });

  // Escape raw HTML except explicit safe inline tags (<kbd>, <br>)
  s = escapeHtml(s);
  s = s.replace(/&lt;kbd&gt;(.*?)&lt;\/kbd&gt;/g, "<kbd>$1</kbd>");
  s = s.replace(/&lt;br\s*\/?&gt;/g, "<br>");

  // Markdown links: [label](url)
  s = s.replace(/\[([^\]]+)\]\(([^)\s]+)\)/g, (_, label, href) => {
    const cleanHref = href.replace(/&amp;/g, "&");
    const isExt = /^https?:\/\//i.test(cleanHref) && !cleanHref.startsWith(BASE_URL);
    const attrs = isExt ? ' target="_blank" rel="noopener"' : "";
    return `<a href="${escapeAttr(cleanHref)}"${attrs}>${label}</a>`;
  });

  // Bold, italic, strikethrough
  s = s.replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>");
  s = s.replace(/~~([^~]+)~~/g, "<del>$1</del>");
  s = s.replace(/(^|[\s(>])\*([^*\n]+)\*(?=[\s.,;:!?)]|$)/g, "$1<em>$2</em>");

  // Restore code spans
  s = s.replace(/\u0000CODE(\d+)\u0000/g, (_, idx) => codeSpans[Number(idx)]);
  return s;
}

function splitTableRow(line) {
  let trimmed = line.trim();
  if (trimmed.startsWith("|")) trimmed = trimmed.slice(1);
  if (trimmed.endsWith("|")) trimmed = trimmed.slice(0, -1);
  // Respect escaped pipes \|
  const cells = [];
  let cur = "";
  for (let i = 0; i < trimmed.length; i++) {
    if (trimmed[i] === "\\" && trimmed[i + 1] === "|") {
      cur += "|";
      i++;
    } else if (trimmed[i] === "|") {
      cells.push(cur.trim());
      cur = "";
    } else {
      cur += trimmed[i];
    }
  }
  cells.push(cur.trim());
  return cells;
}

function isTableSeparator(line) {
  return /^\s*\|?\s*:?-{3,}:?\s*(\|\s*:?-{3,}:?\s*)+\|?\s*$/.test(line);
}

function renderMarkdown(markdown) {
  const lines = markdown.replace(/\r\n/g, "\n").split("\n");
  const out = [];
  const toc = [];
  const usedIds = new Map();

  function uniqueId(text) {
    const base = slugify(text) || "section";
    const count = usedIds.get(base) || 0;
    usedIds.set(base, count + 1);
    return count === 0 ? base : `${base}-${count}`;
  }

  let i = 0;
  while (i < lines.length) {
    const line = lines[i];

    // Blank line
    if (!line.trim()) {
      i++;
      continue;
    }

    // Raw HTML block pass-through (used for card grids on overview page)
    if (/^<(div|section|details|summary|figure)\b/.test(line.trim())) {
      const htmlLines = [];
      while (i < lines.length && lines[i].trim() !== "") {
        htmlLines.push(lines[i]);
        i++;
      }
      out.push(htmlLines.join("\n"));
      continue;
    }

    // Fenced code block
    const fence = line.match(/^(`{3,})([a-zA-Z0-9_+-]*)\s*$/);
    if (fence) {
      const ticks = fence[1];
      const lang = fence[2] || "text";
      const codeLines = [];
      i++;
      while (i < lines.length && !lines[i].startsWith(ticks)) {
        codeLines.push(lines[i]);
        i++;
      }
      if (i < lines.length) i++;
      const label = lang === "sh" ? "shell" : lang;
      out.push(
        `<div class="code-block">` +
          `<div class="code-head"><span>${escapeHtml(label)}</span>` +
          `<button class="copy-btn" type="button" aria-label="Copy code">Copy</button></div>` +
          `<pre><code class="lang-${escapeAttr(lang)}">${escapeHtml(
            codeLines.join("\n")
          )}</code></pre></div>`
      );
      continue;
    }

    // Horizontal rule
    if (/^\s*(---+|\*\*\*+)\s*$/.test(line)) {
      out.push("<hr>");
      i++;
      continue;
    }

    // Headings (## to ####)
    const heading = line.match(/^(#{2,4})\s+(.+?)\s*#*\s*$/);
    if (heading) {
      const depth = heading[1].length;
      const rawText = heading[2].trim();
      const id = uniqueId(rawText);
      const plain = rawText.replace(/`([^`]+)`/g, "$1").replace(/\*\*([^*]+)\*\*/g, "$1");
      if (depth === 2 || depth === 3) {
        toc.push({ depth, id, text: plain });
      }
      const anchor =
        depth <= 3
          ? `<a class="heading-anchor" href="#${escapeAttr(id)}" aria-label="Link to ${escapeAttr(plain)}">#</a>`
          : "";
      out.push(`<h${depth} id="${escapeAttr(id)}">${renderInline(rawText)}${anchor}</h${depth}>`);
      i++;
      continue;
    }

    // Blockquote / GitHub-style Callout alert
    if (line.startsWith(">")) {
      const bqLines = [];
      while (i < lines.length && lines[i].startsWith(">")) {
        bqLines.push(lines[i].replace(/^>\s?/, ""));
        i++;
      }
      const alertMatch = bqLines[0]?.match(/^\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]\s*(.*)$/i);
      if (alertMatch) {
        const kind = alertMatch[1].toLowerCase();
        const rest = [alertMatch[2], ...bqLines.slice(1)].filter((l, idx) => idx > 0 || l.trim() !== "");
        const inner = renderMarkdown(rest.join("\n")).html;
        out.push(
          `<aside class="callout callout-${kind}" role="note">` +
            `<p class="callout-title">${escapeHtml(kind)}</p>${inner}</aside>`
        );
      } else {
        const inner = renderMarkdown(bqLines.join("\n")).html;
        out.push(`<blockquote>${inner}</blockquote>`);
      }
      continue;
    }

    // Pipe table
    if (line.includes("|") && i + 1 < lines.length && isTableSeparator(lines[i + 1])) {
      const headers = splitTableRow(line);
      i += 2;
      const rows = [];
      while (i < lines.length && lines[i].trim() && lines[i].includes("|")) {
        rows.push(splitTableRow(lines[i]));
        i++;
      }
      const thead = `<thead><tr>${headers.map((h) => `<th>${renderInline(h)}</th>`).join("")}</tr></thead>`;
      const tbody = `<tbody>${rows
        .map((r) => `<tr>${headers.map((_, idx) => `<td>${renderInline(r[idx] || "")}</td>`).join("")}</tr>`)
        .join("")}</tbody>`;
      out.push(`<div class="table-wrap"><table>${thead}${tbody}</table></div>`);
      continue;
    }

    // Unordered or ordered list (with 2-space nested sublist support)
    const listStart = line.match(/^(\s*)([-*]|\d+\.)\s+(.+)$/);
    if (listStart) {
      const isOrdered = /^\d+\./.test(listStart[2]);
      const startNum = isOrdered ? Number(listStart[2].slice(0, -1)) : 1;
      const tag = isOrdered ? "ol" : "ul";
      const openTag = isOrdered && startNum !== 1 ? `<ol start="${startNum}">` : `<${tag}>`;
      const baseIndent = listStart[1].length;
      const items = [];
      while (i < lines.length) {
        const m = lines[i].match(/^(\s*)([-*]|\d+\.)\s+(.+)$/);
        if (m && m[1].length === baseIndent && /^\d+\./.test(m[2]) === isOrdered) {
          const itemLines = [m[3]];
          i++;
          while (i < lines.length) {
            if (!lines[i].trim()) {
              // Check if next non-empty line is indented continuation
              if (i + 1 < lines.length && /^\s{2,}/.test(lines[i + 1])) {
                itemLines.push("");
                i++;
                continue;
              }
              break;
            }
            const nextList = lines[i].match(/^(\s*)([-*]|\d+\.)\s+/);
            if (nextList && nextList[1].length <= baseIndent) break;
            if (/^\s{2,}/.test(lines[i])) {
              itemLines.push(lines[i].replace(/^\s{2,3}/, ""));
              i++;
            } else {
              break;
            }
          }
          const rawItem = itemLines.join("\n").trim();
          // If the item contains sublists or multiple paragraphs/code blocks, render as block markdown
          if (/\n(\s*[-*]|\s*\d+\.|\s*```|\n)/.test(rawItem)) {
            items.push(`<li>${renderMarkdown(rawItem).html}</li>`);
          } else {
            items.push(`<li>${renderInline(rawItem.replace(/\n+/g, " "))}</li>`);
          }
        } else {
          break;
        }
      }
      out.push(`${openTag}${items.join("")}</${tag}>`);
      continue;
    }

    // Paragraph
    const paraLines = [];
    while (
      i < lines.length &&
      lines[i].trim() !== "" &&
      !/^(#{2,4})\s+/.test(lines[i]) &&
      !/^`{3,}/.test(lines[i]) &&
      !lines[i].startsWith(">") &&
      !/^\s*(---+|\*\*\*+)\s*$/.test(lines[i]) &&
      !/^\s*([-*]|\d+\.)\s+/.test(lines[i]) &&
      !/^<(div|section|details|summary|figure)\b/.test(lines[i].trim()) &&
      !(lines[i].includes("|") && i + 1 < lines.length && isTableSeparator(lines[i + 1]))
    ) {
      paraLines.push(lines[i].trim());
      i++;
    }
    if (paraLines.length > 0) {
      out.push(`<p>${renderInline(paraLines.join(" "))}</p>`);
    } else {
      i++;
    }
  }

  return { html: out.join("\n"), toc };
}

function stripMarkdownForSearch(md) {
  return md
    .replace(/```[\s\S]*?```/g, " ")
    .replace(/<[^>]+>/g, " ")
    .replace(/\[([^\]]+)\]\([^)]+\)/g, "$1")
    .replace(/[`*_~#>|]/g, " ")
    .replace(/\s+/g, " ")
    .trim();
}

function loadPages() {
  const files = fs
    .readdirSync(CONTENT_DIR)
    .filter((f) => f.endsWith(".md"))
    .sort();

  const pages = files.map((file) => {
    const slug = file.replace(/\.md$/, "");
    const raw = fs.readFileSync(path.join(CONTENT_DIR, file), "utf8");
    const { meta, body } = parseFrontmatter(raw, file);
    const url = slug === "index" ? "/" : `/${slug}/`;
    const mdUrl = slug === "index" ? "/index.md" : `/${slug}.md`;
    const { html, toc } = renderMarkdown(body);
    return {
      file,
      slug,
      url,
      mdUrl,
      ...meta,
      body,
      html,
      toc,
      ids: new Set(toc.map((t) => t.id)),
    };
  });

  pages.sort((a, b) => {
    const sa = SECTION_ORDER.indexOf(a.section);
    const sb = SECTION_ORDER.indexOf(b.section);
    const sCmp = (sa === -1 ? 99 : sa) - (sb === -1 ? 99 : sb);
    if (sCmp !== 0) return sCmp;
    if (a.order !== b.order) return a.order - b.order;
    return a.title.localeCompare(b.title);
  });

  return pages;
}

function renderRawMarkdown(page) {
  const cleanBody = page.body
    .replace(/<div class="card-grid[^"]*">[\s\S]*?<\/div>\n*/g, "")
    .trim();
  return `# ${page.title}\n\n> ${page.description}\n\nSource: ${BASE_URL}${page.url}\n\n${cleanBody}\n`;
}

function renderSidebar(pages, currentUrl) {
  const groups = new Map();
  for (const sec of SECTION_ORDER) groups.set(sec, []);
  for (const p of pages) {
    if (!groups.has(p.section)) groups.set(p.section, []);
    groups.get(p.section).push(p);
  }

  const sectionsHtml = [];
  for (const [sec, items] of groups.entries()) {
    if (!items.length) continue;
    const links = items
      .map((p) => {
        const cur = p.url === currentUrl ? ' aria-current="page"' : "";
        const dash = p.stripe
          ? `<span class="stripe-dash stripe-${escapeAttr(p.stripe)}" aria-hidden="true"></span>`
          : "";
        return `<li><a class="nav-link" href="${escapeAttr(p.url)}"${cur}>${dash}<span>${escapeHtml(
          p.navTitle
        )}</span></a></li>`;
      })
      .join("");
    sectionsHtml.push(
      `<div class="nav-group"><p class="nav-group-title">${escapeHtml(
        sec
      )}</p><ul class="nav-list">${links}</ul></div>`
    );
  }

  return `<div class="sidebar-mobile-head">
    <span>Navigation</span>
    <button class="key icon-key" type="button" id="drawer-close" aria-label="Close navigation"><svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8"/></svg></button>
  </div>
  ${sectionsHtml.join("")}
  <div class="sidebar-agent-box">
    <strong>For AI agents</strong>
    Fetch plain Markdown directly instead of scraping HTML.
    <div class="sidebar-agent-links">
      <a class="pill-link" href="/llms.txt">llms.txt</a>
      <a class="pill-link" href="/llms-full.txt">llms-full.txt</a>
    </div>
  </div>
  <div class="sidebar-mobile-extras">
    <p class="nav-group-title">Appearance</p>
    <div class="theme-switch theme-switch-full" role="group" aria-label="Theme">
      <button type="button" data-theme-set="system" aria-pressed="true">System</button>
      <button type="button" data-theme-set="light" aria-pressed="false">Light</button>
      <button type="button" data-theme-set="dark" aria-pressed="false">Dark</button>
    </div>
    <div class="sidebar-ext-links">
      <a class="key" href="${SITE_URL}/">mxtp.dev</a>
      <a class="key" href="${GITHUB_URL}" target="_blank" rel="noopener">GitHub</a>
    </div>
  </div>`;
}

function renderLayout({ page, pages, prev, next, bodyHtml, cssHref, jsHref, is404 = false }) {
  const fullTitle =
    page.slug === "index"
      ? "Mixtape Docs — Setup, Usage, CLI & Agent Reference"
      : `${page.title} — Mixtape Docs`;
  const canonical = is404 ? `${BASE_URL}/404.html` : `${BASE_URL}${page.url}`;

  const eyebrow = page.stripe
    ? `<span class="eyebrow"><span class="stripe-dash stripe-${escapeAttr(page.stripe)}" aria-hidden="true"></span>${escapeHtml(page.section)}</span>`
    : `<span class="eyebrow eyebrow-all">${escapeHtml(page.section)}</span>`;

  const pageActions = is404
    ? ""
    : `<div class="page-actions">
        <button class="key" type="button" id="copy-md-btn" data-md-url="${escapeAttr(page.mdUrl)}"><span>Copy Markdown</span></button>
        <a class="key" href="${escapeAttr(page.mdUrl)}">View .md</a>
      </div>`;

  const tocHtml =
    !is404 && page.toc.length > 0
      ? `<aside class="toc" aria-label="On this page">
          <p class="toc-title">On this page</p>
          <ul class="toc-list">${page.toc
            .map(
              (h) =>
                `<li><a class="toc-link depth-${h.depth}" href="#${escapeAttr(h.id)}">${escapeHtml(
                  h.text
                )}</a></li>`
            )
            .join("")}</ul>
        </aside>`
      : `<aside class="toc" aria-hidden="true"></aside>`;

  const pagerHtml =
    !is404 && (prev || next)
      ? `<nav class="pager" aria-label="Pagination">
          ${
            prev
              ? `<a class="pager-card prev" href="${escapeAttr(prev.url)}"><span class="pager-dir">← Previous</span><span class="pager-title">${escapeHtml(prev.navTitle)}</span></a>`
              : "<div></div>"
          }
          ${
            next
              ? `<a class="pager-card next" href="${escapeAttr(next.url)}"><span class="pager-dir">Next →</span><span class="pager-title">${escapeHtml(next.navTitle)}</span></a>`
              : ""
          }
        </nav>`
      : "";

  const mdAlt = is404
    ? ""
    : `<link rel="alternate" type="text/markdown" title="${escapeAttr(page.title)} (Markdown)" href="${BASE_URL}${escapeAttr(page.mdUrl)}">`;

  return `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>${escapeHtml(fullTitle)}</title>
<meta name="description" content="${escapeAttr(page.description)}">
<meta name="theme-color" content="#0D0C10">
<link rel="icon" type="image/png" href="/favicon.png">
<link rel="apple-touch-icon" href="/apple-touch-icon.png">
<link rel="canonical" href="${escapeAttr(canonical)}">
${mdAlt}
<meta property="og:type" content="website">
<meta property="og:site_name" content="Mixtape Docs">
<meta property="og:url" content="${escapeAttr(canonical)}">
<meta property="og:title" content="${escapeAttr(fullTitle)}">
<meta property="og:description" content="${escapeAttr(page.description)}">
<meta property="og:image" content="${BASE_URL}/logo-512.png">
<meta name="twitter:card" content="summary">
<link rel="preload" href="/fonts/inter.woff2" as="font" type="font/woff2" crossorigin>
<link rel="preload" href="/fonts/alfa-slab-one.woff2" as="font" type="font/woff2" crossorigin>
<link rel="preload" href="/fonts/ibm-plex-mono-400.woff2" as="font" type="font/woff2" crossorigin>
<link rel="stylesheet" href="/${escapeAttr(cssHref)}">
</head>
<body>
<a class="skip-link" href="#main">Skip to content</a>
<div class="stripe-trim" aria-hidden="true"></div>

<header class="topbar">
  <div class="topbar-inner">
    <button class="key icon-key menu-btn" type="button" id="menu-btn" aria-controls="sidebar" aria-expanded="false" aria-label="Open navigation"><svg viewBox="0 0 18 18" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" aria-hidden="true"><path d="M2.5 4.5h13M2.5 9h13M2.5 13.5h13"/></svg></button>
    <a class="brand" href="/" aria-label="Mixtape Docs home">
      <img src="/mark.svg" alt="" width="28" height="28">
      <span class="brand-word">MIXTAPE</span>
      <span class="brand-badge">DOCS</span>
    </a>
    <span class="nav-sep hide-md" aria-hidden="true"></span>
    <button class="key search-trigger" type="button" data-search-open aria-label="Search documentation">
      <span class="search-label"><svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" aria-hidden="true"><circle cx="7" cy="7" r="4.6"/><path d="M10.6 10.6L14 14"/></svg><span class="search-text">Search docs…</span></span>
      <kbd>/</kbd>
    </button>
    <div class="topbar-right">
      <a class="key hide-md" href="/llms.txt">llms.txt</a>
      <a class="key hide-md" href="${SITE_URL}/">mxtp.dev</a>
      <a class="key hide-md" href="${GITHUB_URL}" target="_blank" rel="noopener">GitHub</a>
      <div class="theme-switch" role="group" aria-label="Theme">
        <button type="button" data-theme-set="system" aria-pressed="true">System</button>
        <button type="button" data-theme-set="light" aria-pressed="false">Light</button>
        <button type="button" data-theme-set="dark" aria-pressed="false">Dark</button>
      </div>
    </div>
  </div>
</header>

<div class="drawer-backdrop" id="drawer-backdrop" hidden></div>

<div class="shell">
  <nav class="sidebar" id="sidebar" aria-label="Documentation">
    ${renderSidebar(pages, is404 ? "" : page.url)}
  </nav>

  <main class="main" id="main">
    <article class="sheet">
      <header class="sheet-head">
        <div class="sheet-head-top">
          ${eyebrow}
          ${pageActions}
        </div>
        <h1 class="page-title">${escapeHtml(page.title)}</h1>
        <p class="page-lede">${escapeHtml(page.description)}</p>
      </header>
      <div class="prose">
        ${bodyHtml}
      </div>
    </article>
    ${pagerHtml}
    <footer class="site-footer">
      <span>Mixtape · Open source under MIT · <a href="${SITE_URL}/">mxtp.dev</a> · <a href="${GITHUB_URL}" target="_blank" rel="noopener">GitHub</a></span>
      <span>Agent index: <a href="/llms.txt">/llms.txt</a> · <a href="/llms-full.txt">/llms-full.txt</a></span>
    </footer>
  </main>

  ${tocHtml}
</div>

<div class="search-backdrop" id="search-backdrop" hidden>
  <div class="search-dialog" role="dialog" aria-modal="true" aria-label="Search documentation">
    <div class="search-input-row">
      <input type="search" id="search-input" placeholder="Search guides, CLI commands, MCP tools, agents…" autocomplete="off" spellcheck="false">
      <button class="key" type="button" id="search-close" aria-label="Close search">Esc</button>
    </div>
    <ul class="search-results" id="search-results" role="listbox"></ul>
  </div>
</div>

<script src="/${escapeAttr(jsHref)}" defer></script>
</body>
</html>
`;
}

function buildFiles(pages) {
  // Map of relative path under docs/public/ -> Buffer
  const files = new Map();

  // Copy shared assets from site/public/
  for (const rel of SHARED_SITE_FILES) {
    const src = path.join(SITE_PUBLIC, rel);
    if (!fs.existsSync(src)) {
      throw new Error(`Missing shared site asset: ${src}`);
    }
    files.set(rel, fs.readFileSync(src));
  }

  // Content-hashed docs CSS & JS so browser and Cloudflare caches never serve stale assets
  const cssBuf = fs.readFileSync(path.join(ASSETS_DIR, "docs.css"));
  const jsBuf = fs.readFileSync(path.join(ASSETS_DIR, "docs.js"));
  const cssHash = crypto.createHash("sha256").update(cssBuf).digest("hex").slice(0, 8);
  const jsHash = crypto.createHash("sha256").update(jsBuf).digest("hex").slice(0, 8);
  const cssHref = `docs.${cssHash}.css`;
  const jsHref = `docs.${jsHash}.js`;
  files.set(cssHref, cssBuf);
  files.set(jsHref, jsBuf);

  // HTML + raw Markdown pages
  for (let i = 0; i < pages.length; i++) {
    const page = pages[i];
    const prev = i > 0 ? pages[i - 1] : null;
    const next = i + 1 < pages.length ? pages[i + 1] : null;
    const html = renderLayout({ page, pages, prev, next, bodyHtml: page.html, cssHref, jsHref });
    const htmlPath = page.slug === "index" ? "index.html" : `${page.slug}/index.html`;
    files.set(htmlPath, Buffer.from(html, "utf8"));

    const md = renderRawMarkdown(page);
    const mdPath = page.slug === "index" ? "index.md" : `${page.slug}.md`;
    files.set(mdPath, Buffer.from(md, "utf8"));
  }

  // 404 page
  const notFoundPage = {
    slug: "404",
    url: "/404.html",
    mdUrl: "",
    title: "Page not found",
    navTitle: "Not found",
    description: "That documentation page does not exist.",
    section: "Mixtape Docs",
    stripe: "",
    toc: [],
  };
  files.set(
    "404.html",
    Buffer.from(
      renderLayout({
        page: notFoundPage,
        pages,
        prev: null,
        next: null,
        bodyHtml: `<p>Try the <a href="/">documentation home</a>, open search with <kbd>/</kbd>, or fetch <a href="/llms.txt">/llms.txt</a> for the full page list.</p>`,
        cssHref,
        jsHref,
        is404: true,
      }),
      "utf8"
    )
  );

  // llms.txt
  const llmsLines = [
    "# Mixtape",
    "",
    "> Self-hosted git hub for your AI agents' skills, instructions, memory, hooks, and MCP servers. Passkey-signed updates, written to each agent's own files.",
    "",
    "Mixtape runs as a single binary (`mxtp`): a private web hub (`mxtp hub`) over Tailscale on Linux and a lightweight client (`mxtp`) on each Linux or macOS machine. Every edit is a git commit; agents can read and update the setup through the built-in `mixtape` MCP server or the `mxtp` CLI.",
    "",
    `- Full documentation in one file: ${BASE_URL}/llms-full.txt`,
    `- Landing page: ${SITE_URL}/`,
    `- Source repository: ${GITHUB_URL}`,
    "",
  ];
  for (const sec of SECTION_ORDER) {
    const secPages = pages.filter((p) => p.section === sec);
    if (!secPages.length) continue;
    llmsLines.push(`## ${sec}`, "");
    for (const p of secPages) {
      llmsLines.push(`- [${p.title}](${BASE_URL}${p.mdUrl}): ${p.description}`);
    }
    llmsLines.push("");
  }
  files.set("llms.txt", Buffer.from(llmsLines.join("\n"), "utf8"));

  // llms-full.txt
  const fullParts = [
    "# Mixtape Documentation (Complete)",
    "",
    `Canonical URL: ${BASE_URL}/`,
    `Index: ${BASE_URL}/llms.txt`,
    "",
  ];
  for (const p of pages) {
    fullParts.push("---", "", renderRawMarkdown(p).trim(), "");
  }
  files.set("llms-full.txt", Buffer.from(fullParts.join("\n"), "utf8"));

  // search-index.json
  const searchIndex = pages.map((p) => ({
    title: p.title,
    section: p.section,
    url: p.url,
    description: p.description,
    headings: p.toc.map((h) => h.text),
    body: stripMarkdownForSearch(p.body).slice(0, 6000),
  }));
  files.set("search-index.json", Buffer.from(JSON.stringify(searchIndex, null, 2) + "\n", "utf8"));

  // sitemap.xml
  const sitemapUrls = pages
    .map((p) => `  <url><loc>${BASE_URL}${p.url}</loc></url>`)
    .join("\n");
  files.set(
    "sitemap.xml",
    Buffer.from(
      `<?xml version="1.0" encoding="UTF-8"?>\n<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">\n${sitemapUrls}\n</urlset>\n`,
      "utf8"
    )
  );

  // robots.txt
  files.set(
    "robots.txt",
    Buffer.from(`User-agent: *\nAllow: /\n\nSitemap: ${BASE_URL}/sitemap.xml\n`, "utf8")
  );

  return files;
}

function collectDiskFiles(dir, prefix = "") {
  const out = new Map();
  if (!fs.existsSync(dir)) return out;
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const rel = prefix ? `${prefix}/${entry.name}` : entry.name;
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      for (const [k, v] of collectDiskFiles(full, rel)) out.set(k, v);
    } else if (entry.isFile()) {
      out.set(rel, fs.readFileSync(full));
    }
  }
  return out;
}

function verifyLinks(pages, generatedFiles) {
  const errors = [];
  const pagesByUrl = new Map(pages.map((p) => [p.url, p]));

  for (const page of pages) {
    // Find markdown links in body (ignoring code blocks)
    const noCode = page.body.replace(/```[\s\S]*?```/g, "");
    const re = /\[[^\]]+\]\(([^)\s]+)\)|href="([^"]+)"/g;
    let m;
    while ((m = re.exec(noCode)) !== null) {
      const href = m[1] || m[2];
      if (!href || /^(https?:|mailto:|tel:)/i.test(href)) continue;

      if (href.startsWith("#")) {
        const anchor = href.slice(1);
        if (!page.ids.has(anchor)) {
          errors.push(`${page.file}: broken anchor ${href}`);
        }
        continue;
      }

      if (href.startsWith("/")) {
        const [rawPath, anchor] = href.split("#");
        if (pagesByUrl.has(rawPath)) {
          if (anchor && !pagesByUrl.get(rawPath).ids.has(anchor)) {
            errors.push(`${page.file}: broken anchor ${href}`);
          }
          continue;
        }
        const relFile = rawPath.replace(/^\//, "");
        if (!generatedFiles.has(relFile)) {
          errors.push(`${page.file}: broken internal link ${href}`);
        }
      }
    }
  }
  return errors;
}

function verifyCodeParity(pages) {
  const errors = [];

  // 1. Every MCP tool declared in internal/hubapi/core_mcp_schema.go (base, artifacts, subagents)
  //    must be documented in mcp-tools.md.
  const mcpSchemaPath = path.join(REPO_ROOT, "internal/hubapi/core_mcp_schema.go");
  const mcpPage = pages.find((p) => p.slug === "mcp-tools");
  if (!mcpPage) {
    errors.push("Missing docs/content/mcp-tools.md");
  } else if (!fs.existsSync(mcpSchemaPath)) {
    errors.push("internal/hubapi/core_mcp_schema.go is missing (update docs/build.mjs)");
  } else {
    const src = fs.readFileSync(mcpSchemaPath, "utf8");
    const tools = [...src.matchAll(/^\s*Name:\s*"([a-z0-9_]+)",/gm)].map((m) => m[1]);
    if (tools.length === 0) {
      errors.push("internal/hubapi/core_mcp_schema.go yielded 0 MCP tools (check parser in docs/build.mjs)");
    }
    for (const toolName of tools) {
      if (!mcpPage.body.includes(`\`${toolName}\``)) {
        errors.push(`docs/content/mcp-tools.md is missing MCP tool \`${toolName}\` from internal/hubapi/core_mcp_schema.go`);
      }
    }
  }

  // 2. Every CLI noun in internal/client/admin.go (AdminNouns) must be documented in cli.md.
  const cliAdminPath = path.join(REPO_ROOT, "internal/client/admin.go");
  const cliPage = pages.find((p) => p.slug === "cli");
  if (!cliPage) {
    errors.push("Missing docs/content/cli.md");
  } else if (!fs.existsSync(cliAdminPath)) {
    errors.push("internal/client/admin.go is missing (update docs/build.mjs)");
  } else {
    const src = fs.readFileSync(cliAdminPath, "utf8");
    const nounsMatch = src.match(/var\s+AdminNouns\s*=\s*\[\]string\{([\s\S]*?)\}/);
    if (!nounsMatch) {
      errors.push("internal/client/admin.go is missing AdminNouns slice (check parser in docs/build.mjs)");
    } else {
      const nouns = [...nounsMatch[1].matchAll(/"([a-z-]+)"/g)].map((m) => m[1]);
      if (nouns.length === 0) {
        errors.push("internal/client/admin.go AdminNouns yielded 0 nouns");
      }
      for (const noun of nouns) {
        if (!cliPage.body.includes(`mxtp ${noun}`)) {
          errors.push(`docs/content/cli.md is missing CLI command group \`mxtp ${noun}\``);
        }
      }
    }
  }

  return errors;
}

function writeBuild(files) {
  fs.rmSync(OUT_DIR, { recursive: true, force: true });
  for (const [rel, buf] of files.entries()) {
    const dest = path.join(OUT_DIR, rel);
    fs.mkdirSync(path.dirname(dest), { recursive: true });
    fs.writeFileSync(dest, buf);
  }
}

function main() {
  const pages = loadPages();
  const generated = buildFiles(pages);
  const errors = [
    ...verifyLinks(pages, generated),
    ...verifyCodeParity(pages),
  ];

  if (CHECK_MODE) {
    const onDisk = collectDiskFiles(OUT_DIR);
    for (const [rel, buf] of generated.entries()) {
      const cur = onDisk.get(rel);
      if (!cur) {
        errors.push(`docs/public/${rel}: missing (run \`node docs/build.mjs\`)`);
      } else if (!cur.equals(buf)) {
        errors.push(`docs/public/${rel}: out of date (run \`node docs/build.mjs\`)`);
      }
    }
    for (const rel of onDisk.keys()) {
      if (!generated.has(rel)) {
        errors.push(`docs/public/${rel}: stale orphan file (run \`node docs/build.mjs\`)`);
      }
    }

    if (errors.length > 0) {
      console.error("Mixtape docs check failed:");
      for (const e of errors) console.error(`  - ${e}`);
      process.exit(1);
    }
    console.log(
      `Mixtape docs check passed: ${pages.length} pages, ${generated.size} generated files, links & code parity verified.`
    );
    return;
  }

  if (errors.length > 0) {
    console.error("Mixtape docs build warnings/errors:");
    for (const e of errors) console.error(`  - ${e}`);
    process.exit(1);
  }

  writeBuild(generated);
  console.log(
    `Built Mixtape docs: ${pages.length} pages -> docs/public/ (${generated.size} files, including llms.txt & llms-full.txt).`
  );
}

main();
