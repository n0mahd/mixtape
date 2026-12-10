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

  function wireTip(el, key, btnSelector) {
    if (!el || !key) return;
    if (isDismissed(key)) {
      el.hidden = true;
      return;
    }
    el.hidden = false;
    var btn = el.querySelector(btnSelector);
    if (btn) {
      btn.addEventListener("click", function () {
        markDismissed(key);
        el.hidden = true;
      });
    }
  }

  // Generic one-time dismissible tips (`data-dismiss-tip="<storage-key>"`).
  document.querySelectorAll("[data-dismiss-tip]").forEach(function (el) {
    wireTip(el, el.getAttribute("data-dismiss-tip"), "[data-tip-dismiss]");
  });

  // Home agent cleanup tip (copy button is handled by mixtape.js via data-copy-from).
  wireTip(
    document.querySelector("[data-home-tip]"),
    "mixtape.homeAgentTipDismissed",
    "[data-home-tip-dismiss]"
  );
})();
