// Mixtape page behaviour. Loaded from /static so the CSP needs no inline script.
(function () {
  var BASE_RE = /^(?:\/[0-9a-f]{64}|\/__mixtape__(?:\/hub-board)?)$/;

  function readBase(doc) {
    var d = doc || document;
    var body = d && d.body;
    if (!body) return "";
    var raw = body.getAttribute("data-base") || "";
    return BASE_RE.test(raw) ? raw : "";
  }

  function stripBase(rawPath, base) {
    var b = base === undefined ? readBase() : base;
    if (!b) return rawPath;
    if (typeof rawPath !== "string") return null;
    if (rawPath === b) return "/";
    if (rawPath.indexOf(b + "/") === 0) return rawPath.slice(b.length);
    return null;
  }

  var windowIdle = document.documentElement.dataset.windowIdle === "1";
  function isWindowIdle() {
    return windowIdle || document.documentElement.dataset.windowIdle === "1";
  }
  window.addEventListener("mixtape:window-idle", function (ev) {
    var idle = !!(ev && ev.detail && ev.detail.idle === true);
    windowIdle = idle;
    if (idle) document.documentElement.dataset.windowIdle = "1";
    else delete document.documentElement.dataset.windowIdle;
  });

  // Single shared observer for <html data-saving> across SSE and PJAX modules.
  var savingChangeHandlers = [];
  function onSavingChange(fn) {
    if (typeof fn === "function") savingChangeHandlers.push(fn);
  }
  if (window.MutationObserver) {
    new MutationObserver(function () {
      for (var i = 0; i < savingChangeHandlers.length; i++) {
        try { savingChangeHandlers[i](); } catch (_) {}
      }
    }).observe(document.documentElement, {
      attributes: true,
      attributeFilter: ["data-saving"]
    });
  }

  // Shared native Deep Hibernation unsaved-state contract (queried by T-171 before hibernating).
  window.__MIXTAPE_HAS_UNSAVED_STATE__ = function () {
    if (document.documentElement.hasAttribute("data-saving")) return true;
    if (typeof window.__MIXTAPE_BOARD_HAS_UNSAVED__ === "function") {
      try { if (window.__MIXTAPE_BOARD_HAS_UNSAVED__()) return true; } catch (_) {}
    }
    if (document.querySelector('dialog[open], [data-signin-modal]:not([hidden]), [data-migrate-modal]:not([hidden]), [data-push-modal]:not([hidden]), [data-update-pop]:not([hidden])')) {
      return true;
    }
    var fields = document.querySelectorAll('textarea, input, select, [contenteditable="true"]');
    for (var i = 0; i < fields.length; i++) {
      var el = fields[i];
      if (el.closest && (el.closest("form[data-live]") || el.closest("form[data-optimistic]"))) continue;
      if (el.isContentEditable) {
        if (el.hasAttribute("data-dirty") || document.activeElement === el) return true;
        continue;
      }
      if (el.tagName === "TEXTAREA") {
        if (el.value !== el.defaultValue) return true;
        continue;
      }
      if (el.tagName === "SELECT") {
        if (el.matches && el.matches("select[data-autosubmit]")) continue;
        for (var j = 0; j < el.options.length; j++) {
          if (el.options[j].selected !== el.options[j].defaultSelected) return true;
        }
        continue;
      }
      if (el.tagName === "INPUT") {
        var t = (el.type || "text").toLowerCase();
        if (t === "hidden" || t === "submit" || t === "button" || t === "reset" || t === "image") {
          continue;
        }
        if (t === "checkbox" || t === "radio") {
          if (el.checked !== el.defaultChecked) return true;
          continue;
        }
        if (el.value !== el.defaultValue) return true;
      }
    }
    return false;
  };

(function () {
  var root = document.documentElement;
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

  // Apply the remembered theme state and desktop-app marker before first paint.
  // In embedded Work Board mode (?embed=1), honor any server-provided data-theme
  // attribute so the host app theme stays authoritative over localStorage.
  // Only MixtapeDesktop/2+ loads the native /_desktop/this-machine bridge, so older v1
  // desktop builds never see a link they can't handle.
  var initialEmbedTheme = root.classList.contains("board-embed") ? root.getAttribute("data-theme") : "";
  if (initialEmbedTheme !== "light" && initialEmbedTheme !== "dark") {
    applyTheme(currentTheme());
  }
  root.classList.add("js");
  if (/\bMixtapeDesktop\/([2-9]|\d{2,})\b/.test(navigator.userAgent)) root.classList.add("in-desktop-app");

  function setFold(section, folded) {
    if (folded) section.setAttribute("data-folded", "true");
    else section.removeAttribute("data-folded");
    section.querySelectorAll("[data-fold-toggle]").forEach(function (b) {
      if (b.closest("[data-fold]") !== section) return;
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
      var defaultFolded = section.getAttribute("data-default-folded") === "true";
      var wantFolded = saved !== null ? saved === "1" : defaultFolded;
      setFold(section, !searching && wantFolded);
    });
  }

  function bulkBoxes(formId, visibleOnly) {
    var safe = window.CSS && CSS.escape ? CSS.escape(formId) : formId;
    var out = Array.prototype.slice.call(document.querySelectorAll('input.pick-box[form="' + safe + '"]:not(:disabled)'));
    var form = document.getElementById(formId);
    if (form) {
      form.querySelectorAll('input[type="checkbox"][data-pick]:not(:disabled)').forEach(function (b) {
        if (out.indexOf(b) === -1) out.push(b);
      });
    }
    if (visibleOnly) {
      out = out.filter(function (b) { return !b.closest("li[hidden]"); });
    }
    return out;
  }

  function syncBulk(formId) {
    var safe = window.CSS && CSS.escape ? CSS.escape(formId) : formId;
    var allBoxes = bulkBoxes(formId, false);
    var visBoxes = bulkBoxes(formId, true);
    var totalChecked = allBoxes.filter(function (b) { return b.checked; }).length;
    var visChecked = visBoxes.filter(function (b) { return b.checked; }).length;
    document.querySelectorAll('[data-select-count="' + safe + '"]').forEach(function (el) {
      el.textContent = totalChecked + " selected";
    });
    document.querySelectorAll('[data-select-all="' + safe + '"]').forEach(function (btn) {
      btn.textContent = visBoxes.length > 0 && visChecked === visBoxes.length ? "Clear" : "Select all";
    });
    document.querySelectorAll('[data-select-set="' + safe + '"]').forEach(function (btn) {
      var mode = btn.getAttribute("data-select-value");
      btn.disabled = mode === "all" ? (visBoxes.length === 0 || visChecked === visBoxes.length) : visChecked === 0;
    });
    var conflictBoxes = visBoxes.filter(function (b) { return b.getAttribute("data-conflict") === "1"; });
    var conflictVisChecked = conflictBoxes.filter(function (b) { return b.checked; }).length;
    document.querySelectorAll('[data-select-conflicts="' + safe + '"]').forEach(function (btn) {
      btn.textContent = conflictBoxes.length > 0 && conflictVisChecked === conflictBoxes.length
        ? "Deselect conflicts"
        : "Select conflicts";
    });
    var form = document.getElementById(formId);
    var submitBtn = form && form.querySelector("#update-all-submit");
    if (submitBtn) {
      var conflictChecked = allBoxes.filter(function (b) {
        return b.checked && b.getAttribute("data-conflict") === "1";
      }).length;
      var cleanChecked = totalChecked - conflictChecked;
      var noun = conflictChecked === 1 ? "1 conflict" : conflictChecked + " conflicts";
      var mode = submitBtn.getAttribute("data-submit-mode");
      submitBtn.disabled = totalChecked === 0;
      if (mode === "conflicts-only") {
        submitBtn.textContent = conflictChecked > 0 ? "Overwrite " + noun : "Overwrite selected";
      } else if (conflictChecked === 0) {
        submitBtn.classList.remove("danger");
        submitBtn.textContent = "Update selected";
      } else {
        submitBtn.classList.add("danger");
        submitBtn.textContent = cleanChecked > 0
          ? "Update & overwrite " + noun
          : "Overwrite " + noun;
      }
    }
  }

  // Mobile collapsible left navigation drawer (<= 720px).
  var mobileNavMQ = window.matchMedia ? window.matchMedia("(max-width: 720px)") : null;
  function isMobileNav() {
    return mobileNavMQ ? mobileNavMQ.matches : window.innerWidth <= 720;
  }
  function navIsOpen() {
    return root.getAttribute("data-nav-open") === "true";
  }
  function syncNavInert() {
    var rail = document.getElementById("nav-rail");
    if (!rail) return;
    var mobile = isMobileNav();
    var open = navIsOpen();
    var hidden = mobile && !open;
    rail.inert = hidden;
    if (hidden) rail.setAttribute("aria-hidden", "true");
    else rail.removeAttribute("aria-hidden");
    var bgInert = mobile && open;
    document.querySelectorAll(".skip, .mobile-bar, #main").forEach(function (el) {
      el.inert = bgInert;
      if (bgInert) el.setAttribute("aria-hidden", "true");
      else el.removeAttribute("aria-hidden");
    });
  }
  function setNavOpen(open, restoreFocus) {
    var shouldOpen = !!open && isMobileNav();
    var wasOpen = navIsOpen();
    if (shouldOpen) root.setAttribute("data-nav-open", "true");
    else root.removeAttribute("data-nav-open");
    var toggle = document.querySelector(".rail-toggle");
    if (toggle) toggle.setAttribute("aria-expanded", shouldOpen ? "true" : "false");
    syncNavInert();
    if (shouldOpen && !wasOpen) {
      var closeBtn = document.querySelector(".rail-close");
      if (closeBtn) closeBtn.focus();
    } else if (!shouldOpen && wasOpen) {
      if (restoreFocus && toggle) toggle.focus();
      document.dispatchEvent(new CustomEvent("mixtape:nav-close"));
    }
  }
  if (mobileNavMQ) {
    var onMobileMQ = function () {
      if (!isMobileNav() && navIsOpen()) setNavOpen(false, false);
      else syncNavInert();
    };
    if (mobileNavMQ.addEventListener) mobileNavMQ.addEventListener("change", onMobileMQ);
    else if (mobileNavMQ.addListener) mobileNavMQ.addListener(onMobileMQ);
  }

  document.addEventListener("click", function (event) {
    var navToggle = event.target.closest(".rail-toggle");
    if (navToggle) {
      setNavOpen(!navIsOpen(), true);
      return;
    }
    var navClose = event.target.closest("[data-nav-close]");
    if (navClose) {
      var insideRail = !!(document.activeElement && document.activeElement.closest && document.activeElement.closest("#nav-rail"));
      setNavOpen(false, insideRail || navClose.classList.contains("rail-close"));
      return;
    }
    if (navIsOpen() && event.target.closest("#nav-rail a[href]")) {
      setNavOpen(false, false);
    }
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
      var boxes = bulkBoxes(formId, true);
      var allChecked = boxes.length > 0 && boxes.every(function (b) { return b.checked; });
      boxes.forEach(function (b) { b.checked = !allChecked; });
      syncBulk(formId);
      return;
    }
    var selSet = event.target.closest("[data-select-set]");
    if (selSet) {
      var targetId = selSet.getAttribute("data-select-set");
      var want = selSet.getAttribute("data-select-value") === "all";
      bulkBoxes(targetId, true).forEach(function (b) { b.checked = want; });
      syncBulk(targetId);
      return;
    }
    var selConflicts = event.target.closest("[data-select-conflicts]");
    if (selConflicts) {
      var cFormId = selConflicts.getAttribute("data-select-conflicts");
      var cBoxes = bulkBoxes(cFormId, true).filter(function (b) {
        return b.getAttribute("data-conflict") === "1";
      });
      var allConflictsChecked = cBoxes.length > 0 && cBoxes.every(function (b) { return b.checked; });
      cBoxes.forEach(function (b) { b.checked = !allConflictsChecked; });
      syncBulk(cFormId);
      return;
    }
    var clearBtn = event.target.closest("[data-filter-clear]");
    if (clearBtn) {
      var targetId = clearBtn.getAttribute("data-filter-clear");
      var input = targetId ? document.getElementById(targetId) : null;
      if (input) {
        input.value = "";
        applyFilter(input);
        input.focus();
      }
      return;
    }
    var mdTab = event.target.closest("[data-md-tab]");
    if (mdTab) {
      switchEditorTab(mdTab);
      return;
    }
    var closeDetails = event.target.closest("[data-close-details]");
    if (closeDetails) {
      var det = closeDetails.closest("details");
      if (det) {
        det.open = false;
        var sum = det.querySelector(":scope > summary");
        if (sum && sum.focus) sum.focus();
      }
      return;
    }
    document.querySelectorAll("details.confirm-remove[open]").forEach(function (d) {
      if (!d.contains(event.target)) d.open = false;
    });
    var themeBtn = event.target.closest("[data-theme-pick]");
    if (themeBtn) {
      var mode = themeBtn.getAttribute("data-theme-pick");
      if (mode === "light" || mode === "dark" || mode === "system") {
        store(THEME_KEY, mode);
        applyTheme(mode);
      }
      return;
    }
    var refreshBtn = event.target.closest("[data-refresh-poll]");
    if (refreshBtn && window.fetch && window.AbortController) {
      var pollId = refreshBtn.getAttribute("data-refresh-poll");
      var targetEl = pollId ? document.getElementById(pollId) : null;
      if (targetEl && targetEl.hasAttribute("data-poll")) {
        event.preventDefault();
        var origLabel = refreshBtn.getAttribute("data-refresh-label") || refreshBtn.textContent;
        refreshBtn.setAttribute("data-refresh-label", origLabel);
        var seq = (parseInt(refreshBtn.getAttribute("data-refresh-seq"), 10) || 0) + 1;
        refreshBtn.setAttribute("data-refresh-seq", String(seq));
        if (refreshBtn._mixtapeTimer) {
          window.clearTimeout(refreshBtn._mixtapeTimer);
          refreshBtn._mixtapeTimer = 0;
        }
        refreshBtn.textContent = "Refreshing…";
        poll(targetEl, true, function (ok) {
          if (refreshBtn.getAttribute("data-refresh-seq") !== String(seq)) return;
          if (!ok) {
            refreshBtn.textContent = origLabel;
            return;
          }
          refreshBtn.textContent = "Refreshed";
          refreshBtn._mixtapeTimer = window.setTimeout(function () {
            refreshBtn._mixtapeTimer = 0;
            if (refreshBtn.getAttribute("data-refresh-seq") === String(seq)) {
              refreshBtn.textContent = origLabel;
            }
          }, 1200);
        });
        return;
      }
    }
    var autoBtn = event.target.closest("[data-auto-refresh]");
    if (autoBtn) {
      toggleAutoRefresh(autoBtn);
      return;
    }
    var moreBtn = event.target.closest("[data-show-more]");
    if (moreBtn) {
      var wrap = moreBtn.parentElement;
      var prev = wrap && wrap.previousElementSibling;
      var list = prev && (prev.matches("[data-capped]") ? prev : prev.querySelector("[data-capped]"));
      if (list) {
        var step = parseInt(moreBtn.getAttribute("data-show-more"), 10) || 10;
        var hidden = Array.prototype.filter.call(list.children, function (el) { return el.hidden; });
        for (var i = 0; i < step && i < hidden.length; i++) hidden[i].hidden = false;
        var left = hidden.length - step;
        var moreLabel = moreBtn.getAttribute("data-more-label") || "Show more";
        if (left > 0) moreBtn.textContent = moreLabel + " (" + left + " remaining)";
        else wrap.remove();
        document.querySelectorAll("[data-select-count]").forEach(function (el) {
          syncBulk(el.getAttribute("data-select-count"));
        });
      }
      return;
    }
  });

  // Pickers marked data-autosubmit submit their form when changed; bulk checkboxes update counts.
  document.addEventListener("change", function (event) {
    var el = event.target;
    if (el.matches && el.matches("select[data-autosubmit]") && el.form) el.form.requestSubmit();
    if (el.matches && el.matches("input.pick-box[form]")) syncBulk(el.getAttribute("form"));
    if (el.matches && el.matches('input[type="checkbox"][data-pick]') && el.form && el.form.id) syncBulk(el.form.id);
  });

  // Client-side list filter (MCP, Hooks, Add from GitHub Step 2).
  function applyFilter(input) {
    var sel = input.getAttribute("data-filter-list");
    if (!sel) return;
    var lists = document.querySelectorAll(sel);
    var q = (input.value || "").trim().toLowerCase();
    lists.forEach(function (list) {
      var shown = 0;
      list.querySelectorAll(":scope > li[data-filter-text]").forEach(function (li) {
        var hay = (li.getAttribute("data-filter-text") || "").toLowerCase();
        var hide = q !== "" && hay.indexOf(q) === -1;
        li.hidden = hide;
        if (!hide) shown += 1;
      });
      var sec = list.closest("section.section");
      if (sec) {
        var count = sec.querySelector(":scope > .section-head .count");
        if (count) {
          if (!count.hasAttribute("data-full-count")) count.setAttribute("data-full-count", count.textContent);
          count.textContent = q !== "" ? String(shown) : count.getAttribute("data-full-count");
        }
        if (q !== "" && shown > 0 && sec.getAttribute("data-folded") === "true") setFold(sec, false);
      }
      var empty = list.nextElementSibling && list.nextElementSibling.hasAttribute("data-filter-empty") ? list.nextElementSibling : null;
      if (!empty && q !== "" && shown === 0) {
        empty = document.createElement("p");
        empty.className = "empty";
        empty.setAttribute("data-filter-empty", "");
        empty.textContent = "No matches.";
        list.insertAdjacentElement("afterend", empty);
      }
      if (empty) empty.hidden = !(q !== "" && shown === 0);
    });
    if (input.id) {
      var safeId = window.CSS && CSS.escape ? CSS.escape(input.id) : input.id;
      document.querySelectorAll('[data-filter-clear="' + safeId + '"]').forEach(function (btn) {
        btn.hidden = (input.value || "") === "";
      });
    }
    var formId = input.getAttribute("data-filter-form");
    if (formId) syncBulk(formId);
  }

  document.addEventListener("input", function (event) {
    var input = event.target;
    if (!input.matches || !input.matches("[data-filter-list]")) return;
    applyFilter(input);
  });

  // Editor Markdown Preview tab (server-rendered, ammonia-sanitised HTML via POST /preview/markdown).
  var previewCtl = null;
  var previewFor = typeof WeakMap === "function" ? new WeakMap() : null;
  function previewError(pane, msg) {
    pane.setAttribute("data-preview-error", "");
    var p = document.createElement("p");
    p.className = "marginalia warn-note";
    p.setAttribute("role", "alert");
    p.textContent = msg;
    pane.replaceChildren(p);
  }
  function switchEditorTab(tab) {
    var form = tab.closest("[data-md-editor]");
    if (!form) return;
    var mode = tab.getAttribute("data-md-tab");
    var textarea = form.querySelector("textarea");
    var pane = form.querySelector("[data-md-preview]");
    if (!textarea || !pane) return;
    form.querySelectorAll("[data-md-tab]").forEach(function (b) {
      b.setAttribute("aria-selected", b.getAttribute("data-md-tab") === mode ? "true" : "false");
    });
    if (mode === "edit") {
      pane.hidden = true;
      textarea.hidden = false;
      textarea.focus();
      return;
    }
    textarea.hidden = true;
    pane.hidden = false;
    var text = textarea.value || "";
    if (previewFor && previewFor.get(pane) === text && !pane.hasAttribute("data-preview-error")) return;
    var url = sameOrigin(form.getAttribute("data-md-editor"));
    if (!url || !window.fetch || !window.AbortController) {
      previewError(pane, "Preview isn't available in this browser.");
      return;
    }
    if (previewCtl) previewCtl.abort();
    previewCtl = new AbortController();
    var ctl = previewCtl;
    var loading = document.createElement("p");
    loading.className = "empty";
    loading.textContent = "Rendering preview…";
    pane.replaceChildren(loading);
    var csrfInput = form.querySelector('input[name="csrf"]');
    var csrfMeta = document.querySelector('meta[name="mixtape-csrf"]');
    var csrf = csrfInput ? csrfInput.value : (csrfMeta ? csrfMeta.getAttribute("content") : "");
    var body = new URLSearchParams();
    body.set("csrf", csrf || "");
    body.set("text", text);
    fetch(url.href, {
      method: "POST",
      credentials: "same-origin",
      redirect: "follow",
      signal: ctl.signal,
      headers: { "Accept": "text/html" },
      body: body
    })
      .then(function (res) {
        if (res.redirected) {
          var to = sameOrigin(res.url);
          if (to && to.pathname === "/signin") {
            to.searchParams.set("next", window.location.pathname + window.location.search);
            window.location.assign(to.href);
            return null;
          }
        }
        var type = res.headers.get("Content-Type") || "";
        if (!res.ok || type.indexOf("text/html") !== 0) throw new Error("status " + res.status);
        return res.text();
      })
      .then(function (html) {
        if (previewCtl === ctl) previewCtl = null;
        if (html === null || html === undefined) return;
        pane.removeAttribute("data-preview-error");
        if (previewFor) previewFor.set(pane, text);
        pane.replaceChildren(fragment(html));
      }, function (err) {
        if (previewCtl === ctl) previewCtl = null;
        if (err && err.name === "AbortError") return;
        previewError(pane, "Couldn't render preview. Switch back to Edit to keep writing.");
      });
  }

  // Keyboard shortcuts: Cmd/Ctrl+S saves an open editor; Escape clears a focused filter or
  // closes confirm boxes; Left/Right arrows switch Edit/Preview tabs.
  document.addEventListener("keydown", function (event) {
    if ((event.metaKey || event.ctrlKey) && event.key && event.key.toLowerCase() === "s") {
      var editor = document.activeElement && document.activeElement.closest ? document.activeElement.closest("form.editor, form.instr-confirm") : document.querySelector("form.editor");
      if (editor) {
        event.preventDefault();
        if (editor.requestSubmit) editor.requestSubmit();
        else editor.submit();
      }
      return;
    }
    if (event.key === "ArrowLeft" || event.key === "ArrowRight") {
      var activeTab = document.activeElement && document.activeElement.matches && document.activeElement.matches("[data-md-tab]") ? document.activeElement : null;
      if (activeTab) {
        var list = activeTab.closest('[role="tablist"]');
        if (list) {
          var tabs = Array.prototype.slice.call(list.querySelectorAll("[data-md-tab]"));
          var idx = tabs.indexOf(activeTab);
          if (idx !== -1 && tabs.length > 1) {
            var next = tabs[(idx + (event.key === "ArrowRight" ? 1 : tabs.length - 1)) % tabs.length];
            event.preventDefault();
            next.focus();
            switchEditorTab(next);
          }
        }
      }
      return;
    }
    if (event.key === "Tab" && navIsOpen()) {
      var rail = document.getElementById("nav-rail");
      if (rail) {
        var focusables = Array.prototype.filter.call(
          rail.querySelectorAll('a[href], button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), [tabindex]:not([tabindex="-1"])'),
          function (el) { return el.offsetParent !== null; }
        );
        if (focusables.length > 0) {
          var first = focusables[0];
          var last = focusables[focusables.length - 1];
          var cur = document.activeElement;
          if (event.shiftKey) {
            if (!rail.contains(cur) || cur === first) {
              event.preventDefault();
              last.focus();
            }
          } else if (!rail.contains(cur) || cur === last) {
            event.preventDefault();
            first.focus();
          }
        }
      }
      return;
    }
    if (event.key === "Escape") {
      if (navIsOpen()) {
        event.preventDefault();
        setNavOpen(false, true);
        return;
      }
      var active = document.activeElement;
      if (active && active.matches && active.matches("[data-filter-list]") && active.value !== "") {
        active.value = "";
        applyFilter(active);
        return;
      }
      var refocusSummary = null;
      document.querySelectorAll("details.confirm-remove[open]").forEach(function (d) {
        if (active && d.contains(active)) {
          refocusSummary = d.querySelector(":scope > summary");
        }
        d.open = false;
      });
      if (refocusSummary && refocusSummary.focus) refocusSummary.focus();
    }
  });

  document.addEventListener("toggle", function (event) {
    var det = event.target;
    if (!det || !det.matches || !det.matches("details.confirm-remove") || !det.open) return;
    if (!document.documentElement.classList.contains("js")) return;
    var sum = det.querySelector(":scope > summary");
    var active = document.activeElement;
    if (!active || active === document.body || active === document.documentElement || active === sum) {
      var first = det.querySelector(".confirm-box input:not([type=hidden]), .confirm-box [data-close-details], .confirm-box button[type=submit]");
      if (first && first.focus) first.focus();
    }
  }, true);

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

  // Parts of a page that refresh themselves, without a framework (decision "Zero-htmx
  // frontend, subsetted fonts, build-time compressed assets, and lean desktop bundle"):
  // - form[data-live="#id"]: a filter. Typing in its q box (after 200 ms), changing any
  //   other field or submitting it fetches the form's GET address and swaps in the
  //   element with that id from the answer; the address goes into the history, and Back
  //   reloads. Without this script the form is a plain GET and the page reloads.
  // - [data-poll="/path"]: a list fetched again every 10 s, and at once when the tab comes
  //   back. No poll while the tab is hidden; nothing is swapped when the answer is
  //   unchanged (focus and selection stay), and rows left open stay open.
  // - [data-load="/path"]: a slow part fetched once after the page loads.
  // Only GETs to this page's own origin; a newer request cancels the one before it; the
  // answer is parsed in a <template> and its scripts are dropped, so nothing it carries
  // runs. A redirect (an expired sign-in) loads the page it leads to.
  var live = { timer: 0, pending: {}, pushed: false, last: {} };
  function sameOrigin(href) {
    try {
      var u = new URL(href, window.location.href);
      return u.origin === window.location.origin ? u : null;
    } catch (e) { return null; }
  }
  function fragment(html) {
    var t = document.createElement("template");
    t.innerHTML = html;
    t.content.querySelectorAll("script").forEach(function (s) { s.remove(); });
    return t.content;
  }
  function settle(scope) {
    restoreFolds(scope);
    document.querySelectorAll("[data-select-count]").forEach(function (el) {
      syncBulk(el.getAttribute("data-select-count"));
    });
    loadAll(scope);
  }
  // GETs url (same origin only) for the slot named key, cancelling that slot's last
  // request; hands the page's HTML to done, or calls onFail on error/abort/non-HTML,
  // or follows a redirect with a full load.
  function get(key, url, done, isFragment, onFail) {
    if (!window.fetch || !window.AbortController) {
      if (onFail) onFail();
      return;
    }
    var u = sameOrigin(url);
    if (!u) {
      if (onFail) onFail();
      return;
    }
    if (live.pending[key]) live.pending[key].abort();
    var ctl = new AbortController();
    live.pending[key] = ctl;
    fetch(u.href, { method: "GET", credentials: "same-origin", redirect: "follow", signal: ctl.signal, headers: { "Accept": "text/html" } })
      .then(function (res) {
        if (res.redirected) {
          var to = sameOrigin(res.url);
          if (to && to.pathname !== u.pathname) {
            if (isFragment && to.pathname === "/signin") {
              to.searchParams.set("next", window.location.pathname + window.location.search);
            }
            window.location.assign(to.href);
            return null;
          }
        }
        var type = res.headers.get("Content-Type") || "";
        return res.ok && type.indexOf("text/html") === 0 ? res.text() : null;
      })
      .then(function (html) {
        if (live.pending[key] === ctl) delete live.pending[key];
        if (html !== null && html !== undefined) done(html);
        else if (onFail) onFail();
      }, function () {
        if (live.pending[key] === ctl) delete live.pending[key];
        if (onFail) onFail();
      });
  }
  function liveUrl(form) {
    var u = sameOrigin(form.getAttribute("action") || window.location.href);
    if (!u) return null;
    u.search = new URLSearchParams(new FormData(form)).toString();
    return u;
  }
  function formHasFilters(form) {
    var found = false;
    form.querySelectorAll("input, select").forEach(function (el) {
      if (el.disabled || el.type === "hidden" || el.type === "submit" || el.type === "button") return;
      if ((el.type === "checkbox" || el.type === "radio") && !el.checked) return;
      if (el.value && el.value.trim() !== "") found = true;
    });
    return found;
  }
  function syncLiveClear(form) {
    var active = formHasFilters(form);
    form.querySelectorAll("[data-live-clear]").forEach(function (a) { a.hidden = !active; });
  }
  function runLive(form) {
    var sel = form.getAttribute("data-live");
    var u = liveUrl(form);
    if (!sel || sel.charAt(0) !== "#" || !u) return;
    syncLiveClear(form);
    get("live:" + sel, u.href, function (html) {
      var doc = fragment(html);
      var old = document.querySelector(sel);
      var fresh = doc.querySelector(sel);
      if (!old || !fresh) return;
      old.replaceWith(fresh);
      live.last["auto-refresh:" + sel] = fresh.innerHTML;
      var countSel = form.getAttribute("data-live-count");
      if (countSel && countSel.charAt(0) === "#") {
        var oldCount = document.querySelector(countSel);
        var freshCount = doc.querySelector(countSel);
        if (oldCount && freshCount) oldCount.textContent = freshCount.textContent;
      }
      if (!live.pushed) {
        history.replaceState({ mixtapeLive: true }, "", window.location.href);
        live.pushed = true;
      }
      if (u.href !== window.location.href) history.pushState({ mixtapeLive: true }, "", u.href);
      document.dispatchEvent(new CustomEvent("mixtape:live-url"));
      settle(fresh);
    });
  }
  function liveForm(el) {
    return el && el.closest ? el.closest("form[data-live]") : null;
  }
  document.addEventListener("input", function (event) {
    var form = liveForm(event.target);
    if (!form || event.target.name !== "q") return;
    window.clearTimeout(live.timer);
    live.timer = window.setTimeout(function () { runLive(form); }, 200);
  });
  document.addEventListener("change", function (event) {
    var form = liveForm(event.target);
    if (form && event.target.name !== "q") runLive(form);
  });
  document.addEventListener("submit", function (event) {
    var form = event.target;
    if (!form.matches || !form.matches("form[data-live]") || !window.fetch || !window.AbortController) return;
    event.preventDefault();
    window.clearTimeout(live.timer);
    runLive(form);
  });
  // Back and Forward over a filtered list load that page afresh.
  window.addEventListener("popstate", function (event) {
    if (event.state && event.state.mixtapeLive) window.location.reload();
  });

  function poll(el, force, done) {
    var src = el.getAttribute("data-poll");
    if (!src || !el.id) {
      if (done) done(false);
      return;
    }
    var id = el.id;
    get("poll:" + id, src, function (html) {
      var old = document.getElementById(id);
      if (!old) {
        if (done) done(false);
        return;
      }
      if (!force && live.last[id] === html) {
        if (done) done(true);
        return;
      }
      var fresh = fragment(html).firstElementChild;
      if (!fresh || fresh.id !== id) {
        if (done) done(false);
        return;
      }
      live.last[id] = html;
      var open = [];
      old.querySelectorAll("details[open][data-key]").forEach(function (d) { open.push(d.getAttribute("data-key")); });
      fresh.querySelectorAll("details[data-key]").forEach(function (d) {
        if (open.indexOf(d.getAttribute("data-key")) !== -1) d.open = true;
      });
      old.replaceWith(fresh);
      settle(fresh);
      if (done) done(true);
    }, true, function () {
      if (done) done(false);
    });
  }
  var pollIntervalId = 0;
  function pollAll() {
    if (document.hidden || isWindowIdle()) return;
    document.querySelectorAll("[data-poll]").forEach(function (el) { poll(el, false); });
  }
  function syncPollTimer() {
    var shouldRun = !document.hidden && !isWindowIdle() && !!document.querySelector("[data-poll]");
    if (shouldRun && !pollIntervalId) {
      pollIntervalId = window.setInterval(pollAll, 10000);
    } else if (!shouldRun && pollIntervalId) {
      window.clearInterval(pollIntervalId);
      pollIntervalId = 0;
    }
  }
  document.addEventListener("mixtape:poll", pollAll);
  document.addEventListener("visibilitychange", function () {
    syncPollTimer();
    if (document.hidden || isWindowIdle()) return;
    pollAll();
    autoRefreshAll();
  });
  window.addEventListener("mixtape:window-idle", function (ev) {
    var idle = !!(ev && ev.detail && ev.detail.idle === true);
    syncPollTimer();
    if (!idle && !document.hidden) {
      pollAll();
      autoRefreshAll();
    }
  });

  // Optional per-page Auto-refresh toggle (e.g. /mcp/activity): off by default, polls
  // same-origin current URL via get() + fragment() (strips <script>).
  var autoTimers = typeof WeakMap === "function" ? new WeakMap() : null;
  var autoTimerIds = [];
  function preserveCapped(oldScope, freshScope) {
    var oldList = oldScope && oldScope.querySelector("[data-capped]");
    var freshList = freshScope && freshScope.querySelector("[data-capped]");
    if (!oldList || !freshList) return;
    var shown = 0;
    for (var i = 0; i < oldList.children.length; i++) {
      if (!oldList.children[i].hidden) shown++;
    }
    var freshShown = 0;
    for (var j = 0; j < freshList.children.length; j++) {
      if (!freshList.children[j].hidden) freshShown++;
    }
    if (shown <= freshShown) return;
    var left = 0;
    for (var k = 0; k < freshList.children.length; k++) {
      if (k < shown) freshList.children[k].hidden = false;
      else if (freshList.children[k].hidden) left++;
    }
    var moreBtn = freshScope.querySelector("[data-show-more]");
    if (moreBtn) {
      var moreLabel = moreBtn.getAttribute("data-more-label") || "Show more";
      if (left > 0) moreBtn.textContent = moreLabel + " (" + left + " remaining)";
      else if (moreBtn.parentElement) moreBtn.parentElement.remove();
    }
  }
  function runAutoRefresh(btn) {
    if (document.hidden || isWindowIdle() || btn.getAttribute("aria-checked") !== "true") return;
    var sel = btn.getAttribute("data-auto-refresh");
    if (!sel || sel.charAt(0) !== "#") return;
    var key = "auto-refresh:" + sel;
    get(key, window.location.href, function (html) {
      if (btn.getAttribute("aria-checked") !== "true") return;
      var doc = fragment(html);
      var old = document.querySelector(sel);
      var fresh = doc.querySelector(sel);
      if (!old || !fresh) return;
      var snap = fresh.innerHTML;
      if (live.last[key] !== snap) {
        live.last[key] = snap;
        preserveCapped(old, fresh);
        old.replaceWith(fresh);
        settle(fresh);
      }
      var countSel = btn.getAttribute("data-refresh-count");
      if (countSel && countSel.charAt(0) === "#") {
        var oldCount = document.querySelector(countSel);
        var freshCount = doc.querySelector(countSel);
        if (oldCount && freshCount) oldCount.textContent = freshCount.textContent;
      }
    });
  }
  function autoRefreshAll() {
    document.querySelectorAll('[data-auto-refresh][aria-checked="true"]').forEach(runAutoRefresh);
  }
  function toggleAutoRefresh(btn) {
    var on = btn.getAttribute("aria-checked") !== "true";
    btn.setAttribute("aria-checked", on ? "true" : "false");
    var state = btn.querySelector(".toggle-state");
    if (state) {
      state.textContent = on
        ? (state.getAttribute("data-on-text") || "On")
        : (state.getAttribute("data-off-text") || "Off");
    }
    var prev = autoTimers ? autoTimers.get(btn) : null;
    if (prev) {
      window.clearInterval(prev);
      var prevIdx = autoTimerIds.indexOf(prev);
      if (prevIdx !== -1) autoTimerIds.splice(prevIdx, 1);
      if (autoTimers) autoTimers.delete(btn);
    }
    var sel = btn.getAttribute("data-auto-refresh");
    if (!on) {
      if (sel && live.pending["auto-refresh:" + sel]) live.pending["auto-refresh:" + sel].abort();
      return;
    }
    var ms = parseInt(btn.getAttribute("data-refresh-interval"), 10) || 5000;
    runAutoRefresh(btn);
    var id = window.setInterval(function () { runAutoRefresh(btn); }, ms);
    autoTimerIds.push(id);
    if (autoTimers) autoTimers.set(btn, id);
  }

  var loadSeq = 0;
  function loadAll(scope) {
    var all = Array.prototype.slice.call((scope || document).querySelectorAll("[data-load]"));
    if (scope && scope.matches && scope.matches("[data-load]")) all.push(scope);
    all.forEach(function (el) {
      var src = el.getAttribute("data-load");
      el.removeAttribute("data-load");
      loadSeq += 1;
      get("load:" + loadSeq + ":" + src, src, function (html) {
        if (el.isConnected) el.replaceWith(fragment(html));
      }, true);
    });
  }

  function rememberAutosave(scope) {
    (scope || document).querySelectorAll('form[data-optimistic="autosave"]').forEach(function (form) {
      form.querySelectorAll("input[type=checkbox], select").forEach(function (f) {
        f.setAttribute("data-saved-value", f.type === "checkbox" ? String(f.checked) : f.value);
      });
    });
  }

  document.addEventListener("mixtape:pjax", function () {
    window.clearTimeout(live.timer);
    live.timer = 0;
    live.pushed = false;
    Object.keys(live.pending).forEach(function (k) {
      try { live.pending[k].abort(); } catch (_) {}
      delete live.pending[k];
    });
    live.last = {};
    while (autoTimerIds.length) window.clearInterval(autoTimerIds.pop());
    if (navIsOpen()) setNavOpen(false, false);
    else syncNavInert();
    var main = document.getElementById("main") || document;
    settle(main);
    rememberAutosave(main);
    syncPollTimer();
  });

  document.addEventListener("DOMContentLoaded", function () {
    var curEmbedTheme = root.classList.contains("board-embed") ? root.getAttribute("data-theme") : "";
    if (curEmbedTheme !== "light" && curEmbedTheme !== "dark") {
      applyTheme(currentTheme());
    }
    settle(document);
    syncNavInert();
    syncPollTimer();
  });
  window.addEventListener("pageshow", function () {
    if (navIsOpen()) setNavOpen(false, false);
    else syncNavInert();
  });
  window.addEventListener("resize", function () {
    if (!isMobileNav() && navIsOpen()) setNavOpen(false, false);
    else syncNavInert();
  }, { passive: true });
})();

// Clipboard copy buttons: [data-copy="literal"], [data-copy-from="#target"], and
// [data-copy-href="url"]. Preserves original label/children across rapid clicks and
// un-hides hidden Copy buttons when clipboard writeText is available.
(function () {
  var canCopy = !!(navigator.clipboard && navigator.clipboard.writeText);
  function syncCopyButtons(scope) {
    var rootEl = scope || document;
    if (!canCopy) {
      rootEl.querySelectorAll("[data-home-tip-copy]").forEach(function (b) { b.hidden = true; });
      return;
    }
    rootEl.querySelectorAll("button[data-copy], button[data-copy-from], button[data-copy-href]").forEach(function (b) { b.hidden = false; });
  }
  document.addEventListener("DOMContentLoaded", function () { syncCopyButtons(document); });
  document.addEventListener("mixtape:pjax", function () { syncCopyButtons(document.getElementById("main") || document); });
  document.addEventListener("click", function (event) {
    var printBtn = event.target.closest("[data-print]");
    if (printBtn && typeof window.print === "function") {
      window.print();
    }
  });
  if (!canCopy) return;
  var saved = typeof WeakMap === "function" ? new WeakMap() : null;
  document.addEventListener("click", function (event) {
    var button = event.target.closest("[data-copy], [data-copy-from], [data-copy-href]");
    if (!button) return;
    var text = null;
    if (button.hasAttribute("data-copy-from")) {
      var sel = button.getAttribute("data-copy-from");
      var src = sel ? document.querySelector(sel) : null;
      if (!src) return;
      if (typeof src.value === "string") {
        text = src.value;
      } else {
        text = (src.textContent || "").trim();
        if (!text) return;
      }
    } else if (button.hasAttribute("data-copy-href")) {
      text = new URL(button.getAttribute("data-copy-href"), location.href).href;
    } else {
      text = button.getAttribute("data-copy");
    }
    if (text === null || text === undefined) return;
    var state = saved ? saved.get(button) : null;
    if (!state) {
      var nodes = Array.prototype.map.call(button.childNodes, function (n) { return n.cloneNode(true); });
      state = { nodes: nodes, timer: 0 };
      if (saved) saved.set(button, state);
    }
    if (state.timer) window.clearTimeout(state.timer);
    function flash(label, ms) {
      button.textContent = label;
      state.timer = window.setTimeout(function () {
        state.timer = 0;
        button.replaceChildren.apply(button, state.nodes.map(function (n) { return n.cloneNode(true); }));
      }, ms);
    }
    try {
      navigator.clipboard.writeText(text).then(function () {
        flash("Copied", 1500);
      }, function () {
        flash("Couldn't copy", 2000);
      });
    } catch (e) {
      flash("Couldn't copy", 2000);
    }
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
  var isDesktopApp = /\bMixtapeDesktop\//.test(navigator.userAgent);
  if (!isDesktopApp && "serviceWorker" in navigator && window.isSecureContext && document.querySelector('link[rel="manifest"]')) {
    window.addEventListener("load", function () {
      if (readBase()) return;
      navigator.serviceWorker.register("/sw.js", { scope: "/" }).catch(function () { /* not installable here */ });
    });
  }
  var offer = null;
  function installed() {
    return isDesktopApp || (window.matchMedia && window.matchMedia("(display-mode: standalone)").matches) || window.navigator.standalone === true;
  }
  function show(on) {
    document.querySelectorAll("[data-install]").forEach(function (b) { b.hidden = !on; });
    var section = document.getElementById("appearance");
    if (section) {
      if (on) section.setAttribute("data-can-install", "");
      else section.removeAttribute("data-can-install");
    }
  }
  function note() {
    if (!installed()) return;
    var row = document.getElementById("install");
    if (row) row.hidden = true;
    var section = document.getElementById("appearance");
    if (section) section.setAttribute("data-app-installed", "");
    show(false);
  }
  window.addEventListener("beforeinstallprompt", function (event) {
    if (installed()) return;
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
  document.addEventListener("mixtape:pjax", function () {
    note();
    if (offer && !installed()) show(true);
  });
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

// Dreaming controls: toggle the session threshold input by cadence, and keep Agent
// availability labels and the uninstalled-agent warning in sync with the chosen machine.
(function () {
  function splitIds(raw) {
    var set = Object.create(null);
    if (!raw) return set;
    var parts = raw.split(",");
    for (var i = 0; i < parts.length; i++) {
      var id = parts[i].trim();
      if (id) set[id] = true;
    }
    return set;
  }

  function syncDreamCadence(sel) {
    var form = sel.closest("form");
    var field = form && form.querySelector("[data-dream-sessions]");
    if (!field) return;
    var hide = sel.value !== "both" && sel.value !== "sessions";
    field.hidden = hide;
    var input = field.querySelector('input[name="session_threshold"]');
    if (input) input.disabled = hide;
  }

  function syncDreamAgents(form) {
    var machineSel = form.querySelector("[data-dream-machine]");
    var agentSel = form.querySelector("[data-dream-agent]");
    if (!machineSel || !agentSel) return;

    var chosenMachine = machineSel.options[machineSel.selectedIndex];
    var machineName = chosenMachine ? chosenMachine.value : "";
    var installed = splitIds(chosenMachine && chosenMachine.getAttribute("data-installed-agents"));
    var missing = splitIds(chosenMachine && chosenMachine.getAttribute("data-missing-agents"));

    for (var i = 0; i < agentSel.options.length; i++) {
      var opt = agentSel.options[i];
      var baseName = opt.getAttribute("data-agent-name");
      if (!baseName) continue;
      if (installed[opt.value]) {
        opt.textContent = baseName + " (installed)";
      } else if (missing[opt.value]) {
        opt.textContent = baseName + " (not installed)";
      } else {
        opt.textContent = baseName;
      }
    }

    var warn = form.querySelector("[data-dream-agent-warn]");
    if (!warn) return;
    var chosenAgent = agentSel.options[agentSel.selectedIndex];
    var agentId = chosenAgent ? chosenAgent.value : "";
    var agentName = chosenAgent ? chosenAgent.getAttribute("data-agent-name") : "";
    if (machineName && agentId && agentName && missing[agentId]) {
      warn.textContent = agentName + " isn't installed on " + machineName + " — pick an installed agent or install it there.";
      warn.hidden = false;
    } else {
      warn.textContent = "";
      warn.hidden = true;
    }
  }

  function syncDreamAllOff(form) {
    var note = form.querySelector("[data-dream-all-off]");
    if (!note) return;
    var checked = form.querySelectorAll('input[data-dream-scope]:checked');
    if (!checked.length) return;
    var anyActive = false;
    checked.forEach(function (el) {
      if (el.value !== "off") anyActive = true;
    });
    note.hidden = anyActive;
  }

  var dreamSaveSeq = 0;
  var dreamSaveInFlight = false;
  var dreamSaveQueued = null;

  function autosaveDreamForm(form) {
    if (!window.fetch || !window.URLSearchParams) return;
    if (dreamSaveInFlight) {
      dreamSaveQueued = form;
      return;
    }
    dreamSaveInFlight = true;
    var seq = ++dreamSaveSeq;
    var statusEl = form.querySelector("[data-dream-status]");
    var errEl = form.querySelector("[data-error]");
    if (errEl) {
      errEl.textContent = "";
      errEl.hidden = true;
    }
    if (statusEl) {
      statusEl.textContent = "Saving…";
      statusEl.hidden = false;
    }
    var params = new URLSearchParams();
    var fd = new FormData(form);
    fd.forEach(function (v, k) {
      params.append(k, String(v));
    });
    fetch(form.action, {
      method: "POST",
      credentials: "same-origin",
      headers: {
        "Accept": "application/json",
        "Content-Type": "application/x-www-form-urlencoded;charset=UTF-8",
      },
      body: params.toString(),
    }).then(function (resp) {
      return resp.json().catch(function () { return {}; }).then(function (data) {
        return { status: resp.status, ok: resp.ok, data: data };
      });
    }).then(function (res) {
      dreamSaveInFlight = false;
      if (dreamSaveQueued) {
        var next = dreamSaveQueued;
        dreamSaveQueued = null;
        autosaveDreamForm(next);
        return;
      }
      if (seq !== dreamSaveSeq) return;
      if (res.status === 403) {
        if (statusEl) statusEl.hidden = true;
        if (typeof form.requestSubmit === "function") {
          form.requestSubmit();
        }
        return;
      }
      if (!res.ok) {
        if (statusEl) statusEl.hidden = true;
        if (errEl) {
          errEl.textContent = (res.data && res.data.error) || "Couldn't save Dreaming settings.";
          errEl.hidden = false;
        }
        return;
      }
      if (statusEl) {
        statusEl.textContent = res.data && res.data.sent ? "Synced" : "Saved";
        statusEl.hidden = false;
      }
    }).catch(function () {
      dreamSaveInFlight = false;
      dreamSaveQueued = null;
      if (statusEl) statusEl.hidden = true;
      if (errEl) {
        errEl.textContent = "Couldn't save right now. Try again.";
        errEl.hidden = false;
      }
    });
  }

  function syncAllDreamForms() {
    document.querySelectorAll("#dreaming form.dream-form").forEach(function (form) {
      var cadenceSel = form.querySelector("[data-dream-cadence]");
      if (cadenceSel) syncDreamCadence(cadenceSel);
      syncDreamAgents(form);
      syncDreamAllOff(form);
    });
  }

  document.addEventListener("change", function (event) {
    var sel = event.target;
    if (!sel || !sel.matches) return;
    if (sel.matches("[data-dream-scope]")) {
      var scopeForm = sel.closest("form.dream-form");
      if (scopeForm) {
        syncDreamAllOff(scopeForm);
        autosaveDreamForm(scopeForm);
      }
      return;
    }
    if (sel.matches("[data-dream-cadence]")) {
      syncDreamCadence(sel);
      return;
    }
    if (sel.matches("[data-dream-machine], [data-dream-agent]")) {
      var dreamForm = sel.closest("form");
      if (dreamForm) syncDreamAgents(dreamForm);
    }
  });

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", syncAllDreamForms);
  } else {
    syncAllDreamForms();
  }
  window.addEventListener("pageshow", syncAllDreamForms);
  document.addEventListener("mixtape:pjax", syncAllDreamForms);
})();

// MCP server form: progressive enhancement showing Local / Remote / Hub sections,
// auth options, machine scoping, and secret helper chip insertion into Env.
(function () {
  function syncMcpForm(form) {
    var kindEl = form.querySelector('input[name="kind"]:checked');
    var kind = kindEl ? kindEl.value : "local";
    form.querySelectorAll("[data-mcp-kinds]").forEach(function (el) {
      var list = (el.getAttribute("data-mcp-kinds") || "").split(/\s+/);
      el.hidden = list.indexOf(kind) === -1;
    });
    form.querySelectorAll("[data-mcp-req]").forEach(function (el) {
      var list = (el.getAttribute("data-mcp-req") || "").split(/\s+/);
      el.required = list.indexOf(kind) !== -1;
    });
    var authEl = form.querySelector('input[name="auth_mode"]:checked');
    var auth = authEl ? authEl.value : "none";
    form.querySelectorAll("[data-mcp-auth]").forEach(function (el) {
      el.hidden = el.getAttribute("data-mcp-auth") !== auth;
    });
    var keySel = form.querySelector('select[name="key_select"]');
    var keyCustom = form.querySelector("[data-mcp-key-custom]");
    if (keySel && keyCustom) {
      keyCustom.hidden = keySel.value !== "__custom__";
    }
    var headerEl = form.querySelector('input[name="header_mode"]:checked');
    var headerCustom = form.querySelector("[data-mcp-header-custom]");
    if (headerCustom) {
      headerCustom.hidden = !headerEl || headerEl.value !== "custom";
    }
    var agentMode = form.querySelector('input[name="mode"]:checked');
    var agentPicks = form.querySelector("[data-mcp-agent-picks]");
    if (agentPicks) {
      agentPicks.hidden = !agentMode || agentMode.value === "all";
    }
    var machMode = form.querySelector('input[name="machines_mode"]:checked');
    var machPicks = form.querySelector("[data-mcp-machine-picks]");
    if (machPicks) {
      machPicks.hidden = !machMode || machMode.value !== "only";
    }
    form.querySelectorAll("input, select, textarea").forEach(function (el) {
      if (el.type === "hidden") return;
      var hiddenAncestor = el.closest("[hidden]");
      el.disabled = !!(hiddenAncestor && form.contains(hiddenAncestor));
    });
  }

  function syncAllMcpForms() {
    document.querySelectorAll("form[data-mcp-form]").forEach(syncMcpForm);
  }

  document.addEventListener("change", function (event) {
    var el = event.target;
    var form = el && el.closest ? el.closest("form[data-mcp-form]") : null;
    if (form) syncMcpForm(form);
  });

  document.addEventListener("click", function (event) {
    var btn = event.target && event.target.closest ? event.target.closest("[data-insert-secret]") : null;
    if (!btn) return;
    var form = btn.closest("form[data-mcp-form]");
    var env = form && form.querySelector("#mcp-env");
    if (!env) return;
    var token = btn.getAttribute("data-insert-secret") || "";
    var secretName = token.replace(/^\{secret:|\}$/g, "");
    var envKey = secretName.toUpperCase().replace(/[^A-Z0-9]+/g, "_").replace(/^_+|_+$/g, "") || "API_KEY";
    if (/^[0-9]/.test(envKey)) envKey = "SECRET_" + envKey;
    var cur = env.value || "";
    var sep = cur.length > 0 && !/\n$/.test(cur) ? "\n" : "";
    env.value = cur + sep + envKey + "=" + token;
    env.focus();
  });

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", syncAllMcpForms);
  } else {
    syncAllMcpForms();
  }
  window.addEventListener("pageshow", syncAllMcpForms);
  document.addEventListener("mixtape:pjax", syncAllMcpForms);
})();

// Owner live refresh: zero-polling push via GET /ui/events (generation tick only).
// Active only on signed-in safe GET pages (<body data-ui-gen="...">), open only while
// visible, closed when hidden/pagehide, and reconnected lazily on visibilitychange/focus.
// On [data-poll] pages (e.g. /machines), triggers the existing in-place poller instead of
// reloading. Never clobbers unsaved edits, focused inputs, open dialogs, passkey ceremonies,
// one-time secrets/pairing codes, active navigations, or same-page optimistic saves.
(function () {
  if (!window.EventSource) return;

  function isLiveRefreshPath(path) {
    return !(
      /\/(edit|new|add|confirm|tidy|compare|compare-copies|update)(\/|$)/.test(path) ||
      /^\/(skills\/add-github|skills\/updates\/all|mcp\/bring-in\/key|send\/(review|check)|mcp\/(approve|connect)|machines\/pair|auth|setup|signin)(\/|$)/.test(path) ||
      /\/(rename|delete)\//.test(path) ||
      /^\/instructions\/[^/]+\/[^/]+\//.test(path)
    );
  }

  function init() {
    var body = document.body;
    if (!body) return;
    var BASE = readBase();
    var eventsURL = BASE + "/ui/events";
    function stripBasePath(p) {
      var stripped = stripBase(p || "/", BASE);
      return stripped === null ? (p || "/") : stripped;
    }
    var hasUIGen = body.hasAttribute("data-ui-gen");
    var hasCSRF = !!document.querySelector('meta[name="mixtape-csrf"]');
    if (!hasUIGen && !hasCSRF) return;
    var currentGen = hasUIGen ? parseInt(body.getAttribute("data-ui-gen"), 10) : 0;
    if (!Number.isFinite(currentGen)) currentGen = 0;

    // Defense-in-depth alongside server-side Page::ui_gen gating: never auto-reload
    // editors, wizards, review/approval ceremonies, or POST-rendered pair pages.
    var pageAllowsLiveRefresh = hasUIGen && isLiveRefreshPath(stripBasePath(window.location.pathname || "/"));

    var es = null;
    var dirty = false;
    var pendingRefresh = false;
    var pendingGen = currentGen;
    var reloadTimer = 0;
    var retryTimer = 0;
    var connectTimer = 0;
    var retries = 0;
    var needsAuthProbe = false;
    var authFailed = false;
    var reloading = false;
    var navigating = false;
    var optimisticUntil = 0;
    var interactionUntil = 0;
    var loadedAt = Date.now();
    var hasInitialFlash = !!document.querySelector(".flash");
    var wasHiddenOrBlurred = false;

    function markOptimistic() {
      optimisticUntil = Date.now() + 4000;
    }

    function cancelReload() {
      if (reloadTimer) {
        window.clearTimeout(reloadTimer);
        reloadTimer = 0;
      }
    }

    function isEditable(el) {
      if (!el) return false;
      if (el.isContentEditable) return true;
      if (!el.matches) return false;
      if (el.matches('textarea, select, [contenteditable="true"]')) return true;
      if (el.matches("input")) {
        var t = (el.type || "text").toLowerCase();
        return t !== "hidden" && t !== "submit" && t !== "button" && t !== "reset" && t !== "image";
      }
      return false;
    }

    function isFocusedEditable() {
      return isEditable(document.activeElement);
    }

    function isBlocked() {
      if (dirty || navigating) return true;
      if (Date.now() < interactionUntil) return true;
      if (isFocusedEditable()) return true;
      if (document.documentElement.hasAttribute("data-saving")) return true;
      if (document.documentElement.getAttribute("data-nav-open") === "true") return true;
      if (document.querySelector('dialog[open], [data-signin-modal]:not([hidden]), [data-migrate-modal]:not([hidden]), [data-push-modal]:not([hidden])')) return true;
      if (document.querySelector("[data-handoff], [data-sending], [data-delegation-unlock]:disabled")) return true;
      if (document.querySelector('form[aria-busy="true"], form[data-busy] button[type="submit"]:disabled')) return true;
      if (document.querySelector("details.confirm-remove[open]")) return true;
      if (document.querySelector('[data-update-pop]:not([hidden]), [data-update-trigger][aria-busy="true"]')) return true;
      // Never lose a shown-once CLI token, share link, or pairing command/QR.
      if (document.querySelector("[data-token], .pair-qr-row")) return true;
      return false;
    }

    function doReload() {
      if (reloading || navigating || document.hidden || isWindowIdle() || isBlocked()) {
        pendingRefresh = true;
        return;
      }
      // On detail pages (skill, memory note, etc.), verify the item still exists via HEAD
      // before reloading so deleting an item outside Mixtape never replaces the screen with
      // a raw 404 page.
      if (document.querySelector("h1.detail-title") && window.fetch) {
        reloading = true;
        fetch(window.location.href, {
          method: "HEAD",
          credentials: "same-origin",
          cache: "no-store",
          redirect: "manual"
        }).then(function (res) {
          if (res.ok && !navigating && !document.hidden && !isWindowIdle() && !isBlocked()) {
            closeStream();
            window.location.reload();
          } else {
            reloading = false;
            if (res.status === 404 || res.status === 410) {
              currentGen = pendingGen;
              pendingRefresh = false;
            } else if (res.ok && (document.hidden || isWindowIdle() || isBlocked())) {
              pendingRefresh = true;
            }
          }
        }, function () {
          reloading = false;
        });
        return;
      }
      reloading = true;
      closeStream();
      window.location.reload();
    }

    function scheduleRefresh() {
      if (reloading || navigating || document.hidden) return;
      if (isWindowIdle() || isBlocked()) {
        pendingRefresh = true;
        return;
      }
      cancelReload();
      reloadTimer = window.setTimeout(function () {
        reloadTimer = 0;
        if (!pendingRefresh || navigating) return;
        doReload();
      }, 250);
    }

    function refreshOverviewBoardInPlace() {
      if (!window.fetch || !window.DOMParser || document.hidden || isWindowIdle() || navigating) return;
      fetch(window.location.href, {
        method: "GET",
        credentials: "same-origin",
        cache: "no-store",
        headers: { "Accept": "text/html" }
      }).then(function (res) {
        return res.ok ? res.text() : null;
      }).then(function (html) {
        if (!html || navigating || document.hidden || isWindowIdle()) return;
        var curPath = stripBasePath(window.location.pathname || "/");
        if (curPath !== "/" && curPath !== "") return;
        var doc = new DOMParser().parseFromString(html, "text/html");
        doc.querySelectorAll("script").forEach(function (s) { s.remove(); });
        var curMain = document.getElementById("main");
        if (curMain) {
          var curBanner = curMain.querySelector("[data-board-overview-banner]");
          var nextBanner = doc.querySelector("[data-board-overview-banner]");
          if (curBanner && nextBanner) {
            curBanner.replaceWith(document.importNode(nextBanner, true));
          } else if (!curBanner && nextBanner) {
            curMain.insertBefore(document.importNode(nextBanner, true), curMain.firstElementChild);
          } else if (curBanner && !nextBanner) {
            curBanner.remove();
          }
        }
        var boardHref = BASE + "/board";
        var curNavBoard = document.querySelector('#nav-rail a[href="' + boardHref + '"]');
        var nextNavBoard = doc.querySelector('#nav-rail a[href="' + boardHref + '"]');
        if (curNavBoard && nextNavBoard) {
          var curBadge = curNavBoard.querySelector(".nav-badge");
          var nextBadge = nextNavBoard.querySelector(".nav-badge");
          if (nextBadge) {
            if (curBadge) {
              curBadge.textContent = nextBadge.textContent;
              curBadge.className = nextBadge.className;
            } else {
              curNavBoard.appendChild(document.importNode(nextBadge, true));
            }
          } else if (curBadge) {
            curBadge.remove();
          }
        }
      }, function () {});
    }

    function onState(gen, fromResume, topic) {
      if (typeof gen !== "number" || !Number.isFinite(gen)) return;
      if (gen === currentGen) return;
      // Hub restarted and reset its monotonic counter: adopt the new baseline without reloading.
      if (gen < currentGen) {
        currentGen = gen;
        pendingRefresh = false;
        cancelReload();
        return;
      }
      if (!pageAllowsLiveRefresh) {
        currentGen = gen;
        pendingRefresh = false;
        cancelReload();
        return;
      }
      // Pages with [data-board-live] (/board) refresh sections in place so mounted
      // sandboxed preview iframes never flicker on generation ticks.
      if (document.querySelector("[data-board-live]")) {
        currentGen = gen;
        pendingRefresh = false;
        cancelReload();
        if (!document.hidden && !isWindowIdle() && !navigating) {
          document.dispatchEvent(new CustomEvent("mixtape:board-refresh"));
        }
        return;
      }
      // Board ticks must NEVER trigger a full page reload on non-Board pages.
      // Only refresh the Overview (/) Work Board banner in place; ignore on all other routes.
      if (topic === "board") {
        currentGen = gen;
        pendingRefresh = false;
        cancelReload();
        var curPath = stripBasePath(window.location.pathname || "/");
        if (curPath === "/" || curPath === "") {
          refreshOverviewBoardInPlace();
        }
        return;
      }
      // Update-status ticks refresh the persistent #rail-update widget (and Settings panel)
      // in place via the mixtape:ui-event listener, so they must never hard-reload the page.
      if (topic === "update_status") {
        currentGen = gen;
        pendingRefresh = false;
        cancelReload();
        return;
      }
      // Pages with [data-poll] (such as /machines) refresh in place without a full reload.
      if (document.querySelector("[data-poll]")) {
        currentGen = gen;
        pendingRefresh = false;
        cancelReload();
        if (!document.hidden && !isWindowIdle() && !navigating) {
          document.dispatchEvent(new CustomEvent("mixtape:poll"));
        }
        return;
      }
      // Ignore live ticks from this page's own optimistic save, post-sign-in / initial load
      // settle window (~1.5s), or a fresh post-redirect flash page settling its async push.
      if (!fromResume) {
        if (document.documentElement.hasAttribute("data-saving") || Date.now() < optimisticUntil) {
          currentGen = gen;
          return;
        }
        var age = Date.now() - loadedAt;
        if (age < 1500 || (hasInitialFlash && age < 2500)) {
          currentGen = gen;
          return;
        }
      }
      pendingGen = gen;
      pendingRefresh = true;
      scheduleRefresh();
    }

    function closeStream() {
      if (connectTimer) {
        window.clearTimeout(connectTimer);
        connectTimer = 0;
      }
      if (retryTimer) {
        window.clearTimeout(retryTimer);
        retryTimer = 0;
      }
      if (es) {
        es.close();
        es = null;
      }
    }

    function scheduleReconnect() {
      if (authFailed || navigating || document.hidden || isWindowIdle() || es || retryTimer) return;
      var delay = Math.min(30000, 2000 * Math.pow(2, Math.min(retries, 4)));
      retries += 1;
      retryTimer = window.setTimeout(function () {
        retryTimer = 0;
        if (authFailed || navigating || document.hidden || isWindowIdle() || es) return;
        if (needsAuthProbe && window.fetch) {
          fetch(eventsURL, {
            method: "HEAD",
            credentials: "same-origin",
            cache: "no-store",
            redirect: "manual"
          }).then(function (res) {
            if (res.status === 401 || res.status === 403 || res.type === "opaqueredirect") {
              authFailed = true;
              return;
            }
            if (res.ok) {
              needsAuthProbe = false;
              connect(false);
            } else {
              scheduleReconnect();
            }
          }, function () {
            scheduleReconnect();
          });
        } else {
          connect(false);
        }
      }, delay);
    }

    function handleError(stream) {
      if (es !== stream) return;
      if (stream.readyState === 2) needsAuthProbe = true;
      closeStream();
      if (document.hidden || authFailed || navigating) return;
      // Wait through exponential backoff before probing/reconnecting so a brief hub restart
      // never spams immediate HEAD requests or 502 console errors.
      scheduleReconnect();
    }

    function connect(fromResume) {
      if (authFailed || navigating || document.hidden || isWindowIdle() || es) return;
      if (connectTimer) {
        window.clearTimeout(connectTimer);
        connectTimer = 0;
      }
      if (retryTimer) {
        window.clearTimeout(retryTimer);
        retryTimer = 0;
      }
      var stream;
      try {
        stream = new EventSource(eventsURL);
      } catch (e) {
        return;
      }
      es = stream;
      var first = true;
      stream.addEventListener("state", function (event) {
        retries = 0;
        needsAuthProbe = false;
        var data;
        try { data = JSON.parse(event.data); } catch (e) { return; }
        var isInitial = first;
        var resumed = isInitial && fromResume;
        first = false;
        if (data && typeof data.gen === "number") {
          var unchanged = data.gen === currentGen;
          var topic = typeof data.topic === "string" ? data.topic : "";
          try {
            document.dispatchEvent(new CustomEvent("mixtape:ui-event", {
              detail: {
                gen: data.gen,
                topic: topic,
                resumed: resumed,
                initial: isInitial,
                unchanged: unchanged
              }
            }));
          } catch (_) {}
          onState(data.gen, resumed, topic);
        }
      });
      stream.onerror = function () { handleError(stream); };
    }

    // Track unsaved edits without marking optimistic switches, live filters, or autosubmit
    // pickers dirty.
    function onUserEdit(event) {
      var el = event.target;
      if (!isEditable(el)) return;
      if (el.closest && el.closest("form[data-optimistic]")) {
        markOptimistic();
        return;
      }
      if (el.closest && el.closest("form[data-live]")) return;
      if (el.matches && el.matches("select[data-autosubmit]")) return;
      dirty = true;
      cancelReload();
    }
    document.addEventListener("input", onUserEdit, true);
    document.addEventListener("change", onUserEdit, true);

    // Cancel any scheduled reload immediately when the user clicks a link/button or submits.
    function onInteract(event) {
      var target = event.target;
      if (!target || !target.closest) return;
      if (target.closest('a[href], button, [role="button"], input[type="submit"]')) {
        cancelReload();
        interactionUntil = Date.now() + 800;
      }
    }
    document.addEventListener("pointerdown", onInteract, true);
    document.addEventListener("click", onInteract, true);

    // Track optimistic saves (both form submits and <html data-saving>) and cancel reloads
    // on plain form submissions that navigate away.
    document.addEventListener("submit", function (event) {
      var form = event.target;
      cancelReload();
      if (form && form.matches && form.matches("form[data-optimistic]")) markOptimistic();
    }, true);
    document.addEventListener("submit", function (event) {
      if (!event.defaultPrevented) {
        navigating = true;
        cancelReload();
        closeStream();
      }
    });
    onSavingChange(markOptimistic);

    // If a refresh waited only because focus was in an unmodified control, run once focus leaves.
    document.addEventListener("focusout", function () {
      if (!pendingRefresh || dirty || navigating) return;
      window.setTimeout(function () {
        if (pendingRefresh && !isBlocked()) scheduleRefresh();
      }, 0);
    });

    // If a refresh waited while the mobile navigation drawer was open, resume once any
    // closing click interaction guard has elapsed.
    document.addEventListener("mixtape:nav-close", function () {
      if (!pendingRefresh || dirty || navigating || document.hidden) return;
      var wait = interactionUntil - Date.now();
      if (wait > 0) {
        cancelReload();
        reloadTimer = window.setTimeout(function () {
          reloadTimer = 0;
          if (pendingRefresh && !isBlocked()) scheduleRefresh();
        }, wait + 20);
      } else if (!isBlocked()) {
        scheduleRefresh();
      }
    });

    window.addEventListener("blur", function () {
      wasHiddenOrBlurred = true;
    });

    document.addEventListener("visibilitychange", function () {
      if (document.hidden) {
        wasHiddenOrBlurred = true;
        closeStream();
        cancelReload();
        return;
      }
      if (isWindowIdle()) return;
      var fromResume = wasHiddenOrBlurred;
      wasHiddenOrBlurred = false;
      retries = 0;
      connect(fromResume);
      if (pendingRefresh && !isBlocked()) scheduleRefresh();
    });

    window.addEventListener("focus", function () {
      if (document.hidden || isWindowIdle() || authFailed || navigating) return;
      var fromResume = wasHiddenOrBlurred;
      wasHiddenOrBlurred = false;
      if (!es && fromResume) {
        retries = 0;
        connect(true);
      }
      if (pendingRefresh && !isBlocked()) scheduleRefresh();
    });

    // Close on beforeunload/pagehide so active navigations never race and bfcache stays valid.
    window.addEventListener("beforeunload", function () {
      navigating = true;
      cancelReload();
      closeStream();
    });
    window.addEventListener("pagehide", function () {
      closeStream();
      cancelReload();
    });
    window.addEventListener("pageshow", function (event) {
      navigating = false;
      if (event.persisted && !document.hidden && !isWindowIdle()) {
        retries = 0;
        connect(true);
      }
    });

    window.addEventListener("mixtape:window-idle", function (event) {
      var idle = !!(event && event.detail && event.detail.idle === true);
      if (idle) {
        wasHiddenOrBlurred = true;
        closeStream();
        cancelReload();
        return;
      }
      if (document.hidden || authFailed || navigating) return;
      wasHiddenOrBlurred = false;
      retries = 0;
      connect(true);
      if (pendingRefresh && !isBlocked()) scheduleRefresh();
    });

    // Keep the SSE stream alive across PJAX <main> swaps while updating per-page live
    // refresh eligibility, generation baseline, and dirty/flash guards.
    document.addEventListener("mixtape:pjax", function (event) {
      var detail = (event && event.detail) || {};
      dirty = false;
      pendingRefresh = false;
      cancelReload();
      loadedAt = Date.now();
      hasInitialFlash = !!document.querySelector(".flash");
      if (typeof detail.uiGen === "number" && Number.isFinite(detail.uiGen) && detail.uiGen > currentGen) {
        currentGen = detail.uiGen;
      }
      pageAllowsLiveRefresh = !!(detail.hasUIGen && isLiveRefreshPath(stripBasePath(window.location.pathname || "/")));
      if (pageAllowsLiveRefresh && !es && !connectTimer && !retryTimer && !document.hidden && !isWindowIdle() && !authFailed && !navigating) {
        connect(false);
      }
    });

    // Defer initial SSE connection briefly (1s) so rapid navigations and immediate
    // post-load restarts don't churn streams; visibilitychange and focus resume still
    // connect immediately.
    if (pageAllowsLiveRefresh && document.visibilityState === "visible" && !isWindowIdle()) {
      connectTimer = window.setTimeout(function () {
        connectTimer = 0;
        connect(false);
      }, 1000);
    }
  }

  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", init);
  else init();
})();

// Unified bottom-left sidebar update button, anchored popover, and Settings #updates
// Hub updater controller. Stays 100% hidden when up to date. Uses createElement + textContent
// exclusively (zero innerHTML, zero inline styles).
(function () {
  var path = window.location.pathname || "/";
  if (
    path === "/a" || path.indexOf("/a/") === 0 ||
    path === "/s" || path.indexOf("/s/") === 0 ||
    path === "/board/preview" || path.indexOf("/board/preview/") === 0
  ) {
    return;
  }

  var desktopState = null;
  var hubState = null;
  var popoverOpen = false;
  var lastUiGen = -1;
  var lastHubFetchAt = 0;
  var hubFetchInFlight = false;
  var desktopPollTimer = 0;
  var restartPollTimer = 0;
  var restartSawDisconnect = false;
  var restartStartVersion = "";
  var restartDeadline = 0;
  var activeAction = ""; // "" | "desktop_install" | "desktop_restart" | "hub_apply" | "hub_check"
  var explicitError = null; // { target: "desktop"|"hub", action: "hub_check"|"hub_apply"|"desktop_install"|"desktop_restart", message: string }
  var handoffState = null; // { code: string, approve: string, cancel: fn }

  var inApp = /\bMixtape(?:Desktop|IOS)\//.test(navigator.userAgent);

  function csrfToken() {
    var m = document.querySelector('meta[name="mixtape-csrf"]');
    return m ? m.getAttribute("content") || "" : "";
  }

  function isOwnerPage() {
    if (!csrfToken()) return false;
    var p = window.location.pathname || "/";
    if (p === "/signin" || p.indexOf("/signin/") === 0 || p === "/setup" || p.indexOf("/setup/") === 0) return false;
    return true;
  }

  function formatVer(raw) {
    if (typeof raw !== "string") return "";
    var clean = raw.trim().replace(/^[vV]/, "");
    return clean ? "v" + clean : "";
  }

  function hasNativePasskey() {
    return !!(window.__MIXTAPE_NATIVE_PASSKEY__ && window.__MIXTAPE_NATIVE_PASSKEY__.available);
  }

  function canTap() {
    return !!window.PublicKeyCredential && (!inApp || hasNativePasskey());
  }

  function isNoLocalPasskey(err) {
    return !!(err && err.mixtapeNoLocalPasskey === true);
  }

  function isCancelled(err) {
    return !!(err && !isNoLocalPasskey(err) && (err.name === "NotAllowedError" || err.name === "AbortError"));
  }

  function toBuf(b64) {
    var s = String(b64).replace(/-/g, "+").replace(/_/g, "/");
    while (s.length % 4) s += "=";
    var bin = atob(s);
    var out = new Uint8Array(bin.length);
    for (var i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out.buffer;
  }

  function toB64(buf) {
    var bytes = new Uint8Array(buf);
    var s = "";
    for (var i = 0; i < bytes.length; i++) s += String.fromCharCode(bytes[i]);
    return btoa(s).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  }

  function plainError(err, fallback) {
    var msg = "";
    if (typeof err === "string") msg = err;
    else if (err && typeof err.error === "string") msg = err.error;
    else if (err && typeof err.message === "string") msg = err.message;
    msg = (msg || "").trim();
    if (!msg) return fallback || "Couldn't complete the update. Try again.";
    if (/github|sha-?256|release server|http \d{3}/i.test(msg)) {
      return fallback || "Couldn't complete the update right now. Try again.";
    }
    return msg;
  }

  function postJson(url, body) {
    return fetch(url, {
      method: "POST",
      credentials: "same-origin",
      headers: {
        "Content-Type": "application/json",
        "Accept": "application/json",
        "X-Mixtape-CSRF": csrfToken()
      },
      body: JSON.stringify(body || {})
    }).then(function (res) {
      return res.text().then(function (raw) {
        var data = null;
        try { data = raw ? JSON.parse(raw) : null; } catch (_) {}
        if (!res.ok) {
          var errMsg = (data && data.error) || raw.trim() || "Couldn't complete the request.";
          throw new Error(errMsg);
        }
        return data || {};
      });
    });
  }

  function runAssertion(pk) {
    var copy = Object.assign({}, pk);
    copy.challenge = toBuf(pk.challenge);
    copy.allowCredentials = (pk.allowCredentials || []).map(function (c) {
      return Object.assign({}, c, { id: toBuf(c.id) });
    });
    return navigator.credentials.get({ publicKey: copy }).then(function (cred) {
      return {
        id: cred.id,
        rawId: toB64(cred.rawId),
        type: cred.type,
        extensions: cred.getClientExtensionResults ? cred.getClientExtensionResults() : {},
        response: {
          authenticatorData: toB64(cred.response.authenticatorData),
          clientDataJSON: toB64(cred.response.clientDataJSON),
          signature: toB64(cred.response.signature),
          userHandle: cred.response.userHandle ? toB64(cred.response.userHandle) : null
        }
      };
    });
  }

  function confirmHubUpdateHandoff() {
    return postJson("/auth/app/confirm/start", { action: "hub_update" }).then(function (start) {
      if (start.grant) return start.grant;
      return new Promise(function (resolve, reject) {
        var cancelled = false;
        var timer = 0;
        handoffState = {
          code: start.code || "",
          approve: start.approve || "/settings#updates",
          cancel: function () {
            cancelled = true;
            if (timer) window.clearTimeout(timer);
            handoffState = null;
            renderAll();
            resolve(null);
          }
        };
        renderAll();
        var until = Date.now() + 5 * 60 * 1000;
        function pollOnce() {
          if (cancelled) return;
          if (Date.now() >= until) {
            handoffState = null;
            renderAll();
            reject(new Error("Confirmation timed out. Try again."));
            return;
          }
          postJson("/auth/app/confirm/poll", { poll: start.poll }).then(function (polled) {
            if (cancelled) return;
            if (polled && polled.grant) {
              handoffState = null;
              renderAll();
              resolve(polled.grant);
              return;
            }
            timer = window.setTimeout(pollOnce, 1500);
          }, function (err) {
            if (cancelled) return;
            handoffState = null;
            renderAll();
            reject(err);
          });
        }
        timer = window.setTimeout(pollOnce, 1500);
      });
    });
  }

  function confirmHubUpdate() {
    if (!canTap()) {
      if (inApp) return confirmHubUpdateHandoff();
      return Promise.reject(new Error("This browser can't confirm with a passkey."));
    }
    return postJson("/auth/confirm/start", { action: "hub_update" }).then(function (start) {
      if (start.grant) return start.grant;
      return runAssertion(start.options.publicKey).then(function (credential) {
        return postJson("/auth/confirm/finish", { flow: start.flow, credential: credential });
      }).then(function (done) {
        return done.grant;
      });
    }).catch(function (err) {
      if (hasNativePasskey() && isNoLocalPasskey(err)) {
        return confirmHubUpdateHandoff();
      }
      if (isCancelled(err)) {
        throw new Error("Passkey confirmation was closed.");
      }
      throw err;
    });
  }

  function desktopBridge() {
    var b = window.__MIXTAPE_DESKTOP__;
    return b && typeof b.getUpdateStatus === "function" ? b : null;
  }

  function stopDesktopPoll() {
    if (desktopPollTimer) {
      window.clearInterval(desktopPollTimer);
      desktopPollTimer = 0;
    }
  }

  function startDesktopPoll() {
    var b = desktopBridge();
    if (desktopPollTimer || !b) return;
    desktopPollTimer = window.setInterval(function () {
      if (document.visibilityState !== "visible") return;
      Promise.resolve(b.getUpdateStatus()).then(function (st) {
        if (st) applyDesktopStatus(st);
        var active = st && (st.state === "downloading" || st.state === "installing");
        if (!active && activeAction !== "desktop_install") stopDesktopPoll();
      }, function () {});
    }, 600);
  }

  function stopRestartPoll() {
    if (restartPollTimer) {
      window.clearTimeout(restartPollTimer);
      restartPollTimer = 0;
    }
  }

  function startRestartPoll(prevVersion) {
    if (restartPollTimer) return;
    restartStartVersion = typeof prevVersion === "string" ? prevVersion : (hubState && hubState.current_version) || "";
    restartSawDisconnect = false;
    restartDeadline = Date.now() + 45000;

    function tick() {
      restartPollTimer = 0;
      if (Date.now() > restartDeadline) {
        if (hubState && hubState.state === "restarting") {
          hubState = Object.assign({}, hubState, { state: "available" });
        }
        explicitError = { target: "hub", action: "hub_apply", message: "Hub is taking longer than expected to restart. Reload to check." };
        activeAction = "";
        renderAll();
        return;
      }
      fetch("/updates/version", {
        method: "GET",
        credentials: "same-origin",
        cache: "no-store",
        headers: { "Accept": "application/json" }
      }).then(function (res) {
        if (!res.ok) {
          restartSawDisconnect = true;
          restartPollTimer = window.setTimeout(tick, 1500);
          return null;
        }
        return res.json();
      }).then(function (data) {
        if (!data) return;
        var nextVer = typeof data.version === "string" ? data.version : "";
        if ((nextVer && restartStartVersion && nextVer !== restartStartVersion) || restartSawDisconnect) {
          window.location.reload();
          return;
        }
        restartPollTimer = window.setTimeout(tick, 1500);
      }).catch(function () {
        restartSawDisconnect = true;
        restartPollTimer = window.setTimeout(tick, 1500);
      });
    }

    restartPollTimer = window.setTimeout(tick, 1500);
  }

  function applyDesktopStatus(st) {
    if (!st || typeof st !== "object") return;
    desktopState = st;
    if (st.state === "downloading" || st.state === "installing") {
      startDesktopPoll();
    } else if (activeAction !== "desktop_install") {
      stopDesktopPoll();
    }
    if (st.state === "ready_to_restart" || st.state === "up_to_date") {
      if (explicitError && explicitError.target === "desktop") explicitError = null;
    }
    renderAll();
  }

  function applyHubStatus(st) {
    if (!st || typeof st !== "object") return;
    hubState = st;
    if (st.state === "restarting") {
      startRestartPoll(st.current_version);
    } else if (st.state === "up_to_date") {
      if (explicitError && explicitError.target === "hub") explicitError = null;
    }
    renderAll();
  }

  function fetchHubStatus(force) {
    if (!isOwnerPage() || !window.fetch) return Promise.resolve();
    var now = Date.now();
    if (!force && (hubFetchInFlight || now - lastHubFetchAt < 1500)) return Promise.resolve();
    hubFetchInFlight = true;
    lastHubFetchAt = now;
    return fetch("/updates/status", {
      method: "GET",
      credentials: "same-origin",
      cache: "no-store",
      headers: { "Accept": "application/json" }
    }).then(function (res) {
      if (!res.ok) return null;
      return res.json();
    }).then(function (data) {
      hubFetchInFlight = false;
      if (data && typeof data === "object") applyHubStatus(data);
    }, function () {
      hubFetchInFlight = false;
    });
  }

  function fetchDesktopStatus() {
    var b = desktopBridge();
    if (!b) return Promise.resolve();
    try {
      return Promise.resolve(b.getUpdateStatus()).then(function (st) {
        if (st) applyDesktopStatus(st);
      }, function () {});
    } catch (_) {
      return Promise.resolve();
    }
  }

  function runDesktopInstall() {
    var b = desktopBridge();
    if (!b || typeof b.installAppUpdate !== "function" || activeAction) return;
    activeAction = "desktop_install";
    explicitError = null;
    desktopState = Object.assign({}, desktopState || {}, { state: "downloading" });
    startDesktopPoll();
    renderAll();
    Promise.resolve(b.installAppUpdate()).then(function (st) {
      activeAction = "";
      stopDesktopPoll();
      if (st && typeof st === "object") applyDesktopStatus(st);
      else fetchDesktopStatus();
      if (st && st.state === "error") {
        explicitError = { target: "desktop", action: "desktop_install", message: plainError(st.error, "Couldn't install the Desktop update. Try again.") };
        renderAll();
      }
      try {
        document.dispatchEvent(new CustomEvent("mixtape:desktop-update", { detail: desktopState }));
      } catch (_) {}
    }, function (err) {
      activeAction = "";
      stopDesktopPoll();
      explicitError = { target: "desktop", action: "desktop_install", message: plainError(err, "Couldn't install the Desktop update. Try again.") };
      fetchDesktopStatus().then(renderAll);
    });
  }

  function runDesktopRestart() {
    var b = desktopBridge();
    if (!b || typeof b.restartToUpdate !== "function" || activeAction) return;
    activeAction = "desktop_restart";
    explicitError = null;
    renderAll();
    Promise.resolve(b.restartToUpdate()).then(function () {
      // App exits cleanly as updated binary takes over.
    }, function (err) {
      activeAction = "";
      explicitError = { target: "desktop", action: "desktop_restart", message: plainError(err, "Couldn't restart Mixtape Desktop. Try again.") };
      setPopoverOpen(true);
      renderAll();
    });
  }

  function runHubApply() {
    if (!isOwnerPage() || !window.fetch || activeAction) return;
    activeAction = "hub_apply";
    explicitError = null;
    renderAll();
    confirmHubUpdate().then(function (grant) {
      if (!grant) {
        activeAction = "";
        renderAll();
        return null;
      }
      hubState = Object.assign({}, hubState || {}, { state: "downloading" });
      renderAll();
      return postJson("/updates/apply", { grant: grant }).then(function (res) {
        activeAction = "";
        if (res && res.restarting) {
          var prevVer = (hubState && hubState.current_version) || "";
          hubState = Object.assign({}, hubState || {}, {
            state: "restarting",
            latest_version: res.target_version || (hubState && hubState.latest_version) || null,
            builds_waiting: typeof res.builds_waiting === "number" ? res.builds_waiting : 0
          });
          renderAll();
          startRestartPoll(prevVer);
        } else {
          hubState = Object.assign({}, hubState || {}, {
            state: "available",
            builds_waiting: typeof res.builds_waiting === "number" ? res.builds_waiting : ((hubState && hubState.builds_waiting) || 0),
            staged_targets: Array.isArray(res.staged_targets) ? res.staged_targets : [],
            hub_managed_reason: res.hub_managed_reason || (hubState && hubState.hub_managed_reason) || null
          });
          renderAll();
          fetchHubStatus(true);
        }
      });
    }).catch(function (err) {
      activeAction = "";
      explicitError = { target: "hub", action: "hub_apply", message: plainError(err, "Couldn't update Mixtape Hub. Try again.") };
      if (hubState && (hubState.state === "downloading" || hubState.state === "applying")) {
        hubState = Object.assign({}, hubState, { state: "available" });
      }
      renderAll();
    });
  }

  function runHubCheck() {
    if (!isOwnerPage() || !window.fetch || activeAction) return;
    activeAction = "hub_check";
    explicitError = null;
    renderAll();
    postJson("/updates/check", {}).then(function (data) {
      activeAction = "";
      if (data && typeof data === "object") {
        if (data.state === "error") {
          explicitError = { target: "hub", action: "hub_check", message: plainError(data.error, "Couldn't check for updates. Try again.") };
        }
        applyHubStatus(data);
      } else {
        fetchHubStatus(true);
      }
    }, function (err) {
      activeAction = "";
      explicitError = { target: "hub", action: "hub_check", message: plainError(err, "Couldn't check for updates. Try again.") };
      renderAll();
    });
  }

  function desktopActiveState() {
    return desktopState && typeof desktopState.state === "string" ? desktopState.state : "";
  }

  function hubActiveState() {
    return hubState && typeof hubState.state === "string" ? hubState.state : "";
  }

  function hubBuildsWaiting() {
    return hubState && typeof hubState.builds_waiting === "number" ? hubState.builds_waiting : 0;
  }

  function hasDesktopUpdate() {
    var st = desktopActiveState();
    return st === "available" || st === "downloading" || st === "installing" || st === "ready_to_restart";
  }

  function hasHubUpdate() {
    var st = hubActiveState();
    return st === "available" || st === "downloading" || st === "applying" || st === "restarting";
  }

  function shouldShowTrigger() {
    var showErr = !!(explicitError && explicitError.action !== "hub_check");
    return hasDesktopUpdate() || hasHubUpdate() || hubBuildsWaiting() > 0 || showErr;
  }

  function computeButtonView() {
    var dState = desktopActiveState();
    var hState = hubActiveState();
    if (hState === "restarting" || activeAction === "desktop_restart") {
      return {
        state: "restarting",
        label: "Restarting…",
        title: "Restarting…",
        ariaLabel: "Restarting to finish update",
        busy: true,
        directRestart: false
      };
    }
    if (dState === "ready_to_restart") {
      return {
        state: "ready_to_restart",
        label: "Restart to update",
        title: "Restart to update",
        ariaLabel: "Restart to update",
        busy: false,
        directRestart: true
      };
    }
    if (
      dState === "downloading" || dState === "installing" ||
      hState === "downloading" || hState === "applying" ||
      activeAction === "desktop_install" || activeAction === "hub_apply"
    ) {
      return {
        state: "updating",
        label: "Updating…",
        title: "Updating…",
        ariaLabel: "Updating Mixtape",
        busy: true,
        directRestart: false
      };
    }
    return {
      state: "available",
      label: "Update",
      title: "Update available",
      ariaLabel: "Update available",
      busy: false,
      directRestart: false
    };
  }

  function setPopoverOpen(open, restoreFocus) {
    popoverOpen = !!open;
    var pop = document.querySelector("[data-update-pop]");
    var btn = document.querySelector("[data-update-trigger]");
    if (pop) pop.hidden = !popoverOpen;
    if (btn) {
      btn.setAttribute("aria-expanded", popoverOpen ? "true" : "false");
      if (!popoverOpen && restoreFocus) btn.focus();
    }
  }

  function buildPopoverRow(titleText, subText, actionNode) {
    var row = document.createElement("div");
    row.className = "rail-update-row";
    var main = document.createElement("div");
    main.className = "rail-update-row-main";
    var title = document.createElement("span");
    title.className = "rail-update-title";
    title.textContent = titleText;
    main.appendChild(title);
    if (subText) {
      var sub = document.createElement("span");
      sub.className = "rail-update-sub";
      sub.textContent = subText;
      main.appendChild(sub);
    }
    row.appendChild(main);
    if (actionNode) {
      var actions = document.createElement("div");
      actions.className = "rail-update-actions";
      actions.appendChild(actionNode);
      row.appendChild(actions);
    }
    return row;
  }

  function makeButton(label, cls, disabled, onClick) {
    var btn = document.createElement("button");
    btn.type = "button";
    btn.className = cls;
    btn.disabled = !!disabled;
    btn.textContent = label;
    btn.addEventListener("click", onClick);
    return btn;
  }

  function buildHandoffBox(extraCls) {
    var hf = document.createElement("div");
    hf.className = extraCls ? "rail-update-handoff " + extraCls : "rail-update-handoff";
    hf.setAttribute("role", "status");
    hf.setAttribute("data-handoff", "");
    var hfText = document.createElement("span");
    hfText.textContent = "Confirm with your passkey in the browser (code ";
    var codeEl = document.createElement("code");
    codeEl.className = "mono";
    codeEl.textContent = handoffState.code;
    hfText.appendChild(codeEl);
    hfText.appendChild(document.createTextNode(")."));
    var hfActions = document.createElement("div");
    hfActions.className = "rail-update-handoff-actions";
    var openLink = document.createElement("a");
    openLink.href = handoffState.approve;
    openLink.target = "_blank";
    openLink.rel = "noopener";
    openLink.className = "button-ink button-small";
    openLink.textContent = "Confirm in browser";
    var cancelBtn = makeButton("Cancel", "button-plain button-small", false, handoffState.cancel);
    hfActions.appendChild(openLink);
    hfActions.appendChild(cancelBtn);
    hf.appendChild(hfText);
    hf.appendChild(hfActions);
    return hf;
  }

  function renderPopover() {
    var pop = document.querySelector("[data-update-pop]");
    if (!pop) return;
    pop.replaceChildren();

    var dState = desktopActiveState();
    var hState = hubActiveState();
    var builds = hubBuildsWaiting();
    var dVer = formatVer(desktopState && desktopState.latest_version);
    var hVer = formatVer(hubState && hubState.latest_version);
    var rowCount = 0;

    // 1. Desktop update row
    if (hasDesktopUpdate()) {
      rowCount += 1;
      if (dState === "ready_to_restart") {
        var rBtn = makeButton(
          activeAction === "desktop_restart" ? "Restarting…" : "Restart to update",
          "button-ink button-small",
          !!activeAction,
          runDesktopRestart
        );
        pop.appendChild(buildPopoverRow(
          dVer ? "Mixtape Desktop " + dVer + " is ready" : "Mixtape Desktop is ready",
          "Restart to finish updating.",
          rBtn
        ));
      } else if (dState === "downloading" || dState === "installing" || activeAction === "desktop_install") {
        pop.appendChild(buildPopoverRow(
          "Updating Mixtape Desktop…",
          dState === "installing" ? "Installing update…" : "Downloading update…",
          null
        ));
      } else if (dState === "available") {
        var canDesktopSelfUpdate = !!(desktopState && desktopState.can_self_update && desktopBridge() && typeof desktopBridge().installAppUpdate === "function");
        if (canDesktopSelfUpdate) {
          var dBtn = makeButton("Update", "button-ink button-small", !!activeAction, runDesktopInstall);
          pop.appendChild(buildPopoverRow(
            dVer ? "Mixtape Desktop " + dVer + " is ready" : "Mixtape Desktop update is ready",
            null,
            dBtn
          ));
        } else {
          pop.appendChild(buildPopoverRow(
            dVer ? "Mixtape Desktop " + dVer + " is ready" : "Mixtape Desktop update is ready",
            "This install is managed externally.",
            null
          ));
        }
      }
    }

    // 2. Hub update row
    if (hasHubUpdate()) {
      rowCount += 1;
      if (hState === "restarting") {
        pop.appendChild(buildPopoverRow(
          "Restarting Mixtape Hub…",
          "This page will reload automatically.",
          null
        ));
      } else if (hState === "downloading" || hState === "applying" || activeAction === "hub_apply") {
        var hubSub = handoffState
          ? "Confirm with your passkey in the browser…"
          : (hState === "applying" ? "Installing update…" : "Downloading update…");
        pop.appendChild(buildPopoverRow(
          "Updating Mixtape Hub…",
          hubSub,
          null
        ));
      } else if (hState === "available") {
        var canSelfHub = !!(hubState && hubState.can_self_update_hub);
        var canStage = !!(hubState && hubState.can_stage_clients);
        if (canSelfHub) {
          var hBtn = makeButton("Update", "button-ink button-small", !!activeAction, runHubApply);
          pop.appendChild(buildPopoverRow(
            hVer ? "Mixtape Hub " + hVer + " is ready" : "Mixtape Hub update is ready",
            null,
            hBtn
          ));
        } else if (canStage) {
          var sBtn = makeButton("Stage updates", "button-ink button-small", !!activeAction, runHubApply);
          var stageRow = buildPopoverRow(
            hVer ? "Mixtape " + hVer + " is ready for your machines" : "Updates are ready for your machines",
            "This Hub is managed externally; staging prepares updates for your machines.",
            sBtn
          );
          stageRow.classList.add("rail-update-row-stack");
          pop.appendChild(stageRow);
        } else {
          pop.appendChild(buildPopoverRow(
            hVer ? "Mixtape Hub " + hVer + " is ready" : "Mixtape Hub update is ready",
            "This Hub is managed externally.",
            null
          ));
        }
      }
    }

    // 3. Staged machine updates row (builds_waiting > 0)
    if (builds > 0) {
      rowCount += 1;
      var form = document.createElement("form");
      form.method = "post";
      form.action = "/send/review";
      form.className = "rail-update-form";
      var csrfInput = document.createElement("input");
      csrfInput.type = "hidden";
      csrfInput.name = "csrf";
      csrfInput.value = csrfToken();
      var nextInput = document.createElement("input");
      nextInput.type = "hidden";
      nextInput.name = "next";
      nextInput.value = "/settings?flash=sent#updates";
      var backInput = document.createElement("input");
      backInput.type = "hidden";
      backInput.name = "back";
      backInput.value = window.location.pathname || "/";
      var sendBtn = document.createElement("button");
      sendBtn.type = "submit";
      sendBtn.className = rowCount === 1 ? "button-ink button-small" : "button-plain button-small";
      sendBtn.textContent = "Send to machines";
      form.appendChild(csrfInput);
      form.appendChild(nextInput);
      form.appendChild(backInput);
      form.appendChild(sendBtn);
      pop.appendChild(buildPopoverRow("Machine updates ready", null, form));
    }

    // 4. Desktop passkey browser hand-off (when confirming Hub update without a local Desktop passkey)
    if (handoffState) {
      pop.appendChild(buildHandoffBox(""));
    }

    // 5. Explicit error row (only after an explicit user click failed)
    if (explicitError) {
      var errBox = document.createElement("div");
      errBox.className = "rail-update-err";
      errBox.setAttribute("role", "alert");
      var errMsg = document.createElement("span");
      errMsg.className = "rail-update-err-msg";
      errMsg.textContent = explicitError.message;
      var retryBtn = makeButton("Try again", "button-plain button-small", !!activeAction, function () {
        var action = explicitError ? explicitError.action : "";
        explicitError = null;
        if (action === "desktop_restart") runDesktopRestart();
        else if (action === "desktop_install") runDesktopInstall();
        else if (action === "hub_check") runHubCheck();
        else if (action === "hub_apply") runHubApply();
      });
      errBox.appendChild(errMsg);
      errBox.appendChild(retryBtn);
      pop.appendChild(errBox);
    }
  }

  function renderRailButton() {
    var wrap = document.querySelector("[data-update-wrap]");
    var btn = document.querySelector("[data-update-trigger]");
    var labelEl = document.querySelector("[data-update-label]");
    if (!wrap || !btn) return;

    var show = shouldShowTrigger();
    wrap.hidden = !show;
    if (!show) {
      if (popoverOpen) setPopoverOpen(false, false);
      var pop = document.querySelector("[data-update-pop]");
      if (pop) pop.replaceChildren();
      return;
    }

    var view = computeButtonView();
    btn.setAttribute("data-state", view.state);
    btn.setAttribute("title", view.title);
    btn.setAttribute("aria-label", view.ariaLabel);
    btn.setAttribute("aria-busy", view.busy ? "true" : "false");
    btn.setAttribute("aria-haspopup", view.directRestart ? "false" : "dialog");
    if (labelEl) labelEl.textContent = view.label;
    if (popoverOpen) renderPopover();
  }

  function renderSettingsHubUpdates() {
    var box = document.querySelector("[data-hub-updates]");
    if (!box) return;
    if (!hubState && !activeAction && !explicitError && !handoffState) return;
    var statusEl = box.querySelector("[data-hub-update-status]");
    var checkBtn = box.querySelector("[data-hub-update-check]");
    var applyBtn = box.querySelector("[data-hub-update-apply]");
    var errEl = box.querySelector("[data-hub-update-error]");

    var hState = hubActiveState();
    var hVer = formatVer(hubState && hubState.latest_version);
    var canSelfHub = !!(hubState && hubState.can_self_update_hub);
    var canStage = !!(hubState && hubState.can_stage_clients);

    var existingHf = box.querySelector(".hub-update-handoff");
    if (handoffState) {
      var nextHf = buildHandoffBox("hub-update-handoff");
      if (existingHf) {
        existingHf.replaceWith(nextHf);
      } else {
        var adv = box.querySelector(".hub-update-advanced");
        if (adv) box.insertBefore(nextHf, adv);
        else box.appendChild(nextHf);
      }
    } else if (existingHf) {
      existingHf.remove();
    }

    if (errEl) {
      if (explicitError && explicitError.target === "hub") {
        errEl.textContent = explicitError.message;
        errEl.hidden = false;
      } else {
        errEl.textContent = "";
        errEl.hidden = true;
      }
    }

    if (activeAction === "hub_check" || hState === "checking") {
      if (statusEl) statusEl.textContent = "Checking for updates…";
      if (checkBtn) {
        checkBtn.disabled = true;
        checkBtn.textContent = "Checking…";
        checkBtn.hidden = false;
      }
      if (applyBtn) applyBtn.hidden = true;
      return;
    }

    if (hState === "restarting") {
      if (statusEl) statusEl.textContent = "Restarting Mixtape Hub… This page will reload automatically.";
      if (checkBtn) checkBtn.hidden = true;
      if (applyBtn) {
        applyBtn.disabled = true;
        applyBtn.textContent = "Restarting…";
        applyBtn.hidden = false;
      }
      return;
    }

    if (hState === "downloading" || hState === "applying" || activeAction === "hub_apply") {
      if (statusEl) {
        statusEl.textContent = handoffState
          ? "Confirm with your passkey in the browser…"
          : (hState === "applying" ? "Installing update…" : "Downloading update…");
      }
      if (checkBtn) checkBtn.hidden = true;
      if (applyBtn) {
        applyBtn.disabled = true;
        applyBtn.textContent = "Updating…";
        applyBtn.hidden = false;
      }
      return;
    }

    if (checkBtn) {
      checkBtn.disabled = !!activeAction;
      checkBtn.textContent = "Check now";
      checkBtn.hidden = false;
    }

    if (hState === "available") {
      if (canSelfHub) {
        if (statusEl) statusEl.textContent = hVer ? "Mixtape Hub " + hVer + " is ready." : "An update is ready.";
        if (applyBtn) {
          applyBtn.disabled = !!activeAction;
          applyBtn.textContent = hVer ? "Update Hub to " + hVer : "Update Hub";
          applyBtn.hidden = false;
        }
      } else if (canStage) {
        if (statusEl) {
          statusEl.textContent = hVer
            ? "Mixtape " + hVer + " is ready for your machines. This Hub binary is managed externally."
            : "An update is ready for your machines. This Hub binary is managed externally.";
        }
        if (applyBtn) {
          applyBtn.disabled = !!activeAction;
          applyBtn.textContent = "Stage updates";
          applyBtn.hidden = false;
        }
      } else {
        if (statusEl) statusEl.textContent = hVer ? "Mixtape Hub " + hVer + " is ready (managed externally)." : "An update is available (managed externally).";
        if (applyBtn) applyBtn.hidden = true;
      }
      return;
    }

    if (hState === "up_to_date") {
      if (statusEl) statusEl.textContent = "Up to date.";
      if (applyBtn) applyBtn.hidden = true;
      return;
    }

    if (statusEl) statusEl.textContent = "Checks quietly in the background.";
    if (applyBtn) applyBtn.hidden = true;
  }

  function renderAll() {
    renderRailButton();
    renderSettingsHubUpdates();
  }

  function wireEvents() {
    document.addEventListener("click", function (event) {
      var trigger = event.target.closest("[data-update-trigger]");
      if (trigger) {
        event.preventDefault();
        var view = computeButtonView();
        if (view.directRestart && !popoverOpen) {
          runDesktopRestart();
          return;
        }
        setPopoverOpen(!popoverOpen, false);
        if (popoverOpen) renderPopover();
        return;
      }

      var checkBtn = event.target.closest("[data-hub-update-check]");
      if (checkBtn) {
        event.preventDefault();
        runHubCheck();
        return;
      }

      var applyBtn = event.target.closest("[data-hub-update-apply]");
      if (applyBtn) {
        event.preventDefault();
        runHubApply();
        return;
      }

      if (popoverOpen) {
        var wrap = document.querySelector("[data-update-wrap]");
        var pop = document.querySelector("[data-update-pop]");
        var path = typeof event.composedPath === "function" ? event.composedPath() : null;
        var inWrap = !!(wrap && (wrap.contains(event.target) || (path && path.indexOf(wrap) !== -1)));
        var inPop = !!(pop && (pop.contains(event.target) || (path && path.indexOf(pop) !== -1)));
        if (!inWrap && !inPop) {
          setPopoverOpen(false, false);
        }
      }
    });

    // Close the update popover first on Escape (capture phase so mobile drawer stays open underneath).
    document.addEventListener("keydown", function (event) {
      if (event.key === "Escape" && popoverOpen) {
        event.preventDefault();
        event.stopPropagation();
        setPopoverOpen(false, true);
      }
    }, true);

    document.addEventListener("mixtape:nav-close", function () {
      if (popoverOpen) setPopoverOpen(false, false);
    });

    document.addEventListener("mixtape:pjax", function () {
      if (popoverOpen) setPopoverOpen(false, false);
      renderSettingsHubUpdates();
    });

    document.addEventListener("mixtape:ui-event", function (event) {
      var detail = (event && event.detail) || {};
      var gen = typeof detail.gen === "number" ? detail.gen : -1;
      var topic = typeof detail.topic === "string" ? detail.topic : "";
      var resumed = detail.resumed === true;
      if (topic !== "update_status" && !resumed) {
        if (gen !== -1) lastUiGen = gen;
        return;
      }
      if (gen !== -1 && gen === lastUiGen && !resumed) return;
      lastUiGen = gen;
      fetchHubStatus(false);
    });

    document.addEventListener("mixtape:desktop-update", function (event) {
      if (event && event.detail) applyDesktopStatus(event.detail);
    });

    var onRawDesktopEvent = function (event) {
      var payload = event && (event.detail || event.payload);
      if (payload && typeof payload === "object") applyDesktopStatus(payload);
    };
    window.addEventListener("update-status-changed", onRawDesktopEvent);
    document.addEventListener("update-status-changed", onRawDesktopEvent);

    document.addEventListener("visibilitychange", function () {
      if (document.hidden || isWindowIdle()) {
        stopDesktopPoll();
      } else {
        fetchDesktopStatus();
      }
    });
    window.addEventListener("mixtape:window-idle", function (event) {
      var idle = !!(event && event.detail && event.detail.idle === true);
      if (idle) {
        stopDesktopPoll();
      } else if (!document.hidden) {
        fetchDesktopStatus();
      }
    });
    window.addEventListener("pagehide", function () {
      stopDesktopPoll();
      stopRestartPoll();
    });
  }

  function initUpdates() {
    wireEvents();
    fetchDesktopStatus();
    fetchHubStatus(true);
    renderAll();
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", initUpdates);
  } else {
    initUpdates();
  }
})();

// One-time dismissible callouts (Home agent tip and Machines T3 Code discovery tip).
// Wired on initial load and after every PJAX swap so overview.html / machines.html need
// no separate page-only script tag.
(function () {
  function wireDismissTips(scope) {
    if (!scope) return;
    function setup(el, key, btnSelector) {
      if (!el || !key) return;
      var dismissed = false;
      try { dismissed = window.localStorage.getItem(key) === "1"; } catch (_) {}
      if (dismissed) {
        el.hidden = true;
        return;
      }
      el.hidden = false;
      var btn = el.querySelector(btnSelector);
      if (btn && !btn.hasAttribute("data-tip-bound")) {
        btn.setAttribute("data-tip-bound", "1");
        btn.addEventListener("click", function () {
          try { window.localStorage.setItem(key, "1"); } catch (_) {}
          el.hidden = true;
        });
      }
    }
    scope.querySelectorAll("[data-dismiss-tip]").forEach(function (el) {
      setup(el, el.getAttribute("data-dismiss-tip"), "[data-tip-dismiss]");
    });
    setup(scope.querySelector("[data-home-tip]"), "mixtape.homeAgentTipDismissed", "[data-home-tip-dismiss]");
  }

  function initTips() {
    wireDismissTips(document);
  }
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", initTips);
  else initTips();
  document.addEventListener("mixtape:pjax", function () {
    wireDismissTips(document.getElementById("main") || document);
  });
})();

// Delegated artifact confirmation and AJAX form handling (also used by Settings -> Artifacts
// so /settings needs no page-only artifacts.js script tag and stays PJAX-compatible).
(function () {
  if (window.__mixtapeArtAjaxBound) return;
  window.__mixtapeArtAjaxBound = true;
  document.addEventListener("submit", function (event) {
    var form = event.target;
    if (!form || !form.getAttribute) return;
    var ask = form.getAttribute("data-art-confirm");
    if (ask && !window.confirm(ask)) {
      event.preventDefault();
      return;
    }
    if (!form.hasAttribute("data-art-ajax")) return;
    event.preventDefault();
    var err = form.querySelector("[data-error]");
    if (err) {
      err.hidden = true;
      err.textContent = "";
    }
    var csrfMeta = document.querySelector('meta[name="mixtape-csrf"]');
    var csrf = csrfMeta ? (csrfMeta.getAttribute("content") || "") : "";
    var params = new URLSearchParams(new FormData(form));
    var submitter = event.submitter;
    if (submitter && submitter.name) {
      params.set(submitter.name, submitter.value);
    }
    var buttons = form.querySelectorAll('button[type="submit"]');
    buttons.forEach(function (b) { b.disabled = true; });
    fetch(form.action, {
      method: "POST",
      headers: {
        "Content-Type": "application/x-www-form-urlencoded",
        "Accept": "application/json",
        "X-Mixtape-Csrf": csrf
      },
      body: params.toString(),
      credentials: "same-origin"
    }).then(function (r) {
      return r.json().catch(function () { return {}; }).then(function (j) {
        if (!r.ok) throw new Error(j.error || ("Hub error " + r.status + "."));
        var next = j.next || location.href;
        var dest = new URL(next, location.href);
        if (dest.origin === location.origin
          && dest.pathname === location.pathname
          && dest.search === location.search
          && dest.hash) {
          if (dest.hash !== location.hash) location.hash = dest.hash;
          location.reload();
        } else {
          location.href = dest.href;
        }
      });
    }).catch(function (e) {
      buttons.forEach(function (b) { b.disabled = false; });
      if (err) {
        err.textContent = e.message;
        err.hidden = false;
      }
    });
  });
})();

// Zero-reload <main> navigation (PJAX) with in-memory hover/pointerdown prefetch
// and on-demand parsing.
// Keeps the persistent left rail, /ui/events SSE stream, and #rail-update widget alive
// across clicks. Strictly in-memory (Map max 4 raw HTML strings, 45s active TTL; never
// persisted to storage, preserving Cache-Control: no-store and Sec-Fetch-Site: same-origin).
// Falls back cleanly to full browser navigation for any ineligible route, unloaded/page-bound
// script, redirect to /signin, non-200/non-HTML answer, or error.
(function () {
  if (!window.fetch || !window.DOMParser || !window.history || typeof window.history.pushState !== "function" || typeof window.Map !== "function") {
    return;
  }

  var PREFETCH_MAX = 4;
  var PREFETCH_TTL_MS = 45000;
  var HOVER_DEBOUNCE_MS = 60;

  // Routes that must always use a full browser navigation (auth, ceremonies, untrusted
  // preview/share frames, native desktop bridge, setup/install, APIs, static assets,
  // and pages with page-bound scripts like /board).
  var SKIP_PREFIXES = [
    "/signin", "/signout", "/auth", "/confirm", "/send",
    "/a", "/s", "/board", "/board/preview", "/_desktop", "/oauth",
    "/setup", "/install", "/api", "/gateway",
    "/mcp/approve", "/mcp/connect",
    "/static", "/updates", "/ui/events", "/sw.js"
  ];

  // Routes that require a signed-in owner session and redirect 302 -> /signin when
  // signed out; idle warm-up and hover prefetch must skip them while signed out.
  var SIGNED_OUT_SKIP_WARM_PREFIXES = [
    "/settings", "/proposals", "/skills/updates/all"
  ];

  // Page-specific scripts that bind directly to <main> DOM nodes on initial load and
  // cannot be safely re-initialized by swapping <main>.
  var PAGE_BOUND_SCRIPTS = {
    "board.js": true,
    "this-machine.js": true
  };

  // Explicit allowlist of same-origin /static/ page scripts safe to lazy-load on PJAX
  // navigation (each re-initializes idempotently via mixtape:pjax / document delegation).
  var PJAX_LOADABLE_SCRIPTS = {
    "agents.js": true,
    "artifacts.js": true
  };

  var pjaxScriptPromises = Object.create(null);

  var cache = new Map();
  var hoverTimer = 0;
  var hoveredLink = null;
  var navSeq = 0;
  var navController = null;
  var currentPathSearch = window.location.pathname + window.location.search;
  var lastKnownGen = null;
  var restorePendingActive = null;

  function readDocUIGen(doc) {
    if (!doc || !doc.body || !doc.body.hasAttribute("data-ui-gen")) return null;
    var v = parseInt(doc.body.getAttribute("data-ui-gen"), 10);
    return Number.isFinite(v) ? v : null;
  }

  function readBodyUIGen() {
    return readDocUIGen(document);
  }

  function hasShell() {
    return !!(document.getElementById("nav-rail") && document.getElementById("main"));
  }

  function sameOriginURL(href) {
    if (!href) return null;
    try {
      var u = new URL(href, window.location.href);
      if (u.origin !== window.location.origin) return null;
      if (u.protocol !== "http:" && u.protocol !== "https:") return null;
      return u;
    } catch (_) {
      return null;
    }
  }

  function hasInvalidPercentEscape(s) {
    for (var i = 0; i < s.length; i++) {
      if (s.charCodeAt(i) === 37) {
        if (i + 2 >= s.length) return true;
        var h1 = s.charCodeAt(i + 1);
        var h2 = s.charCodeAt(i + 2);
        var hex1 = (h1 >= 48 && h1 <= 57) || (h1 >= 65 && h1 <= 70) || (h1 >= 97 && h1 <= 102);
        var hex2 = (h2 >= 48 && h2 <= 57) || (h2 >= 65 && h2 <= 70) || (h2 >= 97 && h2 <= 102);
        if (!hex1 || !hex2) return true;
        i += 2;
      }
    }
    return false;
  }

  function asciiLower(s) {
    var out = "";
    for (var i = 0; i < s.length; i++) {
      var code = s.charCodeAt(i);
      out += (code >= 65 && code <= 90) ? String.fromCharCode(code + 32) : s.charAt(i);
    }
    return out;
  }

  function matchesSkipPrefix(path) {
    for (var i = 0; i < SKIP_PREFIXES.length; i++) {
      var p = SKIP_PREFIXES[i];
      if (path === p || path.indexOf(p + "/") === 0) return true;
    }
    return false;
  }

  function normalizeRoutePath(rawPath) {
    if (typeof rawPath !== "string" || !rawPath || rawPath.charAt(0) !== "/") return null;
    var p = rawPath;
    var qIdx = p.indexOf("?");
    if (qIdx !== -1) p = p.slice(0, qIdx);
    var hIdx = p.indexOf("#");
    if (hIdx !== -1) p = p.slice(0, hIdx);
    if (!p || p.charAt(0) !== "/") return null;
    if (p.indexOf("\\") !== -1 || p.indexOf("\u0000") !== -1) return null;

    var current = p;
    for (var pass = 0; pass < 2; pass++) {
      if (hasInvalidPercentEscape(current)) return null;
      if (current.indexOf("%") === -1) break;
      var next;
      try {
        next = decodeURIComponent(current);
      } catch (_) {
        return null;
      }
      if (next.indexOf("\\") !== -1 || next.indexOf("\u0000") !== -1) return null;
      if (next === current) break;
      current = next;
    }
    if (current.indexOf("\\") !== -1 || current.indexOf("\u0000") !== -1 || current.indexOf("%") !== -1) {
      return null;
    }

    var collapsed = current.replace(/\/+/g, "/");
    var parts = collapsed.split("/");
    var segments = [];
    for (var i = 0; i < parts.length; i++) {
      if (!parts[i]) continue;
      var seg = asciiLower(parts[i]);
      if (seg === "." || seg === "..") return null;
      segments.push(seg);
    }
    return {
      raw: p,
      segments: segments,
      normalized: "/" + segments.join("/")
    };
  }

  function isEligiblePath(rawPath) {
    var stripped = stripBase(rawPath);
    if (stripped === null) return false;
    var parsed = normalizeRoutePath(stripped);
    if (!parsed) return false;
    if (matchesSkipPrefix(parsed.raw) || matchesSkipPrefix(asciiLower(parsed.raw))) return false;
    if (parsed.segments.length > 0) {
      if (parsed.segments[0] === "a" || parsed.segments[0] === "s") return false;
      if (parsed.segments[0] === "board" && parsed.segments.length >= 2 && parsed.segments[1] === "preview") return false;
      // /artifacts/{slug} embeds a sandboxed preview iframe requiring frame-src 'self' CSP;
      // /artifacts and /artifacts/domains have no iframes and stay PJAX-eligible.
      if (parsed.segments[0] === "artifacts" && parsed.segments.length >= 2 && parsed.segments[1] !== "domains") return false;
    }
    if (matchesSkipPrefix(parsed.normalized)) return false;
    return true;
  }

  function isCommonNavigableLink(a) {
    if (!a || a.tagName !== "A") return null;
    var rawHref = a.getAttribute("href");
    if (!rawHref || rawHref.charAt(0) === "#") return null;
    if (a.hasAttribute("download") || a.hasAttribute("data-no-pjax")) return null;
    var target = (a.getAttribute("target") || "").trim().toLowerCase();
    if (target && target !== "_self") return null;
    var rel = (a.getAttribute("rel") || "").toLowerCase();
    if (rel && /\bexternal\b/.test(rel)) return null;
    return sameOriginURL(a.href);
  }

  function isSameURLSelfClick(a) {
    var u = isCommonNavigableLink(a);
    if (!u) return false;
    if (u.pathname !== window.location.pathname || u.search !== window.location.search || u.hash !== "") {
      return false;
    }
    if (isEligiblePath(u.pathname)) return true;
    var stripped = stripBase(u.pathname);
    var parsed = stripped !== null ? normalizeRoutePath(stripped) : null;
    return !!(parsed && (parsed.normalized === "/board" || parsed.normalized === "/artifacts"));
  }

  function eligibleLink(a) {
    var u = isCommonNavigableLink(a);
    if (!u) return null;
    if (!isEligiblePath(u.pathname)) return null;
    // Ignore same-URL clicks (both hash-only browser scroll and non-hash self-clicks).
    if (u.pathname === window.location.pathname && u.search === window.location.search) {
      return null;
    }
    return u;
  }

  function deleteCacheEntry(key) {
    var entry = cache.get(key);
    if (!entry) return;
    if (entry.expiryTimer) {
      window.clearTimeout(entry.expiryTimer);
      entry.expiryTimer = 0;
    }
    cache.delete(key);
  }

  function clearCache() {
    if (hoverTimer) {
      window.clearTimeout(hoverTimer);
      hoverTimer = 0;
    }
    cache.forEach(function (entry) {
      if (!entry) return;
      if (entry.expiryTimer) {
        window.clearTimeout(entry.expiryTimer);
        entry.expiryTimer = 0;
      }
      if (entry.controller && entry.controller !== navController) {
        try { entry.controller.abort(); } catch (_) {}
      }
    });
    cache.clear();
  }

  function cacheKey(u) {
    return u.pathname + u.search;
  }

  function assetPathname(raw) {
    var u = sameOriginURL(raw);
    return u ? u.pathname : null;
  }

  function isPageBoundScript(pathname) {
    if (!pathname) return false;
    var clean = pathname.split("?")[0].split("#")[0];
    var base = asciiLower(clean.split("/").pop() || "");
    if (!base) return false;
    if (PAGE_BOUND_SCRIPTS[base]) return true;
    if (base.slice(-3) !== ".js") return false;
    var keys = Object.keys(PAGE_BOUND_SCRIPTS);
    for (var i = 0; i < keys.length; i++) {
      var stem = keys[i].replace(/\.js$/, "");
      if (base.indexOf(stem + ".") === 0 || base.indexOf(stem + "-") === 0) return true;
    }
    return false;
  }

  function isSignedIn() {
    if (document.body && document.body.hasAttribute("data-signed-in")) {
      return document.body.getAttribute("data-signed-in") === "1";
    }
    return !!document.querySelector('meta[name="mixtape-csrf"]');
  }

  function isSignedOutWarmBlocked(rawPath) {
    if (isSignedIn()) return false;
    var stripped = stripBase(rawPath);
    if (stripped === null) return true;
    var parsed = normalizeRoutePath(stripped);
    if (!parsed) return true;
    for (var i = 0; i < SIGNED_OUT_SKIP_WARM_PREFIXES.length; i++) {
      var p = SIGNED_OUT_SKIP_WARM_PREFIXES[i];
      if (parsed.normalized === p || parsed.normalized.indexOf(p + "/") === 0) return true;
    }
    return false;
  }

  function isPjaxLoadableScript(pathname) {
    if (!pathname || isPageBoundScript(pathname)) return false;
    var stripped = stripBase(pathname);
    if (stripped === null) return false;
    var parsed = normalizeRoutePath(stripped);
    if (!parsed || parsed.segments.length < 2 || parsed.segments.length > 3) return false;
    if (parsed.segments[0] !== "static") return false;
    var base = parsed.segments[parsed.segments.length - 1];
    return !!PJAX_LOADABLE_SCRIPTS[base];
  }

  function ensureScriptsLoaded(scriptPaths) {
    if (!scriptPaths || scriptPaths.length === 0) return Promise.resolve();
    var promises = scriptPaths.map(function (sp) {
      if (pjaxScriptPromises[sp]) return pjaxScriptPromises[sp];
      var already = false;
      document.querySelectorAll("script[src]").forEach(function (s) {
        if (assetPathname(s.getAttribute("src")) === sp) already = true;
      });
      if (already) return Promise.resolve();
      var p = new Promise(function (resolve, reject) {
        var s = document.createElement("script");
        s.src = sp;
        s.async = false;
        s.addEventListener("load", function () { resolve(); }, { once: true });
        s.addEventListener("error", function () {
          delete pjaxScriptPromises[sp];
          s.remove();
          reject(new Error("script load failed: " + sp));
        }, { once: true });
        (document.head || document.documentElement).appendChild(s);
      });
      pjaxScriptPromises[sp] = p;
      return p;
    });
    return Promise.all(promises);
  }

  function checkDocumentCompatibility(freshDoc) {
    if (!freshDoc || !freshDoc.getElementById("main") || !freshDoc.getElementById("nav-rail")) {
      return { compatible: false, missingScripts: [] };
    }
    var curBase = readBase();
    var freshBase = readBase(freshDoc);
    if (curBase !== freshBase) return { compatible: false, missingScripts: [] };
    // Signed-in state must match so passkey.js / optimistic.js and rail controls stay in sync.
    var curSignedIn = isSignedIn();
    var freshSignedIn = freshDoc.body && freshDoc.body.hasAttribute("data-signed-in")
      ? freshDoc.body.getAttribute("data-signed-in") === "1"
      : !!freshDoc.querySelector('meta[name="mixtape-csrf"]');
    if (curSignedIn !== freshSignedIn) return { compatible: false, missingScripts: [] };

    // Never swap a page containing an inline script or an embedded iframe (which may require
    // a relaxed frame-src CSP header that the initial document does not carry).
    if (freshDoc.querySelector("script:not([src])")) return { compatible: false, missingScripts: [] };
    if (freshDoc.querySelector("#main iframe")) return { compatible: false, missingScripts: [] };

    var loadedScripts = Object.create(null);
    document.querySelectorAll("script[src]").forEach(function (s) {
      var p = assetPathname(s.getAttribute("src"));
      if (p) loadedScripts[p] = true;
    });
    var missingScripts = [];
    var seenMissing = Object.create(null);
    var freshScripts = freshDoc.querySelectorAll("script[src]");
    for (var i = 0; i < freshScripts.length; i++) {
      var sp = assetPathname(freshScripts[i].getAttribute("src"));
      if (!sp) return { compatible: false, missingScripts: [] };
      if (isPageBoundScript(sp)) return { compatible: false, missingScripts: [] };
      if (!loadedScripts[sp]) {
        if (!isPjaxLoadableScript(sp)) return { compatible: false, missingScripts: [] };
        if (!seenMissing[sp]) {
          seenMissing[sp] = true;
          missingScripts.push(sp);
        }
      }
    }

    var loadedStyles = Object.create(null);
    document.querySelectorAll('link[rel="stylesheet"][href]').forEach(function (l) {
      var p = assetPathname(l.getAttribute("href"));
      if (p) loadedStyles[p] = true;
    });
    var freshStyles = freshDoc.querySelectorAll('link[rel="stylesheet"][href]');
    for (var j = 0; j < freshStyles.length; j++) {
      var lp = assetPathname(freshStyles[j].getAttribute("href"));
      if (!lp || !loadedStyles[lp]) return { compatible: false, missingScripts: [] };
    }
    return { compatible: true, missingScripts: missingScripts };
  }

  function parseFetchedHTML(html) {
    var freshDoc = new DOMParser().parseFromString(html || "", "text/html");
    var freshSignedIn = freshDoc.body && freshDoc.body.hasAttribute("data-signed-in")
      ? freshDoc.body.getAttribute("data-signed-in") === "1"
      : !!freshDoc.querySelector('meta[name="mixtape-csrf"]');
    var compat = checkDocumentCompatibility(freshDoc);
    if (!compat.compatible) {
      return { compatible: false, doc: null, signedIn: freshSignedIn, missingScripts: [] };
    }
    var freshMain = freshDoc.getElementById("main");
    if (!freshMain) {
      return { compatible: false, doc: null, signedIn: freshSignedIn, missingScripts: [] };
    }
    freshMain.querySelectorAll("script").forEach(function (s) { s.remove(); });
    var freshNav = freshDoc.querySelector("#nav-rail ul.nav");
    if (freshNav) freshNav.querySelectorAll("script").forEach(function (s) { s.remove(); });
    return {
      compatible: true,
      doc: freshDoc,
      signedIn: freshSignedIn,
      missingScripts: compat.missingScripts
    };
  }

  function fetchPage(u, useCache) {
    var key = cacheKey(u);
    var now = Date.now();
    if (useCache && cache.has(key)) {
      var existing = cache.get(key);
      if (now - existing.ts <= PREFETCH_TTL_MS && (!existing.controller || !existing.controller.signal.aborted)) {
        return existing;
      }
      deleteCacheEntry(key);
    }
    if (useCache && cache.size >= PREFETCH_MAX) {
      var oldest = cache.keys().next().value;
      if (oldest !== undefined) deleteCacheEntry(oldest);
    }
    var reqUrl = u.origin + u.pathname + u.search;
    var controller = typeof window.AbortController === "function" ? new window.AbortController() : null;
    var entry = {
      ts: now,
      url: reqUrl,
      html: null,
      finalUrl: null,
      promise: null,
      controller: controller,
      settled: false,
      result: null,
      expiryTimer: 0
    };
    var dropEntry = function () {
      if (cache.get(key) === entry) deleteCacheEntry(key);
    };
    var fetchOpts = {
      method: "GET",
      credentials: "same-origin",
      redirect: "follow",
      headers: { "Accept": "text/html" }
    };
    if (controller) fetchOpts.signal = controller.signal;
    var promise = fetch(reqUrl, fetchOpts).then(function (res) {
      if (res.status !== 200) {
        dropEntry();
        return { fallback: res.url || u.href };
      }
      var finalU = sameOriginURL(res.url || reqUrl);
      if (!finalU || !isEligiblePath(finalU.pathname)) {
        dropEntry();
        return { fallback: res.url || u.href };
      }
      var ct = (res.headers.get("Content-Type") || "").toLowerCase();
      if (ct.indexOf("text/html") !== 0) {
        dropEntry();
        return { fallback: res.url || u.href };
      }
      return res.text().then(function (html) {
        var finalUrl = finalU.pathname + finalU.search + (u.hash || finalU.hash || "");
        var result = {
          html: html,
          url: reqUrl,
          finalUrl: finalUrl,
          ts: Date.now()
        };
        entry.html = html;
        entry.finalUrl = finalUrl;
        entry.settled = true;
        entry.result = result;
        return result;
      });
    }).catch(function () {
      dropEntry();
      return null;
    });
    entry.promise = promise;
    if (useCache) {
      entry.expiryTimer = window.setTimeout(dropEntry, PREFETCH_TTL_MS);
      cache.set(key, entry);
    }
    return entry;
  }

  function syncActiveAttrs(curEl, freshEl) {
    if (!curEl || !freshEl) return;
    if (freshEl.classList.contains("active")) curEl.classList.add("active");
    else curEl.classList.remove("active");
    if (freshEl.hasAttribute("aria-current")) curEl.setAttribute("aria-current", freshEl.getAttribute("aria-current"));
    else curEl.removeAttribute("aria-current");
  }

  function applyOptimisticRailActive(clickedLink) {
    if (restorePendingActive) {
      restorePendingActive();
      restorePendingActive = null;
    }
    if (!clickedLink || !clickedLink.closest || !clickedLink.closest("#nav-rail")) return null;
    var rail = document.getElementById("nav-rail");
    if (!rail) return null;
    var prev = [];
    rail.querySelectorAll('a.active, a[aria-current="page"]').forEach(function (a) {
      prev.push({
        el: a,
        hadActive: a.classList.contains("active"),
        ariaCurrent: a.getAttribute("aria-current")
      });
      a.classList.remove("active");
      a.removeAttribute("aria-current");
    });
    var clickedPrev = {
      el: clickedLink,
      hadActive: clickedLink.classList.contains("active"),
      ariaCurrent: clickedLink.getAttribute("aria-current")
    };
    clickedLink.classList.add("active");
    clickedLink.setAttribute("aria-current", "page");

    var restored = false;
    var restore = function () {
      if (restored) return;
      restored = true;
      if (restorePendingActive === restore) restorePendingActive = null;
      if (clickedPrev.hadActive) clickedPrev.el.classList.add("active");
      else clickedPrev.el.classList.remove("active");
      if (clickedPrev.ariaCurrent !== null) clickedPrev.el.setAttribute("aria-current", clickedPrev.ariaCurrent);
      else clickedPrev.el.removeAttribute("aria-current");
      prev.forEach(function (item) {
        if (item.hadActive) item.el.classList.add("active");
        else item.el.classList.remove("active");
        if (item.ariaCurrent !== null) item.el.setAttribute("aria-current", item.ariaCurrent);
        else item.el.removeAttribute("aria-current");
      });
    };
    restorePendingActive = restore;
    return restore;
  }

  function syncSyncPill(curEl, freshEl, parentEl, insertBeforeEl) {
    if (!curEl && !freshEl) return;
    if (curEl && !freshEl) {
      curEl.remove();
      return;
    }
    if (!curEl && freshEl) {
      if (!parentEl) return;
      var imported = document.importNode(freshEl, true);
      imported.querySelectorAll("script").forEach(function (s) { s.remove(); });
      if (insertBeforeEl && insertBeforeEl.parentNode === parentEl) {
        parentEl.insertBefore(imported, insertBeforeEl);
      } else {
        parentEl.appendChild(imported);
      }
      return;
    }
    ["data-sync", "aria-label", "title"].forEach(function (attr) {
      if (freshEl.hasAttribute(attr)) curEl.setAttribute(attr, freshEl.getAttribute(attr));
      else curEl.removeAttribute(attr);
    });
    var curLed = curEl.querySelector(".led");
    var freshLed = freshEl.querySelector(".led");
    if (curLed && freshLed) curLed.className = freshLed.className;
    var curWord = curEl.querySelector(".label") || curEl.querySelector("span:last-child");
    var freshWord = freshEl.querySelector(".label") || freshEl.querySelector("span:last-child");
    if (curWord && freshWord && curWord !== curLed) curWord.textContent = freshWord.textContent;
  }

  function syncShell(freshDoc) {
    // Title
    if (typeof freshDoc.title === "string" && freshDoc.title) {
      document.title = freshDoc.title;
    }

    // Fresh CSRF token for meta tag and persistent rail sign-out form.
    var freshCsrfMeta = freshDoc.querySelector('meta[name="mixtape-csrf"]');
    var curCsrfMeta = document.querySelector('meta[name="mixtape-csrf"]');
    if (freshCsrfMeta && curCsrfMeta) {
      var token = freshCsrfMeta.getAttribute("content") || "";
      curCsrfMeta.setAttribute("content", token);
      document.querySelectorAll('#nav-rail form.foot-form input[name="csrf"]').forEach(function (inp) {
        inp.value = token;
      });
    }

    // Body data-ui-gen attribute: never rewind backwards on older cached PJAX hits.
    var bodyGen = readBodyUIGen();
    var curGen = bodyGen;
    if (lastKnownGen !== null && (curGen === null || lastKnownGen > curGen)) {
      curGen = lastKnownGen;
    }
    var freshHasUIGen = !!(freshDoc.body && freshDoc.body.hasAttribute("data-ui-gen"));
    var freshGen = readDocUIGen(freshDoc);
    var isStaleShell = freshGen !== null && curGen !== null && freshGen < curGen;
    if (freshHasUIGen) {
      if (isStaleShell) {
        if (bodyGen === null) {
          document.body.setAttribute("data-ui-gen", String(curGen));
        }
      } else {
        document.body.setAttribute("data-ui-gen", freshDoc.body.getAttribute("data-ui-gen"));
      }
    } else {
      document.body.removeAttribute("data-ui-gen");
    }

    // Mobile bar and rail head brand active state.
    syncActiveAttrs(document.querySelector(".mobile-bar a.brand"), freshDoc.querySelector(".mobile-bar a.brand"));
    syncActiveAttrs(document.querySelector("#nav-rail .rail-head a.brand"), freshDoc.querySelector("#nav-rail .rail-head a.brand"));

    // Preserve live sync pills and hub problem dot when swapping in an older cached shell.
    if (!isStaleShell) {
      // Sync LED pills (handle appear / disappear / update cleanly).
      var mobileBar = document.querySelector(".mobile-bar");
      syncSyncPill(
        mobileBar ? mobileBar.querySelector(".mobile-sync") : null,
        freshDoc.querySelector(".mobile-bar .mobile-sync"),
        mobileBar,
        null
      );
      var railFoot = document.querySelector("#nav-rail .rail-foot");
      syncSyncPill(
        railFoot ? railFoot.querySelector(".live-pill") : null,
        freshDoc.querySelector("#nav-rail .rail-foot .live-pill"),
        railFoot,
        railFoot ? railFoot.firstElementChild : null
      );

      // Hub problem dot.
      var curDot = document.querySelector("#nav-rail .hub-line .dot");
      var freshDot = freshDoc.querySelector("#nav-rail .hub-line .dot");
      if (curDot && freshDot) curDot.className = freshDot.className;
    }

    // Nav list active states & badges (preserve existing DOM nodes when section list matches).
    var curNav = document.querySelector("#nav-rail ul.nav");
    var freshNav = freshDoc.querySelector("#nav-rail ul.nav");
    if (curNav && freshNav) {
      freshNav.querySelectorAll("script").forEach(function (s) { s.remove(); });
      var curLinks = curNav.querySelectorAll("a[href]");
      var freshLinks = freshNav.querySelectorAll("a[href]");
      var sameStructure = curLinks.length === freshLinks.length;
      if (sameStructure) {
        for (var i = 0; i < curLinks.length; i++) {
          if (curLinks[i].getAttribute("href") !== freshLinks[i].getAttribute("href")) {
            sameStructure = false;
            break;
          }
        }
      }
      if (sameStructure) {
        for (var k = 0; k < curLinks.length; k++) {
          syncActiveAttrs(curLinks[k], freshLinks[k]);
          if (isStaleShell && curLinks[k].getAttribute("href") === "/board") {
            continue;
          }
          var curBadge = curLinks[k].querySelector(".nav-badge");
          var freshBadge = freshLinks[k].querySelector(".nav-badge");
          if (freshBadge) {
            if (curBadge) {
              curBadge.textContent = freshBadge.textContent;
              curBadge.className = freshBadge.className;
              if (freshBadge.hasAttribute("title")) curBadge.setAttribute("title", freshBadge.getAttribute("title"));
              else curBadge.removeAttribute("title");
              if (freshBadge.hasAttribute("aria-label")) curBadge.setAttribute("aria-label", freshBadge.getAttribute("aria-label"));
              else curBadge.removeAttribute("aria-label");
            } else {
              curLinks[k].appendChild(document.importNode(freshBadge, true));
            }
          } else if (curBadge) {
            curBadge.remove();
          }
        }
      } else {
        var liveBoardBadge = null;
        if (isStaleShell) {
          var curBoardLink = curNav.querySelector('a[href="/board"]');
          var curBoardBadge = curBoardLink ? curBoardLink.querySelector(".nav-badge") : null;
          if (curBoardBadge) liveBoardBadge = curBoardBadge.cloneNode(true);
        }
        var importedNav = document.importNode(freshNav, true);
        if (isStaleShell) {
          var nextBoardLink = importedNav.querySelector('a[href="/board"]');
          if (nextBoardLink) {
            var nextBoardBadge = nextBoardLink.querySelector(".nav-badge");
            if (nextBoardBadge) nextBoardBadge.remove();
            if (liveBoardBadge) nextBoardLink.appendChild(liveBoardBadge);
          }
        }
        curNav.replaceWith(importedNav);
      }
    }

    // Rail footer links (/settings, /_desktop/this-machine, etc.).
    var freshFootByHref = Object.create(null);
    freshDoc.querySelectorAll("#nav-rail .rail-foot a.foot-link[href]").forEach(function (a) {
      freshFootByHref[a.getAttribute("href")] = a;
    });
    document.querySelectorAll("#nav-rail .rail-foot a.foot-link[href]").forEach(function (a) {
      var match = freshFootByHref[a.getAttribute("href")];
      if (match) syncActiveAttrs(a, match);
    });
  }

  function scrollForURL(urlStr) {
    var u = sameOriginURL(urlStr);
    if (u && u.hash && u.hash.length > 1) {
      var id = u.hash.slice(1);
      try { id = decodeURIComponent(id); } catch (_) {}
      var target = document.getElementById(id);
      if (target && typeof target.scrollIntoView === "function") {
        target.scrollIntoView();
        return;
      }
    }
    window.scrollTo(0, 0);
  }

  function navigate(u, isPopstate, clickedLink) {
    var seq = ++navSeq;
    var key = cacheKey(u);
    if (restorePendingActive) {
      restorePendingActive();
      restorePendingActive = null;
    }
    if (navController) {
      try { navController.abort(); } catch (_) {}
      navController = null;
    }

    var entry = fetchPage(u, true);
    var restoreActive = null;
    if (!isPopstate && clickedLink && !entry.settled) {
      restoreActive = applyOptimisticRailActive(clickedLink);
    }

    var fallback = function (url) {
      if (restoreActive) restoreActive();
      if (isPopstate) window.location.reload();
      else window.location.assign(url || u.href);
    };

    var controller = entry.controller;
    navController = controller;

    entry.promise.then(function (result) {
      if (navController === controller) navController = null;
      if (cache.get(key) === entry) deleteCacheEntry(key);
      if (seq !== navSeq) {
        if (restoreActive) restoreActive();
        return;
      }
      if (!result || result.fallback) {
        fallback(result && result.fallback ? result.fallback : u.href);
        return;
      }
      var parsed = parseFetchedHTML(result.html || "");
      var curSignedIn = isSignedIn();
      if (!parsed || !parsed.compatible || !parsed.doc || parsed.signedIn !== curSignedIn) {
        fallback(result.finalUrl || u.href);
        return;
      }
      var freshDoc = parsed.doc;
      var curMain = document.getElementById("main");
      var freshMain = freshDoc.getElementById("main");
      if (!curMain || !freshMain) {
        fallback(result.finalUrl || u.href);
        return;
      }

      var targetFinalUrl = result.finalUrl;
      if (u.hash && targetFinalUrl.indexOf("#") === -1) {
        targetFinalUrl += u.hash;
      }

      var importedMain = document.importNode(freshMain, true);
      importedMain.querySelectorAll("script").forEach(function (s) { s.remove(); });

      if (!isPopstate) {
        if (!history.state || (!history.state.mixtapePjax && !history.state.mixtapeLive)) {
          history.replaceState({ mixtapePjax: true, url: window.location.href }, "", window.location.href);
        }
        if (targetFinalUrl !== window.location.pathname + window.location.search + window.location.hash) {
          history.pushState({ mixtapePjax: true, url: targetFinalUrl }, "", targetFinalUrl);
        }
      }

      restorePendingActive = null;
      syncShell(freshDoc);
      curMain.replaceWith(importedMain);
      currentPathSearch = window.location.pathname + window.location.search;
      scrollForURL(window.location.href);

      var hasUIGen = document.body.hasAttribute("data-ui-gen");
      var uiGen = hasUIGen ? parseInt(document.body.getAttribute("data-ui-gen"), 10) : NaN;
      if (Number.isFinite(uiGen) && (lastKnownGen === null || uiGen > lastKnownGen)) {
        lastKnownGen = uiGen;
      }
      var dispatchPjax = function () {
        document.dispatchEvent(new CustomEvent("mixtape:pjax", {
          detail: {
            url: window.location.href,
            hasUIGen: hasUIGen,
            uiGen: Number.isFinite(uiGen) ? uiGen : null
          }
        }));
      };
      var missing = parsed.missingScripts || [];
      if (missing.length > 0) {
        ensureScriptsLoaded(missing).then(function () {
          if (seq === navSeq) dispatchPjax();
        }, function () {
          if (seq === navSeq) fallback(result.finalUrl || u.href);
        });
      } else {
        dispatchPjax();
      }
    }, function () {
      if (navController === controller) navController = null;
      if (seq === navSeq) fallback(u.href);
      else if (restoreActive) restoreActive();
    });
  }

  // Hover prefetch (debounced ~60ms) on same-origin eligible Hub links.
  document.addEventListener("pointerover", function (event) {
    if (event.pointerType === "touch") return;
    if (navigator.connection && navigator.connection.saveData) return;
    if (!hasShell() || isWindowIdle() || document.documentElement.hasAttribute("data-saving")) return;
    var a = event.target && event.target.closest ? event.target.closest("a[href]") : null;
    if (!a || a === hoveredLink) return;
    if (hoverTimer) {
      window.clearTimeout(hoverTimer);
      hoverTimer = 0;
    }
    hoveredLink = a;
    var u = eligibleLink(a);
    if (!u || isSignedOutWarmBlocked(u.pathname) || cacheKey(u) === currentPathSearch) return;
    hoverTimer = window.setTimeout(function () {
      hoverTimer = 0;
      if (hoveredLink === a && !isWindowIdle() && !document.documentElement.hasAttribute("data-saving")) {
        fetchPage(u, true);
      }
    }, HOVER_DEBOUNCE_MS);
  });

  document.addEventListener("pointerout", function (event) {
    if (!hoveredLink) return;
    if (event.relatedTarget && hoveredLink.contains(event.relatedTarget)) return;
    if (hoverTimer) {
      window.clearTimeout(hoverTimer);
      hoverTimer = 0;
    }
    hoveredLink = null;
  });

  // Immediate prefetch on pointerdown / touchstart.
  function prefetchNow(event) {
    if (event.type === "pointerdown" && (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey)) return;
    if (!hasShell() || document.documentElement.hasAttribute("data-saving")) return;
    var a = event.target && event.target.closest ? event.target.closest("a[href]") : null;
    var u = eligibleLink(a);
    if (!u || isSignedOutWarmBlocked(u.pathname) || cacheKey(u) === currentPathSearch) return;
    if (hoverTimer) {
      window.clearTimeout(hoverTimer);
      hoverTimer = 0;
    }
    fetchPage(u, true);
  }
  document.addEventListener("pointerdown", prefetchNow, { passive: true });
  document.addEventListener("touchstart", prefetchNow, { passive: true });

  // Intercept unmodified primary-button clicks on eligible same-origin Hub links
  // and no-op same-URL non-hash self-clicks.
  document.addEventListener("click", function (event) {
    if (event.defaultPrevented) return;
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    if (!hasShell() || document.documentElement.hasAttribute("data-saving")) return;
    var a = event.target && event.target.closest ? event.target.closest("a[href]") : null;
    if (!a) return;
    if (isSameURLSelfClick(a)) {
      event.preventDefault();
      window.scrollTo(0, 0);
      return;
    }
    var u = eligibleLink(a);
    if (!u) return;
    event.preventDefault();
    navigate(u, false, a);
  });

  // Keep currentPathSearch synced when form[data-live] updates history via pushState/replaceState.
  document.addEventListener("mixtape:live-url", function () {
    currentPathSearch = window.location.pathname + window.location.search;
  });

  // Browser Back / Forward over PJAX, live-filter, and in-page anchor history entries.
  window.addEventListener("popstate", function (event) {
    if (event.state && event.state.mixtapeLive) return;
    var nextPathSearch = window.location.pathname + window.location.search;
    if (nextPathSearch === currentPathSearch) return;
    var u = sameOriginURL(window.location.href);
    if (u && hasShell() && isEligiblePath(u.pathname) && !document.documentElement.hasAttribute("data-saving")) {
      navigate(u, true, null);
    } else {
      window.location.reload();
    }
  });

  // Intercept GET scope/machine switcher forms (#scope-pick / #machine-pick) so switching
  // scope on /instructions, /memory, /skills swaps <main> via PJAX without full reload.
  document.addEventListener("submit", function (event) {
    if (event.defaultPrevented) return;
    var form = event.target;
    if (!form || form.tagName !== "FORM") return;
    if (!form.classList.contains("scope")) return;
    var method = (form.getAttribute("method") || "get").toLowerCase();
    if (method !== "get") return;
    if (!hasShell() || document.documentElement.hasAttribute("data-saving")) return;
    var action = form.getAttribute("action") || window.location.pathname;
    var u = sameOriginURL(action);
    if (!u || !isEligiblePath(u.pathname)) return;
    var qs = new URLSearchParams(new FormData(form)).toString();
    u.search = qs ? ("?" + qs) : "";
    event.preventDefault();
    navigate(u, false, null);
  });

  // Invalidate in-memory prefetch cache immediately on any mutation or live event.
  document.addEventListener("submit", function (event) {
    var form = event.target;
    if (form && form.tagName === "FORM" && form.classList.contains("scope") && ((form.getAttribute("method") || "get").toLowerCase() === "get")) {
      return;
    }
    clearCache();
  }, true);
  document.addEventListener("change", function (event) {
    var el = event.target;
    if (!el || !el.closest) return;
    if (el.closest("form[data-optimistic]") || (el.matches && el.matches("[data-dream-scope]"))) {
      clearCache();
    }
  }, true);
  onSavingChange(clearCache);
  document.addEventListener("visibilitychange", function () {
    if (document.hidden || document.visibilityState !== "visible") clearCache();
  });
  window.addEventListener("mixtape:window-idle", function (event) {
    if (event && event.detail && event.detail.idle === true) clearCache();
  });
  window.addEventListener("pagehide", clearCache);
  window.addEventListener("beforeunload", clearCache);
  document.addEventListener("mixtape:ui-event", function (event) {
    var detail = (event && event.detail) || {};
    var gen = typeof detail.gen === "number" && Number.isFinite(detail.gen) ? detail.gen : null;
    var topic = typeof detail.topic === "string" ? detail.topic : "";
    if (lastKnownGen === null) {
      lastKnownGen = readBodyUIGen();
    }
    if (detail.initial === true && detail.unchanged === true) {
      if (gen !== null && (lastKnownGen === null || gen > lastKnownGen)) lastKnownGen = gen;
      return;
    }
    if (gen !== null && lastKnownGen !== null && gen === lastKnownGen) {
      return;
    }
    var hubRestarted = gen !== null && lastKnownGen !== null && gen < lastKnownGen;
    if (gen !== null && (hubRestarted || lastKnownGen === null || gen > lastKnownGen)) {
      lastKnownGen = gen;
    }
    if (!hubRestarted && (topic === "update_status" || topic === "board")) {
      var base = readBase();
      var homePath = base ? base + "/" : "/";
      var topicPath = base
        ? base + (topic === "board" ? "/board" : "/settings")
        : (topic === "board" ? "/board" : "/settings");
      var keysToDrop = [];
      cache.forEach(function (_val, key) {
        if (
          key === homePath || key.indexOf(homePath + "?") === 0 || (base && key === base) ||
          key === topicPath || key.indexOf(topicPath + "?") === 0 || key.indexOf(topicPath + "/") === 0
        ) {
          keysToDrop.push(key);
        }
      });
      for (var i = 0; i < keysToDrop.length; i++) {
        deleteCacheEntry(keysToDrop[i]);
      }
      return;
    }
    clearCache();
  });
  window.addEventListener("pageshow", function (event) {
    if (event.persisted) clearCache();
  });
})();

// Progressive enhancement for hook Standard / Custom (code) mode toggle under strict CSP.
(function () {
  var STD_STARTER = "#!/bin/sh\nset -eu\n\n";
  var CUSTOM_STARTER =
    "#!/bin/sh\nset -eu\n\n" +
    "case \"${MIXTAPE_HOOK_EVENT:-}\" in\n" +
    "  session-start)\n" +
    "    # Silent exit 0 adds zero token overhead\n" +
    "    ;;\n" +
    "  user-prompt)\n" +
    "    ;;\n" +
    "  pre-tool-use)\n" +
    "    ;;\n" +
    "  post-tool-use)\n" +
    "    ;;\n" +
    "  stop)\n" +
    "    ;;\n" +
    "esac\n" +
    "exit 0\n";

  document.addEventListener("change", function (event) {
    var target = event.target;
    if (!target || target.tagName !== "INPUT") return;
    var form = target.closest ? target.closest("form[data-hook-form]") : null;
    if (!form) return;

    if (target.name === "hook_mode") {
      var mode = target.value === "custom" ? "custom" : "standard";
      form.setAttribute("data-hook-mode", mode);
      if (form.hasAttribute("data-hook-new")) {
        var scriptEl = form.querySelector("#hook-script-text");
        if (scriptEl) {
          if (mode === "custom") {
            if (scriptEl.value.trim() === "" || scriptEl.value === STD_STARTER) {
              scriptEl.setAttribute("data-prev-starter", scriptEl.value);
              scriptEl.value = CUSTOM_STARTER;
            }
          } else if (scriptEl.value === CUSTOM_STARTER && scriptEl.hasAttribute("data-prev-starter")) {
            scriptEl.value = scriptEl.getAttribute("data-prev-starter") || "";
            scriptEl.removeAttribute("data-prev-starter");
          }
        }
      }
      var mf = form.querySelector(".matcher-field[data-matcher-error]");
      if (mf && mode === "standard") {
        mf.removeAttribute("data-matcher-error");
      }
    } else if (target.name === "events" && target.checked && target.value.slice(-8) === "tool-use") {
      var mf2 = form.querySelector(".matcher-field[data-matcher-error]");
      if (mf2) mf2.removeAttribute("data-matcher-error");
    }
  });

  document.addEventListener("input", function (event) {
    var target = event.target;
    if (!target || target.id !== "hook-matcher") return;
    if (target.value.trim() === "") {
      var mf = target.closest ? target.closest(".matcher-field[data-matcher-error]") : null;
      if (mf) mf.removeAttribute("data-matcher-error");
    }
  });
})();

(function () {
  var activeDialog = null;
  function openConfirmModal(title, message, confirmLabel, onConfirm) {
    if (typeof HTMLDialogElement === "undefined") {
      onConfirm();
      return;
    }
    if (activeDialog && activeDialog.parentNode) {
      activeDialog.parentNode.removeChild(activeDialog);
      activeDialog = null;
    }
    var dlg = document.createElement("dialog");
    dlg.className = "confirm-dialog";
    var h = document.createElement("h3");
    h.className = "confirm-dialog-title";
    h.textContent = title || "Confirm";
    var p = document.createElement("p");
    p.className = "confirm-dialog-body";
    p.textContent = message;
    var acts = document.createElement("div");
    acts.className = "confirm-dialog-actions";
    var cancelBtn = document.createElement("button");
    cancelBtn.type = "button";
    cancelBtn.className = "button-plain";
    cancelBtn.textContent = "Cancel";
    var okBtn = document.createElement("button");
    okBtn.type = "button";
    okBtn.className = "button-plain danger";
    okBtn.textContent = confirmLabel || "Confirm";
    acts.appendChild(cancelBtn);
    acts.appendChild(okBtn);
    dlg.appendChild(h);
    dlg.appendChild(p);
    dlg.appendChild(acts);
    document.body.appendChild(dlg);
    activeDialog = dlg;

    function cleanup() {
      if (dlg.open) dlg.close();
      if (dlg.parentNode) dlg.parentNode.removeChild(dlg);
      if (activeDialog === dlg) activeDialog = null;
    }
    cancelBtn.addEventListener("click", cleanup);
    dlg.addEventListener("cancel", function (e) {
      e.preventDefault();
      cleanup();
    });
    okBtn.addEventListener("click", function () {
      cleanup();
      onConfirm();
    });
    dlg.showModal();
  }

  document.addEventListener("submit", function (event) {
    var form = event.target;
    if (!form || form.tagName !== "FORM") return;
    if (form.getAttribute("data-confirmed-submit") === "1") {
      form.removeAttribute("data-confirmed-submit");
      return;
    }
    var msg = form.getAttribute("data-confirm-modal");
    var label = form.getAttribute("data-confirm-label") || "Remove";
    var submitter = event.submitter;
    if (!msg && submitter && submitter.hasAttribute("data-confirm-bulk-delete")) {
      var checked = document.querySelectorAll('input.pick-box[form="' + form.id + '"]:checked').length;
      if (checked <= 0) return;
      msg = checked === 1 ? "Remove 1 selected skill?" : "Remove " + checked + " selected skills?";
      label = "Remove selected";
    }
    if (!msg) return;
    event.preventDefault();
    openConfirmModal(label, msg, label, function () {
      var hidden = form.querySelector('input[name="confirmed"]');
      if (!hidden) {
        hidden = document.createElement("input");
        hidden.type = "hidden";
        hidden.name = "confirmed";
        form.appendChild(hidden);
      }
      hidden.value = "1";
      if (submitter && submitter.name) {
        var actIn = form.querySelector('input[type="hidden"][name="' + submitter.name + '"]');
        if (!actIn) {
          actIn = document.createElement("input");
          actIn.type = "hidden";
          actIn.name = submitter.name;
          form.appendChild(actIn);
        }
        actIn.value = submitter.value;
      }
      form.setAttribute("data-confirmed-submit", "1");
      form.submit();
    });
  });

  // Section header "More" overflow menus: one open at a time, close on Escape,
  // outside click, or menu item click; never bubble into parent collapsible headers.
  function openMoreMenus() {
    return Array.prototype.slice.call(document.querySelectorAll("details[data-more-menu][open]"));
  }
  document.addEventListener("click", function (event) {
    var menu = event.target.closest ? event.target.closest("details[data-more-menu]") : null;
    if (menu) {
      event.stopPropagation();
      if (event.target.closest(".more-menu-item")) {
        menu.removeAttribute("open");
      }
    }
    openMoreMenus().forEach(function (other) {
      if (other !== menu) other.removeAttribute("open");
    });
  });
  document.addEventListener("keydown", function (event) {
    if (event.key !== "Escape") return;
    var open = openMoreMenus();
    if (open.length === 0) return;
    event.preventDefault();
    open.forEach(function (m) { m.removeAttribute("open"); });
    var sum = open[0].querySelector("summary");
    if (sum) sum.focus();
  });
})();
})();
