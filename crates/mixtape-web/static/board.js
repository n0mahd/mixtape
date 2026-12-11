// Mixtape Hub Live Work Board behavior (/board).
// Loaded from /static so CSP needs no inline script or inline styles.
(function () {
  var root = document.getElementById("board-root");
  if (!root) return;

  var spread = false;
  var activeIndex = 0;
  var toastTimer = 0;
  var refreshing = false;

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

  function closeLightbox() {
    var dlg = document.getElementById("board-lightbox");
    if (!dlg) return;
    var body = dlg.querySelector("[data-lb-body]");
    if (body) body.textContent = "";
    if (typeof dlg.close === "function" && dlg.open) dlg.close();
    else dlg.removeAttribute("open");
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

  // Live refresh in place on ui_events generation ticks without flickering mounted iframes.
  function refreshBoardInPlace() {
    if (refreshing || document.hidden || !window.fetch || !window.DOMParser) return;
    var dlg = document.getElementById("board-lightbox");
    if (dlg && dlg.open) return;
    var active = document.activeElement;
    if (active && active.matches && active.matches("input, textarea, select")) return;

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
      if (!html) return;
      var doc = new DOMParser().parseFromString(html, "text/html");

      // Preserve existing mounted iframes keyed by their immutable preview src so they never flicker.
      var mountedFrames = {};
      root.querySelectorAll("iframe[data-preview-src]").forEach(function (f) {
        mountedFrames[f.getAttribute("data-preview-src")] = f;
      });

      // Preserve open workstream rows and Done fold state.
      var openWs = {};
      root.querySelectorAll("details[data-ws-id][open]").forEach(function (d) {
        openWs[d.getAttribute("data-ws-id")] = true;
      });
      var doneOpen = !!root.querySelector("details[data-ws-done][open]");

      ["board-needs-section", "board-workstreams-section", "board-machines-section"].forEach(function (id) {
        var current = document.getElementById(id);
        var incoming = doc.getElementById(id);
        if (!current || !incoming) return;
        if (current.innerHTML === incoming.innerHTML) return;

        // Re-adopt matching mounted iframes into the incoming fragment before swapping.
        incoming.querySelectorAll("iframe[data-preview-src]").forEach(function (nextFrame) {
          var src = nextFrame.getAttribute("data-preview-src");
          if (src && mountedFrames[src]) {
            nextFrame.parentNode.replaceChild(mountedFrames[src], nextFrame);
            delete mountedFrames[src];
          }
        });
        current.replaceWith(incoming);
      });

      // Restore open <details> state.
      root.querySelectorAll("details[data-ws-id]").forEach(function (d) {
        if (openWs[d.getAttribute("data-ws-id")]) d.open = true;
      });
      var doneFold = root.querySelector("details[data-ws-done]");
      if (doneFold && doneOpen) doneFold.open = true;

      // Refresh nav badge and page totals cleanly.
      var curTotals = document.getElementById("page-totals");
      var nextTotals = doc.getElementById("page-totals");
      if (curTotals && nextTotals) curTotals.textContent = nextTotals.textContent;

      var curNav = document.querySelector('#nav-rail a[href="/board"]');
      var nextNav = doc.querySelector('#nav-rail a[href="/board"]');
      if (curNav && nextNav && curNav.innerHTML !== nextNav.innerHTML) {
        curNav.innerHTML = nextNav.innerHTML;
      }

      refreshDeck();
    }).catch(function () {
      refreshing = false;
    });
  }

  document.addEventListener("mixtape:board-refresh", refreshBoardInPlace);
  refreshDeck();
})();
