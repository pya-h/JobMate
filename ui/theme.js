/* Pre-paint appearance bootstrap: applies saved theme, accent, density,
   motion, and corner radius before first paint so there is no visual flash.
   Kept external because the server CSP forbids inline scripts (script-src 'self'). */
(function () {
  var root = document.documentElement;
  function read(key) {
    try { return localStorage.getItem(key); } catch (e) { return null; }
  }
  var themePref = read("jobmate_theme_pref") || read("jobmate_theme") || "system";
  var resolvedTheme = "light";
  if (themePref === "dark" || themePref === "light") {
    resolvedTheme = themePref;
  } else if (window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches) {
    resolvedTheme = "dark";
  }
  root.setAttribute("data-theme", resolvedTheme);

  var accent = read("jobmate_accent");
  root.setAttribute("data-accent", /^(indigo|emerald|ocean|amber|rose)$/.test(accent || "") ? accent : "indigo");

  var density = read("jobmate_density");
  root.setAttribute("data-density", density === "compact" ? "compact" : "comfortable");

  var motion = read("jobmate_motion");
  root.setAttribute("data-motion", motion === "reduced" ? "reduced" : "full");

  var radius = read("jobmate_radius");
  root.setAttribute("data-radius", radius === "sharp" ? "sharp" : "rounded");

  var agentRail = read("jobmate_agent_rail");
  if (agentRail !== "collapsed" && agentRail !== "expanded") {
    agentRail = (window.innerWidth && window.innerWidth <= 1280) ? "collapsed" : "expanded";
  }
  root.setAttribute("data-agent-rail", agentRail);
})();
