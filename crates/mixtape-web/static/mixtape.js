// Mixtape page behaviour. Loaded from /static so the CSP needs no inline script.
(function () {
  var root = document.documentElement;
  var KEY = "mixtape.rail";
  var THEME_KEY = "mixtape.theme";

  function stored(key) {
    try { return localStorage.getItem(key); } catch (e) { return null; }
  }
  function store(key, value) {
    try { localStorage.setItem(key, value); } catch (e) { /* private mode: not remembered */ }
  }
  function currentTheme() {
    var t = stored(THEME_KEY);
    return t === "light" || t === "dark" ? t : "system";
  }
  function applyTheme(mode) {
    if (mode === "light" || mode === "dark") root.setAttribute("data-theme", mode);
    else root.removeAttribute("data-theme");
    document.querySelectorAll("[data-theme-pick]").forEach(function (b) {
      b.setAttribute("aria-pressed", b.getAttribute("data-theme-pick") === mode ? "true" : "false");
    });
  }

  // Apply the remembered rail and theme state before first paint (this file loads in <head>).
  if (stored(KEY) === "collapsed") root.setAttribute("data-rail", "collapsed");
  applyTheme(currentTheme());

  function setFold(section, folded) {
    if (folded) section.setAttribute("data-folded", "true");
    else section.removeAttribute("data-folded");
    section.querySelectorAll("[data-fold-toggle]").forEach(function (b) {
      b.setAttribute("aria-expanded", folded ? "false" : "true");
    });
  }
  function foldKey(id) { return "mixtape.fold." + id; }
  function restoreFolds(scope) {
    var searching = false;
    document.querySelectorAll(".toolbar input.search").forEach(function (i) {
      if (i.value && i.value.trim() !== "") searching = true;
    });
    (scope || document).querySelectorAll("[data-fold]").forEach(function (section) {
      var id = section.getAttribute("data-fold");
      var saved = null;
      try { saved = sessionStorage.getItem(foldKey(id)); } catch (e) {}
      setFold(section, !searching && saved === "1");
    });
  }

  function syncBulk(formId) {
    var boxes = Array.prototype.slice.call(document.querySelectorAll('input.pick-box[form="' + formId + '"]'));
    var checked = boxes.filter(function (b) { return b.checked; }).length;
    document.querySelectorAll('[data-select-count="' + formId + '"]').forEach(function (el) {
      el.textContent = checked + " selected";
    });
    document.querySelectorAll('[data-select-all="' + formId + '"]').forEach(function (btn) {
      btn.textContent = boxes.length > 0 && checked === boxes.length ? "Clear" : "Select all";
    });
  }

  document.addEventListener("click", function (event) {
    var foldBtn = event.target.closest("[data-fold-toggle]");
    if (foldBtn) {
      var section = foldBtn.closest("[data-fold]");
      if (section) {
        var folded = section.getAttribute("data-folded") !== "true";
        setFold(section, folded);
        try { sessionStorage.setItem(foldKey(section.getAttribute("data-fold")), folded ? "1" : "0"); } catch (e) {}
      }
      return;
    }
    var selAll = event.target.closest("[data-select-all]");
    if (selAll) {
      var formId = selAll.getAttribute("data-select-all");
      var boxes = Array.prototype.slice.call(document.querySelectorAll('input.pick-box[form="' + formId + '"]'));
      var allChecked = boxes.length > 0 && boxes.every(function (b) { return b.checked; });
      boxes.forEach(function (b) { b.checked = !allChecked; });
      syncBulk(formId);
      return;
    }
    var themeBtn = event.target.closest("[data-theme-pick]");
    if (themeBtn) {
      var mode = themeBtn.getAttribute("data-theme-pick");
      if (mode === "light" || mode === "dark" || mode === "system") {
        store(THEME_KEY, mode);
        applyTheme(mode);
      }
      return;
    }
    var toggle = event.target.closest("[data-rail-toggle]");
    if (toggle) {
      var collapsed = root.getAttribute("data-rail") === "collapsed";
      if (collapsed) root.removeAttribute("data-rail"); else root.setAttribute("data-rail", "collapsed");
      store(KEY, collapsed ? "open" : "collapsed");
      toggle.setAttribute("aria-expanded", collapsed ? "true" : "false");
      return;
    }
    var copy = event.target.closest("[data-copy]");
    if (copy && navigator.clipboard && navigator.clipboard.writeText) {
      var text = copy.getAttribute("data-copy");
      var original = copy.textContent;
      navigator.clipboard.writeText(text).then(function () {
        copy.textContent = "Copied";
        window.setTimeout(function () { copy.textContent = original; }, 1500);
      });
    }
  });

  // Pickers marked data-autosubmit submit their form when changed; bulk checkboxes update counts.
  document.addEventListener("change", function (event) {
    var el = event.target;
    if (el.matches && el.matches("select[data-autosubmit]") && el.form) el.form.requestSubmit();
    if (el.matches && el.matches("input.pick-box[form]")) syncBulk(el.getAttribute("form"));
  });

  // Slow forms marked data-busy disable their button while the hub works, so a second
  // press doesn't start the same job twice.
  document.addEventListener("submit", function (event) {
    var form = event.target;
    if (!form.hasAttribute || !form.hasAttribute("data-busy")) return;
    var button = form.querySelector("button[type=submit]");
    if (!button) return;
    button.disabled = true;
    button.textContent = form.getAttribute("data-busy");
  });

  // Lists marked data-poll refresh themselves (hx-trigger "every 10s"). They don't poll
  // while the tab is hidden, aren't swapped when nothing changed (so focus and selection
  // stay), and rows left open stay open. The htmx config forbids eval, so this lives here
  // rather than in an hx-trigger filter.
  var lastPoll = {};
  var openRows = null;
  document.addEventListener("htmx:beforeRequest", function (event) {
    var el = event.detail.elt;
    if (el.hasAttribute("data-poll") && document.visibilityState !== "visible") event.preventDefault();
  });
  document.addEventListener("htmx:beforeSwap", function (event) {
    var target = event.detail.target;
    if (!target.hasAttribute || !target.hasAttribute("data-poll") || !event.detail.shouldSwap) return;
    var html = event.detail.serverResponse;
    if (lastPoll[target.id] === html) { event.detail.shouldSwap = false; return; }
    lastPoll[target.id] = html;
    openRows = [];
    target.querySelectorAll("details[open][data-key]").forEach(function (d) { openRows.push(d.getAttribute("data-key")); });
  });
  document.addEventListener("htmx:load", function (event) {
    var el = event.detail.elt;
    if (!openRows || !el.hasAttribute || !el.hasAttribute("data-poll")) return;
    el.querySelectorAll("details[data-key]").forEach(function (d) {
      if (openRows.indexOf(d.getAttribute("data-key")) !== -1) d.open = true;
    });
    openRows = null;
  });

  document.addEventListener("htmx:afterSwap", function (event) {
    restoreFolds(event.detail.target || document);
    document.querySelectorAll("[data-select-count]").forEach(function (el) {
      syncBulk(el.getAttribute("data-select-count"));
    });
  });

  document.addEventListener("DOMContentLoaded", function () {
    var toggle = document.querySelector("[data-rail-toggle]");
    if (toggle) toggle.setAttribute("aria-expanded", root.getAttribute("data-rail") === "collapsed" ? "false" : "true");
    applyTheme(currentTheme());
    restoreFolds(document);
    document.querySelectorAll("[data-select-count]").forEach(function (el) {
      syncBulk(el.getAttribute("data-select-count"));
    });
  });
})();

