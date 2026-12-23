// Mixtape Hub Live Work Board behavior (/board).
// Loaded from /static so CSP needs no inline script or inline styles.
// Strictly uses DOM APIs (createElement/textContent/importNode) with zero HTML string injection.
(function () {
  var root = document.getElementById("board-root");
  if (!root) return;

  var activeTab = root.getAttribute("data-active-tab") || "needs";
  var activeFeature = root.getAttribute("data-active-feature") || "";
  var activeCardId = root.getAttribute("data-active-need") || null;
  var initialReaderKey = root.getAttribute("data-open-reader-key") || null;
  var openReaderKey = (activeTab === "running" && initialReaderKey) ? initialReaderKey : null;
  var openDoneReaderKey = (activeTab === "done" && initialReaderKey) ? initialReaderKey : null;
  var activityOpen = false;
  var mobileFiltersOpen = false;
  var answeredIds = {};
  var sessionReplies = [];
  var toastTimer = 0;
  var refreshing = false;
  var pendingRefresh = false;
  var needCache = {};
  var needInFlight = {};
  var readerInFlight = {};

  function resetCardScroll(card) {
    if (!card) return;
    var scroller = card.querySelector(".board-card-scroll");
    if (scroller) scroller.scrollTop = 0;
    var body = card.querySelector(".board-card-body");
    if (body) body.scrollTop = 0;
  }

  function syncMobileFiltersState() {
    var hasForm = !!root.querySelector("[data-board-filters]");
    if (!hasForm) mobileFiltersOpen = false;
    if (mobileFiltersOpen) {
      root.setAttribute("data-filters-open", "true");
    } else {
      root.removeAttribute("data-filters-open");
    }
    var toggle = root.querySelector("[data-mobile-filter-toggle]");
    if (toggle) {
      toggle.setAttribute("aria-expanded", mobileFiltersOpen ? "true" : "false");
      var dot = toggle.querySelector("[data-filter-active-badge]");
      if (dot) {
        dot.hidden = !isBoardFiltered();
      }
    }
  }

  function showToast(msg) {
    var bar = root.querySelector("[data-board-toast]");
    var text = root.querySelector("[data-board-toast-text]");
    if (!bar || !text) return;
    text.textContent = msg;
    bar.hidden = false;
    if (toastTimer) window.clearTimeout(toastTimer);
    toastTimer = window.setTimeout(function () {
      bar.hidden = true;
    }, 3400);
  }

  var supportsFieldSizing = !!(window.CSS && typeof window.CSS.supports === "function" && window.CSS.supports("field-sizing", "content"));

  function autoGrowTextarea(el) {
    if (!el || el.tagName !== "TEXTAREA") return;
    if (supportsFieldSizing) return;
    var text = el.value || "";
    var lines = text ? text.split("\n") : [""];
    var approxCols = Math.max(20, Math.floor((el.clientWidth || 320) / 8));
    var rows = 0;
    for (var i = 0; i < lines.length; i++) {
      rows += Math.max(1, Math.ceil((lines[i].length || 1) / approxCols));
    }
    el.rows = Math.max(1, Math.min(rows, 5));
  }

  function allNeedCards() {
    var stack = root.querySelector("[data-needs-stack]");
    if (!stack) return [];
    return Array.prototype.slice.call(stack.querySelectorAll("[data-need-card]"));
  }

  function visibleNeedCards() {
    return allNeedCards().filter(function (card) {
      var id = card.getAttribute("data-need-id") || "";
      return !id || !answeredIds[id];
    });
  }

  function closeQueuePopover() {
    var pop = root.querySelector("[data-queue-popover]");
    var btn = root.querySelector("[data-queue-toggle]");
    if (pop) pop.hidden = true;
    if (btn) btn.setAttribute("aria-expanded", "false");
  }

  function renderQueuePopover(cards, currentIdx) {
    var pop = root.querySelector("[data-queue-popover]");
    if (!pop) return;
    pop.textContent = "";

    var head = document.createElement("div");
    head.className = "board-queue-pop-head";
    var hLeft = document.createElement("span");
    hLeft.textContent = "Needs your answer";
    var hRight = document.createElement("span");
    hRight.textContent = cards.length + " open";
    head.appendChild(hLeft);
    head.appendChild(hRight);
    pop.appendChild(head);

    cards.forEach(function (card, idx) {
      var item = document.createElement("button");
      item.type = "button";
      item.className = "board-queue-pop-item" + (idx === currentIdx ? " current" : "");
      item.setAttribute("role", "menuitem");
      item.setAttribute("data-jump-need", card.getAttribute("data-need-id") || "");

      var meta = document.createElement("div");
      meta.className = "board-queue-pop-meta";
      var num = document.createElement("span");
      num.textContent = (idx + 1) + ".";
      var proj = document.createElement("strong");
      proj.textContent = card.getAttribute("data-project") || "";
      var kind = document.createElement("span");
      kind.textContent = "\u00b7 " + (card.getAttribute("data-kind") || "");
      meta.appendChild(num);
      meta.appendChild(proj);
      meta.appendChild(kind);
      var updated = card.getAttribute("data-updated") || "";
      if (updated) {
        var tm = document.createElement("span");
        tm.className = "board-queue-pop-time";
        tm.textContent = updated;
        meta.appendChild(tm);
      }

      var title = document.createElement("div");
      title.className = "board-queue-pop-title";
      title.textContent = card.getAttribute("data-headline") || "";

      item.appendChild(meta);
      item.appendChild(title);
      pop.appendChild(item);
    });
  }

  function renderSessionSentLog() {
    var log = root.querySelector("[data-session-sent-log]");
    if (!log) return;
    if (sessionReplies.length === 0) {
      log.hidden = true;
      log.textContent = "";
      return;
    }
    log.textContent = "";
    sessionReplies.forEach(function (entry) {
      var row = document.createElement("div");
      row.className = "board-sent-log-row";

      var meta = document.createElement("div");
      meta.className = "board-card-meta-row";
      if (entry.project) {
        var p = document.createElement("span");
        p.className = "board-meta-project";
        p.textContent = entry.project;
        meta.appendChild(p);
      }
      if (entry.machine) {
        var m = document.createElement("span");
        m.className = "meta-host";
        m.textContent = entry.machine;
        meta.appendChild(m);
      }
      var tm = document.createElement("span");
      tm.className = "board-meta-time";
      tm.textContent = "Just now";
      meta.appendChild(tm);

      var headline = document.createElement("div");
      headline.className = "board-meta-quiet";
      headline.textContent = entry.headline || "";

      var reply = document.createElement("div");
      reply.className = "board-sent-log-reply";
      reply.textContent = "\u201c" + entry.reply + "\u201d";

      row.appendChild(meta);
      if (entry.headline) row.appendChild(headline);
      row.appendChild(reply);
      log.appendChild(row);
    });
    log.hidden = false;
  }

  function isBoardFiltered() {
    var projSel = root.querySelector('select[data-board-filter="project"]');
    if (projSel && projSel.value && projSel.value !== "all") return true;
    var machSel = root.querySelector('select[data-board-filter="machine"]');
    if (machSel && machSel.value && machSel.value !== "all") return true;
    try {
      var u = new URL(window.location.href);
      var p = u.searchParams.get("project") || "";
      var m = u.searchParams.get("machine") || "";
      if ((p && p !== "all") || (m && m !== "all")) return true;
    } catch (_) {}
    return false;
  }

  function updateRailBadgeCount(count) {
    var navLink = document.querySelector('#nav-rail a[href="/board"]');
    if (!navLink) return;
    var badge = navLink.querySelector(".nav-badge");
    if (count > 0) {
      if (!badge) {
        badge = document.createElement("span");
        badge.className = "nav-badge";
        navLink.appendChild(badge);
      }
      badge.textContent = String(count);
      badge.setAttribute("aria-label", count + " waiting on you");
    } else if (badge) {
      badge.remove();
    }
  }

  function syncURLState() {
    if (!window.history || typeof window.history.replaceState !== "function") return;
    try {
      var u = new URL(window.location.href);
      if (activeTab === "needs") u.searchParams.delete("tab");
      else u.searchParams.set("tab", activeTab);
      if (activeFeature) u.searchParams.set("feature", activeFeature);
      else u.searchParams.delete("feature");
      var projSel = root.querySelector('select[data-board-filter="project"]');
      if (projSel) {
        if (projSel.value) u.searchParams.set("project", projSel.value);
        else u.searchParams.delete("project");
      }
      var machSel = root.querySelector('select[data-board-filter="machine"]');
      if (machSel) {
        if (machSel.value) u.searchParams.set("machine", machSel.value);
        else u.searchParams.delete("machine");
      }
      if (u.href !== window.location.href) {
        window.history.replaceState(window.history.state, "", u.href);
      }
    } catch (_) {}
  }

  function findFeatureCard(slug) {
    if (!slug) return null;
    var cards = root.querySelectorAll("[data-feature-card]");
    for (var i = 0; i < cards.length; i++) {
      if (cards[i].getAttribute("data-feature-card") === slug) return cards[i];
    }
    return null;
  }

  function syncFeatureFilterState() {
    var featCard = findFeatureCard(activeFeature);
    if (activeFeature && !featCard) {
      activeFeature = "";
    }
    root.setAttribute("data-active-feature", activeFeature);

    var featTitle = featCard ? (featCard.getAttribute("data-feature-title") || activeFeature) : "";
    var featTotal = featCard ? (featCard.getAttribute("data-feature-total") || "") : "";
    var featTone = featCard ? (featCard.getAttribute("data-feature-tone") || "") : "";

    root.querySelectorAll("[data-feature-card]").forEach(function (card) {
      var isSel = activeFeature !== "" && card.getAttribute("data-feature-card") === activeFeature;
      card.setAttribute("aria-pressed", isSel ? "true" : "false");
    });

    root.querySelectorAll("[data-feature-filter-row]").forEach(function (row) {
      row.hidden = activeFeature === "";
      var lbl = row.querySelector("[data-feature-filter-label]");
      if (lbl) lbl.textContent = featTitle;
      var clearBtn = row.querySelector("[data-clear-feature]");
      if (clearBtn) {
        clearBtn.setAttribute("aria-label", featTitle ? ("Clear " + featTitle + " filter") : "Clear feature filter");
      }
    });

    // Filter Running tab groups & rows
    var runningVisibleCount = 0;
    var anyRunningGroupVisible = false;
    ["ready-to-deploy", "working-now", "up-next"].forEach(function (groupKey) {
      var groupEl = root.querySelector('[data-ws-group="' + groupKey + '"]');
      if (!groupEl) return;
      var rows = Array.prototype.slice.call(groupEl.querySelectorAll("[data-running-row]"));
      var visible = 0;
      rows.forEach(function (row) {
        var rowFeat = row.getAttribute("data-feature") || "";
        var show = activeFeature === "" || rowFeat === activeFeature;
        row.hidden = !show;
        var chip = row.querySelector("[data-row-feature-chip]");
        if (chip) chip.hidden = activeFeature !== "";
        if (show) visible++;
      });
      groupEl.hidden = visible === 0;
      var countEl = groupEl.querySelector("[data-group-count]");
      if (countEl) countEl.textContent = String(visible);
      if (visible > 0) {
        anyRunningGroupVisible = true;
        if (groupKey !== "up-next") runningVisibleCount += visible;
      }
    });

    var countRunning = root.querySelector("[data-count-running]");
    if (countRunning) countRunning.textContent = String(runningVisibleCount);

    var filteredEmpty = root.querySelector("[data-running-filtered-empty]");
    if (filteredEmpty) {
      var showFilteredEmpty = activeFeature !== "" && !anyRunningGroupVisible;
      filteredEmpty.hidden = !showFilteredEmpty;
      if (showFilteredEmpty) {
        var tEl = filteredEmpty.querySelector("[data-filtered-empty-title]");
        var sEl = filteredEmpty.querySelector("[data-filtered-empty-sub]");
        if (tEl) {
          tEl.textContent = featTone === "live"
            ? (featTitle + " is all done and live.")
            : ("Nothing running in " + featTitle + " right now.");
        }
        if (sEl) {
          sEl.textContent = featTone === "live" && featTotal
            ? ("All " + featTotal + " items have shipped.")
            : "Active work appears here automatically.";
        }
      }
    }

    // Filter Done tab rows
    var doneSection = root.querySelector("[data-ws-done]");
    if (doneSection) {
      var doneRows = Array.prototype.slice.call(doneSection.querySelectorAll("[data-done-row]"));
      var doneVisible = 0;
      doneRows.forEach(function (row) {
        var rowFeat = row.getAttribute("data-feature") || "";
        var show = activeFeature === "" || rowFeat === activeFeature;
        row.hidden = !show;
        var chip = row.querySelector("[data-row-feature-chip]");
        if (chip) chip.hidden = activeFeature !== "";
        if (show) doneVisible++;
      });
      var doneCountEl = doneSection.querySelector("[data-done-group-count]");
      if (doneCountEl) doneCountEl.textContent = String(doneVisible);
      var tabDoneCount = root.querySelector("[data-count-done]");
      if (tabDoneCount) tabDoneCount.textContent = String(doneVisible);
      var doneEmpty = doneSection.querySelector("[data-done-filtered-empty]");
      if (doneEmpty) {
        doneEmpty.hidden = !(doneRows.length > 0 && doneVisible === 0);
      }
    }
  }

  function buildBoardFetchURL(extraParams) {
    try {
      var u = new URL(window.location.href);
      u.searchParams.delete("need");
      u.searchParams.delete("reader");
      if (extraParams) {
        Object.keys(extraParams).forEach(function (k) {
          if (extraParams[k]) u.searchParams.set(k, extraParams[k]);
        });
      }
      return u.href;
    } catch (_) {
      return window.location.href;
    }
  }

  function applyHydratedNeedCard(targetCard, sourceCard) {
    if (!targetCard || !sourceCard) return;
    var imported = document.importNode(sourceCard, true);
    imported.hidden = targetCard.hidden;
    imported.removeAttribute("data-need-lazy");
    targetCard.replaceWith(imported);
    if (!imported.hidden) {
      var ta = imported.querySelector("textarea.board-reply-input");
      if (ta) autoGrowTextarea(ta);
    }
  }

  function fetchNeedCard(needId, hydrateImmediately) {
    if (!needId || !window.fetch || !window.DOMParser) return;
    if (needCache[needId]) {
      if (hydrateImmediately) {
        var cachedCards = allNeedCards();
        for (var c = 0; c < cachedCards.length; c++) {
          if (cachedCards[c].getAttribute("data-need-id") === needId && cachedCards[c].hasAttribute("data-need-lazy")) {
            applyHydratedNeedCard(cachedCards[c], needCache[needId]);
            break;
          }
        }
      }
      return;
    }
    if (needInFlight[needId]) return;
    needInFlight[needId] = true;
    fetch(buildBoardFetchURL({ need: needId }), {
      method: "GET",
      credentials: "same-origin",
      cache: "no-store"
    }).then(function (res) {
      return res.ok ? res.text() : null;
    }).then(function (html) {
      delete needInFlight[needId];
      if (!root.isConnected || !html) return;
      var doc = new DOMParser().parseFromString(html, "text/html");
      doc.querySelectorAll("script").forEach(function (s) { s.remove(); });
      var fresh = null;
      doc.querySelectorAll("[data-need-card]").forEach(function (c) {
        if (c.getAttribute("data-need-id") === needId && !c.hasAttribute("data-need-lazy")) {
          fresh = c;
        }
      });
      if (!fresh) return;
      needCache[needId] = fresh;
      if (hydrateImmediately || activeCardId === needId) {
        var cards = allNeedCards();
        for (var i = 0; i < cards.length; i++) {
          if (cards[i].getAttribute("data-need-id") === needId && cards[i].hasAttribute("data-need-lazy")) {
            applyHydratedNeedCard(cards[i], fresh);
            break;
          }
        }
      }
    }).catch(function () {
      delete needInFlight[needId];
    });
  }

  function ensureNeedHydrated(card, cards, currentIdx) {
    if (!card) return;
    var needId = card.getAttribute("data-need-id") || "";
    if (needId && card.hasAttribute("data-need-lazy")) {
      fetchNeedCard(needId, true);
    }
    if (cards && currentIdx + 1 < cards.length) {
      var nextCard = cards[currentIdx + 1];
      var nextId = nextCard && nextCard.getAttribute("data-need-id");
      if (nextId && nextCard.hasAttribute("data-need-lazy") && !needCache[nextId] && !needInFlight[nextId]) {
        fetchNeedCard(nextId, false);
      }
    }
  }

  function clearOpenReaderKey(key, isDone) {
    if (isDone) {
      if (openDoneReaderKey === key) {
        openDoneReaderKey = null;
        syncReaderState();
      }
    } else if (openReaderKey === key) {
      openReaderKey = null;
      syncReaderState();
    }
  }

  function loadReaderSheetOnDemand(key, isDone) {
    if (!key) return;
    if (!window.fetch || !window.DOMParser) {
      clearOpenReaderKey(key, isDone);
      return;
    }
    var flightKey = (isDone ? "done:" : "run:") + key;
    if (readerInFlight[flightKey]) return;
    readerInFlight[flightKey] = true;
    var params = { reader: key };
    if (isDone) params.tab = "done";
    else params.tab = "running";
    fetch(buildBoardFetchURL(params), {
      method: "GET",
      credentials: "same-origin",
      cache: "no-store"
    }).then(function (res) {
      return res.ok ? res.text() : null;
    }).then(function (html) {
      delete readerInFlight[flightKey];
      if (!root.isConnected) return;
      if (!html) {
        clearOpenReaderKey(key, isDone);
        return;
      }
      var doc = new DOMParser().parseFromString(html, "text/html");
      doc.querySelectorAll("script").forEach(function (s) { s.remove(); });
      var attr = isDone ? "data-done-reader-sheet" : "data-reader-sheet";
      var hostSel = isDone ? "[data-done-readers]" : "[data-running-readers]";
      var fresh = null;
      doc.querySelectorAll("[" + attr + "]").forEach(function (s) {
        if (s.getAttribute(attr) === key) fresh = s;
      });
      var host = root.querySelector(hostSel);
      if (!fresh || !host) {
        clearOpenReaderKey(key, isDone);
        return;
      }
      var existing = null;
      host.querySelectorAll("[" + attr + "]").forEach(function (s) {
        if (s.getAttribute(attr) === key) existing = s;
      });
      var imported = document.importNode(fresh, true);
      if (existing) existing.replaceWith(imported);
      else host.appendChild(imported);
      syncReaderState();
      resetCardScroll(imported);
    }).catch(function () {
      delete readerInFlight[flightKey];
      if (root.isConnected) clearOpenReaderKey(key, isDone);
    });
  }

  function syncReaderState() {
    var listEl = root.querySelector("[data-running-list]");
    var readersHost = root.querySelector("[data-running-readers]");
    if (listEl && readersHost) {
      var sheets = Array.prototype.slice.call(readersHost.querySelectorAll("[data-reader-sheet]"));
      var matched = null;
      if (openReaderKey) {
        for (var i = 0; i < sheets.length; i++) {
          if (sheets[i].getAttribute("data-reader-sheet") === openReaderKey) {
            matched = sheets[i];
            break;
          }
        }
      }
      if (matched) {
        listEl.hidden = true;
        readersHost.hidden = false;
        sheets.forEach(function (sheet) { sheet.hidden = sheet !== matched; });
        var ta = matched.querySelector("textarea.board-reply-input");
        if (ta) autoGrowTextarea(ta);
      } else if (openReaderKey) {
        loadReaderSheetOnDemand(openReaderKey, false);
      } else {
        listEl.hidden = false;
        readersHost.hidden = true;
        sheets.forEach(function (sheet) { sheet.hidden = true; });
      }
    }

    var doneListEl = root.querySelector("[data-done-list]");
    var doneReadersHost = root.querySelector("[data-done-readers]");
    if (doneListEl && doneReadersHost) {
      var doneSheets = Array.prototype.slice.call(doneReadersHost.querySelectorAll("[data-done-reader-sheet]"));
      var matchedDone = null;
      if (openDoneReaderKey) {
        for (var j = 0; j < doneSheets.length; j++) {
          if (doneSheets[j].getAttribute("data-done-reader-sheet") === openDoneReaderKey) {
            matchedDone = doneSheets[j];
            break;
          }
        }
      }
      if (matchedDone) {
        doneListEl.hidden = true;
        doneReadersHost.hidden = false;
        doneSheets.forEach(function (sheet) { sheet.hidden = sheet !== matchedDone; });
      } else if (openDoneReaderKey) {
        loadReaderSheetOnDemand(openDoneReaderKey, true);
      } else {
        doneListEl.hidden = false;
        doneReadersHost.hidden = true;
        doneSheets.forEach(function (sheet) { sheet.hidden = true; });
      }
    }
  }

  function syncActivityDrawer() {
    var trigger = root.querySelector("[data-activity-trigger]");
    var drawer = root.querySelector("[data-activity-drawer]");
    var backdrop = root.querySelector("[data-drawer-backdrop]");
    if (!trigger || !drawer || !backdrop) {
      activityOpen = false;
      return;
    }
    trigger.setAttribute("aria-expanded", activityOpen ? "true" : "false");
    drawer.classList.toggle("open", activityOpen);
    drawer.setAttribute("aria-hidden", activityOpen ? "false" : "true");
    backdrop.classList.toggle("open", activityOpen);
  }

  function setActivityOpen(open) {
    var trigger = root.querySelector("[data-activity-trigger]");
    var drawer = root.querySelector("[data-activity-drawer]");
    if (!trigger || !drawer) {
      activityOpen = false;
      return;
    }
    activityOpen = open;
    syncActivityDrawer();
    if (open) {
      var closeBtn = drawer.querySelector("[data-activity-close]");
      if (closeBtn) closeBtn.focus();
    } else {
      trigger.focus();
    }
  }

  function refreshLockCountdowns() {
    var nowSec = Math.floor(Date.now() / 1000);
    root.querySelectorAll("[data-lock-expires-unix]").forEach(function (el) {
      var exp = parseInt(el.getAttribute("data-lock-expires-unix") || "0", 10);
      if (!exp) return;
      var rem = exp - nowSec;
      if (rem <= 0) {
        el.textContent = "ending soon";
        return;
      }
      var mins = Math.round(rem / 60);
      if (mins < 1) el.textContent = "<1m left";
      else if (mins < 60) el.textContent = mins + "m left";
      else {
        var h = Math.floor(mins / 60);
        var m = mins % 60;
        el.textContent = m === 0 ? (h + "h left") : (h + "h " + m + "m left");
      }
    });
  }

  function syncUI() {
    root.setAttribute("data-active-tab", activeTab);
    var tabInput = root.querySelector("[data-filter-tab-input]");
    if (tabInput) tabInput.value = activeTab;

    root.querySelectorAll("[data-board-tab]").forEach(function (btn) {
      var tab = btn.getAttribute("data-board-tab");
      btn.setAttribute("aria-selected", tab === activeTab ? "true" : "false");
    });
    root.querySelectorAll("[data-tab-panel]").forEach(function (panel) {
      panel.hidden = panel.getAttribute("data-tab-panel") !== activeTab;
    });

    var cards = visibleNeedCards();
    var allCards = allNeedCards();
    var total = cards.length;

    var countNeeds = root.querySelector("[data-count-needs]");
    if (countNeeds) countNeeds.textContent = String(total);

    var answeredCount = Object.keys(answeredIds).length;
    if (answeredCount > 0 && !isBoardFiltered()) {
      updateRailBadgeCount(total);
    }

    var currentIdx = 0;
    if (total > 0) {
      var found = -1;
      if (activeCardId) {
        for (var i = 0; i < total; i++) {
          if (cards[i].getAttribute("data-need-id") === activeCardId) {
            found = i;
            break;
          }
        }
      }
      currentIdx = found >= 0 ? found : 0;
      activeCardId = cards[currentIdx].getAttribute("data-need-id") || null;
    } else {
      activeCardId = null;
    }

    var activeCard = total > 0 ? cards[currentIdx] : null;
    allCards.forEach(function (card) {
      card.hidden = card !== activeCard;
      card.classList.remove("advancing");
    });

    var deckWrap = root.querySelector("[data-deck-wrap]");
    var calmEl = root.querySelector("[data-board-calm]");
    var nextCue = root.querySelector("[data-next-cue]");
    if (deckWrap) deckWrap.hidden = total === 0;
    if (calmEl) calmEl.hidden = total > 0;
    if (nextCue) nextCue.hidden = total <= 1;

    if (total === 0) {
      renderSessionSentLog();
    } else if (activeCard) {
      ensureNeedHydrated(activeCard, cards, currentIdx);
      var activeTa = activeCard.querySelector("textarea.board-reply-input");
      if (activeTa) autoGrowTextarea(activeTa);
    }

    var navWrap = root.querySelector("[data-queue-nav-wrap]");
    var prevBtn = root.querySelector("[data-deck-prev]");
    var nextBtn = root.querySelector("[data-deck-next]");
    var skipBtn = root.querySelector("[data-deck-skip]");
    var posBtn = root.querySelector("[data-queue-toggle]");
    var showNav = activeTab === "needs" && total > 0;
    if (navWrap) navWrap.hidden = !showNav;
    if (showNav) {
      if (posBtn) posBtn.textContent = (currentIdx + 1) + " of " + total;
      if (prevBtn) prevBtn.disabled = currentIdx <= 0;
      if (nextBtn) nextBtn.disabled = currentIdx >= total - 1;
      if (skipBtn) skipBtn.disabled = total <= 1;
      renderQueuePopover(cards, currentIdx);
    } else {
      closeQueuePopover();
    }

    syncFeatureFilterState();
    syncReaderState();
    syncActivityDrawer();
    syncMobileFiltersState();
  }

  function stepDeck(delta, wrap) {
    var cards = visibleNeedCards();
    if (cards.length <= 1) return;
    var idx = 0;
    for (var i = 0; i < cards.length; i++) {
      if (cards[i].getAttribute("data-need-id") === activeCardId) {
        idx = i;
        break;
      }
    }
    var nextIdx = idx + delta;
    if (wrap) {
      nextIdx = (nextIdx + cards.length) % cards.length;
    } else {
      if (nextIdx < 0 || nextIdx >= cards.length) return;
    }
    activeCardId = cards[nextIdx].getAttribute("data-need-id") || null;
    closeQueuePopover();
    syncUI();
    resetCardScroll(cards[nextIdx]);
  }

  function isValidPreviewURL(url) {
    if (typeof url !== "string") return false;
    if (!/^\/board\/preview\/[^/?#\\]+\/[^/?#\\]+$/.test(url)) return false;
    if (/%2e|%2f|%5c/i.test(url)) return false;
    var parts = url.split("/");
    for (var i = 3; i < parts.length; i++) {
      var seg = parts[i];
      if (seg === "." || seg === "..") return false;
      try {
        var decoded = decodeURIComponent(seg);
        if (decoded === "." || decoded === ".." || /[/?#\\]/.test(decoded)) return false;
      } catch (_) {
        return false;
      }
    }
    return true;
  }

  function openLightbox(url, title, kind) {
    if (!isValidPreviewURL(url)) return;
    var dlg = document.getElementById("board-lightbox");
    var titleEl = document.getElementById("board-lb-title");
    var body = dlg && dlg.querySelector("[data-lb-body]");
    if (!dlg || !body) return;
    if (titleEl) titleEl.textContent = title || "Preview";
    body.textContent = "";
    body.classList.remove("is-html", "is-image");
    body.classList.add(kind === "html" ? "is-html" : "is-image");
    if (kind === "html") {
      var iframe = document.createElement("iframe");
      iframe.className = "board-lb-iframe";
      iframe.setAttribute("sandbox", "allow-scripts allow-forms");
      iframe.setAttribute("referrerpolicy", "no-referrer");
      iframe.setAttribute("title", title || "HTML preview");
      iframe.src = url;
      body.appendChild(iframe);
    } else {
      var img = document.createElement("img");
      img.className = "board-lb-img";
      img.src = url;
      img.alt = title || "Preview image";
      body.appendChild(img);
    }
    if (typeof dlg.showModal === "function") {
      if (!dlg.open) dlg.showModal();
    } else {
      dlg.setAttribute("open", "");
    }
  }

  function flushPendingRefresh() {
    if (!root.isConnected) { pendingRefresh = false; return; }
    if (!pendingRefresh) return;
    window.setTimeout(function () {
      if (!root.isConnected) { pendingRefresh = false; return; }
      if (pendingRefresh) refreshBoardInPlace();
    }, 0);
  }

  function closeLightbox() {
    var dlg = document.getElementById("board-lightbox");
    if (!dlg) return;
    var body = dlg.querySelector("[data-lb-body]");
    if (body) {
      body.textContent = "";
      body.classList.remove("is-html", "is-image");
    }
    if (typeof dlg.close === "function" && dlg.open) dlg.close();
    else dlg.removeAttribute("open");
    flushPendingRefresh();
  }

  // Click delegation
  document.addEventListener("click", function (event) {
    if (!root.isConnected) { pendingRefresh = false; return; }
    var target = event.target;
    if (!target || !target.closest) return;

    if (!target.closest(".board-queue-nav")) {
      closeQueuePopover();
    }
    if (!root.contains(target)) return;

    var tabBtn = target.closest("[data-board-tab], [data-jump-tab]");
    if (tabBtn) {
      event.preventDefault();
      var nextTab = tabBtn.getAttribute("data-board-tab") || tabBtn.getAttribute("data-jump-tab");
      if (nextTab === "needs" || nextTab === "running" || nextTab === "done") {
        activeTab = nextTab;
        openReaderKey = null;
        openDoneReaderKey = null;
        closeQueuePopover();
        syncURLState();
        syncUI();
      }
      return;
    }

    var featBtn = target.closest("[data-feature-card]");
    if (featBtn) {
      event.preventDefault();
      var slug = featBtn.getAttribute("data-feature-card") || "";
      activeFeature = (activeFeature === slug) ? "" : slug;
      syncURLState();
      syncUI();
      return;
    }

    if (target.closest("[data-clear-feature]")) {
      event.preventDefault();
      activeFeature = "";
      syncURLState();
      syncUI();
      return;
    }

    if (target.closest("[data-mobile-filter-toggle]")) {
      event.preventDefault();
      mobileFiltersOpen = !mobileFiltersOpen;
      syncMobileFiltersState();
      return;
    }

    if (target.closest("[data-activity-trigger]")) {
      event.preventDefault();
      setActivityOpen(!activityOpen);
      return;
    }

    if (target.closest("[data-activity-close]") || target.closest("[data-drawer-backdrop]")) {
      event.preventDefault();
      setActivityOpen(false);
      return;
    }

    var lbBtn = target.closest("[data-open-lightbox]");
    if (lbBtn) {
      event.preventDefault();
      event.stopPropagation();
      openLightbox(
        lbBtn.getAttribute("data-lb-url") || "",
        lbBtn.getAttribute("data-lb-title") || "Preview",
        lbBtn.getAttribute("data-lb-kind") || "html"
      );
      return;
    }

    var htmlEmbedHead = target.closest(".board-embed.is-html .board-embed-head");
    if (htmlEmbedHead && !target.closest("a, button")) {
      var openBtn = htmlEmbedHead.querySelector("[data-open-lightbox]");
      if (openBtn) {
        event.preventDefault();
        openLightbox(
          openBtn.getAttribute("data-lb-url") || "",
          openBtn.getAttribute("data-lb-title") || "Preview",
          openBtn.getAttribute("data-lb-kind") || "html"
        );
        return;
      }
    }

    if (target.closest("[data-close-lightbox]")) {
      event.preventDefault();
      closeLightbox();
      return;
    }

    if (target.closest("[data-deck-prev]")) {
      event.preventDefault();
      stepDeck(-1, false);
      return;
    }

    if (target.closest("[data-deck-next]")) {
      event.preventDefault();
      stepDeck(1, false);
      return;
    }

    if (target.closest("[data-deck-skip]")) {
      event.preventDefault();
      stepDeck(1, true);
      showToast("Skipped for now \u2014 moved to next item");
      return;
    }

    var popToggle = target.closest("[data-queue-toggle]");
    if (popToggle) {
      event.preventDefault();
      event.stopPropagation();
      var pop = root.querySelector("[data-queue-popover]");
      if (pop) {
        var willOpen = pop.hidden;
        pop.hidden = !willOpen;
        popToggle.setAttribute("aria-expanded", willOpen ? "true" : "false");
      }
      return;
    }

    var jumpItem = target.closest("[data-jump-need]");
    if (jumpItem) {
      event.preventDefault();
      activeCardId = jumpItem.getAttribute("data-jump-need") || null;
      closeQueuePopover();
      syncUI();
      var jumpedCards = visibleNeedCards();
      for (var jc = 0; jc < jumpedCards.length; jc++) {
        if (jumpedCards[jc].getAttribute("data-need-id") === activeCardId) {
          resetCardScroll(jumpedCards[jc]);
          break;
        }
      }
      return;
    }

    var openReaderBtn = target.closest("[data-open-reader]");
    if (openReaderBtn) {
      event.preventDefault();
      openReaderKey = openReaderBtn.getAttribute("data-open-reader") || null;
      syncReaderState();
      var sheet = null;
      if (openReaderKey) {
        var sheets = root.querySelectorAll("[data-reader-sheet]");
        for (var i = 0; i < sheets.length; i++) {
          if (sheets[i].getAttribute("data-reader-sheet") === openReaderKey) {
            sheet = sheets[i];
            break;
          }
        }
      }
      resetCardScroll(sheet);
      return;
    }

    if (target.closest("[data-close-reader]")) {
      event.preventDefault();
      openReaderKey = null;
      syncReaderState();
      return;
    }

    var openDoneBtn = target.closest("[data-open-done-reader]");
    if (openDoneBtn) {
      event.preventDefault();
      openDoneReaderKey = openDoneBtn.getAttribute("data-open-done-reader") || null;
      syncReaderState();
      if (openDoneReaderKey) {
        var doneSheets = root.querySelectorAll("[data-done-reader-sheet]");
        for (var ds = 0; ds < doneSheets.length; ds++) {
          if (doneSheets[ds].getAttribute("data-done-reader-sheet") === openDoneReaderKey) {
            resetCardScroll(doneSheets[ds]);
            break;
          }
        }
      }
      return;
    }

    if (target.closest("[data-close-done-reader]")) {
      event.preventDefault();
      openDoneReaderKey = null;
      syncReaderState();
      return;
    }
  });

  // Filter select change: reset feature filter & drawer, update URL, fetch filtered board in place
  root.addEventListener("change", function (event) {
    var sel = event.target;
    if (!sel || !sel.matches || !sel.matches("select[data-board-filter]")) return;
    openReaderKey = null;
    openDoneReaderKey = null;
    activeCardId = null;
    activeFeature = "";
    activityOpen = false;
    syncURLState();
    syncMobileFiltersState();
    refreshBoardInPlace(true);
  });

  // Auto-grow reply textareas
  root.addEventListener("input", function (event) {
    var ta = event.target;
    if (ta && ta.matches && ta.matches("textarea.board-reply-input")) {
      autoGrowTextarea(ta);
    }
  });

  // Keyboard shortcuts
  document.addEventListener("keydown", function (event) {
    if (!root.isConnected) { pendingRefresh = false; return; }
    var dlg = document.getElementById("board-lightbox");
    var lightboxOpen = !!(dlg && dlg.open);

    if (event.key === "Escape") {
      if (lightboxOpen) {
        closeLightbox();
        return;
      }
      if (activityOpen) {
        setActivityOpen(false);
        return;
      }
      var pop = root.querySelector("[data-queue-popover]");
      if (pop && !pop.hidden) {
        closeQueuePopover();
        return;
      }
      if (activeTab === "running" && openReaderKey) {
        openReaderKey = null;
        syncReaderState();
        return;
      }
      if (activeTab === "done" && openDoneReaderKey) {
        openDoneReaderKey = null;
        syncReaderState();
        return;
      }
      return;
    }

    var target = event.target;
    if (target && target.matches && target.matches("textarea.board-reply-input")) {
      if ((event.metaKey || event.ctrlKey) && event.key === "Enter") {
        var form = target.closest("form[data-board-action]");
        if (form) {
          event.preventDefault();
          if (typeof form.requestSubmit === "function") form.requestSubmit();
          else form.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
        }
      }
      return;
    }

    if (target && (target.tagName === "TEXTAREA" || target.tagName === "INPUT" || target.tagName === "SELECT" || target.isContentEditable)) {
      return;
    }
    if (activeTab !== "needs" || lightboxOpen || activityOpen) return;

    var cards = visibleNeedCards();
    if (cards.length === 0) return;

    if (event.key === "ArrowLeft") {
      event.preventDefault();
      stepDeck(-1, false);
    } else if (event.key === "ArrowRight") {
      event.preventDefault();
      stepDeck(1, false);
    } else if (event.key >= "1" && event.key <= "9") {
      var activeCard = null;
      for (var i = 0; i < cards.length; i++) {
        if (!cards[i].hidden) {
          activeCard = cards[i];
          break;
        }
      }
      if (!activeCard) return;
      var choiceBtn = activeCard.querySelector('[data-choice-index="' + event.key + '"]');
      if (choiceBtn && !choiceBtn.disabled) {
        event.preventDefault();
        choiceBtn.click();
      }
    }
  });

  var lightbox = document.getElementById("board-lightbox");
  if (lightbox) {
    lightbox.addEventListener("click", function (event) {
      if (event.target === lightbox) closeLightbox();
    });
    lightbox.addEventListener("cancel", function () {
      var body = lightbox.querySelector("[data-lb-body]");
      if (body) {
        body.textContent = "";
        body.classList.remove("is-html", "is-image");
      }
      flushPendingRefresh();
    });
  }

  // Optimistic Send -> Auto-Advance for board action forms
  root.addEventListener("submit", function (event) {
    var form = event.target;
    if (!form || !form.matches || !form.matches("form[data-board-action]")) return;
    if (!window.fetch || !window.URLSearchParams) return;
    event.preventDefault();

    var textarea = form.querySelector("textarea.board-reply-input");
    if (textarea && textarea.value.trim() === "") {
      textarea.focus();
      return;
    }

    var submitBtn = form.querySelector('button[type="submit"]');
    if (submitBtn) submitBtn.disabled = true;

    var needId = form.getAttribute("data-need-id") || "";
    var project = form.getAttribute("data-project") || "";
    var machineName = form.getAttribute("data-machine-name") || "";
    var headline = form.getAttribute("data-headline") || "";
    var replyText = textarea ? textarea.value.trim() : (form.getAttribute("data-reply-label") || "");

    var body = new URLSearchParams(new FormData(form));
    fetch(form.action, {
      method: "POST",
      credentials: "same-origin",
      headers: {
        "Accept": "application/json",
        "X-Requested-With": "XMLHttpRequest",
        "Content-Type": "application/x-www-form-urlencoded"
      },
      body: body.toString()
    }).then(function (res) {
      return res.json().catch(function () { return {}; }).then(function (data) {
        return { ok: res.ok, data: data };
      });
    }).then(function (out) {
      if (submitBtn) submitBtn.disabled = false;
      if (!out.ok) {
        showToast(out.data.error || "Could not send reply.");
        return;
      }

      if (textarea) {
        textarea.value = "";
        autoGrowTextarea(textarea);
      }

      var targetLabel = project && machineName ? (project + " \u00b7 " + machineName) : (out.data.target_machine_id || "machine");
      if (needId) {
        var curCards = visibleNeedCards();
        var curIdx = -1;
        for (var i = 0; i < curCards.length; i++) {
          if (curCards[i].getAttribute("data-need-id") === needId) {
            curIdx = i;
            break;
          }
        }
        var nextCard = null;
        if (curIdx >= 0 && curIdx + 1 < curCards.length) nextCard = curCards[curIdx + 1];
        else if (curIdx > 0) nextCard = curCards[curIdx - 1];

        answeredIds[needId] = true;
        sessionReplies.push({
          id: needId,
          project: project,
          machine: machineName,
          headline: headline,
          reply: replyText || "Sent"
        });

        var remaining = visibleNeedCards().length;
        showToast(
          remaining > 0
            ? ("Sent to " + targetLabel + " \u2014 opening next")
            : ("Sent to " + targetLabel + " \u2014 queue clear")
        );

        activeCardId = nextCard ? (nextCard.getAttribute("data-need-id") || null) : null;
        syncUI();
      } else {
        showToast("Sent to " + targetLabel);
      }
      refreshBoardInPlace(false);
    }).catch(function () {
      if (submitBtn) submitBtn.disabled = false;
      form.submit();
    });
  });

  // =========================================================================
  // Live /ui/events SSE in-place patching (zero HTML string injection, zero iframe reloads)
  // =========================================================================

  function isCsrfInput(node) {
    return (
      node &&
      node.nodeType === 1 &&
      node.tagName === "INPUT" &&
      node.getAttribute("type") === "hidden" &&
      node.getAttribute("name") === "csrf"
    );
  }

  function collectComparableAttrs(el) {
    var map = {};
    var isDetails = el.tagName === "DETAILS";
    var isDynamicHidden = el.hasAttribute("data-need-card") ||
      el.hasAttribute("data-reader-sheet") ||
      el.hasAttribute("data-done-reader-sheet") ||
      el.hasAttribute("data-running-row") ||
      el.hasAttribute("data-done-row") ||
      el.hasAttribute("data-ws-group") ||
      el.hasAttribute("data-feature-filter-row") ||
      el.hasAttribute("data-row-feature-chip");
    for (var i = 0; i < el.attributes.length; i++) {
      var attr = el.attributes[i];
      if (isDetails && attr.name === "open") continue;
      if (isDynamicHidden && attr.name === "hidden") continue;
      if (el.hasAttribute("data-feature-card") && attr.name === "aria-pressed") continue;
      if (el.tagName === "TEXTAREA" && attr.name === "style") continue;
      map[attr.name] = attr.value;
    }
    return map;
  }

  function nodesEqualIgnoringDynamic(a, b) {
    if (!a || !b) return a === b;
    if (a.nodeType !== b.nodeType) return false;
    if (a.nodeType === 3) return a.nodeValue === b.nodeValue;
    if (a.nodeType !== 1) return a.nodeValue === b.nodeValue;
    if (a.tagName !== b.tagName) return false;
    if (isCsrfInput(a)) return isCsrfInput(b);

    var attrsA = collectComparableAttrs(a);
    var attrsB = collectComparableAttrs(b);
    var keysA = Object.keys(attrsA);
    var keysB = Object.keys(attrsB);
    if (keysA.length !== keysB.length) return false;
    for (var i = 0; i < keysA.length; i++) {
      var k = keysA[i];
      if (!Object.prototype.hasOwnProperty.call(attrsB, k) || attrsA[k] !== attrsB[k]) {
        return false;
      }
    }

    if (a.childNodes.length !== b.childNodes.length) return false;
    for (var j = 0; j < a.childNodes.length; j++) {
      if (!nodesEqualIgnoringDynamic(a.childNodes[j], b.childNodes[j])) return false;
    }
    return true;
  }

  function syncCsrfInputs(curEl, nextEl) {
    var nextInputs = nextEl.querySelectorAll('input[type="hidden"][name="csrf"]');
    if (nextInputs.length === 0) return;
    var token = nextInputs[0].getAttribute("value") || nextInputs[0].value || "";
    if (!token) return;
    curEl.querySelectorAll('input[type="hidden"][name="csrf"]').forEach(function (input) {
      input.value = token;
      input.defaultValue = token;
    });
  }

  function previewKeyOf(el) {
    if (!el || el.nodeType !== 1 || !el.hasAttribute("data-preview-card")) return null;
    var frame = el.querySelector("iframe[data-preview-src]");
    if (frame) return "iframe:" + (frame.getAttribute("data-preview-src") || "");
    var img = el.querySelector("img.board-preview-img");
    if (img) return "img:" + (img.getAttribute("src") || "");
    var lb = el.querySelector("[data-open-lightbox]");
    if (lb) return "lb:" + (lb.getAttribute("data-lb-url") || "");
    return null;
  }

  function patchPreviewHeader(curPrev, nextPrev) {
    var curTitle = curPrev.querySelector(".board-embed-title");
    var nextTitle = nextPrev.querySelector(".board-embed-title");
    if (curTitle && nextTitle && curTitle.textContent !== nextTitle.textContent) {
      curTitle.textContent = nextTitle.textContent;
    }
    var curBtn = curPrev.querySelector("[data-open-lightbox]");
    var nextBtn = nextPrev.querySelector("[data-open-lightbox]");
    if (curBtn && nextBtn) {
      ["data-lb-url", "data-lb-title", "data-lb-kind"].forEach(function (attr) {
        var val = nextBtn.getAttribute(attr);
        if (val === null) curBtn.removeAttribute(attr);
        else if (curBtn.getAttribute(attr) !== val) curBtn.setAttribute(attr, val);
      });
    }
  }

  function patchCardBodyInPlace(curBody, nextBody) {
    var existingPreviews = {};
    var curEarlier = curBody.querySelector(".board-earlier-fold");
    var curMd = curBody.querySelector(".board-md[data-need-body]") || curBody.querySelector(":scope > .board-md");

    Array.prototype.slice.call(curBody.children).forEach(function (child) {
      var pKey = previewKeyOf(child);
      if (pKey && !existingPreviews[pKey]) {
        existingPreviews[pKey] = child;
      }
    });

    var desired = [];
    Array.prototype.slice.call(nextBody.children).forEach(function (nextChild) {
      var pKey = previewKeyOf(nextChild);
      if (pKey && existingPreviews[pKey]) {
        var curPrev = existingPreviews[pKey];
        delete existingPreviews[pKey];
        patchPreviewHeader(curPrev, nextChild);
        desired.push(curPrev);
        return;
      }
      if (nextChild.classList.contains("board-earlier-fold") && curEarlier && nodesEqualIgnoringDynamic(curEarlier, nextChild)) {
        desired.push(curEarlier);
        return;
      }
      if (nextChild.classList.contains("board-md") && curMd && nodesEqualIgnoringDynamic(curMd, nextChild)) {
        desired.push(curMd);
        return;
      }
      desired.push(document.importNode(nextChild, true));
    });

    Array.prototype.slice.call(curBody.children).forEach(function (child) {
      if (desired.indexOf(child) === -1) curBody.removeChild(child);
    });
    for (var i = 0; i < desired.length; i++) {
      var want = desired[i];
      if (curBody.children[i] !== want) {
        curBody.insertBefore(want, curBody.children[i] || null);
      }
    }
  }

  function syncCardAttributes(curCard, nextCard) {
    var wasHidden = curCard.hidden;
    var nextAttrs = {};
    for (var i = 0; i < nextCard.attributes.length; i++) {
      var attr = nextCard.attributes[i];
      nextAttrs[attr.name] = attr.value;
    }
    for (var j = curCard.attributes.length - 1; j >= 0; j--) {
      var name = curCard.attributes[j].name;
      if (name === "hidden") continue;
      if (!Object.prototype.hasOwnProperty.call(nextAttrs, name)) {
        curCard.removeAttribute(name);
      }
    }
    Object.keys(nextAttrs).forEach(function (name) {
      if (name === "hidden") return;
      if (curCard.getAttribute(name) !== nextAttrs[name]) {
        curCard.setAttribute(name, nextAttrs[name]);
      }
    });
    curCard.hidden = wasHidden;
  }

  function patchThreadCardInPlace(curCard, nextCard) {
    syncCardAttributes(curCard, nextCard);

    var curHead = curCard.querySelector(":scope > .board-card-scroll > .board-card-head, :scope > .board-card-head");
    var nextHead = nextCard.querySelector(":scope > .board-card-scroll > .board-card-head, :scope > .board-card-head");
    if (curHead && nextHead && !nodesEqualIgnoringDynamic(curHead, nextHead)) {
      curHead.replaceWith(document.importNode(nextHead, true));
    }

    var curBody = curCard.querySelector(":scope > .board-card-scroll > .board-card-body, :scope > .board-card-body");
    var nextBody = nextCard.querySelector(":scope > .board-card-scroll > .board-card-body, :scope > .board-card-body");
    if (curBody && nextBody) {
      if (!nodesEqualIgnoringDynamic(curBody, nextBody)) {
        patchCardBodyInPlace(curBody, nextBody);
      }
    }

    var curDock = curCard.querySelector(":scope > .board-reply-dock");
    var nextDock = nextCard.querySelector(":scope > .board-reply-dock");
    if (curDock && nextDock) {
      if (nodesEqualIgnoringDynamic(curDock, nextDock)) {
        syncCsrfInputs(curDock, nextDock);
      } else {
        curDock.replaceWith(document.importNode(nextDock, true));
      }
    } else if (!curDock && nextDock) {
      curCard.appendChild(document.importNode(nextDock, true));
    } else if (curDock && !nextDock) {
      curDock.remove();
    }
  }

  function saveDraftsAndFolds() {
    var drafts = {};
    var openFolds = {};
    var upNextOpen = false;
    root.querySelectorAll("[data-need-card]").forEach(function (card) {
      var id = card.getAttribute("data-need-id");
      if (!id) return;
      var ta = card.querySelector("textarea.board-reply-input");
      if (ta && ta.value !== "") drafts["need:" + id] = ta.value;
    });
    root.querySelectorAll("[data-reader-sheet]").forEach(function (sheet) {
      var key = sheet.getAttribute("data-reader-sheet");
      if (!key) return;
      var ta = sheet.querySelector("textarea.board-reply-input");
      if (ta && ta.value !== "") drafts["reader:" + key] = ta.value;
    });
    root.querySelectorAll("details[data-earlier-fold][open]").forEach(function (d) {
      openFolds[d.getAttribute("data-earlier-fold")] = true;
    });
    var upFold = root.querySelector("details[data-up-next-fold]");
    if (upFold && upFold.open) upNextOpen = true;
    return { drafts: drafts, openFolds: openFolds, upNextOpen: upNextOpen };
  }

  function restoreDraftsAndFolds(saved) {
    root.querySelectorAll("[data-need-card]").forEach(function (card) {
      var id = card.getAttribute("data-need-id");
      var key = id ? ("need:" + id) : "";
      if (!key || !Object.prototype.hasOwnProperty.call(saved.drafts, key)) return;
      var ta = card.querySelector("textarea.board-reply-input");
      if (ta && ta.value !== saved.drafts[key]) {
        ta.value = saved.drafts[key];
        autoGrowTextarea(ta);
      }
    });
    root.querySelectorAll("[data-reader-sheet]").forEach(function (sheet) {
      var rKey = sheet.getAttribute("data-reader-sheet");
      var key = rKey ? ("reader:" + rKey) : "";
      if (!key || !Object.prototype.hasOwnProperty.call(saved.drafts, key)) return;
      var ta = sheet.querySelector("textarea.board-reply-input");
      if (ta && ta.value !== saved.drafts[key]) {
        ta.value = saved.drafts[key];
        autoGrowTextarea(ta);
      }
    });
    root.querySelectorAll("details[data-earlier-fold]").forEach(function (d) {
      if (saved.openFolds[d.getAttribute("data-earlier-fold")]) d.open = true;
    });
    var upFold = root.querySelector("details[data-up-next-fold]");
    if (upFold && saved.upNextOpen) upFold.open = true;
  }

  function patchFiltersAndActivity(doc) {
    var curStrip = root.querySelector(".board-top-strip");
    var curForm = curStrip && curStrip.querySelector("[data-board-filters]");
    var nextForm = doc.querySelector("[data-board-filters]");
    if (curForm && nextForm) {
      if (!nodesEqualIgnoringDynamic(curForm, nextForm)) {
        curForm.replaceWith(document.importNode(nextForm, true));
      }
    } else if (!curForm && nextForm && curStrip) {
      var topRight = curStrip.querySelector(".board-top-right");
      curStrip.insertBefore(document.importNode(nextForm, true), topRight || null);
    } else if (curForm && !nextForm) {
      curForm.remove();
    }

    var curTopRight = curStrip && curStrip.querySelector(".board-top-right");
    var curTopActions = curStrip && curStrip.querySelector("[data-top-actions]");
    var actionsParent = curTopActions || curTopRight;

    var curFilterToggle = root.querySelector("[data-mobile-filter-toggle]");
    var nextFilterToggle = doc.querySelector("[data-mobile-filter-toggle]");
    if (curFilterToggle && nextFilterToggle) {
      var importedToggle = document.importNode(nextFilterToggle, true);
      importedToggle.setAttribute("aria-expanded", mobileFiltersOpen ? "true" : "false");
      if (!nodesEqualIgnoringDynamic(curFilterToggle, importedToggle)) {
        curFilterToggle.replaceWith(importedToggle);
      }
    } else if (!curFilterToggle && nextFilterToggle && actionsParent) {
      var importedNewToggle = document.importNode(nextFilterToggle, true);
      importedNewToggle.setAttribute("aria-expanded", mobileFiltersOpen ? "true" : "false");
      var actRef = actionsParent.querySelector("[data-activity-trigger]");
      actionsParent.insertBefore(importedNewToggle, actRef || null);
    } else if (curFilterToggle && !nextFilterToggle) {
      curFilterToggle.remove();
      mobileFiltersOpen = false;
    }

    var curTrigger = root.querySelector("[data-activity-trigger]");
    var nextTrigger = doc.querySelector("[data-activity-trigger]");
    if (curTrigger && nextTrigger) {
      var importedTrig = document.importNode(nextTrigger, true);
      importedTrig.setAttribute("aria-expanded", activityOpen ? "true" : "false");
      if (!nodesEqualIgnoringDynamic(curTrigger, importedTrig)) {
        curTrigger.replaceWith(importedTrig);
      }
    } else if (!curTrigger && nextTrigger && actionsParent) {
      actionsParent.appendChild(document.importNode(nextTrigger, true));
    } else if (curTrigger && !nextTrigger) {
      curTrigger.remove();
      activityOpen = false;
    }

    syncMobileFiltersState();

    var curBackdrop = root.querySelector("[data-drawer-backdrop]");
    var curDrawer = root.querySelector("[data-activity-drawer]");
    var nextBackdrop = doc.querySelector("[data-drawer-backdrop]");
    var nextDrawer = doc.querySelector("[data-activity-drawer]");
    if (curDrawer && nextDrawer) {
      var curBody = curDrawer.querySelector("[data-activity-drawer-body]");
      var nextBody = nextDrawer.querySelector("[data-activity-drawer-body]");
      if (curBody && nextBody && !nodesEqualIgnoringDynamic(curBody, nextBody)) {
        curBody.replaceWith(document.importNode(nextBody, true));
      }
    } else if (!curDrawer && nextDrawer) {
      var toast = root.querySelector("[data-board-toast]");
      if (nextBackdrop) root.insertBefore(document.importNode(nextBackdrop, true), toast || null);
      root.insertBefore(document.importNode(nextDrawer, true), toast || null);
    } else if (curDrawer && !nextDrawer) {
      if (curBackdrop) curBackdrop.remove();
      curDrawer.remove();
      activityOpen = false;
    }
  }

  function patchNeedsPanel(doc) {
    var curStack = root.querySelector("[data-needs-stack]");
    var nextStack = doc.querySelector("[data-needs-stack]");
    if (!curStack || !nextStack) return;

    var existingById = {};
    Array.prototype.slice.call(curStack.querySelectorAll("[data-need-card]")).forEach(function (card) {
      var id = card.getAttribute("data-need-id");
      if (id) existingById[id] = card;
    });

    var incomingCards = Array.prototype.slice.call(nextStack.querySelectorAll("[data-need-card]"));
    var incomingIds = {};
    incomingCards.forEach(function (card) {
      var id = card.getAttribute("data-need-id");
      if (id) incomingIds[id] = true;
    });

    Object.keys(answeredIds).forEach(function (id) {
      if (!incomingIds[id]) delete answeredIds[id];
    });

    Array.prototype.slice.call(curStack.children).forEach(function (child) {
      var id = child.getAttribute && child.getAttribute("data-need-id");
      if (!id || !incomingIds[id]) curStack.removeChild(child);
    });

    for (var i = 0; i < incomingCards.length; i++) {
      var nextCard = incomingCards[i];
      var id = nextCard.getAttribute("data-need-id");
      var curCard = id && existingById[id] ? existingById[id] : null;
      var incomingIsLazy = nextCard.hasAttribute("data-need-lazy");
      if (curCard) {
        if (incomingIsLazy && !curCard.hasAttribute("data-need-lazy")) {
          // Keep already-hydrated non-active card intact until refreshed when active.
          syncCardAttributes(curCard, nextCard);
          curCard.removeAttribute("data-need-lazy");
        } else if (curCard.hasAttribute("data-need-lazy") && !incomingIsLazy) {
          var importedFresh = document.importNode(nextCard, true);
          importedFresh.hidden = curCard.hidden;
          curCard.replaceWith(importedFresh);
          curCard = importedFresh;
        } else if (nodesEqualIgnoringDynamic(curCard, nextCard)) {
          syncCsrfInputs(curCard, nextCard);
        } else {
          patchThreadCardInPlace(curCard, nextCard);
        }
        if (curStack.children[i] !== curCard) {
          curStack.insertBefore(curCard, curStack.children[i] || null);
        }
      } else {
        curStack.insertBefore(document.importNode(nextCard, true), curStack.children[i] || null);
      }
    }

    var curCalm = root.querySelector("[data-board-calm]");
    var nextCalm = doc.querySelector("[data-board-calm]");
    if (curCalm && nextCalm && sessionReplies.length === 0 && !nodesEqualIgnoringDynamic(curCalm, nextCalm)) {
      curCalm.replaceWith(document.importNode(nextCalm, true));
    }
  }

  function patchRunningPanel(doc) {
    var curList = root.querySelector("[data-running-list]");
    var nextList = doc.querySelector("[data-running-list]");
    if (curList && nextList && !nodesEqualIgnoringDynamic(curList, nextList)) {
      var wasHidden = curList.hidden;
      var imported = document.importNode(nextList, true);
      imported.hidden = wasHidden;
      curList.replaceWith(imported);
    }

    var curReaders = root.querySelector("[data-running-readers]");
    var nextReaders = doc.querySelector("[data-running-readers]");
    if (!curReaders || !nextReaders) return;

    var existingByKey = {};
    Array.prototype.slice.call(curReaders.querySelectorAll("[data-reader-sheet]")).forEach(function (sheet) {
      var k = sheet.getAttribute("data-reader-sheet");
      if (k) existingByKey[k] = sheet;
    });
    var incomingSheets = Array.prototype.slice.call(nextReaders.querySelectorAll("[data-reader-sheet]"));
    var incomingKeys = {};
    incomingSheets.forEach(function (sheet) {
      var k = sheet.getAttribute("data-reader-sheet");
      if (k) incomingKeys[k] = true;
    });
    Array.prototype.slice.call(curReaders.children).forEach(function (child) {
      var k = child.getAttribute && child.getAttribute("data-reader-sheet");
      if (!k || !incomingKeys[k]) curReaders.removeChild(child);
    });
    for (var i = 0; i < incomingSheets.length; i++) {
      var nextSheet = incomingSheets[i];
      var k = nextSheet.getAttribute("data-reader-sheet");
      var curSheet = k && existingByKey[k] ? existingByKey[k] : null;
      if (curSheet) {
        if (nodesEqualIgnoringDynamic(curSheet, nextSheet)) {
          syncCsrfInputs(curSheet, nextSheet);
        } else {
          patchThreadCardInPlace(curSheet, nextSheet);
        }
        if (curReaders.children[i] !== curSheet) {
          curReaders.insertBefore(curSheet, curReaders.children[i] || null);
        }
      } else {
        curReaders.insertBefore(document.importNode(nextSheet, true), curReaders.children[i] || null);
      }
    }
  }

  function patchDonePanel(doc) {
    var curDone = document.getElementById("board-done-section");
    var nextDone = doc.getElementById("board-done-section");
    if (!curDone || !nextDone) return;
    if (nodesEqualIgnoringDynamic(curDone, nextDone)) return;
    var imported = document.importNode(nextDone, true);
    imported.hidden = activeTab !== "done";
    curDone.replaceWith(imported);
  }

  function patchCountsAndNav(doc) {
    ["running", "done"].forEach(function (key) {
      var cur = root.querySelector("[data-count-" + key + "]");
      var next = doc.querySelector("[data-count-" + key + "]");
      if (cur && next && cur.textContent !== next.textContent) {
        cur.textContent = next.textContent;
      }
    });

    var curTotals = document.getElementById("page-totals");
    var nextTotals = doc.getElementById("page-totals");
    if (curTotals && nextTotals && curTotals.textContent !== nextTotals.textContent) {
      curTotals.textContent = nextTotals.textContent;
    }

    if (Object.keys(answeredIds).length === 0) {
      var curNav = document.querySelector('#nav-rail a[href="/board"]');
      var nextNav = doc.querySelector('#nav-rail a[href="/board"]');
      if (curNav && nextNav) {
        var curBadge = curNav.querySelector(".nav-badge");
        var nextBadge = nextNav.querySelector(".nav-badge");
        if (nextBadge) {
          if (!curBadge) {
            curBadge = document.createElement("span");
            curBadge.className = "nav-badge";
            curNav.appendChild(curBadge);
          }
          var nextText = nextBadge.textContent || "";
          var nextAria = nextBadge.getAttribute("aria-label") || "";
          if (curBadge.textContent !== nextText) curBadge.textContent = nextText;
          if (curBadge.getAttribute("aria-label") !== nextAria) {
            curBadge.setAttribute("aria-label", nextAria);
          }
        } else if (curBadge) {
          curBadge.remove();
        }
      }
    }

    var nextMeta = doc.querySelector('meta[name="mixtape-csrf"]');
    if (nextMeta) {
      var token = nextMeta.getAttribute("content") || "";
      if (token) {
        var curMeta = document.querySelector('meta[name="mixtape-csrf"]');
        if (curMeta) curMeta.setAttribute("content", token);
        var signoutCsrf = document.querySelector('#nav-rail form.foot-form input[name="csrf"]');
        if (signoutCsrf) {
          signoutCsrf.value = token;
          signoutCsrf.defaultValue = token;
        }
      }
    }
  }

  function refreshBoardInPlace(forceEvenIfFocused) {
    if (!root.isConnected) { pendingRefresh = false; return; }
    if (!window.fetch || !window.DOMParser) return;
    if (refreshing || document.hidden) {
      pendingRefresh = true;
      return;
    }
    var dlg = document.getElementById("board-lightbox");
    if (dlg && dlg.open) {
      pendingRefresh = true;
      return;
    }
    if (!forceEvenIfFocused) {
      var active = document.activeElement;
      if (active && active.matches && active.matches("input, textarea, select")) {
        pendingRefresh = true;
        return;
      }
    }

    pendingRefresh = false;
    refreshing = true;
    needCache = {};
    var fetchParams = {};
    if (activeCardId) fetchParams.need = activeCardId;
    var activeReader = activeTab === "running" ? openReaderKey : (activeTab === "done" ? openDoneReaderKey : null);
    if (activeReader) fetchParams.reader = activeReader;
    fetch(buildBoardFetchURL(fetchParams), {
      method: "GET",
      credentials: "same-origin",
      cache: "no-store"
    }).then(function (res) {
      if (!res.ok) return null;
      return res.text();
    }).then(function (html) {
      refreshing = false;
      if (!root.isConnected) { pendingRefresh = false; return; }
      if (!html) {
        flushPendingRefresh();
        return;
      }
      var doc = new DOMParser().parseFromString(html, "text/html");
      doc.querySelectorAll("script").forEach(function (s) { s.remove(); });
      var saved = saveDraftsAndFolds();

      patchFiltersAndActivity(doc);
      patchNeedsPanel(doc);
      patchRunningPanel(doc);
      patchDonePanel(doc);
      patchCountsAndNav(doc);

      restoreDraftsAndFolds(saved);
      syncUI();
      flushPendingRefresh();
    }).catch(function () {
      refreshing = false;
      if (!root.isConnected) { pendingRefresh = false; return; }
      flushPendingRefresh();
    });
  }

  document.addEventListener("focusout", function () {
    if (!root.isConnected) { pendingRefresh = false; return; }
    flushPendingRefresh();
  });

  document.addEventListener("visibilitychange", function () {
    if (!root.isConnected) { pendingRefresh = false; return; }
    if (!document.hidden && pendingRefresh) {
      refreshBoardInPlace(false);
    }
  });

  document.addEventListener("mixtape:board-refresh", function () {
    if (!root.isConnected) { pendingRefresh = false; return; }
    refreshBoardInPlace(false);
  });

  var ttlInterval = window.setInterval(function () {
    if (!root.isConnected) {
      window.clearInterval(ttlInterval);
      return;
    }
    refreshLockCountdowns();
  }, 30000);

  syncUI();
})();
