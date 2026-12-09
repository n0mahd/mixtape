// One-time dismissible callouts (Home agent tip and Machines T3 Code discovery tip).
// Progressive enhancement: zero inline JS, .textContent only, safe in private mode.
(function () {
  "use strict";

  function isDismissed(key) {
    try {
      return window.localStorage.getItem(key) === "1";
    } catch (e) {
      return false;
    }
  }

  function markDismissed(key) {
    try {
      window.localStorage.setItem(key, "1");
    } catch (e) {
      // Private mode or restricted storage: hide for this page load without throwing.
    }
  }

  // Generic one-time dismissible tips (`data-dismiss-tip="<storage-key>"`).
  document.querySelectorAll("[data-dismiss-tip]").forEach(function (el) {
    var key = el.getAttribute("data-dismiss-tip");
    if (!key) return;
    if (isDismissed(key)) {
      el.hidden = true;
      return;
    }
    el.hidden = false;
    var btn = el.querySelector("[data-tip-dismiss]");
    if (btn) {
      btn.addEventListener("click", function () {
        markDismissed(key);
        el.hidden = true;
      });
    }
  });

  var STORAGE_KEY = "mixtape.homeAgentTipDismissed";
  var tip = document.querySelector("[data-home-tip]");
  if (!tip) return;

  if (isDismissed(STORAGE_KEY)) {
    tip.hidden = true;
    return;
  }

  tip.hidden = false;

  var dismissBtn = tip.querySelector("[data-home-tip-dismiss]");
  if (dismissBtn) {
    dismissBtn.addEventListener("click", function () {
      markDismissed(STORAGE_KEY);
      tip.hidden = true;
    });
  }

  var copyBtn = tip.querySelector("[data-home-tip-copy]");
  var promptEl = tip.querySelector("[data-home-tip-prompt]");
  if (copyBtn && promptEl) {
    var origLabel = copyBtn.textContent;
    var timer = 0;
    if (!navigator.clipboard || !navigator.clipboard.writeText) {
      copyBtn.hidden = true;
    } else {
      copyBtn.addEventListener("click", function () {
        var text = (promptEl.textContent || "").trim();
        if (!text) return;
        function flash(label) {
          if (timer) window.clearTimeout(timer);
          copyBtn.textContent = label;
          timer = window.setTimeout(function () {
            timer = 0;
            copyBtn.textContent = origLabel;
          }, 1500);
        }
        try {
          navigator.clipboard.writeText(text).then(function () {
            flash("Copied");
          }).catch(function () {
            flash("Couldn't copy");
          });
        } catch (e) {
          flash("Couldn't copy");
        }
      });
    }
  }
})();
