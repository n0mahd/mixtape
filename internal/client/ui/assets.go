package ui

import (
	"embed"
	"html/template"
	"net/http"
	"path"
	"strings"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed favicon.png
var faviconPNG []byte

// ViewTemplates holds the 10 embedded html/template views for Local Mixtape.
var ViewTemplates = []string{
	"base.html",
	"machine.html",
	"message.html",
	"next.html",
	"off.html",
	"projects.html",
	"project_skill.html",
	"proposals.html",
	"proposals_hub.html",
	"switch_row.html",
}

const localCSS = `
:root { color-scheme: light dark; --bg: #faf9f6; --fg: #1c1b19; --muted: #66635c; --line: #e2dfd7; --card: #ffffff; --accent: #c85a17; --danger: #b42318; }
@media (prefers-color-scheme: dark) {
  :root { --bg: #151412; --fg: #edeae3; --muted: #9e998e; --line: #2b2925; --card: #1d1c19; --accent: #e07b39; --danger: #f97066; }
}
* { box-sizing: border-box; }
body { margin: 0; font-family: system-ui, -apple-system, sans-serif; background: var(--bg); color: var(--fg); line-height: 1.5; }
.shell { display: grid; grid-template-columns: 220px 1fr; min-height: 100vh; }
.rail { border-right: 1px solid var(--line); padding: 1.25rem 1rem; display: flex; flex-direction: column; gap: 1rem; }
.brand { font-weight: 700; letter-spacing: 0.04em; text-transform: uppercase; font-size: 0.9rem; }
.nav { display: flex; flex-direction: column; gap: 0.25rem; }
.nav a { color: var(--fg); text-decoration: none; padding: 0.45rem 0.65rem; border-radius: 6px; font-size: 0.92rem; }
.nav a.active, .nav a:hover { background: var(--line); }
.rail-foot { margin-top: auto; font-size: 0.8rem; color: var(--muted); word-break: break-all; }
.main { padding: 1.75rem 2rem; max-width: 960px; }
.masthead { margin-bottom: 1rem; }
.running { display: flex; justify-content: space-between; font-size: 0.82rem; color: var(--muted); margin-bottom: 0.35rem; }
.section { margin-bottom: 1.5rem; }
.section-head { display: flex; align-items: baseline; gap: 0.5rem; }
.count { font-size: 0.85rem; color: var(--muted); }
.rows { list-style: none; padding: 0; margin: 0; background: var(--card); border: 1px solid var(--line); border-radius: 8px; }
.rows > li { border-bottom: 1px solid var(--line); }
.rows > li:last-child { border-bottom: none; }
details.row { display: block; padding: 0; border-bottom: none; }
details.row > summary { display: flex; align-items: center; justify-content: space-between; gap: 1rem; padding: 0.65rem 0.9rem; cursor: pointer; list-style: none; }
.drawer { padding: 0.5rem 0.9rem 0.85rem; border-top: 1px solid var(--line); }
.list-plain { list-style: none; padding: 0; margin: 0.35rem 0; }
.mono { font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.85rem; }
h1 { margin: 0 0 0.75rem; font-size: 1.45rem; }
h2 { margin: 1.5rem 0 0.5rem; font-size: 1.05rem; color: var(--muted); text-transform: uppercase; letter-spacing: 0.04em; }
.card { background: var(--card); border: 1px solid var(--line); border-radius: 8px; padding: 1rem 1.15rem; margin-bottom: 0.85rem; }
.notice { background: var(--card); border-left: 3px solid var(--accent); padding: 0.65rem 0.9rem; margin-bottom: 1rem; border-radius: 4px; }
.flag { color: var(--danger); font-weight: 600; }
.muted { color: var(--muted); font-size: 0.88rem; }
.row { display: flex; align-items: center; justify-content: space-between; gap: 1rem; padding: 0.55rem 0; border-bottom: 1px solid var(--line); }
.row:last-child { border-bottom: none; }
button, .btn { background: var(--accent); color: #fff; border: none; border-radius: 6px; padding: 0.45rem 0.85rem; cursor: pointer; font-size: 0.88rem; text-decoration: none; display: inline-block; }
button.secondary { background: transparent; color: var(--fg); border: 1px solid var(--line); }
textarea { width: 100%; min-height: 320px; font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.9rem; padding: 0.75rem; background: var(--bg); color: var(--fg); border: 1px solid var(--line); border-radius: 6px; }
@media (max-width: 720px) { .shell { grid-template-columns: 1fr; } .rail { border-right: none; border-bottom: 1px solid var(--line); } }
`

// Safe, zero-innerHTML progressive enhancement script for data-load fragments.
const localJS = `
(function () {
  "use strict";
  document.addEventListener("DOMContentLoaded", function () {
    var nodes = document.querySelectorAll("[data-load]");
    nodes.forEach(function (el) {
      var src = el.getAttribute("data-load");
      if (!src || src.charAt(0) !== "/") return;
      fetch(src, { credentials: "same-origin" })
        .then(function (r) { return r.ok ? r.text() : Promise.reject(r.status); })
        .then(function (html) {
          var doc = new DOMParser().parseFromString(html, "text/html");
          var frag = document.createDocumentFragment();
          Array.from(doc.body.childNodes).forEach(function (n) {
            if (n.nodeName !== "SCRIPT") frag.appendChild(document.importNode(n, true));
          });
          el.replaceChildren(frag);
        })
        .catch(function () {
          el.textContent = "Could not load live hub status.";
        });
    });
  });
})();
`

func serveStatic(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(path.Clean(r.URL.Path), "/static/")
	switch name {
	case "local.css":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		if _, err := w.Write([]byte(localCSS)); err != nil {
			_ = err
		}
	case "local.js":
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		if _, err := w.Write([]byte(localJS)); err != nil {
			_ = err
		}
	case "favicon.png":
		w.Header().Set("Content-Type", "image/png")
		if _, err := w.Write(faviconPNG); err != nil {
			_ = err
		}
	default:
		http.Error(w, "Not found.", http.StatusNotFound)
	}
}

func loadTemplates() (map[string]*template.Template, error) {
	pages := []string{
		"machine.html",
		"message.html",
		"off.html",
		"projects.html",
		"project_skill.html",
		"proposals.html",
	}
	fragments := []string{
		"next.html",
		"proposals_hub.html",
	}
	compiled := make(map[string]*template.Template, len(pages)+len(fragments))
	for _, p := range pages {
		t, err := template.ParseFS(templateFS, "templates/base.html", "templates/switch_row.html", "templates/"+p)
		if err != nil {
			return nil, err
		}
		compiled[p] = t
	}
	for _, f := range fragments {
		t, err := template.ParseFS(templateFS, "templates/"+f)
		if err != nil {
			return nil, err
		}
		compiled[f] = t
	}
	return compiled, nil
}
