// One-time dismissible Home callout ("Ask an agent to import & clean up").
// Progressive enhancement: zero inline JS, .textContent only, safe in private mode.
(function () {
  "use strict";

  var STORAGE_KEY = "mixtape.homeAgentTipDismissed";
  var tip = document.querySelector("[data-home-tip]");
  if (!tip) return;

  function isDismissed() {
    try {
      return window.localStorage.getItem(STORAGE_KEY) === "1";
    } catch (e) {
      return false;
    }
  }

  function markDismissed() {
    try {
      window.localStorage.setItem(STORAGE_KEY, "1");
    } catch (e) {
      // Private mode or restricted storage: hide for this page load without throwing.
    }
  }

  if (isDismissed()) {
    tip.hidden = true;
    return;
  }

  tip.hidden = false;

  var dismissBtn = tip.querySelector("[data-home-tip-dismiss]");
  if (dismissBtn) {
    dismissBtn.addEventListener("click", function () {
      markDismissed();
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
