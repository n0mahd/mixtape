// Mixtape page behaviour. Loaded from /static so the CSP needs no inline script.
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
  // Only MixtapeDesktop/2+ loads the native /_desktop/this-machine bridge, so older v1
  // desktop builds never see a link they can't handle.
  applyTheme(currentTheme());
  root.classList.add("js");
  if (/\bMixtapeDesktop\/([2-9]|\d{2,})\b/.test(navigator.userAgent)) root.classList.add("in-desktop-app");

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
      if (det) det.open = false;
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

  // Client-side list filter (MCP, Hooks, Subagents, Add from GitHub Step 2).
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
      document.querySelectorAll("details.confirm-remove[open]").forEach(function (d) { d.open = false; });
    }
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
  function pollAll() {
    if (document.hidden) return;
    document.querySelectorAll("[data-poll]").forEach(function (el) { poll(el, false); });
  }
  window.setInterval(pollAll, 10000);
  document.addEventListener("mixtape:poll", pollAll);
  document.addEventListener("visibilitychange", function () {
    if (document.hidden) return;
    pollAll();
    autoRefreshAll();
  });

  // Optional per-page Auto-refresh toggle (e.g. /mcp/activity): off by default, polls
  // same-origin current URL via get() + fragment() (strips <script>).
  var autoTimers = typeof WeakMap === "function" ? new WeakMap() : null;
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
    if (document.hidden || btn.getAttribute("aria-checked") !== "true") return;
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

  document.addEventListener("DOMContentLoaded", function () {
    applyTheme(currentTheme());
    settle(document);
    syncNavInert();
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
  document.addEventListener("DOMContentLoaded", function () {
    if (!canCopy) {
      document.querySelectorAll("[data-home-tip-copy]").forEach(function (b) { b.hidden = true; });
      return;
    }
    document.querySelectorAll("button[data-copy], button[data-copy-href]").forEach(function (b) { b.hidden = false; });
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
})();

// Owner live refresh: zero-polling push via GET /ui/events (generation tick only).
// Active only on signed-in safe GET pages (<body data-ui-gen="...">), open only while
// visible, closed when hidden/pagehide, and reconnected lazily on visibilitychange/focus.
// On [data-poll] pages (e.g. /machines), triggers the existing in-place poller instead of
// reloading. Never clobbers unsaved edits, focused inputs, open dialogs, passkey ceremonies,
// one-time secrets/pairing codes, active navigations, or same-page optimistic saves.
(function () {
  if (!window.EventSource) return;

  function init() {
    var body = document.body;
    if (!body || !body.hasAttribute("data-ui-gen")) return;
    var currentGen = parseInt(body.getAttribute("data-ui-gen"), 10);
    if (!Number.isFinite(currentGen)) return;

    // Defense-in-depth alongside server-side Page::ui_gen gating: never auto-reload
    // editors, wizards, review/approval ceremonies, or POST-rendered pair pages.
    var path = window.location.pathname || "/";
    if (
      /\/(edit|new|add|confirm|tidy|compare|compare-copies|update)(\/|$)/.test(path) ||
      /^\/(skills\/add-github|skills\/updates\/all|mcp\/bring-in\/key|send\/(review|check)|mcp\/(approve|connect)|machines\/pair|auth|setup|signin)(\/|$)/.test(path) ||
      /\/(rename|delete)\//.test(path) ||
      /^\/instructions\/[^/]+\/[^/]+\//.test(path)
    ) {
      return;
    }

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
      if (document.querySelector("dialog[open]")) return true;
      if (document.querySelector("[data-handoff], [data-sending], [data-delegation-unlock]:disabled")) return true;
      if (document.querySelector('form[aria-busy="true"], form[data-busy] button[type="submit"]:disabled')) return true;
      if (document.querySelector("details.confirm-remove[open]")) return true;
      // Never lose a shown-once CLI token, share link, or pairing command/QR.
      if (document.querySelector("[data-token], .pair-qr-row")) return true;
      return false;
    }

    function doReload() {
      if (reloading || navigating || document.hidden || isBlocked()) {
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
          if (res.ok && !navigating && !document.hidden && !isBlocked()) {
            closeStream();
            window.location.reload();
          } else {
            reloading = false;
            if (res.status === 404 || res.status === 410) {
              currentGen = pendingGen;
              pendingRefresh = false;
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
      if (isBlocked()) {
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

    function onState(gen, fromResume) {
      if (typeof gen !== "number" || !Number.isFinite(gen)) return;
      if (gen === currentGen) return;
      // Hub restarted and reset its monotonic counter: adopt the new baseline without reloading.
      if (gen < currentGen) {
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
        if (!document.hidden && !navigating) {
          document.dispatchEvent(new CustomEvent("mixtape:board-refresh"));
        }
        return;
      }
      // Pages with [data-poll] (such as /machines) refresh in place without a full reload.
      if (document.querySelector("[data-poll]")) {
        currentGen = gen;
        pendingRefresh = false;
        cancelReload();
        if (!document.hidden && !navigating) {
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
      if (authFailed || navigating || document.hidden || es || retryTimer) return;
      var delay = Math.min(30000, 2000 * Math.pow(2, Math.min(retries, 4)));
      retries += 1;
      retryTimer = window.setTimeout(function () {
        retryTimer = 0;
        if (authFailed || navigating || document.hidden || es) return;
        if (needsAuthProbe && window.fetch) {
          fetch("/ui/events", {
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
      if (authFailed || navigating || document.hidden || es) return;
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
        stream = new EventSource("/ui/events");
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
        var resumed = first && fromResume;
        first = false;
        if (data && typeof data.gen === "number") onState(data.gen, resumed);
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
    if (window.MutationObserver) {
      new MutationObserver(function () {
        markOptimistic();
      }).observe(document.documentElement, { attributes: true, attributeFilter: ["data-saving"] });
    }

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
      var fromResume = wasHiddenOrBlurred;
      wasHiddenOrBlurred = false;
      retries = 0;
      connect(fromResume);
      if (pendingRefresh && !isBlocked()) scheduleRefresh();
    });

    window.addEventListener("focus", function () {
      if (document.hidden || authFailed || navigating) return;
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
      if (event.persisted && !document.hidden) {
        retries = 0;
        connect(true);
      }
    });

    // Defer initial SSE connection briefly (1s) so rapid navigations and immediate
    // post-load restarts don't churn streams; visibilitychange and focus resume still
    // connect immediately.
    if (document.visibilityState === "visible") {
      connectTimer = window.setTimeout(function () {
        connectTimer = 0;
        connect(false);
      }, 1000);
    }
  }

  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", init);
  else init();
})();

// Mixtape Desktop sidebar update indicator: quietly queries read-only getUpdateStatus()
// once on load on paired Desktop pages and reveals a calm dot on "This machine" ONLY when
// an update is available or ready to restart. Invisible in browsers and when up to date.
(function () {
  var DEFAULT_HREF = "/_desktop/this-machine";
  var DEFAULT_TITLE = "This machine's local sync and browser sign-ins";
  var DEFAULT_LABEL = "This machine";

  function applyDesktopUpdateIndicator(st) {
    var link = document.querySelector('.rail-foot a.foot-link[href^="/_desktop/this-machine"]');
    if (!link) return;
    var dot = link.querySelector("[data-desktop-update-dot]");
    if (!dot) return;
    var state = st && typeof st.state === "string" ? st.state : "";
    var ready = state === "ready_to_restart";
    var showDot = state === "available" || ready;
    dot.hidden = !showDot;
    dot.classList.toggle("is-ready", ready);
    if (!showDot) {
      link.setAttribute("href", DEFAULT_HREF);
      link.setAttribute("title", DEFAULT_TITLE);
      link.setAttribute("aria-label", DEFAULT_LABEL);
      return;
    }
    link.setAttribute("href", "/_desktop/this-machine#app-updates");
    var rawVer = st && typeof st.latest_version === "string" ? st.latest_version.trim().replace(/^[vV]/, "") : "";
    var ver = rawVer ? "v" + rawVer : "";
    if (ready) {
      link.setAttribute("title", ver ? "Mixtape Desktop " + ver + " ready — click to restart" : "Mixtape Desktop update ready — click to restart");
      link.setAttribute("aria-label", ver ? "This machine — Mixtape Desktop " + ver + " ready to restart" : "This machine — Mixtape Desktop update ready to restart");
    } else {
      link.setAttribute("title", ver ? "Mixtape Desktop " + ver + " available" : "Mixtape Desktop update available");
      link.setAttribute("aria-label", ver ? "This machine — Mixtape Desktop " + ver + " available" : "This machine — Mixtape Desktop update available");
    }
  }

  function queryDesktopUpdate() {
    var bridge = window.__MIXTAPE_DESKTOP__;
    if (!bridge || typeof bridge.getUpdateStatus !== "function") return;
    try {
      Promise.resolve(bridge.getUpdateStatus()).then(applyDesktopUpdateIndicator, function () {});
    } catch (_) { /* ignore */ }
  }

  document.addEventListener("mixtape:desktop-update", function (event) {
    applyDesktopUpdateIndicator(event && event.detail);
  });

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", queryDesktopUpdate);
  } else {
    queryDesktopUpdate();
  }
})();
