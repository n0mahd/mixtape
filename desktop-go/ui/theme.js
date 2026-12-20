// Applies the remembered theme before the page paints. System follows the OS.
(function () {
  var choice = "system";
  try { choice = localStorage.getItem("mixtape-theme") || "system"; } catch (e) { /* none */ }
  if (choice === "light" || choice === "dark") {
    document.documentElement.setAttribute("data-theme", choice);
  }
})();
