/* Pre-paint theme bootstrap: applies the saved (or system) theme before the
   stylesheet renders, avoiding a flash of the wrong theme. Kept as an external
   file because the server CSP forbids inline scripts (script-src 'self'). */
(function () {
  var theme = "light";
  try {
    var saved = localStorage.getItem("jobmate_theme");
    if (saved === "dark" || saved === "light") {
      theme = saved;
    } else if (window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches) {
      theme = "dark";
    }
  } catch (e) {}
  document.documentElement.setAttribute("data-theme", theme);
})();