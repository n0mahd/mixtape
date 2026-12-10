/* Shared site script: zero-FOUC theme init, light/dark toggle, and [data-copy] buttons.
   Load synchronously before site.css in <head> so the saved theme applies before first paint. */
(function () {
  "use strict";
  var KEY = "mxtp-theme";
  var INTERNAL = /^(\/|\.\/|\.\.\/|\/download\/|\.\/download\/)(?:\?theme=(?:dark|light))?(#.*)?$/;
  var root = document.documentElement;
  var canStore = (function () {
    try { var k = "__mxtp_t__"; localStorage.setItem(k, "1"); localStorage.removeItem(k); return true; }
    catch (e) { return false; }
  })();

  function stored() {
    if (!canStore) return null;
    try { var v = localStorage.getItem(KEY); return (v === "dark" || v === "light") ? v : null; }
    catch (e) { return null; }
  }
  function fromQuery() {
    try { var q = new URLSearchParams(location.search).get("theme"); return (q === "dark" || q === "light") ? q : null; }
    catch (e) { return null; }
  }
  function saved() { return stored() || fromQuery(); }
  function current() { return root.dataset.theme === "light" ? "light" : "dark"; }
  function syncLinks(theme) {
    if (canStore) return;
    var links = document.querySelectorAll("a[href]");
    for (var i = 0; i < links.length; i++) {
      var a = links[i], raw = a.getAttribute("href");
      var m = raw && INTERNAL.exec(raw);
      if (m) a.setAttribute("href", m[1] + "?theme=" + theme + (m[2] || ""));
    }
  }

  var explicit = !!saved();
  var btn = null;

  function apply(theme, persist, notify) {
    root.dataset.theme = theme;
    var meta = document.querySelector('meta[name="theme-color"]');
    if (meta) meta.setAttribute("content", theme === "dark" ? "#0D0C10" : "#F5F2EB");
    if (btn) {
      var isDark = theme === "dark";
      var lbl = isDark ? "Switch to light theme" : "Switch to dark theme";
      btn.setAttribute("aria-pressed", String(isDark));
      btn.setAttribute("aria-label", lbl);
      btn.setAttribute("title", lbl);
    }
    if (persist) {
      explicit = true;
      if (canStore) { try { localStorage.setItem(KEY, theme); } catch (e) {} }
    }
    if (!canStore && explicit && document.readyState !== "loading") syncLinks(theme);
    if (notify) {
      try { window.dispatchEvent(new CustomEvent("mxtp-theme-change", { detail: theme })); } catch (e) {}
    }
  }

  /* Synchronous pre-paint theme init (zero FOUC) */
  apply(saved() || "dark", false, false);

  function copyText(text) {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      return navigator.clipboard.writeText(text);
    }
    return new Promise(function (resolve, reject) {
      var ta = document.createElement("textarea");
      ta.value = text;
      ta.setAttribute("readonly", "");
      ta.style.position = "fixed";
      ta.style.opacity = "0";
      document.body.appendChild(ta);
      ta.select();
      try {
        document.execCommand("copy") ? resolve() : reject(new Error("copy failed"));
      } catch (err) {
        reject(err);
      } finally {
        document.body.removeChild(ta);
      }
    });
  }

  function wireControls() {
    btn = document.getElementById("theme-toggle");
    apply(saved() || current(), false, true);

    if (btn) {
      btn.addEventListener("click", function () {
        apply(current() === "dark" ? "light" : "dark", true, true);
      });
    }
    if (canStore) {
      window.addEventListener("storage", function (e) {
        if (e.key === KEY) apply(stored() || "dark", false, true);
      });
    }

    document.addEventListener("click", function (event) {
      var copyBtn = event.target.closest("[data-copy]");
      if (!copyBtn) return;
      var text = copyBtn.getAttribute("data-copy");
      var label = copyBtn.querySelector("span") || copyBtn;
      var orig = copyBtn.getAttribute("data-orig-label") || label.textContent;
      copyBtn.setAttribute("data-orig-label", orig);
      copyText(text).then(function () {
        label.textContent = "Copied";
        copyBtn.setAttribute("data-copied", "true");
        clearTimeout(copyBtn._copyTimer);
        copyBtn._copyTimer = setTimeout(function () {
          label.textContent = orig;
          copyBtn.removeAttribute("data-copied");
        }, 1600);
      }).catch(function () {});
    });
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", wireControls);
  } else {
    wireControls();
  }
})();