// "Copy path" buttons (hidden until this script can use the clipboard).
(function () {
  if (!navigator.clipboard) return;
  document.addEventListener("DOMContentLoaded", function () {
    document.querySelectorAll("button[data-copy]").forEach(function (b) { b.hidden = false; });
  });
  document.addEventListener("click", function (event) {
    var button = event.target.closest("button[data-copy]");
    if (!button) return;
    var label = button.textContent;
    navigator.clipboard.writeText(button.getAttribute("data-copy")).then(function () {
      button.textContent = "Copied";
      setTimeout(function () { button.textContent = label; }, 1600);
    }, function () {
      button.textContent = "Couldn't copy";
    });
  });
})();

// (i) info popovers: a round button beside a setting's name toggles its explanation.
// One is open at a time; Escape or a click elsewhere closes it, and a popover that would
// run off the right edge opens leftwards (on a phone it docks to the bottom, in CSS).
(function () {
  function setInfo(button, open) {
    button.setAttribute("aria-expanded", open ? "true" : "false");
    var wrap = button.closest(".info-wrap");
    if (!wrap) return;
    wrap.classList.remove("end");
    if (!open) return;
    var pop = wrap.querySelector(".info-pop");
    if (pop && pop.getBoundingClientRect().right > document.documentElement.clientWidth - 8) wrap.classList.add("end");
  }
  function openInfos() {
    return Array.prototype.slice.call(document.querySelectorAll('.info-btn[aria-expanded="true"]'));
  }
  document.addEventListener("click", function (event) {
    if (event.target.closest(".info-pop")) return;
    var button = event.target.closest(".info-btn");
    openInfos().forEach(function (b) { if (b !== button) setInfo(b, false); });
    if (button) {
      event.preventDefault();
      setInfo(button, button.getAttribute("aria-expanded") !== "true");
    }
  });
  document.addEventListener("keydown", function (event) {
    if (event.key !== "Escape") return;
    var open = openInfos();
    if (open.length === 0) return;
    open.forEach(function (b) { setInfo(b, false); });
    var focused = document.activeElement;
    if (!focused || !focused.closest || !focused.closest(".info-wrap")) open[0].focus();
    else focused.closest(".info-wrap").querySelector(".info-btn").focus();
  });
})();

