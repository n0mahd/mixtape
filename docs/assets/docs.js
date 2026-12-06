/* Mixtape Docs client script: theme switch, copy buttons, Copy as Markdown,
   instant search (/ or Cmd+K), mobile sidebar drawer, TOC scroll-spy. */
(function () {
  "use strict";
  var d = document, root = d.documentElement;

  /* Theme switch (System / Light / Dark), matching Mixtape hub behavior */
  var themeKey = "mixtape-docs-theme";
  var themeBtns = Array.prototype.slice.call(d.querySelectorAll("[data-theme-set]"));
  function applyTheme(mode) {
    if (mode === "light" || mode === "dark") {
      root.setAttribute("data-theme", mode);
    } else {
      root.removeAttribute("data-theme");
      mode = "system";
    }
    themeBtns.forEach(function (b) {
      b.setAttribute("aria-pressed", b.getAttribute("data-theme-set") === mode ? "true" : "false");
    });
  }
  var savedTheme = "system";
  try { savedTheme = localStorage.getItem(themeKey) || "system"; } catch (e) {}
  applyTheme(savedTheme);
  themeBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var mode = btn.getAttribute("data-theme-set") || "system";
      try {
        if (mode === "system") localStorage.removeItem(themeKey);
        else localStorage.setItem(themeKey, mode);
      } catch (e) {}
      applyTheme(mode);
    });
  });

  /* Mobile sidebar drawer */
  var menuBtn = d.getElementById("menu-btn");
  var sidebar = d.getElementById("sidebar");
  var drawerClose = d.getElementById("drawer-close");
  var drawerBackdrop = d.getElementById("drawer-backdrop");
  function setDrawer(open) {
    if (!sidebar || !menuBtn) return;
    sidebar.classList.toggle("open", open);
    d.body.classList.toggle("drawer-open", open);
    menuBtn.setAttribute("aria-expanded", open ? "true" : "false");
    if (drawerBackdrop) drawerBackdrop.hidden = !open;
  }
  if (menuBtn && sidebar) {
    menuBtn.addEventListener("click", function () {
      setDrawer(!sidebar.classList.contains("open"));
    });
    if (drawerClose) drawerClose.addEventListener("click", function () { setDrawer(false); });
    if (drawerBackdrop) drawerBackdrop.addEventListener("click", function () { setDrawer(false); });
    d.addEventListener("keydown", function (ev) {
      if (ev.key === "Escape" && sidebar.classList.contains("open")) setDrawer(false);
    });
  }

  /* Code block copy buttons */
  Array.prototype.slice.call(d.querySelectorAll(".copy-btn")).forEach(function (btn) {
    btn.addEventListener("click", function () {
      var pre = btn.closest(".code-block") && btn.closest(".code-block").querySelector("pre code");
      if (!pre || !navigator.clipboard) return;
      navigator.clipboard.writeText(pre.textContent || "").then(function () {
        var orig = btn.textContent;
        btn.textContent = "Copied";
        btn.setAttribute("data-copied", "true");
        setTimeout(function () {
          btn.textContent = orig;
          btn.removeAttribute("data-copied");
        }, 1600);
      }).catch(function () {});
    });
  });

  /* Copy page as Markdown */
  var copyMdBtn = d.getElementById("copy-md-btn");
  if (copyMdBtn) {
    copyMdBtn.addEventListener("click", function () {
      var mdUrl = copyMdBtn.getAttribute("data-md-url");
      if (!mdUrl || !navigator.clipboard) return;
      var label = copyMdBtn.querySelector("span");
      fetch(mdUrl).then(function (r) { return r.ok ? r.text() : Promise.reject(); }).then(function (txt) {
        return navigator.clipboard.writeText(txt);
      }).then(function () {
        if (label) label.textContent = "Copied Markdown";
        setTimeout(function () { if (label) label.textContent = "Copy Markdown"; }, 1800);
      }).catch(function () {});
    });
  }

  /* TOC active heading scroll-spy */
  var tocLinks = Array.prototype.slice.call(d.querySelectorAll(".toc-link"));
  if (tocLinks.length > 0 && "IntersectionObserver" in window) {
    var headings = tocLinks.map(function (a) {
      var id = (a.getAttribute("href") || "").slice(1);
      return id ? d.getElementById(id) : null;
    }).filter(Boolean);
    var activeId = "";
    function setActive(id) {
      if (!id || id === activeId) return;
      activeId = id;
      tocLinks.forEach(function (a) {
        a.classList.toggle("active", a.getAttribute("href") === "#" + id);
      });
    }
    var obs = new IntersectionObserver(function (entries) {
      entries.forEach(function (e) {
        if (e.isIntersecting) setActive(e.target.id);
      });
    }, { rootMargin: "-76px 0px -70% 0px", threshold: 0 });
    headings.forEach(function (h) { obs.observe(h); });
  }

  /* Instant search modal */
  var backdrop = d.getElementById("search-backdrop");
  var input = d.getElementById("search-input");
  var list = d.getElementById("search-results");
  var searchClose = d.getElementById("search-close");
  var triggers = Array.prototype.slice.call(d.querySelectorAll("[data-search-open]"));
  var indexPromise = null;
  var selected = -1;

  function loadIndex() {
    if (!indexPromise) {
      indexPromise = fetch("/search-index.json").then(function (r) {
        return r.ok ? r.json() : [];
      }).catch(function () { return []; });
    }
    return indexPromise;
  }

  function openSearch() {
    if (!backdrop || !input) return;
    backdrop.hidden = false;
    input.value = "";
    renderResults([]);
    input.focus();
    loadIndex().then(function (docs) { renderResults(docs.slice(0, 8)); });
  }

  function closeSearch() {
    if (!backdrop) return;
    backdrop.hidden = true;
    selected = -1;
  }

  function renderResults(items) {
    if (!list) return;
    list.textContent = "";
    selected = items.length ? 0 : -1;
    if (!items.length) {
      var li = d.createElement("li");
      li.className = "search-empty";
      li.textContent = input && input.value.trim() ? "No matching docs found." : "Type to search guides, CLI commands, MCP tools, or agents.";
      list.appendChild(li);
      return;
    }
    items.forEach(function (item, idx) {
      var li = d.createElement("li");
      var a = d.createElement("a");
      a.className = "search-result";
      a.href = item.url;
      a.setAttribute("aria-selected", idx === 0 ? "true" : "false");
      var top = d.createElement("div");
      top.className = "search-result-top";
      var strong = d.createElement("strong");
      strong.textContent = item.title;
      var small = d.createElement("small");
      small.textContent = item.section;
      top.appendChild(strong);
      top.appendChild(small);
      var p = d.createElement("p");
      p.textContent = item.snippet;
      a.appendChild(top);
      a.appendChild(p);
      a.addEventListener("click", closeSearch);
      li.appendChild(a);
      list.appendChild(li);
    });
  }

  function search(q, docs) {
    var terms = q.toLowerCase().trim().split(/\s+/).filter(Boolean);
    if (!terms.length) return docs.slice(0, 8);
    var scored = [];
    docs.forEach(function (doc) {
      var titleL = doc.title.toLowerCase();
      var secL = doc.section.toLowerCase();
      var headsL = (doc.headings || []).join(" ").toLowerCase();
      var bodyL = (doc.body || "").toLowerCase();
      var score = 0;
      for (var i = 0; i < terms.length; i++) {
        var t = terms[i];
        var hit = false;
        if (titleL.indexOf(t) !== -1) { score += 12; hit = true; }
        if (headsL.indexOf(t) !== -1) { score += 6; hit = true; }
        if (secL.indexOf(t) !== -1) { score += 4; hit = true; }
        if (bodyL.indexOf(t) !== -1) { score += 2; hit = true; }
        if (!hit) return;
      }
      var snippet = doc.description;
      var pos = bodyL.indexOf(terms[0]);
      if (pos !== -1) {
        var start = Math.max(0, pos - 48);
        var end = Math.min(doc.body.length, pos + 110);
        snippet = (start > 0 ? "…" : "") + doc.body.slice(start, end).trim() + (end < doc.body.length ? "…" : "");
      }
      scored.push({ score: score, url: doc.url, title: doc.title, section: doc.section, snippet: snippet });
    });
    scored.sort(function (a, b) { return b.score - a.score; });
    return scored.slice(0, 10);
  }

  triggers.forEach(function (t) { t.addEventListener("click", openSearch); });

  if (searchClose) {
    searchClose.addEventListener("click", closeSearch);
  }
  if (backdrop) {
    backdrop.addEventListener("click", function (ev) {
      if (ev.target === backdrop) closeSearch();
    });
  }

  if (input) {
    input.addEventListener("input", function () {
      var q = input.value;
      loadIndex().then(function (docs) { renderResults(search(q, docs)); });
    });
    input.addEventListener("keydown", function (ev) {
      var links = list ? Array.prototype.slice.call(list.querySelectorAll(".search-result")) : [];
      if (ev.key === "Escape") { closeSearch(); return; }
      if (!links.length) return;
      if (ev.key === "ArrowDown") {
        ev.preventDefault();
        selected = (selected + 1) % links.length;
      } else if (ev.key === "ArrowUp") {
        ev.preventDefault();
        selected = (selected - 1 + links.length) % links.length;
      } else if (ev.key === "Enter" && selected >= 0 && links[selected]) {
        ev.preventDefault();
        window.location.href = links[selected].getAttribute("href");
        closeSearch();
        return;
      } else {
        return;
      }
      links.forEach(function (a, idx) {
        a.setAttribute("aria-selected", idx === selected ? "true" : "false");
        if (idx === selected) a.scrollIntoView({ block: "nearest" });
      });
    });
  }

  d.addEventListener("keydown", function (ev) {
    var tag = ev.target && ev.target.tagName;
    var typing = tag === "INPUT" || tag === "TEXTAREA" || (ev.target && ev.target.isContentEditable);
    if ((ev.metaKey || ev.ctrlKey) && ev.key.toLowerCase() === "k") {
      ev.preventDefault();
      if (backdrop && !backdrop.hidden) closeSearch();
      else openSearch();
    } else if (!typing && ev.key === "/" && !ev.metaKey && !ev.ctrlKey && !ev.altKey) {
      ev.preventDefault();
      openSearch();
    } else if (ev.key === "Escape" && backdrop && !backdrop.hidden) {
      closeSearch();
    }
  });
})();
