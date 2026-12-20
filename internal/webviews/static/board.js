// Mixtape Hub Live Work Board behavior (/board).
// Loaded from /static so CSP needs no inline script or inline styles.
(function () {
  var root = document.getElementById("board-root");
  if (!root) return;

  var spread = false;
  var activeIndex = 0;
  var toastTimer = 0;
  var refreshing = false;
  var pendingRefresh = false;

  function showToast(msg) {
    var bar = root.querySelector("[data-board-toast]");
    var text = root.querySelector("[data-board-toast-text]");
    if (!bar || !text) return;
    text.textContent = msg;
    bar.hidden = false;
    if (toastTimer) window.clearTimeout(toastTimer);
    toastTimer = window.setTimeout(function () {
      bar.hidden = true;
    }, 4500);
  }

  function refreshDeck() {
    var wrap = root.querySelector("[data-deck-wrap]");
    var stack = root.querySelector("[data-needs-stack]");
    var heading = root.querySelector("[data-deck-heading]");
    var spreadBtn = root.querySelector("[data-deck-spread]");
    var prevBtn = root.querySelector("[data-deck-prev]");
    var nextBtn = root.querySelector("[data-deck-next]");
    if (!wrap || !stack) return;

    var cards = Array.prototype.slice.call(stack.querySelectorAll("[data-need-card]"));
    var total = cards.length;
    if (total === 0) return;
    if (activeIndex >= total) activeIndex = 0;
    if (activeIndex < 0) activeIndex = total - 1;

    wrap.classList.remove("empty", "one", "two", "spread");
    if (spread && total > 1) {
      wrap.classList.add("spread");
    } else if (total === 1) {
      wrap.classList.add("one");
    } else if (total === 2) {
      wrap.classList.add("two");
    }

    cards.forEach(function (card, idx) {
      card.classList.toggle("hidden-in-stack", !spread && idx !== activeIndex);
    });

    if (heading) {
      if (spread || total === 1) {
        heading.textContent = "Needs you \u00b7 " + total;
      } else {
        heading.textContent = "Needs you \u00b7 " + (activeIndex + 1) + " of " + total;
      }
    }
    if (spreadBtn) {
      spreadBtn.textContent = spread ? "Stack cards" : "Show all " + total;
    }
    if (prevBtn) prevBtn.hidden = spread || total <= 1;
    if (nextBtn) nextBtn.hidden = spread || total <= 1;
  }

  function openLightbox(url, title, kind) {
    if (!url || url.indexOf("/board/preview/") !== 0) return;
    var dlg = document.getElementById("board-lightbox");
    var titleEl = document.getElementById("board-lb-title");
    var body = dlg && dlg.querySelector("[data-lb-body]");
    if (!dlg || !body) return;
    if (titleEl) titleEl.textContent = title || "Preview";
    body.textContent = "";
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
    if (!pendingRefresh) return;
    window.setTimeout(function () {
      if (pendingRefresh) refreshBoardInPlace();
    }, 0);
  }

  function closeLightbox() {
    var dlg = document.getElementById("board-lightbox");
    if (!dlg) return;
    var body = dlg.querySelector("[data-lb-body]");
    if (body) body.textContent = "";
    if (typeof dlg.close === "function" && dlg.open) dlg.close();
    else dlg.removeAttribute("open");
    flushPendingRefresh();
  }

  root.addEventListener("click", function (event) {
    var target = event.target;
    if (!target || !target.closest) return;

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

    if (target.closest("[data-close-lightbox]")) {
      event.preventDefault();
      closeLightbox();
      return;
    }

    if (target.closest("[data-deck-spread]")) {
      event.preventDefault();
      spread = !spread;
      refreshDeck();
      return;
    }

    if (target.closest("[data-deck-prev]")) {
      event.preventDefault();
      activeIndex -= 1;
      refreshDeck();
      return;
    }

    if (target.closest("[data-deck-next]")) {
      event.preventDefault();
      activeIndex += 1;
      refreshDeck();
      return;
    }
  });

  var lightbox = document.getElementById("board-lightbox");
  if (lightbox) {
    lightbox.addEventListener("click", function (event) {
      if (event.target === lightbox) closeLightbox();
    });
    lightbox.addEventListener("cancel", function () {
      var body = lightbox.querySelector("[data-lb-body]");
      if (body) body.textContent = "";
      flushPendingRefresh();
    });
  }

  // Progressive enhancement for board action forms: submit via fetch with JSON Accept so
  // mounted iframes and deck position stay smooth, falling back to plain POST if fetch fails.
  root.addEventListener("submit", function (event) {
    var form = event.target;
    if (!form || !form.matches || !form.matches("form[data-board-action]")) return;
    if (!window.fetch || !window.URLSearchParams) return;
    event.preventDefault();

    var submitBtn = form.querySelector('button[type="submit"]');
    if (submitBtn) submitBtn.disabled = true;

    var body = new URLSearchParams(new FormData(form));
    fetch(form.action, {
      method: "POST",
      credentials: "same-origin",
      headers: {
        "Accept": "application/json",
        "Content-Type": "application/x-www-form-urlencoded"
      },
      body: body.toString()
    }).then(function (res) {
      return res.json().catch(function () { return {}; }).then(function (data) {
        return { ok: res.ok, data: data };
      });
    }).then(function (out) {
      if (submitBtn) submitBtn.disabled = false;
      if (out.ok) {
        var textInput = form.querySelector('input[type="text"]');
        if (textInput) textInput.value = "";
        showToast("Queued action for " + (out.data.target_machine_id || "machine") + ".");
        refreshBoardInPlace();
      } else {
        showToast(out.data.error || "Could not queue action.");
      }
    }).catch(function () {
      if (submitBtn) submitBtn.disabled = false;
      form.submit();
    });
  });

  function isCsrfInput(node) {
    return (
      node &&
      node.nodeType === 1 &&
      node.tagName === "INPUT" &&
      node.getAttribute("type") === "hidden" &&
      node.getAttribute("name") === "csrf"
    );
  }

  function normalizedCardClasses(el) {
    return (el.getAttribute("class") || "")
      .trim()
      .split(/\s+/)
      .filter(function (c) { return c && c !== "hidden-in-stack"; })
      .join(" ");
  }

  function collectComparableAttrs(el) {
    var map = {};
    var isDetails = el.tagName === "DETAILS";
    var isCard = el.hasAttribute("data-need-card");
    for (var i = 0; i < el.attributes.length; i++) {
      var attr = el.attributes[i];
      if (isDetails && attr.name === "open") continue;
      if (isCard && attr.name === "class") {
        map[attr.name] = normalizedCardClasses(el);
      } else {
        map[attr.name] = attr.value;
      }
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
    return null;
  }

  function cardChildRole(el) {
    if (!el || el.nodeType !== 1) return null;
    if (el.classList.contains("need-meta")) return "need-meta";
    if (el.classList.contains("need-title")) return "need-title";
    if (el.classList.contains("need-note")) return "need-note";
    if (el.classList.contains("board-hint-row")) return "board-hint-row";
    if (el.classList.contains("need-actions")) return "need-actions";
    return null;
  }

  function patchPreviewCardHeader(curPreview, nextPreview) {
    var curLabel = curPreview.querySelector(".r-left");
    var nextLabel = nextPreview.querySelector(".r-left");
    if (curLabel && nextLabel && curLabel.textContent !== nextLabel.textContent) {
      curLabel.textContent = nextLabel.textContent;
    }
    var curBtn = curPreview.querySelector("[data-open-lightbox]");
    var nextBtn = nextPreview.querySelector("[data-open-lightbox]");
    if (curBtn && nextBtn) {
      ["data-lb-url", "data-lb-title", "data-lb-kind"].forEach(function (attr) {
        var val = nextBtn.getAttribute(attr);
        if (val === null) curBtn.removeAttribute(attr);
        else if (curBtn.getAttribute(attr) !== val) curBtn.setAttribute(attr, val);
      });
    }
  }

  function syncCardAttributes(curCard, nextCard) {
    var wasHidden = curCard.classList.contains("hidden-in-stack");
    var nextAttrs = {};
    for (var i = 0; i < nextCard.attributes.length; i++) {
      var attr = nextCard.attributes[i];
      nextAttrs[attr.name] = attr.value;
    }
    for (var j = curCard.attributes.length - 1; j >= 0; j--) {
      var name = curCard.attributes[j].name;
      if (!Object.prototype.hasOwnProperty.call(nextAttrs, name)) {
        curCard.removeAttribute(name);
      }
    }
    Object.keys(nextAttrs).forEach(function (name) {
      if (name === "class") {
        curCard.setAttribute("class", nextAttrs[name]);
        curCard.classList.toggle("hidden-in-stack", wasHidden);
      } else if (curCard.getAttribute(name) !== nextAttrs[name]) {
        curCard.setAttribute(name, nextAttrs[name]);
      }
    });
  }

  // Patch a changed need card in place while keeping unchanged preview iframes mounted.
  function patchNeedCardInPlace(curCard, nextCard) {
    syncCardAttributes(curCard, nextCard);

    var existingPreviews = {};
    var existingByRole = {};
    Array.prototype.slice.call(curCard.children).forEach(function (child) {
      var pKey = previewKeyOf(child);
      if (pKey && !existingPreviews[pKey]) {
        existingPreviews[pKey] = child;
        return;
      }
      var role = cardChildRole(child);
      if (role && !existingByRole[role]) {
        existingByRole[role] = child;
      }
    });

    var desired = [];
    Array.prototype.slice.call(nextCard.children).forEach(function (nextChild) {
      var pKey = previewKeyOf(nextChild);
      if (pKey && existingPreviews[pKey]) {
        var curPrev = existingPreviews[pKey];
        delete existingPreviews[pKey];
        patchPreviewCardHeader(curPrev, nextChild);
        desired.push(curPrev);
        return;
      }
      var role = cardChildRole(nextChild);
      if (role && existingByRole[role]) {
        var curMatch = existingByRole[role];
        delete existingByRole[role];
        if (nodesEqualIgnoringDynamic(curMatch, nextChild)) {
          syncCsrfInputs(curMatch, nextChild);
          desired.push(curMatch);
          return;
        }
      }
      desired.push(document.importNode(nextChild, true));
    });

    Array.prototype.slice.call(curCard.children).forEach(function (child) {
      if (desired.indexOf(child) === -1) {
        curCard.removeChild(child);
      }
    });
    for (var i = 0; i < desired.length; i++) {
      var want = desired[i];
      if (curCard.children[i] !== want) {
        curCard.insertBefore(want, curCard.children[i] || null);
      }
    }
  }

  function patchNeedsSection(current, incoming) {
    // Save non-empty reply drafts keyed by data-need-id before patching.
    var drafts = {};
    var activeCardId = null;
    var curCardsBefore = Array.prototype.slice.call(current.querySelectorAll("[data-need-card]"));
    if (!spread && curCardsBefore[activeIndex]) {
      activeCardId = curCardsBefore[activeIndex].getAttribute("data-need-id");
    }
    curCardsBefore.forEach(function (card) {
      var id = card.getAttribute("data-need-id");
      if (!id) return;
      var input = card.querySelector('input[type="text"][name="message"]');
      if (input && input.value !== "") {
        drafts[id] = input.value;
      }
    });

    // Patch section header in place (LED state, heading text, deck controls).
    var curHead = current.querySelector(".board-sec-head");
    var nextHead = incoming.querySelector(".board-sec-head");
    if (curHead && nextHead) {
      var curLed = curHead.querySelector(".board-led");
      var nextLed = nextHead.querySelector(".board-led");
      if (curLed && nextLed && curLed.className !== nextLed.className) {
        curLed.className = nextLed.className;
      }
      var curHeading = curHead.querySelector("[data-deck-heading]");
      var nextHeading = nextHead.querySelector("[data-deck-heading]");
      if (curHeading && nextHeading && curHeading.textContent !== nextHeading.textContent) {
        curHeading.textContent = nextHeading.textContent;
      }
      var curCtrl = curHead.querySelector(".board-deck-controls");
      var nextCtrl = nextHead.querySelector(".board-deck-controls");
      if (!curCtrl && nextCtrl) {
        curHead.appendChild(document.importNode(nextCtrl, true));
      } else if (curCtrl && !nextCtrl) {
        curCtrl.remove();
      } else if (curCtrl && nextCtrl) {
        var curSpread = curCtrl.querySelector("[data-deck-spread]");
        var nextSpread = nextCtrl.querySelector("[data-deck-spread]");
        if (curSpread && nextSpread) {
          var total = nextSpread.getAttribute("data-total") || "";
          if (curSpread.getAttribute("data-total") !== total) {
            curSpread.setAttribute("data-total", total);
          }
        }
      }
    }

    // Reconcile deck cards in place so unchanged cards and preview iframes never detach.
    var curStack = current.querySelector("[data-needs-stack]");
    var nextStack = incoming.querySelector("[data-needs-stack]");
    if (curStack && nextStack) {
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

      Array.prototype.slice.call(curStack.children).forEach(function (child) {
        var id = child.getAttribute && child.getAttribute("data-need-id");
        if (!id || !incomingIds[id]) {
          curStack.removeChild(child);
        }
      });

      for (var i = 0; i < incomingCards.length; i++) {
        var nextCard = incomingCards[i];
        var id = nextCard.getAttribute("data-need-id");
        var curCard = id && existingById[id] ? existingById[id] : null;
        if (curCard) {
          if (nodesEqualIgnoringDynamic(curCard, nextCard)) {
            syncCsrfInputs(curCard, nextCard);
          } else {
            patchNeedCardInPlace(curCard, nextCard);
          }
          if (curStack.children[i] !== curCard) {
            curStack.insertBefore(curCard, curStack.children[i] || null);
          }
        } else {
          curStack.insertBefore(document.importNode(nextCard, true), curStack.children[i] || null);
        }
      }

      if (!spread && activeCardId) {
        var curCardsAfter = Array.prototype.slice.call(curStack.querySelectorAll("[data-need-card]"));
        for (var k = 0; k < curCardsAfter.length; k++) {
          if (curCardsAfter[k].getAttribute("data-need-id") === activeCardId) {
            activeIndex = k;
            break;
          }
        }
      }
    } else {
      var curBody = current.querySelector("[data-deck-wrap], [data-board-calm]");
      var nextBody = incoming.querySelector("[data-deck-wrap], [data-board-calm]");
      if (curBody && nextBody) {
        if (!nodesEqualIgnoringDynamic(curBody, nextBody)) {
          curBody.replaceWith(document.importNode(nextBody, true));
        }
      } else if (!curBody && nextBody) {
        current.appendChild(document.importNode(nextBody, true));
      } else if (curBody && !nextBody) {
        curBody.remove();
      }
    }

    // Restore non-empty reply drafts across any in-place patch.
    current.querySelectorAll("[data-need-card]").forEach(function (card) {
      var id = card.getAttribute("data-need-id");
      if (!id || !Object.prototype.hasOwnProperty.call(drafts, id)) return;
      var input = card.querySelector('input[type="text"][name="message"]');
      if (input && input.value !== drafts[id]) {
        input.value = drafts[id];
      }
    });
  }

  function patchFilters(doc) {
    var curFilters = root.querySelector(".board-filters");
    var nextFilters = doc.querySelector(".board-filters");
    if (curFilters && nextFilters) {
      if (!nodesEqualIgnoringDynamic(curFilters, nextFilters)) {
        curFilters.replaceWith(document.importNode(nextFilters, true));
      }
    } else if (!curFilters && nextFilters) {
      var needsSec = document.getElementById("board-needs-section");
      var imported = document.importNode(nextFilters, true);
      if (needsSec && needsSec.parentNode === root) {
        root.insertBefore(imported, needsSec);
      } else {
        root.insertBefore(imported, root.firstChild);
      }
    } else if (curFilters && !nextFilters) {
      curFilters.remove();
    }
  }

  function patchNavBadge(doc) {
    var curNav = document.querySelector('#nav-rail a[href="/board"]');
    var nextNav = doc.querySelector('#nav-rail a[href="/board"]');
    if (!curNav || !nextNav) return;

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

  function patchGlobalCsrf(doc) {
    var nextMeta = doc.querySelector('meta[name="mixtape-csrf"]');
    if (!nextMeta) return;
    var token = nextMeta.getAttribute("content") || "";
    if (!token) return;
    var curMeta = document.querySelector('meta[name="mixtape-csrf"]');
    if (curMeta) curMeta.setAttribute("content", token);
    var signoutCsrf = document.querySelector('#nav-rail form.foot-form input[name="csrf"]');
    if (signoutCsrf) {
      signoutCsrf.value = token;
      signoutCsrf.defaultValue = token;
    }
  }

  // Live refresh in place on ui_events generation ticks without flickering mounted iframes.
  function refreshBoardInPlace() {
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
    var active = document.activeElement;
    if (active && active.matches && active.matches("input, textarea, select")) {
      pendingRefresh = true;
      return;
    }

    pendingRefresh = false;
    refreshing = true;
    fetch(window.location.href, {
      method: "GET",
      credentials: "same-origin",
      cache: "no-store"
    }).then(function (res) {
      if (!res.ok) return null;
      return res.text();
    }).then(function (html) {
      refreshing = false;
      if (!html) {
        flushPendingRefresh();
        return;
      }
      var doc = new DOMParser().parseFromString(html, "text/html");

      // Preserve open workstream rows and Done fold state.
      var openWs = {};
      root.querySelectorAll("details[data-ws-id][open]").forEach(function (d) {
        openWs[d.getAttribute("data-ws-id")] = true;
      });
      var doneOpen = !!root.querySelector("details[data-ws-done][open]");

      patchFilters(doc);

      var curNeeds = document.getElementById("board-needs-section");
      var nextNeeds = doc.getElementById("board-needs-section");
      if (curNeeds && nextNeeds) {
        patchNeedsSection(curNeeds, nextNeeds);
      }

      ["board-workstreams-section", "board-machines-section"].forEach(function (id) {
        var current = document.getElementById(id);
        var incoming = doc.getElementById(id);
        if (!current || !incoming) return;
        if (nodesEqualIgnoringDynamic(current, incoming)) return;
        current.replaceWith(document.importNode(incoming, true));
      });

      // Restore open <details> state.
      root.querySelectorAll("details[data-ws-id]").forEach(function (d) {
        if (openWs[d.getAttribute("data-ws-id")]) d.open = true;
      });
      var doneFold = root.querySelector("details[data-ws-done]");
      if (doneFold && doneOpen) doneFold.open = true;

      // Refresh page totals, nav badge, and global CSRF cleanly without string HTML injection.
      var curTotals = document.getElementById("page-totals");
      var nextTotals = doc.getElementById("page-totals");
      if (curTotals && nextTotals && curTotals.textContent !== nextTotals.textContent) {
        curTotals.textContent = nextTotals.textContent;
      }
      patchNavBadge(doc);
      patchGlobalCsrf(doc);
      refreshDeck();
      flushPendingRefresh();
    }).catch(function () {
      refreshing = false;
      flushPendingRefresh();
    });
  }

  document.addEventListener("focusout", function () {
    flushPendingRefresh();
  });

  document.addEventListener("visibilitychange", function () {
    if (!document.hidden && pendingRefresh) {
      refreshBoardInPlace();
    }
  });

  document.addEventListener("mixtape:board-refresh", refreshBoardInPlace);
  refreshDeck();
})();