// Install as an app: the service worker (/sw.js, network-only, caches nothing) makes the
// hub installable; the Install buttons show only when the browser offers to install it.
// Only pages that link the manifest (the hub's, not Local Mixtape's) register it.
(function () {
  if ("serviceWorker" in navigator && window.isSecureContext && document.querySelector('link[rel="manifest"]')) {
    window.addEventListener("load", function () {
      navigator.serviceWorker.register("/sw.js", { scope: "/" }).catch(function () { /* not installable here */ });
    });
  }
  var offer = null;
  function installed() {
    return (window.matchMedia && window.matchMedia("(display-mode: standalone)").matches) || window.navigator.standalone === true;
  }
  function show(on) {
    document.querySelectorAll("[data-install]").forEach(function (b) { b.hidden = !on; });
  }
  function note() {
    if (!installed()) return;
    document.querySelectorAll("[data-install-state]").forEach(function (el) { el.textContent = "Installed: you are in the app."; });
  }
  window.addEventListener("beforeinstallprompt", function (event) {
    event.preventDefault();
    offer = event;
    show(true);
  });
  window.addEventListener("appinstalled", function () {
    offer = null;
    show(false);
    note();
  });
  document.addEventListener("click", function (event) {
    var button = event.target.closest("[data-install]");
    if (!button || !offer) return;
    var pending = offer;
    offer = null;
    show(false);
    // A prompt can be shown once; the browser offers again later if it was dismissed.
    pending.prompt();
  });
  document.addEventListener("DOMContentLoaded", note);
})();

// Drawers that wait until opened (decision "Immutable static assets, BREACH-gated
// compression, SVG sprites, lazy drawers, and POST fragment settles"). A closed skill row on
// the Skills list carries only its summary and a link to the skill's page; opening it (a
// click, Enter or Space on the summary) fetches the drawer once and puts it in place.
// Without this script the link reaches every switch on the skill's own page.
(function () {
  if (!window.fetch) return;
  function load(drawer) {
    var src = drawer.getAttribute("data-drawer-src");
    if (!src || drawer.hasAttribute("aria-busy")) return;
    drawer.setAttribute("aria-busy", "true");
    fetch(src, { credentials: "same-origin", headers: { "Accept": "text/html" } })
      .then(function (res) { return res.ok ? res.text() : null; })
      .then(function (html) {
        drawer.removeAttribute("aria-busy");
        if (!html || !drawer.isConnected || !drawer.hasAttribute("data-drawer-src")) return;
        var t = document.createElement("template");
        t.innerHTML = html.trim();
        var fresh = t.content.firstElementChild;
        if (!fresh || fresh.id !== drawer.id) return;
        drawer.replaceWith(fresh);
        if (window.htmx && window.htmx.process) window.htmx.process(fresh);
      }, function () { drawer.removeAttribute("aria-busy"); });
  }
  // toggle doesn't bubble: listen while it goes down.
  document.addEventListener("toggle", function (event) {
    var details = event.target;
    if (!details.open || !details.matches || !details.matches("details.row")) return;
    var drawer = details.querySelector(":scope > .drawer[data-drawer-src]");
    if (drawer) load(drawer);
  }, true);
})();
