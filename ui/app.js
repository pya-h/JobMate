(() => {
  "use strict";

  const state = {
    view: "workspace",
    user: "default",
    token: sessionStorage.getItem("jobmate_token") || "",
    authRequired: false,
    bucket: "pending",
    previewTab: "resume",
    selectedSlug: null,
    selectedBundle: null,
    catalog: { version: "", commands: [] },
    sseAbort: null,
    sseEvents: [],
    sseFilter: "all",
    sseCollapsed: true,
    sseUnread: 0,
    discoverLogEvents: [],
    discoverLogCollapsed: true,
    discoverLogUnread: 0,
    agentPoppedOut: false,
    agentCards: new Map(),
    agentCardOrder: [],
    agentRunningCount: 0,
    health: { allow_full_auto: false, is_loopback: true, log_level: "info" },
    wsTab: (() => { try { return sessionStorage.getItem("jobmate_ws_tab") || "kb"; } catch { return "kb"; } })(),
    logsCategory: "",
    logsRunID: "",
    logsLevel: "",
    logsStage: "",
    logsQuery: "",
    logsLastEntries: [],
    logsPollTimer: null,
    lastWhy: null,
    whyRaw: false,
    qaRaw: false,
    objectURLs: [],
    busyCount: 0,
    workspaceSeq: 0,
    identitySeq: 0,
    settingsUser: null,
    settingsSeq: 0,
    deliverablesSeq: 0,
    inspectorSeq: 0,
  };

  const VIEW_META = {
    workspace: ["Workspace, KB & Memory", "Knowledge base ingestion, portfolio mining, facts, providers, and backups."],
    discover: ["Discover & Jobs", "Run discovery, refresh sources, pull registry packs, inspect scores and eligibility."],
    deliverables: ["Run & Deliverables", "Monitor SSE runs, preview resumes/PDFs, ATS scorecards, Humanizer feedback, and reports."],
    logs: ["Process Logs", "Step-by-step JSONL logs persisted per operation run."],
    help: ["Help & CLI Catalog", "Live command metadata exported directly from the running JobMate binary."],
  };

  const RECIPES = [
    ["Daily discovery & eval", "jobmate discover && jobmate evaluate && jobmate digest"],
    ["Single URL pipeline", "jobmate job https://boards.greenhouse.io/company/jobs/12345"],
    ["Benchmark AI providers", "jobmate providers bench --json"],
    ["Add custom feed source", "jobmate sources add https://example.com/jobs.xml --adapter rss_atom"],
    ["Import LinkedIn CSV export", "jobmate kb import && jobmate collect"],
    ["Audit & inspect provenance", "jobmate audit <slug>"],
    ["Generate offline prep guide", "jobmate prep <slug>"],
    ["Streaming backup round-trip", "jobmate db export --out backup.tar.zst && jobmate db import --in backup.tar.zst"],
    ["Multi-user scripting", "jobmate --user alice --json status"],
    ["Run server on LAN/Tailscale", "JOBMATE_SERVER_TOKEN=<secret> jobmate serve --host 0.0.0.0 --port 7420"],
  ];

  const $ = (id) => document.getElementById(id);

  function el(tag, attrs = {}, children = []) {
    const node = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs)) {
      if (k === "class") node.className = v;
      else if (k === "text") node.textContent = v;
      else if (k.startsWith("on") && typeof v === "function") node.addEventListener(k.slice(2), v);
      else if (v !== null && v !== undefined && v !== false) node.setAttribute(k, String(v));
    }
    for (const child of children) {
      if (child === null || child === undefined) continue;
      node.appendChild(typeof child === "string" ? document.createTextNode(child) : child);
    }
    return node;
  }

  function clear(node) {
    while (node.firstChild) node.removeChild(node.firstChild);
  }

  function revokeObjectURLs() {
    for (const u of state.objectURLs) URL.revokeObjectURL(u);
    state.objectURLs = [];
  }

  const THEME_KEY = "jobmate_theme";
  const THEME_PREF_KEY = "jobmate_theme_pref";
  const ACCENT_KEY = "jobmate_accent";
  const DENSITY_KEY = "jobmate_density";
  const MOTION_KEY = "jobmate_motion";
  const RADIUS_KEY = "jobmate_radius";

  function readPref(key, fallback) {
    try { return localStorage.getItem(key) || fallback; } catch { return fallback; }
  }
  function writePref(key, val) {
    try { localStorage.setItem(key, val); } catch {}
  }

  function currentTheme() {
    return document.documentElement.getAttribute("data-theme") === "dark" ? "dark" : "light";
  }

  function resolveThemePref(pref) {
    if (pref === "dark" || pref === "light") return pref;
    return window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
  }

  function applyTheme(theme, persist = true) {
    document.documentElement.setAttribute("data-theme", theme);
    if (persist) {
      writePref(THEME_KEY, theme);
      writePref(THEME_PREF_KEY, theme);
    }
    const btn = $("theme-toggle-btn");
    if (btn) {
      const next = theme === "dark" ? "light" : "dark";
      btn.setAttribute("aria-label", `Switch to ${next} theme`);
      btn.title = `Switch to ${next} theme (t)`;
    }
    syncAppearanceControls();
  }

  function applyAppearancePref(kind, val) {
    const root = document.documentElement;
    if (kind === "theme") {
      writePref(THEME_PREF_KEY, val);
      if (val === "dark" || val === "light") writePref(THEME_KEY, val);
      else { try { localStorage.removeItem(THEME_KEY); } catch {} }
      applyTheme(resolveThemePref(val), false);
    } else if (kind === "accent") {
      const ok = /^(indigo|emerald|ocean|amber|rose)$/.test(val) ? val : "indigo";
      root.setAttribute("data-accent", ok);
      writePref(ACCENT_KEY, ok);
    } else if (kind === "density") {
      const ok = val === "compact" ? "compact" : "comfortable";
      root.setAttribute("data-density", ok);
      writePref(DENSITY_KEY, ok);
    } else if (kind === "motion") {
      const ok = val === "reduced" ? "reduced" : "full";
      root.setAttribute("data-motion", ok);
      writePref(MOTION_KEY, ok);
    } else if (kind === "radius") {
      const ok = val === "sharp" ? "sharp" : "rounded";
      root.setAttribute("data-radius", ok);
      writePref(RADIUS_KEY, ok);
    }
    syncAppearanceControls();
  }

  function syncAppearanceControls() {
    const root = document.documentElement;
    const themePref = readPref(THEME_PREF_KEY, readPref(THEME_KEY, "system"));
    const cur = {
      theme: themePref,
      density: root.getAttribute("data-density") || "comfortable",
      motion: root.getAttribute("data-motion") || "full",
      radius: root.getAttribute("data-radius") || "rounded",
    };
    document.querySelectorAll(".segmented[data-pref]").forEach((grp) => {
      const pref = grp.dataset.pref;
      grp.querySelectorAll("button[data-val]").forEach((btn) => {
        btn.classList.toggle("active", btn.dataset.val === cur[pref]);
      });
    });
    const accent = root.getAttribute("data-accent") || "indigo";
    document.querySelectorAll("#accent-swatches .swatch").forEach((sw) => {
      sw.classList.toggle("active", sw.dataset.accent === accent);
    });
  }

  function initTheme() {
    applyTheme(currentTheme(), false);
    syncAppearanceControls();
    const btn = $("theme-toggle-btn");
    if (btn) btn.addEventListener("click", () => applyTheme(currentTheme() === "dark" ? "light" : "dark"));
    if (window.matchMedia) {
      const mq = window.matchMedia("(prefers-color-scheme: dark)");
      const followSystem = (e) => {
        const pref = readPref(THEME_PREF_KEY, "system");
        if (pref === "system") applyTheme(e.matches ? "dark" : "light", false);
      };
      if (mq.addEventListener) mq.addEventListener("change", followSystem);
    }
  }

  let toastTimer = null;
  function toast(msg, isErr = false) {
    const area = $("toast-area");
    area.textContent = msg;
    area.className = "";
    void area.offsetWidth; // flush layout so the entry animation restarts every time
    area.className = isErr ? "toast err" : "toast";
    if (toastTimer) clearTimeout(toastTimer);
    toastTimer = setTimeout(() => {
      area.classList.add("hidden");
      toastTimer = null;
    }, 4500);
  }

  function setBusy(delta) {
    state.busyCount = Math.max(0, state.busyCount + delta);
    const active = state.busyCount > 0;
    const bar = $("global-progress");
    if (bar) {
      bar.classList.toggle("hidden", !active);
      bar.setAttribute("aria-hidden", active ? "false" : "true");
    }
    const main = $("main-content");
    if (main) main.setAttribute("aria-busy", active ? "true" : "false");
  }

  function uiAction(fn) {
    return async (ev) => {
      const trigger = ev
        ? (ev.currentTarget instanceof HTMLButtonElement
          ? ev.currentTarget
          : (ev.submitter instanceof HTMLButtonElement ? ev.submitter : null))
        : null;
      if (trigger) {
        trigger.disabled = true;
        trigger.classList.add("is-loading");
        trigger.setAttribute("aria-busy", "true");
      }
      setBusy(1);
      try {
        await fn(ev);
      } catch (err) {
        if (err && err.message !== "Unauthorized") toast(err.message || String(err), true);
      } finally {
        if (trigger) {
          trigger.disabled = false;
          trigger.classList.remove("is-loading");
          trigger.removeAttribute("aria-busy");
        }
        setBusy(-1);
      }
    };
  }

  function apiURL(path, params = {}) {
    const u = new URL(path, window.location.origin);
    if (!params.user) u.searchParams.set("user", state.user);
    for (const [k, v] of Object.entries(params)) {
      if (v !== undefined && v !== null && v !== "") u.searchParams.set(k, String(v));
    }
    return u.pathname + u.search;
  }

  function authHeaders(extra = {}) {
    const h = { ...extra };
    if (state.token) h["Authorization"] = `Bearer ${state.token}`;
    return h;
  }

  async function apiFetch(path, opts = {}) {
    setBusy(1);
    try {
      const { params, json, headers, ...rest } = opts;
      const h = authHeaders(headers || {});
      let body = rest.body;
      if (json !== undefined) {
        h["Content-Type"] = "application/json";
        body = JSON.stringify(json);
      }
      const res = await fetch(apiURL(path, params), { ...rest, headers: h, body });
      if (res.status === 401) {
        state.authRequired = true;
        showAuthModal("Valid Bearer token required.");
        throw new Error("Unauthorized");
      }
      const ct = res.headers.get("Content-Type") || "";
      const isJSON = ct.includes("application/json");
      if (!res.ok) {
        let msg = `${res.status} ${res.statusText}`;
        if (isJSON) {
          try {
            const data = await res.json();
            if (data.error) msg = data.error;
          } catch {}
        }
        throw new Error(msg);
      }
      if (isJSON) return await res.json();
      return res;
    } finally {
      setBusy(-1);
    }
  }

  function showAuthModal(errMsg = "") {
    $("auth-modal").classList.remove("hidden");
    const e = $("auth-modal-err");
    if (errMsg) {
      e.textContent = errMsg;
      e.classList.remove("hidden");
    } else {
      e.classList.add("hidden");
    }
    $("logout-token-btn").classList.toggle("hidden", !state.token);
  }

  function hideAuthModal() {
    $("auth-modal").classList.add("hidden");
    $("logout-token-btn").classList.toggle("hidden", !state.token);
  }

  function badgeClass(val) {
    const s = String(val || "").toUpperCase();
    if (s === "OK" || s === "ELIGIBLE" || s === "APPLIED" || s === "HEALTHY" || s === "ACTIVE" || s === "TRUE") return "badge ok";
    if (s.includes("WARN") || s.includes("NEED") || s.includes("PENDING") || s.includes("DEGRADED") || s.includes("AWAITING") || s.includes("UNCONF")) return "badge warn";
    if (s.includes("ERR") || s.includes("INELIG") || s.includes("BLOCK") || s.includes("FAIL") || s.includes("PRUN") || s.includes("DEAD") || s.includes("UNREACH")) return "badge err";
    return "badge info";
  }

  function switchView(name) {
    if (state.view === "logs" && name !== "logs") clearLogsPollTimer();
    state.view = name;
    document.querySelectorAll(".nav-item").forEach((b) => b.classList.toggle("active", b.dataset.view === name));
    document.querySelectorAll(".view").forEach((v) => v.classList.toggle("active", v.id === `view-${name}`));
    const [title, sub] = VIEW_META[name] || VIEW_META.workspace;
    $("view-title").textContent = title;
    $("view-subtitle").textContent = sub;
    window.scrollTo({ top: 0, behavior: "smooth" });
    refreshCurrentView();
  }

  async function refreshCurrentView() {
    try {
      if (state.view === "workspace") await loadWorkspaceView();
      else if (state.view === "discover") await loadDiscoverView();
      else if (state.view === "deliverables") await loadDeliverablesView();
      else if (state.view === "logs") await loadLogsView();
      else if (state.view === "help") await loadHelpView();
    } catch (err) {
      if (err.message !== "Unauthorized") toast(err.message, true);
    }
  }

  function setInlineProgress(prefix, label, current, total, show = true, indeterminate = false) {
    const wrap = $(`${prefix}-progress`);
    const lbl = $(`${prefix}-progress-label`);
    const pctEl = $(`${prefix}-progress-pct`);
    const fill = $(`${prefix}-progress-fill`);
    if (!wrap || !lbl || !pctEl || !fill) return;
    wrap.classList.toggle("hidden", !show);
    if (!show) return;
    lbl.textContent = label || "";
    if (indeterminate || !total || total <= 0) {
      fill.classList.add("indeterminate");
      fill.style.width = "";
      pctEl.textContent = current > 0 ? `${current}` : "";
    } else {
      fill.classList.remove("indeterminate");
      const pct = Math.max(0, Math.min(100, Math.round((current / total) * 100)));
      fill.style.width = `${pct}%`;
      pctEl.textContent = `${current}/${total} (${pct}%)`;
    }
  }

  function updateAgentStatusUI(text, running = false, isErr = false) {
    const dotCls = isErr ? "status-dot off" : (running ? "status-dot on" : "status-dot off");
    for (const id of ["topbar-agent-dot", "agent-rail-dot", "agent-modal-dot"]) {
      const d = $(id);
      if (d) d.className = dotCls;
    }
    const pillLbl = $("topbar-agent-label");
    if (pillLbl) pillLbl.textContent = `Agent: ${text}`;
    const taskEl = $("agent-active-task");
    if (taskEl) taskEl.textContent = text;
  }

  function setAgentRailCollapsed(collapsed) {
    const val = collapsed ? "collapsed" : "expanded";
    document.documentElement.setAttribute("data-agent-rail", val);
    writePref("jobmate_agent_rail", val);
  }

  function openAgentModal() {
    if (state.agentPoppedOut) return;
    const body = $("agent-stream-body");
    const target = $("agent-modal-body");
    if (!body || !target) return;
    setAgentRailCollapsed(true);
    target.appendChild(body);
    $("agent-modal").classList.remove("hidden");
    state.agentPoppedOut = true;
  }

  function closeAgentModal(expandSidebar = true) {
    if (!state.agentPoppedOut) {
      $("agent-modal").classList.add("hidden");
      return;
    }
    const body = $("agent-stream-body");
    const dock = $("agent-rail-dock");
    if (body && dock) dock.appendChild(body);
    $("agent-modal").classList.add("hidden");
    state.agentPoppedOut = false;
    if (expandSidebar) setAgentRailCollapsed(false);
  }

  function ensureAgentCard(callID, meta = {}) {
    const key = callID || `call-${Date.now()}-${state.agentCardOrder.length}`;
    let entry = state.agentCards.get(key);
    if (entry) return entry;
    const list = $("agent-stream-list");
    if (list && list.firstChild && list.firstChild.classList && list.firstChild.classList.contains("muted") && state.agentCardOrder.length === 0) {
      clear(list);
    }
    const badge = el("span", { class: "badge info", text: "running" });
    const title = el("strong", { text: [meta.provider, meta.model].filter(Boolean).join(":") || meta.task || "AI Call" });
    const sub = el("div", { class: "muted small", text: meta.task ? `Task: ${meta.task}${meta.tier ? " • " + meta.tier : ""}` : "" });
    const thinkPre = el("pre", { text: "" });
    const thinkBox = el("details", { class: "agent-thinking hidden" }, [
      el("summary", { text: "Thinking / Reasoning" }),
      thinkPre,
    ]);
    const outPre = el("pre", { class: "agent-output hidden", text: "" });
    const errDiv = el("div", { class: "error-text hidden", text: "" });
    const foot = el("div", { class: "muted small", text: "" });
    const card = el("div", { class: "agent-card running" }, [
      el("div", { class: "agent-card-head" }, [title, badge]),
      sub,
      thinkBox,
      outPre,
      errDiv,
      foot,
    ]);
    entry = { card, badge, title, sub, thinkBox, thinkPre, outPre, errDiv, foot, thought: "", output: "" };
    state.agentCards.set(key, entry);
    state.agentCardOrder.push(key);
    while (state.agentCardOrder.length > 40) {
      const oldKey = state.agentCardOrder.shift();
      const old = state.agentCards.get(oldKey);
      if (old && old.card && old.card.parentNode) old.card.parentNode.removeChild(old.card);
      state.agentCards.delete(oldKey);
    }
    if (list) {
      list.appendChild(card);
      list.scrollTop = list.scrollHeight;
    }
    return entry;
  }

  function handleAgentEvent(ev) {
    const d = ev.data || {};
    const callID = d.call_id || d.id || "";
    const modelLabel = [d.provider, d.model].filter(Boolean).join(":");
    if (ev.kind === "agent_config") {
      if (modelLabel) $("agent-active-model-pill").textContent = modelLabel;
      return;
    }
    if (ev.kind === "agent_start") {
      state.agentRunningCount += 1;
      const entry = ensureAgentCard(callID, d);
      entry.card.className = "agent-card running";
      entry.badge.className = "badge info";
      entry.badge.textContent = d.cached ? "cache" : "running";
      if (modelLabel) {
        entry.title.textContent = modelLabel;
        $("agent-active-model-pill").textContent = modelLabel;
      }
      updateAgentStatusUI(modelLabel || d.task || "running", true, false);
      return;
    }
    if (ev.kind === "agent_thinking") {
      const entry = ensureAgentCard(callID, d);
      const chunk = d.delta || d.text || ev.message || "";
      if (chunk) {
        entry.thought += chunk;
        entry.thinkPre.textContent = entry.thought;
        entry.thinkBox.classList.remove("hidden");
        const list = $("agent-stream-list");
        if (list) list.scrollTop = list.scrollHeight;
      }
      return;
    }
    if (ev.kind === "agent_delta") {
      const entry = ensureAgentCard(callID, d);
      const chunk = d.delta || d.text || ev.message || "";
      if (chunk) {
        entry.output += chunk;
        entry.outPre.textContent = entry.output;
        entry.outPre.classList.remove("hidden");
        const list = $("agent-stream-list");
        if (list) list.scrollTop = list.scrollHeight;
      }
      return;
    }
    if (ev.kind === "agent_done") {
      state.agentRunningCount = Math.max(0, state.agentRunningCount - 1);
      const entry = ensureAgentCard(callID, d);
      entry.card.className = "agent-card";
      entry.badge.className = "badge ok";
      entry.badge.textContent = d.cached ? "cached" : "done";
      const stats = [];
      if (d.latency_ms) stats.push(`${d.latency_ms}ms`);
      if (d.prompt_tokens || d.completion_tokens) stats.push(`tok ${d.prompt_tokens || 0}→${d.completion_tokens || 0}`);
      if (stats.length) entry.foot.textContent = stats.join(" • ");
      if (!entry.output && d.text) {
        entry.output = d.text;
        entry.outPre.textContent = entry.output;
        entry.outPre.classList.remove("hidden");
      }
      updateAgentStatusUI(state.agentRunningCount > 0 ? "running" : "idle", state.agentRunningCount > 0, false);
      return;
    }
    if (ev.kind === "agent_error") {
      state.agentRunningCount = Math.max(0, state.agentRunningCount - 1);
      const entry = ensureAgentCard(callID, d);
      entry.card.className = "agent-card error";
      entry.badge.className = "badge err";
      entry.badge.textContent = "error";
      entry.errDiv.textContent = d.error || ev.message || "Agent call failed";
      entry.errDiv.classList.remove("hidden");
      updateAgentStatusUI("error", false, true);
    }
  }

  function appendDiscoverLog(ev) {
    state.discoverLogEvents.push(ev);
    if (state.discoverLogEvents.length > 200) state.discoverLogEvents.shift();
    if (state.discoverLogCollapsed) {
      state.discoverLogUnread += 1;
      const b = $("discover-log-badge");
      if (b) {
        b.textContent = String(state.discoverLogUnread);
        b.classList.remove("hidden");
      }
    }
    renderDiscoverLog();
  }

  function renderDiscoverLog() {
    const box = $("discover-log-box");
    if (!box) return;
    clear(box);
    if (!state.discoverLogEvents.length) {
      box.textContent = "No discovery events yet.";
      return;
    }
    for (const ev of state.discoverLogEvents) {
      const ts = ev.timestamp ? new Date(ev.timestamp).toLocaleTimeString() : "";
      const k = String(ev.kind || "").toLowerCase();
      const cls = k.includes("warn") || k.includes("err") ? "log-line warn" : (ev.data?.phase === "done" ? "log-line ok" : "log-line info");
      box.appendChild(el("span", { class: cls, text: `[${ts}] ${ev.message || ""}` }));
    }
    box.scrollTop = box.scrollHeight;
  }

  function syncRunApplyModeHint() {
    const sel = $("run-apply-mode");
    const hint = $("run-apply-mode-hint");
    if (!sel || !hint) return;
    const isFull = sel.value === "full_auto";
    if (!isFull) {
      hint.classList.add("hidden");
      hint.textContent = "";
      return;
    }
    if (state.health.allow_full_auto) {
      hint.textContent = "full_auto enabled by server flag/env.";
      hint.classList.remove("hidden");
      return;
    }
    if (state.health.is_loopback) {
      hint.textContent = "On loopback, full_auto requires Workspace Settings Apply Mode = full_auto (or --allow-full-auto / JOBMATE_ALLOW_FULL_AUTO=1).";
    } else {
      hint.textContent = "full_auto on non-loopback requires --allow-full-auto or JOBMATE_ALLOW_FULL_AUTO=1.";
    }
    hint.classList.remove("hidden");
  }

  function switchWorkspaceTab(tab) {
    state.wsTab = tab || "kb";
    try { sessionStorage.setItem("jobmate_ws_tab", state.wsTab); } catch {}
    document.querySelectorAll("#workspace-subtabs .subtab").forEach((b) => {
      b.classList.toggle("active", b.dataset.wsTab === state.wsTab);
    });
    document.querySelectorAll(".ws-panel").forEach((p) => {
      p.classList.toggle("active", p.dataset.wsPanel === state.wsTab);
    });
  }

  async function loadAgentModels() {
    const sel = $("agent-model-select");
    if (!sel) return;
    try {
      const res = await apiFetch("/api/v1/providers/models");
      const groups = res.providers || [];
      clear(sel);
      sel.appendChild(el("option", { value: "", text: "(select model)" }));
      for (const g of groups) {
        const og = el("optgroup", { label: `${g.provider}${g.active ? "" : " (inactive)"}` });
        const models = (g.models && g.models.length) ? g.models : (g.configured_models || []);
        for (const m of models) {
          const val = `${g.provider}:${m}`;
          og.appendChild(el("option", { value: val, text: `${m}` }));
        }
        if (og.children.length) sel.appendChild(og);
      }
      const curPinned = $("ws-pinned-model")?.value?.trim() || "";
      if (curPinned) sel.value = curPinned;
    } catch {
      clear(sel);
      sel.appendChild(el("option", { value: "", text: "(models unavailable)" }));
    }
  }

  // --- SSE STREAM ---
  let sseRefreshTimer = null;
  function scheduleSSERefresh() {
    if (sseRefreshTimer) return;
    sseRefreshTimer = setTimeout(() => {
      sseRefreshTimer = null;
      if (state.view === "deliverables" || state.view === "workspace") refreshCurrentView();
    }, 400);
  }

  async function connectSSE() {
    if (state.sseAbort) state.sseAbort.abort();
    const ctrl = new AbortController();
    state.sseAbort = ctrl;
    const scheduleReconnect = () => {
      $("sse-dot").className = "status-dot off";
      $("sse-label").textContent = "Stream reconnecting...";
      setTimeout(() => {
        if (state.sseAbort === ctrl) connectSSE();
      }, 3000);
    };
    try {
      const res = await fetch(apiURL("/api/v1/events", { replay: "1" }), {
        headers: authHeaders(),
        signal: ctrl.signal,
      });
      if (res.status === 401) {
        state.authRequired = true;
        $("sse-dot").className = "status-dot off";
        $("sse-label").textContent = "Auth required";
        showAuthModal("Valid Bearer token required.");
        return;
      }
      if (!res.ok || !res.body) throw new Error("SSE HTTP " + res.status);
      $("sse-dot").className = "status-dot on";
      $("sse-label").textContent = "Stream connected";

      const reader = res.body.getReader();
      const dec = new TextDecoder();
      let buf = "";
      while (true) {
        const { done, value } = await reader.read();
        if (done) break;
        buf = (buf + dec.decode(value, { stream: true })).replace(/\r\n/g, "\n");
        const parts = buf.split("\n\n");
        buf = parts.pop() || "";
        for (const block of parts) {
          const dataLines = block
            .split("\n")
            .filter((l) => l.startsWith("data:"))
            .map((l) => l.slice(5).replace(/^ /, ""));
          if (!dataLines.length) continue;
          try {
            const ev = JSON.parse(dataLines.join("\n"));
            if (ev.kind && ev.kind.startsWith("agent_")) {
              handleAgentEvent(ev);
              continue;
            }
            const d = ev.data || {};
            if (ev.stage === "discover" || ev.stage === "evaluate") {
              appendDiscoverLog(ev);
              if (typeof d.total === "number" && d.total > 0) {
                setInlineProgress("discover", ev.message || "Working...", d.current || 0, d.total, true, false);
              } else if (d.phase === "start") {
                setInlineProgress("discover", ev.message || "Starting...", 0, 0, true, true);
              }
              if (d.phase === "done" || d.phase === "error") {
                if (d.phase === "done") toast(ev.message || `${ev.stage} finished`);
                else toast(ev.message || `${ev.stage} failed`, true);
                if (state.view === "discover") loadDiscoverView().catch(() => {});
              }
            }
            if (ev.stage === "mining") {
              if (typeof d.total === "number" && d.total > 0) {
                setInlineProgress("mine", ev.message || "Mining...", d.current || 0, d.total, true, false);
              } else if (d.phase !== "done" && d.phase !== "error") {
                setInlineProgress("mine", ev.message || "Mining...", 0, 0, true, true);
              }
              if (d.phase === "done" || d.phase === "error") {
                setInlineProgress("mine", "", 0, 0, false, false);
                toast(ev.message || "Mining finished", d.phase === "error");
                if (state.view === "workspace") loadWorkspaceView().catch(() => {});
              }
            }
            if (ev.stage === "kb" || ev.stage === "kb_finalize") {
              if (typeof d.total === "number" && d.total > 0) {
                setInlineProgress("kb", ev.message || "Processing KB...", d.current || 0, d.total, true, false);
              }
              if (d.phase === "done") {
                setInlineProgress("kb", "", 0, 0, false, false);
              }
            }
            if (ev.stage === "run") {
              if (typeof d.total === "number" && d.total > 0) {
                setInlineProgress("run", ev.message || "Running batch...", d.current || 0, d.total, true, false);
              }
              if (d.phase === "done") {
                setInlineProgress("run", ev.message || "Batch complete", d.total || 1, d.total || 1, true, false);
              }
            }
            appendSSELog(ev);
            if (ev.kind === "run_summary" || ev.kind === "job_completed") scheduleSSERefresh();
          } catch {}
        }
      }
      if (!ctrl.signal.aborted && state.sseAbort === ctrl) scheduleReconnect();
    } catch (err) {
      if (err.name === "AbortError") return;
      scheduleReconnect();
    }
  }

  function sseCategory(ev) {
    const k = String(ev.kind || "").toLowerCase();
    if (k.includes("warn") || k.includes("err") || k.includes("fail")) return "warning";
    if (k.includes("job") || k.includes("run_summary")) return "job";
    return "progress";
  }

  function renderSSELog() {
    const box = $("sse-log");
    clear(box);
    const filtered = state.sseEvents.filter((ev) => state.sseFilter === "all" || sseCategory(ev) === state.sseFilter);
    if (!filtered.length) {
      box.textContent = state.sseEvents.length ? `No events matching "${state.sseFilter}".` : "Waiting for pipeline events...";
      return;
    }
    for (const ev of filtered) {
      const ts = ev.timestamp ? new Date(ev.timestamp).toLocaleTimeString() : "";
      const cat = sseCategory(ev);
      const cls = cat === "warning" ? "log-line warn" : (ev.kind === "run_summary" || ev.kind === "job_completed" ? "log-line ok" : "log-line info");
      box.appendChild(el("span", {
        class: cls,
        text: `[${ts}] [${ev.kind || "event"}${ev.stage ? ":" + ev.stage : ""}] ${ev.message || ""}`,
      }));
    }
    box.scrollTop = box.scrollHeight;
  }

  function appendSSELog(ev) {
    state.sseEvents.push(ev);
    if (state.sseEvents.length > 300) state.sseEvents.shift();
    if (state.sseCollapsed) {
      state.sseUnread += 1;
      const b = $("sse-unread-badge");
      if (b) {
        b.textContent = String(state.sseUnread);
        b.classList.remove("hidden");
      }
    }
    renderSSELog();
  }

  // --- VIEW 1: WORKSPACE, KB & MEMORY ---
  async function loadWorkspaceView() {
    const user = state.user;
    const seq = ++state.workspaceSeq;
    const results = await Promise.all([
      apiFetch("/api/v1/status"),
      apiFetch("/api/v1/kb/staged"),
      apiFetch("/api/v1/questions"),
      apiFetch("/api/v1/projects"),
      apiFetch("/api/v1/problems"),
      apiFetch("/api/v1/providers"),
      apiFetch("/api/v1/kb/files").catch(() => ({ files: [] })),
      apiFetch("/api/v1/ai/stats").catch(() => null),
    ]).catch((err) => {
      if (state.user !== user || seq !== state.workspaceSeq) return null;
      throw err;
    });
    if (!results || state.user !== user || seq !== state.workspaceSeq) return;
    const [status, staged, questions, projects, problems, providers, kbFiles, aiStats] = results;
    renderIdentitySummary().catch(() => {});
    loadWorkspaceSettings();
    renderKBFiles(kbFiles?.files || []);
    renderAIStats(aiStats);

    const kpis = $("status-kpis");
    clear(kpis);
    const items = [
      ["Workspace", status.workspace_exists ? "Ready" : "Missing", status.user_slug],
      ["Database", status.db_state, status.schema_version ? `v${status.schema_version}` : (status.db_error || "offline mode")],
      ["Jobs Discovered", String(status.discovered_jobs_count || 0), "stored candidates"],
      ["Pending Bundles", String(status.pending_count || 0), `${status.awaiting_approval_count || 0} awaiting approval`],
      ["Applied", String(status.applied_count || 0), "output/applied"],
      ["Active Providers", String(status.active_providers_count || 0), `${status.pending_questions_count || 0} open questions`],
    ];
    for (const [label, val, sub] of items) {
      kpis.appendChild(el("div", { class: "kpi-card" }, [
        el("div", { class: "kpi-label", text: label }),
        el("div", { class: "kpi-value", text: val }),
        el("div", { class: "kpi-sub", text: sub }),
      ]));
    }

    const sl = $("staged-kb-list");
    clear(sl);
    const sfiles = staged.files || [];
    if (!sfiles.length) {
      sl.appendChild(el("li", { class: "muted", text: "No files staged yet." }));
    } else {
      for (const f of sfiles) {
        sl.appendChild(el("li", {}, [
          el("span", { text: f }),
          el("button", {
            class: "btn btn-sm btn-danger",
            text: "Remove",
            onclick: uiAction(async () => {
              await apiFetch(`/api/v1/kb/staged/${f.split("/").map(encodeURIComponent).join("/")}`, { method: "DELETE" });
              toast("Removed staged file");
              await loadWorkspaceView();
            }),
          }),
        ]));
      }
    }

    const ql = $("pending-questions-list");
    clear(ql);
    const qs = questions.questions || [];
    if (!qs.length) {
      ql.appendChild(el("div", { class: "muted small", text: "No open questions." }));
    } else {
      for (const q of qs) {
        const inp = el("input", { class: "input input-sm", type: "text", placeholder: "Your answer..." });
        ql.appendChild(el("div", { class: "list-card" }, [
          el("strong", { text: q.question }),
          q.context ? el("div", { class: "muted small", text: q.context }) : null,
          el("div", { class: "inline-row" }, [
            inp,
            el("button", {
              class: "btn btn-sm btn-primary",
              text: "Save",
              onclick: uiAction(async () => {
                if (!inp.value.trim()) return;
                await apiFetch(`/api/v1/questions/${encodeURIComponent(q.id)}/answer`, {
                  method: "POST",
                  json: { answer: inp.value.trim(), confirmed: true },
                });
                toast("Question answered");
                await loadWorkspaceView();
              }),
            }),
          ]),
        ]));
      }
    }

    renderProjects(projects.projects || []);
    renderProblems(problems.problems || []);
    renderProviders(providers.providers || [], providers.warnings || []);
  }

  async function renderIdentitySummary() {
    const user = state.user;
    const seq = ++state.identitySeq;
    const box = $("kb-identity-summary");
    let sum;
    try {
      sum = await apiFetch("/api/v1/kb/identity-summary");
    } catch (err) {
      if (state.user !== user || seq !== state.identitySeq) return false;
      if (err && err.message === "Unauthorized") throw err;
      clear(box);
      box.appendChild(el("div", { class: "error-text", text: "Failed to load identity summary: " + err.message }));
      throw err;
    }
    if (state.user !== user || seq !== state.identitySeq) return false;
    const id = sum.identity || {};
    const links = id.links || {};
    clear(box);

    const rows = [];
    const addRow = (label, val) => {
      if (val && String(val).trim()) rows.push([label, String(val).trim()]);
    };
    addRow("Name", id.full_name || id.display_name);
    addRow("Email", id.email);
    addRow("Phone", id.phone);
    addRow("Residence", id.residence_country);
    addRow("Timezone", id.timezone);
    if ((id.citizenship_countries || []).length) addRow("Citizenship", id.citizenship_countries.join(", "));
    if ((id.work_authorization_facts || []).length) addRow("Work auth", id.work_authorization_facts.join("; "));
    addRow("Relocation", id.relocation_willingness);
    addRow("Notice period", id.notice_period);
    if ((id.languages || []).length) addRow("Languages", id.languages.map((l) => `${l.name}${l.level ? ` (${l.level})` : ""}`).join(", "));
    addRow("GitHub", links.github);
    addRow("LinkedIn", links.linkedin);
    addRow("Portfolio", links.portfolio);
    addRow("Website", links.website);
    addRow("X", links.x);

    if (!rows.length) {
      box.appendChild(el("div", { class: "muted small", text: "No identity details collected yet. Add your profile to the KB, then collect." }));
    } else {
      const tbl = el("div", { class: "stack-list" });
      for (const [label, val] of rows) {
        tbl.appendChild(el("div", { class: "list-card" }, [
          el("span", { class: "field-label", text: label }),
          el("div", { text: val }),
        ]));
      }
      box.appendChild(tbl);
    }

    const counts = el("div", { class: "inline-row wrap" }, [
      el("span", { class: "badge info", text: `${sum.skills_count || 0} skills` }),
      el("span", { class: "badge info", text: `${sum.experience_count || 0} experiences` }),
      el("span", { class: "badge info", text: `${sum.education_count || 0} education` }),
      el("span", { class: "badge info", text: `${sum.proud_projects_count || 0} proud projects` }),
      el("span", { class: "badge info", text: `${sum.solved_problems_count || 0} problems` }),
    ]);
    box.appendChild(counts);

    if ((sum.top_skills || []).length) {
      box.appendChild(el("h3", { text: "Top Skills" }));
      box.appendChild(el("div", { class: "chip-wrap" }, sum.top_skills.map((sk) => el("span", { class: "chip skill", text: sk }))));
    }

    const voiceRows = [];
    if (sum.voice_avg_sentence_len > 0) voiceRows.push(["Avg sentence", `${sum.voice_avg_sentence_len} words`]);
    if (sum.voice_contraction_rate > 0) voiceRows.push(["Contractions", `~${Math.round(sum.voice_contraction_rate * 100)} per 100 words`]);
    if ((sum.common_openers || []).length) voiceRows.push(["Common openers", sum.common_openers.join(", ")]);
    if ((sum.avoided_words || []).length) voiceRows.push(["Avoided words", sum.avoided_words.join(", ")]);
    if ((sum.banned_phrases || []).length) voiceRows.push(["Banned phrases", sum.banned_phrases.join(", ")]);
    if (sum.voice_notes) voiceRows.push(["Voice notes", sum.voice_notes]);
    if (voiceRows.length) {
      box.appendChild(el("h3", { text: "Voice & Tone (what generated text is matched to)" }));
      const vbox = el("div", { class: "stack-list" });
      for (const [label, val] of voiceRows) {
        vbox.appendChild(el("div", { class: "list-card" }, [
          el("span", { class: "field-label", text: label }),
          el("div", { text: val }),
        ]));
      }
      box.appendChild(vbox);
    }

    const qs = sum.open_questions || [];
    box.appendChild(el("h3", { text: "Wants to know more about" }));
    if (!qs.length) {
      box.appendChild(el("div", { class: "muted small", text: "No open questions — the profile looks complete." }));
    } else {
      const qbox = el("ul", { class: "item-list" });
      for (const q of qs.slice(0, 10)) {
        qbox.appendChild(el("li", { text: q.question }));
      }
      box.appendChild(qbox);
    }
    return true;
  }

  function setInputValue(id, value) {
    $(id).value = value === null || value === undefined ? "" : String(value);
  }

  function syncPinnedModelField() {
    const input = $("ws-pinned-model");
    const pinned = $("ws-ai-mode").value === "pinned";
    input.disabled = !pinned;
    input.required = pinned;
    input.placeholder = pinned ? "provider/model (required)" : "provider/model (used when AI mode is pinned)";
  }

  function readIntField(id, label, min) {
    const raw = $(id).value.trim();
    if (raw === "") throw new Error(`${label} is required`);
    if (!/^\d+$/.test(raw)) throw new Error(`${label} must be a whole number >= ${min}`);
    const value = Number(raw);
    if (!Number.isSafeInteger(value) || value < min) {
      throw new Error(`${label} must be a whole number >= ${min}`);
    }
    return value;
  }

  function renderKBFiles(files) {
    const box = $("kb-files-list");
    const cnt = $("kb-files-count");
    if (!box || !cnt) return;
    clear(box);
    cnt.textContent = `${files.length} file${files.length === 1 ? "" : "s"}`;
    if (!files.length) {
      box.appendChild(el("span", { class: "muted small", text: "No KB documents yet. Upload files or initialize starter templates." }));
      return;
    }
    for (const f of files) {
      const kbSize = f.size_bytes >= 1024 ? `${(f.size_bytes / 1024).toFixed(1)} KB` : `${f.size_bytes} B`;
      box.appendChild(el("span", { class: "chip", text: `${f.path} (${kbSize})` }));
    }
  }

  function renderAIStats(stats) {
    const box = $("ai-stats-strip");
    if (!box) return;
    clear(box);
    if (!stats) return;
    const items = [
      ["Mode", stats.ai_mode || "auto"],
      ["Council", stats.council_enabled ? (stats.council_trigger || "on") : "off"],
      ["Calls Today", stats.db_connected ? String(stats.calls_today || 0) : "n/a"],
      ["Cloud Tokens", stats.db_connected ? String(stats.cloud_tokens_today || 0) : "n/a"],
      ["Local Tokens", stats.db_connected ? String(stats.local_tokens_today || 0) : "n/a"],
      ["Learned Tells", stats.db_connected ? String(stats.learned_tells || 0) : "n/a"],
    ];
    for (const [label, val] of items) {
      box.appendChild(el("div", { class: "stat-pill" }, [
        el("div", { class: "stat-pill-label", text: label }),
        el("div", { class: "stat-pill-value", text: val }),
      ]));
    }
  }

  function renderWorkspaceSettings(s) {
    $("ws-apply-mode").value = s.apply_mode ?? "prepare_only";
    $("ws-cover-letter-policy").value = s.cover_letter_policy ?? "when_asked_or_unknown";
    $("ws-ai-mode").value = s.ai_mode ?? "auto";
    setInputValue("ws-pinned-model", s.pinned_model);
    $("ws-council-trigger").value = s.council_trigger ?? "auto_complex";
    $("ws-council-enabled").checked = s.council_enabled ?? true;
    setInputValue("ws-max-candidates", s.max_candidates_per_run ?? 15);
    setInputValue("ws-daily-apply-cap", s.daily_apply_cap ?? 10);
    setInputValue("ws-kb-refresh-hours", s.kb_refresh_interval_hours ?? 24);
    setInputValue("ws-source-refresh-hours", s.source_refresh_interval_hours ?? 12);
    setInputValue("ws-max-ai-requests", s.max_ai_requests_per_run ?? 100);
    setInputValue("ws-primary-titles", (s.primary_titles || []).join(", "));
    setInputValue("ws-work-modes", (s.work_modes || []).join(", "));
    setInputValue("ws-residence-country", s.residence_country ?? "");
    setInputValue("ws-min-score", s.min_score ?? 55);
    setInputValue("ws-freshness-days", s.freshness_max_days ?? 14);
    $("ws-salary-style").value = s.salary_answer_style || "range_plus_ask";
    setInputValue("ws-comp-currency", s.comp_currency ?? "USD");
    $("ws-comp-period").value = s.comp_period || "annual";
    setInputValue("ws-comp-target", s.comp_target_ask ?? 0);
    $("ws-humanizer-enabled").checked = s.humanizer_enabled ?? true;
    $("ws-learn-edits").checked = s.learn_from_edits ?? true;
    $("ws-redact-pii").checked = s.redact_pii_for_cloud ?? true;
    $("ws-allow-training").checked = !!s.allow_training_providers;
    $("ws-respect-robots").checked = s.respect_robots ?? true;
    if ($("ws-force-cheap-trivial")) $("ws-force-cheap-trivial").checked = s.force_cheap_for_trivial ?? true;
    if ($("agent-mode-select")) $("agent-mode-select").value = s.ai_mode ?? "auto";
    if ($("agent-keep-cheap")) $("agent-keep-cheap").checked = s.force_cheap_for_trivial ?? true;
    if ($("agent-active-model-pill")) {
      $("agent-active-model-pill").textContent = (s.ai_mode === "pinned" && s.pinned_model) ? s.pinned_model : (s.ai_mode || "auto");
    }
    if ($("run-apply-mode") && s.apply_mode) {
      $("run-apply-mode").value = s.apply_mode;
      syncRunApplyModeHint();
    }
    syncPinnedModelField();
  }

  function resetWorkspaceUserState() {
    state.identitySeq += 1;
    state.settingsSeq += 1;
    state.settingsUser = null;
    const idBox = $("kb-identity-summary");
    clear(idBox);
    idBox.appendChild(el("div", { class: "muted small", text: "Collect the KB or press Refresh to load the summary." }));
    renderWorkspaceSettings({});
    $("ws-config-path").textContent = "";
    const out = $("ws-settings-output");
    out.textContent = "";
    out.classList.add("hidden");
  }

  async function loadWorkspaceSettings() {
    const user = state.user;
    const seq = ++state.settingsSeq;
    state.settingsUser = null;
    let res;
    try {
      res = await apiFetch("/api/v1/workspace/settings");
    } catch (err) {
      if (state.user !== user || seq !== state.settingsSeq) return;
      if (err && err.message === "Unauthorized") return;
      $("ws-config-path").textContent = "Failed to load workspace settings: " + err.message;
      return;
    }
    if (state.user !== user || seq !== state.settingsSeq) return;
    const s = res.settings || {};
    renderWorkspaceSettings(s);
    $("ws-config-path").textContent = s.config_file || "";
    state.settingsUser = user;
  }

  async function saveWorkspaceSettings() {
    const user = state.user;
    if (state.settingsUser !== user) {
      throw new Error("Workspace settings are not ready for this workspace");
    }
    const aiMode = $("ws-ai-mode").value;
    const pinnedModel = $("ws-pinned-model").value.trim();
    if (aiMode === "pinned" && !pinnedModel) {
      throw new Error("Pinned Model is required when AI Mode is pinned");
    }
    const readFloatField = (id, label, min, max) => {
      const raw = $(id).value.trim();
      if (raw === "") return 0;
      const v = Number(raw);
      if (!Number.isFinite(v) || v < min || (max !== undefined && v > max)) {
        throw new Error(`${label} must be between ${min}${max !== undefined ? " and " + max : ""}`);
      }
      return v;
    };
    const splitCommaList = (id) => $(id).value.split(",").map((x) => x.trim()).filter(Boolean);
    const patch = {
      apply_mode: $("ws-apply-mode").value,
      cover_letter_policy: $("ws-cover-letter-policy").value,
      ai_mode: aiMode,
      pinned_model: pinnedModel,
      council_enabled: $("ws-council-enabled").checked,
      council_trigger: $("ws-council-trigger").value,
      max_candidates_per_run: readIntField("ws-max-candidates", "Max Candidates/Run", 1),
      daily_apply_cap: readIntField("ws-daily-apply-cap", "Daily Apply Cap", 0),
      kb_refresh_interval_hours: readIntField("ws-kb-refresh-hours", "KB Refresh", 0),
      source_refresh_interval_hours: readIntField("ws-source-refresh-hours", "Source Refresh", 0),
      max_ai_requests_per_run: readIntField("ws-max-ai-requests", "Max AI Requests/Run", 0),
      primary_titles: splitCommaList("ws-primary-titles"),
      work_modes: splitCommaList("ws-work-modes"),
      residence_country: $("ws-residence-country").value.trim(),
      min_score: readFloatField("ws-min-score", "Min Score", 0, 100),
      freshness_max_days: readIntField("ws-freshness-days", "Freshness Max Days", 0),
      salary_answer_style: $("ws-salary-style").value,
      comp_currency: $("ws-comp-currency").value.trim().toUpperCase(),
      comp_period: $("ws-comp-period").value,
      comp_target_ask: readFloatField("ws-comp-target", "Target Ask", 0),
      humanizer_enabled: $("ws-humanizer-enabled").checked,
      learn_from_edits: $("ws-learn-edits").checked,
      redact_pii_for_cloud: $("ws-redact-pii").checked,
      allow_training_providers: $("ws-allow-training").checked,
      respect_robots: $("ws-respect-robots").checked,
      force_cheap_for_trivial: $("ws-force-cheap-trivial").checked,
    };
    const out = $("ws-settings-output");
    const res = await apiFetch("/api/v1/workspace/settings", { method: "PUT", json: patch });
    if (state.user !== user || state.settingsUser !== user) return;
    renderWorkspaceSettings(res.settings || {});
    toast("Workspace settings saved");
    out.textContent = JSON.stringify(res.settings || {}, null, 2);
    out.classList.remove("hidden");
  }

  function renderProjects(list) {
    const box = $("projects-list");
    clear(box);
    if (!list.length) {
      box.appendChild(el("div", { class: "muted small", text: "No proud projects yet." }));
      return;
    }
    for (const p of list) {
      const card = el("div", { class: "list-card" });
      const editBox = el("div", { class: "mini-form hidden" });
      const titleInp = el("input", { class: "input input-sm", value: p.title || "", placeholder: "Title" });
      const repoInp = el("input", { class: "input input-sm", value: p.repo_url || "", placeholder: "Repo URL" });
      const stackInp = el("input", { class: "input input-sm", value: (p.stack || []).join(", "), placeholder: "Stack comma-separated" });
      const sumInp = el("textarea", { class: "textarea textarea-sm", rows: 2, placeholder: "Summary" });
      sumInp.value = p.summary || "";
      const statusSel = el("select", { class: "select select-sm" }, [
        el("option", { value: "confirmed", text: "confirmed", selected: p.status === "confirmed" }),
        el("option", { value: "auto_mined", text: "auto_mined", selected: p.status === "auto_mined" }),
        el("option", { value: "archived", text: "archived", selected: p.status === "archived" }),
      ]);
      editBox.appendChild(titleInp);
      editBox.appendChild(repoInp);
      editBox.appendChild(stackInp);
      editBox.appendChild(sumInp);
      editBox.appendChild(statusSel);
      editBox.appendChild(el("div", { class: "btn-group" }, [
        el("button", {
          class: "btn btn-sm btn-primary",
          text: "Save",
          onclick: uiAction(async () => {
            await apiFetch(`/api/v1/projects/${encodeURIComponent(p.id)}`, {
              method: "PATCH",
              json: {
                title: titleInp.value.trim(),
                repo_url: repoInp.value.trim(),
                summary: sumInp.value.trim(),
                stack: stackInp.value.split(",").map((x) => x.trim()).filter(Boolean),
                status: statusSel.value,
              },
            });
            toast("Project updated");
            await loadWorkspaceView();
          }),
        }),
        el("button", {
          class: "btn btn-sm",
          text: "Cancel",
          onclick: () => editBox.classList.add("hidden"),
        }),
      ]));

      card.appendChild(el("div", { class: "inline-row space-between" }, [
        el("strong", { text: p.title || p.id }),
        el("div", { class: "btn-group" }, [
          el("button", {
            class: "btn btn-sm",
            text: "Edit",
            onclick: () => editBox.classList.toggle("hidden"),
          }),
          el("button", {
            class: "btn btn-sm btn-danger",
            text: "Delete",
            onclick: uiAction(async () => {
              await apiFetch(`/api/v1/projects/${encodeURIComponent(p.id)}`, { method: "DELETE" });
              toast("Project removed");
              await loadWorkspaceView();
            }),
          }),
        ]),
      ]));
      if (p.summary) card.appendChild(el("div", { class: "small", text: p.summary }));
      card.appendChild(el("div", { class: "muted small", text: [(p.stack || []).join(", "), p.repo_url || "", p.status || ""].filter(Boolean).join(" • ") }));
      card.appendChild(editBox);
      box.appendChild(card);
    }
  }

  function renderProblems(list) {
    const box = $("problems-list");
    clear(box);
    if (!list.length) {
      box.appendChild(el("div", { class: "muted small", text: "No solved problems yet." }));
      return;
    }
    for (const p of list) {
      const card = el("div", { class: "list-card" });
      const editBox = el("div", { class: "mini-form hidden" });
      const titleInp = el("input", { class: "input input-sm", value: p.title || "", placeholder: "Title" });
      const symInp = el("input", { class: "input input-sm", value: p.symptom || "", placeholder: "Symptom" });
      const rcInp = el("input", { class: "input input-sm", value: p.root_cause || "", placeholder: "Root cause" });
      const solInp = el("textarea", { class: "textarea textarea-sm", rows: 2, placeholder: "Solution & tradeoffs" });
      solInp.value = p.solution_and_tradeoffs || "";
      const impInp = el("input", { class: "input input-sm", value: p.impact || "", placeholder: "Impact" });
      const statusSel = el("select", { class: "select select-sm" }, [
        el("option", { value: "confirmed", text: "confirmed", selected: p.status === "confirmed" }),
        el("option", { value: "auto_mined", text: "auto_mined", selected: p.status === "auto_mined" }),
        el("option", { value: "archived", text: "archived", selected: p.status === "archived" }),
      ]);
      editBox.appendChild(titleInp);
      editBox.appendChild(symInp);
      editBox.appendChild(rcInp);
      editBox.appendChild(solInp);
      editBox.appendChild(impInp);
      editBox.appendChild(statusSel);
      editBox.appendChild(el("div", { class: "btn-group" }, [
        el("button", {
          class: "btn btn-sm btn-primary",
          text: "Save",
          onclick: uiAction(async () => {
            await apiFetch(`/api/v1/problems/${encodeURIComponent(p.id)}`, {
              method: "PATCH",
              json: {
                title: titleInp.value.trim(),
                symptom: symInp.value.trim(),
                root_cause: rcInp.value.trim(),
                solution_and_tradeoffs: solInp.value.trim(),
                impact: impInp.value.trim(),
                status: statusSel.value,
              },
            });
            toast("Problem updated");
            await loadWorkspaceView();
          }),
        }),
        el("button", {
          class: "btn btn-sm",
          text: "Cancel",
          onclick: () => editBox.classList.add("hidden"),
        }),
      ]));

      card.appendChild(el("div", { class: "inline-row space-between" }, [
        el("strong", { text: p.title || p.id }),
        el("div", { class: "btn-group" }, [
          el("button", {
            class: "btn btn-sm",
            text: "Edit",
            onclick: () => editBox.classList.toggle("hidden"),
          }),
          el("button", {
            class: "btn btn-sm btn-danger",
            text: "Delete",
            onclick: uiAction(async () => {
              await apiFetch(`/api/v1/problems/${encodeURIComponent(p.id)}`, { method: "DELETE" });
              toast("Problem removed");
              await loadWorkspaceView();
            }),
          }),
        ]),
      ]));
      if (p.symptom) card.appendChild(el("div", { class: "small", text: `Symptom: ${p.symptom}` }));
      if (p.root_cause) card.appendChild(el("div", { class: "small", text: `Root cause: ${p.root_cause}` }));
      if (p.solution_and_tradeoffs) card.appendChild(el("div", { class: "small", text: `Fix: ${p.solution_and_tradeoffs}` }));
      if (p.impact) card.appendChild(el("div", { class: "muted small", text: `Impact: ${p.impact}` }));
      const sourceRefs = [...new Set([p.commit_url, ...(p.provenance?.source_refs || [])].filter((ref) => /^https?:\/\//i.test(ref || "")))];
      if (sourceRefs.length) {
        const evidence = el("div", { class: "muted small" }, [document.createTextNode("Commit evidence: ")]);
        sourceRefs.forEach((ref, i) => {
          if (i) evidence.appendChild(document.createTextNode(" · "));
          evidence.appendChild(el("a", { href: ref, target: "_blank", rel: "noopener noreferrer", text: `commit ${i + 1}` }));
        });
        card.appendChild(evidence);
      }
      card.appendChild(editBox);
      box.appendChild(card);
    }
  }

  function renderProviders(list, warnings = []) {
    const tbody = $("providers-tbody");
    clear(tbody);
    if (!list.length) {
      tbody.appendChild(el("tr", {}, [el("td", { colspan: "5", class: "muted", text: "No providers configured." })]));
    } else {
      for (const p of list) {
        const tier = [p.cost_tier || (p.local ? "local" : "cloud"), p.local ? "local" : ""].filter((v, i, arr) => v && arr.indexOf(v) === i).join(" • ");
        const notes = [p.skipped_reason || "", p.trains_on_free_tier ? "trains on free tier" : ""].filter(Boolean).join(" • ");
        const isDisabled = String(p.skipped_reason || "").toLowerCase().includes("disabled");
        const nextEnabled = isDisabled || !p.active;
        tbody.appendChild(el("tr", {}, [
          el("td", { text: p.name || "" }),
          el("td", { text: tier }),
          el("td", {}, [el("span", { class: badgeClass(p.active ? "active" : "off"), text: p.active ? "active" : "inactive" })]),
          el("td", { class: "muted", text: notes }),
          el("td", {}, [
            el("button", {
              class: "btn btn-sm",
              text: isDisabled ? "Enable" : "Disable",
              onclick: uiAction(async () => {
                await apiFetch("/api/v1/providers/toggle", {
                  method: "POST",
                  json: { provider: p.name, enabled: nextEnabled },
                });
                toast(`${p.name} ${nextEnabled ? "enabled" : "disabled"}`);
                await loadWorkspaceView();
                loadAgentModels();
              }),
            }),
          ]),
        ]));
      }
    }
    const out = $("providers-output");
    if (warnings.length) {
      out.classList.remove("hidden");
      out.textContent = warnings.map((w) => `Warning: ${w}`).join("\n");
    } else if (out.textContent.startsWith("Warning:")) {
      out.textContent = "";
      out.classList.add("hidden");
    }
  }

  // --- VIEW 2: DISCOVER & JOBS ---
  async function loadDiscoverView() {
    $("sources-summary").textContent = "Loading sources...";
    const [sources, jobs] = await Promise.all([
      apiFetch("/api/v1/sources"),
      apiFetch("/api/v1/jobs", {
        params: {
          q: $("job-filter-query").value.trim(),
          eligibility: $("job-filter-elig").value,
          min_score: $("job-filter-minscore").value.trim(),
          scam: $("job-filter-scam").checked ? "1" : "",
          agency: $("job-filter-agency").checked ? "1" : "",
          limit: 150,
        },
      }),
    ]);
    const slist = sources.sources || [];
    $("sources-summary").textContent = slist.length > 60
      ? `${slist.length} registered source(s) (showing first 60)`
      : `${slist.length} registered source(s)`;
    const stbody = $("sources-tbody");
    clear(stbody);
    for (const s of slist.slice(0, 60)) {
      const actions = [
        el("button", {
          class: "btn btn-sm",
          text: "Test",
          onclick: uiAction(async () => {
            const res = await apiFetch("/api/v1/sources/test", { method: "POST", json: { id_or_url: s.id || s.endpoint_url } });
            const out = $("discover-output");
            out.classList.remove("hidden");
            out.textContent = JSON.stringify(res, null, 2);
          }),
        }),
      ];
      if (s.status === "paused" || s.status === "pruned") {
        actions.push(el("button", {
          class: "btn btn-sm btn-primary",
          text: "Resume",
          onclick: uiAction(async () => {
            await apiFetch("/api/v1/sources/resume", { method: "POST", json: { source_id: s.id } });
            toast(`Resumed ${s.id}`);
            await loadDiscoverView();
          }),
        }));
      }
      stbody.appendChild(el("tr", {}, [
        el("td", { text: s.id || s.endpoint_url }),
        el("td", { text: s.adapter || "" }),
        el("td", {}, [el("span", { class: badgeClass(s.status), text: s.status || "active" })]),
        el("td", { text: typeof s.health_score === "number" ? s.health_score.toFixed(2) : "-" }),
        el("td", {}, [el("div", { class: "btn-group" }, actions)]),
      ]));
    }

    const jtbody = $("jobs-tbody");
    clear(jtbody);
    const jlist = jobs.jobs || [];
    if (!jlist.length) {
      jtbody.appendChild(el("tr", {}, [el("td", { colspan: "5", class: "muted", text: "No matching jobs. Run Discover or add a single URL." })]));
      return;
    }
    for (const item of jlist) {
      const j = item.job || {};
      const ev = item.evaluation || null;
      const flags = [];
      if (ev && ev.agency_flag) flags.push(el("span", { class: "badge warn", text: "agency" }));
      if (ev && ev.scam_flags && ev.scam_flags.length) flags.push(el("span", { class: "badge err", text: `scam:${ev.scam_flags.length}` }));

      jtbody.appendChild(el("tr", {}, [
        el("td", {}, [
          el("strong", { text: j.title || "(untitled)" }),
          el("div", { class: "muted small", text: `${j.company || "Unknown"} • ${j.location_raw || j.work_mode || ""}` }),
        ]),
        el("td", { text: ev ? ev.score_total.toFixed(3) : "-" }),
        el("td", {}, [ev ? el("span", { class: badgeClass(ev.eligibility_status), text: ev.eligibility_status }) : el("span", { class: "badge", text: "UNSCORED" })]),
        el("td", {}, flags.length ? flags : [el("span", { class: "muted", text: "-" })]),
        el("td", {}, [
          el("div", { class: "btn-group" }, [
            el("button", {
              class: "btn btn-sm",
              text: "Why",
              onclick: () => loadWhy(j.canonical_id || j.apply_url),
            }),
            j.apply_url ? el("button", {
              class: "btn btn-sm btn-primary",
              text: "Tailor",
              onclick: uiAction(async () => {
                const res = await apiFetch("/api/v1/job", {
                  method: "POST",
                  json: {
                    url: j.apply_url,
                    deterministic: $("single-job-deterministic").checked,
                    offline_links: $("single-job-offline").checked,
                  },
                });
                const out = $("discover-output");
                out.classList.remove("hidden");
                out.textContent = JSON.stringify(res, null, 2);
                toast(`Tailored bundle ${res.slug || ""} ready`);
              }),
            }) : null,
          ]),
        ]),
      ]));
    }
  }

  function renderMeterRow(label, value, maxVal, tone = "") {
    const num = typeof value === "number" && Number.isFinite(value) ? value : 0;
    const pct = maxVal > 0 ? Math.max(0, Math.min(100, (num / maxVal) * 100)) : 0;
    const fillCls = tone ? `meter-fill ${tone}` : "meter-fill";
    return el("div", { class: "meter-row" }, [
      el("span", { text: label }),
      el("div", { class: "meter-track" }, [el("div", { class: fillCls, style: `width:${pct.toFixed(1)}%` })]),
      el("span", { class: "meter-val", text: num.toFixed(maxVal > 1 ? 0 : 2) }),
    ]);
  }

  function renderWhyPanel() {
    const panel = $("why-panel");
    clear(panel);
    const data = state.lastWhy;
    if (!data) {
      panel.appendChild(el("div", { class: "muted small", text: "Select a job to inspect score components, matched skills, disqualifiers, and flags." }));
      return;
    }
    if (state.whyRaw) {
      panel.appendChild(el("div", { class: "output-box", text: JSON.stringify(data, null, 2) }));
      return;
    }
    const j = data.job || {};
    const ev = data.evaluation || {};
    const br = ev.score_breakdown || {};
    panel.appendChild(el("div", { class: "inline-row space-between" }, [
      el("div", {}, [
        el("strong", { text: j.title || j.canonical_id || "Job" }),
        el("div", { class: "muted small", text: `${j.company || "Company"} • ${j.work_mode || j.location_raw || "remote"}` }),
      ]),
      el("span", { class: badgeClass(ev.eligibility_status), text: ev.eligibility_status || "UNSCORED" }),
    ]));

    const actions = el("div", { class: "btn-group" });
    if (j.apply_url) {
      actions.appendChild(el("button", {
        class: "btn btn-sm btn-primary",
        text: "Tailor Role",
        onclick: uiAction(async () => {
          const res = await apiFetch("/api/v1/job", { method: "POST", json: { url: j.apply_url, offline_links: true } });
          toast(`Bundle ready: ${res.slug || ""}`);
        }),
      }));
      actions.appendChild(el("button", {
        class: "btn btn-sm",
        text: "Inspect Form",
        onclick: () => {
          $("form-inspect-url").value = j.apply_url;
          $("btn-inspect-form").click();
        },
      }));
    }
    if (j.company) {
      actions.appendChild(el("button", {
        class: "btn btn-sm",
        text: "Research Co.",
        onclick: () => {
          $("osint-company-input").value = j.company;
          $("btn-research-company").click();
        },
      }));
    }
    panel.appendChild(actions);

    panel.appendChild(el("div", { class: "stack-list" }, [
      renderMeterRow("Total Score", ev.score_total || 0, 100, (ev.score_total || 0) >= 70 ? "ok" : ((ev.score_total || 0) >= 50 ? "warn" : "err")),
      renderMeterRow("BM25F Text", br.bm25f_text || 0, 1),
      renderMeterRow("Skill DAG", br.skill_dag_coverage || 0, 1),
      renderMeterRow("Seniority", br.seniority_fit || 0, 1),
      renderMeterRow("Timezone", br.timezone_fit || 0, 1),
      renderMeterRow("Compensation", br.compensation_fit || 0, 1),
      renderMeterRow("Freshness", br.freshness_decay || 0, 1),
    ]));

    if ((data.matched_skills || []).length) {
      panel.appendChild(el("div", { class: "field-label", text: "Matched Skills" }));
      panel.appendChild(el("div", { class: "chip-wrap" }, data.matched_skills.map((s) => el("span", { class: "chip skill", text: s }))));
    }
    if ((data.gap_flags || []).length) {
      panel.appendChild(el("div", { class: "field-label", text: "Skill Gaps" }));
      panel.appendChild(el("div", { class: "chip-wrap" }, data.gap_flags.map((s) => el("span", { class: "chip gap", text: s }))));
    }
    if ((ev.disqualifiers || []).length) {
      panel.appendChild(el("div", { class: "field-label", text: "Disqualifiers" }));
      panel.appendChild(el("div", { class: "chip-wrap" }, ev.disqualifiers.map((d) => el("span", { class: "badge err", text: d }))));
    }
    if ((ev.eligibility_notes || []).length) {
      panel.appendChild(el("div", { class: "output-box small", text: ev.eligibility_notes.join("\n") }));
    }
  }

  async function loadWhy(idOrURL) {
    const panel = $("why-panel");
    clear(panel);
    panel.appendChild(el("div", { class: "muted small", text: "Loading explanation..." }));
    try {
      state.lastWhy = await apiFetch("/api/v1/jobs/why", { params: { id: idOrURL } });
      renderWhyPanel();
    } catch (err) {
      clear(panel);
      panel.appendChild(el("div", { class: "error-text", text: "Error: " + err.message }));
    }
  }

  function renderDigest(dig) {
    const box = $("digest-panel");
    clear(box);
    box.classList.remove("hidden");
    box.appendChild(el("div", { class: "inline-row space-between" }, [
      el("h3", { text: `Digest (${dig.total_evaluated || 0} evaluated)` }),
      el("div", { class: "btn-group" }, [
        el("span", { class: "badge ok", text: `Top Eligible: ${(dig.top_eligible || []).length}` }),
        el("span", { class: "badge warn", text: `Needs Research: ${(dig.needs_research || []).length}` }),
        el("span", { class: "badge err", text: `Scam: ${dig.scam_count || 0}` }),
        el("span", { class: "badge info", text: `Agency: ${dig.agency_count || 0}` }),
      ]),
    ]));
    const grid = el("div", { class: "card-grid two-col" });
    const topCol = el("div", { class: "stack-list" }, [el("div", { class: "field-label", text: "Top Eligible" })]);
    for (const e of (dig.top_eligible || []).slice(0, 5)) {
      topCol.appendChild(el("div", { class: "list-card clickable", onclick: () => loadWhy(e.job_id) }, [
        el("div", { class: "inline-row space-between" }, [
          el("strong", { text: e.title }),
          el("span", { class: "badge ok", text: Number(e.score || 0).toFixed(1) }),
        ]),
        el("div", { class: "muted small", text: `${e.company} • ${e.track || ""}` }),
      ]));
    }
    const rejEntries = Object.entries(dig.rejected_by_reason || {}).sort((a, b) => b[1] - a[1]);
    const maxRej = rejEntries.length ? rejEntries[0][1] : 1;
    const rejCol = el("div", { class: "stack-list" }, [el("div", { class: "field-label", text: "Rejection Reasons" })]);
    if (!rejEntries.length) {
      rejCol.appendChild(el("div", { class: "muted small", text: "No rejections recorded." }));
    } else {
      for (const [reason, count] of rejEntries.slice(0, 6)) {
        rejCol.appendChild(renderMeterRow(reason, count, maxRej, "err"));
      }
    }
    grid.appendChild(topCol);
    grid.appendChild(rejCol);
    box.appendChild(grid);
  }

  function renderResearchResult(res) {
    const box = $("inspector-tool-output");
    clear(box);
    const b = res.brief || {};
    const card = el("div", { class: "list-card" }, [
      el("div", { class: "inline-row space-between" }, [
        el("strong", { text: b.company_slug || "Company Brief" }),
        el("span", { class: badgeClass(b.us_eu_nexus_risk === "high" ? "err" : (b.us_eu_nexus_risk === "low" ? "ok" : "info")), text: b.hiring_model_evidence || "unknown" }),
      ]),
      b.legal_jurisdiction ? el("div", { class: "small", text: `Jurisdiction: ${b.legal_jurisdiction}` }) : null,
      b.parent_entity ? el("div", { class: "small", text: `Parent: ${b.parent_entity}` }) : null,
      b.product_summary ? el("div", { class: "muted small", text: b.product_summary }) : null,
    ]);
    if ((b.eor_partners_seen || []).length) {
      card.appendChild(el("div", { class: "chip-wrap" }, b.eor_partners_seen.map((e) => el("span", { class: "chip skill", text: `EOR: ${e}` }))));
    }
    if ((b.assessment_hints || []).length) {
      card.appendChild(el("div", { class: "chip-wrap" }, b.assessment_hints.map((h) => el("span", { class: "chip gap", text: h }))));
    }
    box.appendChild(card);
  }

  function renderFormInspectResult(res) {
    const box = $("inspector-tool-output");
    clear(box);
    const cap = res.capture || {};
    const schema = cap.schema || {};
    const card = el("div", { class: "list-card" }, [
      el("div", { class: "inline-row space-between" }, [
        el("strong", { text: `Form (${cap.ats_vendor || "generic"})` }),
        el("span", { class: badgeClass(cap.primary_blocker ? "warn" : "ok"), text: cap.primary_blocker || "CLEAN" }),
      ]),
      el("div", { class: "chip-wrap" }, [
        el("span", { class: "chip", text: `Layer: ${schema.capture_layer || "none"}` }),
        el("span", { class: "chip", text: `Fields: ${(schema.fields || []).length}` }),
        res.canary_passed === true ? el("span", { class: "badge ok", text: "Country Canary OK" }) : null,
        res.canary_passed === false ? el("span", { class: "badge err", text: "Country Excluded" }) : null,
        cap.has_antibot_gate ? el("span", { class: "badge err", text: "CAPTCHA Gate" }) : null,
        schema.has_own_words_clause ? el("span", { class: "badge warn", text: "Own-Words Clause" }) : null,
        schema.has_ai_directed_instruction ? el("span", { class: "badge warn", text: "AI-Directed Text" }) : null,
      ]),
    ]);
    if (cap.primary_blocker_notes) {
      card.appendChild(el("div", { class: "muted small", text: cap.primary_blocker_notes }));
    }
    box.appendChild(card);
  }

  // --- VIEW 3: RUN & DELIVERABLES ---
  function syncBundleSelection() {
    document.querySelectorAll("#bundles-list .list-card[data-slug]").forEach((card) => {
      card.classList.toggle("selected", card.dataset.slug === state.selectedSlug);
    });
  }

  function resetInspector() {
    state.inspectorSeq += 1;
    state.selectedSlug = null;
    state.selectedBundle = null;
    revokeObjectURLs();
    syncBundleSelection();
    $("inspector-title").textContent = "Select a Bundle or Report";
    $("inspector-meta").textContent = "";
    clear($("bundle-score-strip"));
    clear($("preview-pane"));
    document.querySelectorAll("#bundle-actions button, #bundle-actions a, #bundle-actions select").forEach((b) => b.classList.add("hidden"));
  }

  async function loadDeliverablesView() {
    const seq = ++state.deliverablesSeq;
    const listBox = $("bundles-list");
    clear(listBox);
    listBox.appendChild(el("div", { class: "muted small", text: "Loading..." }));
    try {
      if (state.bucket === "reports") {
        const res = await apiFetch("/api/v1/reports");
        if (seq !== state.deliverablesSeq) return;
        if (state.selectedSlug || state.selectedBundle) resetInspector();
        clear(listBox);
        const reps = res.reports || [];
        if (!reps.length) {
          listBox.appendChild(el("div", { class: "muted small", text: "No run reports generated yet." }));
          return;
        }
        for (const r of reps) {
          const name = (r.report_path || "").split("/").pop() || "report.md";
          const appliedN = (r.applied_slugs || []).length;
          const pendingN = (r.pending_slugs || []).length;
          listBox.appendChild(el("div", {
            class: "list-card clickable",
            onclick: () => { inspectReport(name, r); },
          }, [
            el("strong", { text: name }),
            el("div", { class: "muted small", text: `Applied: ${appliedN} • Pending: ${pendingN} • Rejected: ${r.rejected_count || 0}` }),
          ]));
        }
        return;
      }

      const res = await apiFetch("/api/v1/applications", { params: { bucket: state.bucket } });
      if (seq !== state.deliverablesSeq) return;
      clear(listBox);
      const apps = res.applications || [];
      if (!apps.length) {
        if (state.selectedSlug || state.selectedBundle) resetInspector();
        listBox.appendChild(el("div", { class: "muted small", text: `No bundles in ${state.bucket}/.` }));
        return;
      }
      for (const a of apps) {
        listBox.appendChild(el("div", {
          class: "list-card clickable" + (state.selectedSlug === a.slug ? " selected" : ""),
          "data-slug": a.slug,
          onclick: () => { inspectBundle(a.slug); },
        }, [
          el("div", { class: "inline-row space-between" }, [
            el("strong", { text: a.role || a.slug }),
            el("span", { class: badgeClass(a.state), text: a.state }),
          ]),
          el("div", { class: "muted small", text: [a.company || "", a.ats_score ? `ATS ${a.ats_score}/100` : "", a.blocker || ""].filter(Boolean).join(" • ") }),
        ]));
      }
      if (state.selectedSlug && apps.some((a) => a.slug === state.selectedSlug)) {
        await inspectBundle(state.selectedSlug);
      } else if (state.selectedSlug || state.selectedBundle) {
        resetInspector();
      }
    } catch (err) {
      if (seq !== state.deliverablesSeq || (err && err.message === "Unauthorized")) return;
      clear(listBox);
      listBox.appendChild(el("div", { class: "error-text", text: "Failed to load deliverables: " + err.message }));
      throw err;
    }
  }

  async function inspectReport(fileName, rep) {
    const seq = ++state.inspectorSeq;
    state.selectedSlug = null;
    state.selectedBundle = null;
    revokeObjectURLs();
    const appliedN = (rep.applied_slugs || []).length;
    const pendingN = (rep.pending_slugs || []).length;
    $("inspector-title").textContent = fileName;
    $("inspector-meta").textContent = `Run ID: ${rep.run_id || "-"} • Applied ${appliedN} • Pending ${pendingN}`;
    clear($("bundle-score-strip"));
    document.querySelectorAll("#bundle-actions button").forEach((b) => b.classList.add("hidden"));
    const pane = $("preview-pane");
    clear(pane);
    try {
      const resp = await apiFetch(`/api/v1/reports/files/${encodeURIComponent(fileName)}`);
      if (seq !== state.inspectorSeq) return;
      const text = await resp.text();
      if (seq !== state.inspectorSeq) return;
      pane.appendChild(el("div", { class: "output-box", text }));
    } catch (err) {
      if (seq !== state.inspectorSeq || (err && err.message === "Unauthorized")) return;
      pane.appendChild(el("div", { class: "output-box", text: JSON.stringify(rep, null, 2) }));
    }
  }

  async function inspectBundle(slug) {
    const seq = ++state.inspectorSeq;
    state.selectedSlug = slug;
    syncBundleSelection();
    let details;
    try {
      details = await apiFetch(`/api/v1/applications/${encodeURIComponent(slug)}`);
    } catch (err) {
      if (seq !== state.inspectorSeq || state.selectedSlug !== slug) return;
      if (err && err.message === "Unauthorized") return;
      state.selectedBundle = null;
      revokeObjectURLs();
      $("inspector-title").textContent = slug;
      $("inspector-meta").textContent = "Failed to load bundle";
      clear($("bundle-score-strip"));
      document.querySelectorAll("#bundle-actions button").forEach((b) => b.classList.add("hidden"));
      const pane = $("preview-pane");
      clear(pane);
      pane.appendChild(el("div", { class: "error-text", text: err.message }));
      return;
    }
    if (seq !== state.inspectorSeq || state.selectedSlug !== slug) return;
    state.selectedBundle = details;
    const s = details.summary || {};
    $("inspector-title").textContent = s.role || slug;
    $("inspector-meta").textContent = `${s.company || "Company"} • ${s.bucket}/ • ${s.state}${s.blocker ? " • " + s.blocker : ""}`;

    const isAwaiting = s.state === "awaiting_approval";
    const isApplied = s.bucket === "applied";
    const postLink = $("link-bundle-posting");
    if (s.apply_url && /^https?:\/\//i.test(s.apply_url)) {
      postLink.setAttribute("href", s.apply_url);
      postLink.classList.remove("hidden");
    } else {
      postLink.classList.add("hidden");
    }
    $("btn-bundle-approve").classList.toggle("hidden", !isAwaiting);
    $("btn-bundle-decline").classList.toggle("hidden", !isAwaiting);
    $("btn-bundle-mark-applied").classList.toggle("hidden", isApplied);
    $("select-bundle-state").classList.remove("hidden");
    $("select-bundle-state").value = "";
    $("btn-bundle-archive").classList.toggle("hidden", s.bucket === "archive");
    $("btn-bundle-prep").classList.remove("hidden");
    $("btn-bundle-audit").classList.remove("hidden");

    const strip = $("bundle-score-strip");
    clear(strip);
    const atsTotal = details.audit?.ats_score?.total ?? s.ats_score ?? 0;
    const qaPassed = details.audit?.passed ?? s.qa_passed;
    const pdfPages = details.audit?.pdf?.page_count;
    const humFixes = details.audit?.humanizer?.fixes ?? 0;
    strip.appendChild(el("span", { class: badgeClass(atsTotal >= 75 ? "ok" : "warn"), text: `ATS ${atsTotal}/100` }));
    strip.appendChild(el("span", { class: badgeClass(qaPassed ? "ok" : "err"), text: qaPassed ? "QA PASS" : "QA ISSUES" }));
    if (pdfPages) strip.appendChild(el("span", { class: badgeClass(pdfPages === 1 ? "ok" : "warn"), text: `PDF ${pdfPages} page` }));
    strip.appendChild(el("span", { class: "badge info", text: `Humanizer fixes: ${humFixes}` }));
    if (s.has_prep_app) {
      strip.appendChild(el("button", {
        class: "btn btn-sm",
        text: "Open Prep App",
        onclick: () => openFileBlob(`/api/v1/applications/${encodeURIComponent(slug)}/files/prep-app/index.html`),
      }));
    }

    renderPreviewTab();
  }

  async function fetchFileResponse(filePath) {
    setBusy(1);
    try {
      const res = await fetch(apiURL(filePath), { headers: authHeaders() });
      if (res.status === 401) {
        state.authRequired = true;
        showAuthModal("Valid Bearer token required.");
        throw new Error("Unauthorized");
      }
      if (!res.ok) throw new Error("Preview unavailable (" + res.status + ")");
      return res;
    } finally {
      setBusy(-1);
    }
  }

  async function fetchPreviewBlobURL(filePath, seq) {
    const res = await fetchFileResponse(filePath);
    const blob = await res.blob();
    const url = URL.createObjectURL(blob);
    if (seq !== state.inspectorSeq) {
      URL.revokeObjectURL(url);
      return null;
    }
    state.objectURLs.push(url);
    return url;
  }

  async function openFileBlob(filePath) {
    if (!state.token) {
      window.open(apiURL(filePath), "_blank", "noopener");
      return;
    }
    const res = await fetchFileResponse(filePath);
    const blob = await res.blob();
    const url = URL.createObjectURL(blob);
    window.open(url, "_blank", "noopener");
    setTimeout(() => URL.revokeObjectURL(url), 60000);
  }

  async function renderPreviewTab() {
    const seq = ++state.inspectorSeq;
    revokeObjectURLs();
    document.querySelectorAll("#preview-tabs button").forEach((b) => b.classList.toggle("active", b.dataset.tab === state.previewTab));
    const pane = $("preview-pane");
    clear(pane);
    const d = state.selectedBundle;
    if (!d) return;
    const s = d.summary || {};
    const slug = s.slug;
    if (s.blocker === "AI_INSTRUCTION_REVIEW" || d.handoff?.has_ai_directed_instruction === true) {
      pane.appendChild(el("div", {
        class: "review-notice",
        role: "alert",
        text: "Manual review required: this form contains text addressed to an AI or automated agent. JobMate ignored it, withheld free-text suggestions, and blocked automated submission. Review the employer instructions before answering.",
      }));
    }

    try {
      if (state.previewTab === "resume") {
        const file = s.has_resume_pdf ? "resume.pdf" : (s.files || []).includes("resume.html") ? "resume.html" : null;
        if (!file) {
          pane.appendChild(el("div", { class: "muted", text: "No resume file found in bundle." }));
          return;
        }
        const path = `/api/v1/applications/${encodeURIComponent(slug)}/files/${file}`;
        const src = state.token ? await fetchPreviewBlobURL(path, seq) : apiURL(path);
        if (!src) return;
        const frameAttrs = { class: "preview-frame", src, title: "Resume Preview" };
        if (file.endsWith(".html")) frameAttrs.sandbox = "";
        pane.appendChild(el("iframe", frameAttrs));
      } else if (state.previewTab === "cover") {
        const file = s.has_cover_pdf ? "cover-letter.pdf" : (s.files || []).includes("cover-letter.html") ? "cover-letter.html" : null;
        if (!file) {
          pane.appendChild(el("div", { class: "muted", text: "No cover letter generated for this role." }));
          return;
        }
        const path = `/api/v1/applications/${encodeURIComponent(slug)}/files/${file}`;
        const src = state.token ? await fetchPreviewBlobURL(path, seq) : apiURL(path);
        if (!src) return;
        const frameAttrs = { class: "preview-frame", src, title: "Cover Letter Preview" };
        if (file.endsWith(".html")) frameAttrs.sandbox = "";
        pane.appendChild(el("iframe", frameAttrs));
      } else if (state.previewTab === "answers") {
        const ta = el("textarea", { class: "textarea", rows: 16 });
        ta.value = d.answers_md || "";
        const learnOut = el("div", { class: "output-box muted small", text: "Edit answers above and click Save & Learn to feed your edits back into the self-improving Humanizer." });
        pane.appendChild(ta);
        pane.appendChild(el("div", { class: "inline-row right" }, [
          el("button", {
            class: "btn btn-primary",
            text: "Save & Learn",
            onclick: uiAction(async () => {
              const res = await apiFetch(`/api/v1/applications/${encodeURIComponent(slug)}/answers`, {
                method: "POST",
                json: { text: ta.value, model: "" },
              });
              d.answers_md = ta.value;
              learnOut.textContent = "Saved. Learned patterns: " + JSON.stringify(res.learned_patterns || []);
              toast("Answers saved & fed to Humanizer");
            }),
          }),
        ]));
        pane.appendChild(learnOut);
      } else if (state.previewTab === "notes") {
        pane.appendChild(el("div", { class: "output-box", text: d.notes_md || "No notes.md present." }));
      } else if (state.previewTab === "qa") {
        const a = d.audit;
        if (!a) {
          pane.appendChild(el("div", { class: "muted", text: "Click Audit to compute ATS Scorecard & Humanizer findings." }));
          return;
        }
        const ats = a.ats_score || {};
        const total = ats.total || 0;
        const tone = total >= 80 ? "ok" : (total >= 60 ? "warn" : "err");
        const r = 40;
        const circ = 2 * Math.PI * r;
        const offset = circ * (1 - Math.max(0, Math.min(100, total)) / 100);
        const svgNS = "http://www.w3.org/2000/svg";
        const svg = document.createElementNS(svgNS, "svg");
        svg.setAttribute("viewBox", "0 0 96 96");
        const bgCircle = document.createElementNS(svgNS, "circle");
        bgCircle.setAttribute("cx", "48");
        bgCircle.setAttribute("cy", "48");
        bgCircle.setAttribute("r", String(r));
        bgCircle.setAttribute("class", "ats-ring-bg");
        const fgCircle = document.createElementNS(svgNS, "circle");
        fgCircle.setAttribute("cx", "48");
        fgCircle.setAttribute("cy", "48");
        fgCircle.setAttribute("r", String(r));
        fgCircle.setAttribute("class", `ats-ring-fg ${tone}`);
        fgCircle.setAttribute("stroke-dasharray", circ.toFixed(1));
        fgCircle.setAttribute("stroke-dashoffset", offset.toFixed(1));
        svg.appendChild(bgCircle);
        svg.appendChild(fgCircle);

        const hero = el("div", { class: "ats-hero" }, [
          el("div", { class: "ats-ring" }, [svg, el("div", { class: "ats-ring-num", text: String(total) })]),
          el("div", { class: "ats-breakdown" }, [
            renderMeterRow("Selectable Text", ats.selectable_text || 0, 20, tone),
            renderMeterRow("Reading Order", ats.reading_order || 0, 20, tone),
            renderMeterRow("Headings Hygiene", ats.headings_hygiene || 0, 15, tone),
            renderMeterRow("Keyword Coverage", ats.keyword_coverage || 0, 30, tone),
            renderMeterRow("Provenance Safety", ats.provenance_safety || 0, 15, tone),
          ]),
        ]);
        pane.appendChild(hero);
        const hum = a.humanizer || {};
        pane.appendChild(el("div", { class: "inline-row space-between wrap" }, [
          el("div", { class: "chip-wrap" }, [
            el("span", { class: badgeClass(a.passed ? "ok" : "err"), text: a.passed ? "QA PASS" : "QA FAILED" }),
            el("span", { class: "chip", text: `Humanizer fixes: ${hum.fixes || 0}` }),
            el("span", { class: "chip", text: `Burstiness: ${Number(hum.burstiness || 0).toFixed(2)}` }),
            el("span", { class: "chip", text: `Provenance refs: ${(a.provenance || []).length}` }),
          ]),
          el("button", {
            class: "btn btn-sm",
            text: state.qaRaw ? "Visual View" : "Raw JSON",
            onclick: () => {
              state.qaRaw = !state.qaRaw;
              renderPreviewTab();
            },
          }),
        ]));
        if (state.qaRaw) {
          pane.appendChild(el("div", { class: "output-box", text: JSON.stringify({ ats_score: a.ats_score, pdf: a.pdf, humanizer: a.humanizer, issues: a.issues, provenance_count: (a.provenance || []).length }, null, 2) }));
        } else if ((a.issues || []).length) {
          const issBox = el("div", { class: "stack-list" });
          for (const iss of a.issues) {
            issBox.appendChild(el("div", { class: "list-card" }, [
              el("div", { class: "inline-row space-between" }, [
                el("strong", { text: iss.code || "ISSUE" }),
                el("span", { class: badgeClass(iss.severity === "error" ? "err" : "warn"), text: iss.severity || "warn" }),
              ]),
              el("div", { class: "small", text: iss.message || "" }),
              iss.snippet ? el("code", { text: iss.snippet }) : null,
            ]));
          }
          pane.appendChild(issBox);
        } else {
          pane.appendChild(el("div", { class: "muted small", text: "Zero QA or Humanizer issues detected." }));
        }
      } else if (state.previewTab === "handoff") {
        if (s.has_receipt) {
          const path = `/api/v1/applications/${encodeURIComponent(slug)}/files/submission-receipt.png`;
          const src = state.token ? await fetchPreviewBlobURL(path, seq) : apiURL(path);
          if (!src) return;
          pane.appendChild(el("img", { class: "preview-image", src, alt: "Submission Receipt" }));
        } else if (s.has_attempt_screenshot) {
          const path = `/api/v1/applications/${encodeURIComponent(slug)}/files/submission-attempt.png`;
          const src = state.token ? await fetchPreviewBlobURL(path, seq) : apiURL(path);
          if (!src) return;
          pane.appendChild(el("div", { class: "muted small", text: "Submission attempt screenshot (manual completion required):" }));
          pane.appendChild(el("img", { class: "preview-image", src, alt: "Submission Attempt Screenshot" }));
        }
        pane.appendChild(el("div", { class: "output-box", text: d.handoff ? JSON.stringify(d.handoff, null, 2) : "No handoff.json present." }));
      }
    } catch (err) {
      if (seq !== state.inspectorSeq || (err && err.message === "Unauthorized")) return;
      pane.appendChild(el("div", { class: "error-text", text: err.message }));
    }
  }

  // --- VIEW 4: PROCESS LOGS EXPLORER ---
  function clearLogsPollTimer() {
    if (state.logsPollTimer) {
      clearTimeout(state.logsPollTimer);
      state.logsPollTimer = null;
    }
  }

  async function loadLogsView() {
    clearLogsPollTimer();
    const badge = $("logs-level-badge");
    if (badge) badge.textContent = `JOBMATE_LOG_LEVEL: ${state.health.log_level || "info"}`;
    const res = await apiFetch("/api/v1/logs/categories");
    if (res.log_level && badge) badge.textContent = `JOBMATE_LOG_LEVEL: ${res.log_level}`;
    const cats = res.categories || [];
    const box = $("logs-categories-list");
    clear(box);
    if (!cats.length) {
      box.appendChild(el("div", { class: "muted small", text: "No process logs recorded yet." }));
      clear($("logs-runs-list"));
      clear($("logs-entries-list"));
      $("logs-run-meta").textContent = "Run a KB collect, mining, discovery, evaluate, or batch operation to generate logs.";
      return;
    }
    if (!state.logsCategory || !cats.some((c) => c.category === state.logsCategory)) {
      state.logsCategory = cats[0].category;
      state.logsRunID = "";
    }
    for (const c of cats) {
      const badges = [el("span", { class: "badge info", text: `${c.run_count || 0} run(s)` })];
      if (c.recent_errors > 0) badges.push(el("span", { class: "badge err", text: `${c.recent_errors} err` }));
      else if (c.recent_warnings > 0) badges.push(el("span", { class: "badge warn", text: `${c.recent_warnings} warn` }));
      box.appendChild(el("div", {
        class: "list-card clickable" + (state.logsCategory === c.category ? " selected" : ""),
        onclick: () => {
          state.logsCategory = c.category;
          state.logsRunID = "";
          loadLogsView().catch(() => {});
        },
      }, [
        el("strong", { text: c.label || c.category }),
        el("div", { class: "chip-wrap" }, badges),
      ]));
    }
    await loadLogRuns(state.logsCategory);
  }

  async function loadLogRuns(category) {
    $("logs-runs-heading").textContent = `Runs (${category})`;
    const res = await apiFetch("/api/v1/logs/runs", { params: { category, limit: 50 } });
    const runs = res.runs || [];
    const box = $("logs-runs-list");
    clear(box);
    if (!runs.length) {
      box.appendChild(el("div", { class: "muted small", text: "No runs found for this operation." }));
      clear($("logs-entries-list"));
      return;
    }
    if (!state.logsRunID || !runs.some((r) => r.run_id === state.logsRunID)) {
      state.logsRunID = runs[0].run_id;
    }
    for (const r of runs) {
      const when = r.started_at ? new Date(r.started_at).toLocaleString() : "";
      const stCls = (r.status === "ok" || r.status === "completed") ? "ok" : ((r.status === "error" || r.status === "failed") ? "err" : (r.status === "completed_with_warnings" ? "warn" : "info"));
      const totalEntries = (r.debug_count || 0) + (r.info_count || 0) + (r.warn_count || 0) + (r.error_count || 0);
      const card = el("div", {
        class: "list-card clickable" + (state.logsRunID === r.run_id ? " selected" : ""),
        onclick: () => {
          state.logsRunID = r.run_id;
          document.querySelectorAll("#logs-runs-list .list-card").forEach((x) => x.classList.remove("selected"));
          card.classList.add("selected");
          loadLogRunDetail(r.run_id).catch(() => {});
        },
      }, [
        el("div", { class: "inline-row space-between" }, [
          el("span", { class: "small", text: when || r.run_id }),
          el("span", { class: badgeClass(stCls), text: r.status || "completed" }),
        ]),
        el("div", { class: "muted small", text: `${totalEntries} entries • ${r.warn_count || 0}w / ${r.error_count || 0}e${r.duration_ms ? ` • ${r.duration_ms}ms` : ""}` }),
        r.summary ? el("div", { class: "small muted", text: r.summary }) : null,
      ]);
      box.appendChild(card);
    }
    await loadLogRunDetail(state.logsRunID);
  }

  async function loadLogRunDetail(runID) {
    clearLogsPollTimer();
    const res = await apiFetch(`/api/v1/logs/runs/${encodeURIComponent(runID)}`, {
      params: {
        level: state.logsLevel,
        stage: state.logsStage,
        q: state.logsQuery,
        limit: 500,
      },
    });
    const meta = res.meta || {};
    const entries = res.entries || [];
    state.logsLastEntries = entries;

    const stageSel = $("logs-stage-select");
    if (stageSel) {
      const stageSet = new Set(res.stages || []);
      for (const e of entries) {
        if (e.stage) stageSet.add(e.stage);
      }
      if (state.logsStage) stageSet.add(state.logsStage);
      const stages = [...stageSet].sort();
      const cur = state.logsStage;
      clear(stageSel);
      stageSel.appendChild(el("option", { value: "", text: "All stages" }));
      for (const st of stages) {
        stageSel.appendChild(el("option", { value: st, text: st, selected: st === cur }));
      }
    }

    $("logs-run-meta").textContent = [
      meta.title || meta.category || runID,
      meta.status ? `status=${meta.status}` : "",
      meta.duration_ms ? `${meta.duration_ms}ms` : "",
      `${entries.length} shown`,
      meta.summary || "",
    ].filter(Boolean).join(" • ");

    const list = $("logs-entries-list");
    clear(list);
    if (!entries.length) {
      list.appendChild(el("div", { class: "muted small", text: "No log entries match the active filters." }));
    } else {
      for (const e of entries) {
        const lvl = String(e.level || "info").toLowerCase();
        const tsRaw = e.timestamp || e.ts;
        const ts = tsRaw ? new Date(tsRaw).toLocaleTimeString() : "";
        const children = [
          el("div", { class: "log-entry-head" }, [
            el("span", { class: "muted", text: ts }),
            el("span", { class: badgeClass(lvl === "error" ? "err" : (lvl === "warn" ? "warn" : (lvl === "debug" ? "" : "info"))), text: lvl.toUpperCase() }),
            e.stage ? el("span", { class: "chip", text: e.stage }) : null,
          ]),
          el("div", { class: "log-entry-msg", text: e.message || "" }),
        ];
        if (e.fields && Object.keys(e.fields).length) {
          children.push(el("details", { class: "log-entry-fields" }, [
            el("summary", { class: "muted small", text: "fields" }),
            el("pre", { text: JSON.stringify(e.fields, null, 2) }),
          ]));
        }
        list.appendChild(el("div", { class: `log-entry level-${lvl}` }, children));
      }
    }
    if (meta.status === "running" && state.view === "logs" && state.logsRunID === runID) {
      state.logsPollTimer = setTimeout(() => {
        if (state.view === "logs" && state.logsRunID === runID) loadLogRunDetail(runID).catch(() => {});
      }, 2000);
    }
  }

  // --- VIEW 5: HELP & CLI CATALOG ---
  async function loadHelpView() {
    if (!state.catalog.commands.length) {
      state.catalog = await apiFetch("/api/v1/catalog");
    }
    $("catalog-version").textContent = `Binary version: ${state.catalog.version || "dev"} • ${(state.catalog.commands || []).length} commands exported live.`;
    renderCatalog();
    const rg = $("recipes-grid");
    clear(rg);
    for (const [title, cmd] of RECIPES) {
      rg.appendChild(el("div", { class: "cmd-card" }, [
        el("strong", { text: title }),
        el("code", { text: cmd }),
        el("button", {
          class: "btn btn-sm",
          text: "Copy",
          onclick: async () => {
            try { await navigator.clipboard.writeText(cmd); toast("Copied command"); } catch {}
          },
        }),
      ]));
    }
  }

  function renderCatalog() {
    const q = $("catalog-search").value.trim().toLowerCase();
    const grid = $("catalog-grid");
    clear(grid);
    const cmds = (state.catalog.commands || []).filter((c) => {
      if (!q) return true;
      const hay = `${c.path} ${c.short} ${(c.aliases || []).join(" ")} ${(c.flags || []).map((f) => f.name).join(" ")}`.toLowerCase();
      return hay.includes(q);
    });
    for (const c of cmds) {
      const card = el("div", { class: "cmd-card" }, [
        el("div", { class: "inline-row space-between" }, [
          el("span", { class: "cmd-name", text: c.path }),
          el("button", {
            class: "btn btn-sm",
            text: "Copy",
            onclick: async () => {
              try { await navigator.clipboard.writeText(c.path); toast("Copied " + c.path); } catch {}
            },
          }),
        ]),
        el("div", { class: "small", text: c.short || "" }),
        c.aliases && c.aliases.length ? el("div", { class: "muted small", text: "Aliases: " + c.aliases.join(", ") }) : null,
      ]);
      if (c.flags && c.flags.length) {
        const flagBox = el("div", {}, c.flags.map((f) => el("div", {
          class: "flag-row",
          text: `--${f.name}${f.shorthand ? " (-" + f.shorthand + ")" : ""} [${f.type}${f.default ? "=" + f.default : ""}] ${f.description}`,
        })));
        card.appendChild(flagBox);
      }
      grid.appendChild(card);
    }
  }

  // --- EVENT BINDINGS ---
  function bindEvents() {
    document.querySelectorAll(".nav-item").forEach((b) => b.addEventListener("click", () => switchView(b.dataset.view)));
    $("refresh-all-btn").addEventListener("click", refreshCurrentView);
    $("user-apply-btn").addEventListener("click", () => {
      const val = $("user-slug-input").value.trim() || "default";
      state.user = val;
      state.workspaceSeq += 1;
      state.deliverablesSeq += 1;
      resetWorkspaceUserState();
      resetInspector();
      state.sseEvents = [];
      renderSSELog();
      state.lastWhy = null;
      renderWhyPanel();
      clear($("staged-kb-list"));
      clear($("pending-questions-list"));
      clear($("projects-list"));
      clear($("problems-list"));
      clear($("sources-tbody"));
      clear($("jobs-tbody"));
      clear($("bundles-list"));
      clear($("kb-files-list"));
      clear($("ai-stats-strip"));
      $("digest-panel").classList.add("hidden");
      toast(`Switched workspace to ${val}`);
      connectSSE();
      refreshCurrentView();
    });
    $("logout-token-btn").addEventListener("click", () => {
      if (state.sseAbort) {
        state.sseAbort.abort();
        state.sseAbort = null;
      }
      state.token = "";
      sessionStorage.removeItem("jobmate_token");
      $("sse-dot").className = "status-dot off";
      $("sse-label").textContent = "Stream offline";
      showAuthModal("Token cleared.");
    });
    $("auth-token-submit").addEventListener("click", async () => {
      const candidate = $("auth-token-input").value.trim();
      if (!candidate) {
        showAuthModal("Bearer token is required.");
        return;
      }
      try {
        const res = await fetch(apiURL("/api/v1/status"), {
          headers: { Authorization: `Bearer ${candidate}` },
        });
        if (!res.ok) {
          throw new Error(res.status === 401 ? "Invalid Bearer token." : `Server returned ${res.status}`);
        }
        state.token = candidate;
        sessionStorage.setItem("jobmate_token", candidate);
        hideAuthModal();
        connectSSE();
        refreshCurrentView();
      } catch (err) {
        showAuthModal(err.message);
      }
    });

    // Workspace actions
    $("btn-init-ws").addEventListener("click", uiAction(async () => {
      const res = await apiFetch("/api/v1/init", { method: "POST" });
      $("kb-lint-output").textContent = JSON.stringify(res, null, 2);
      toast("Workspace initialized");
      await loadWorkspaceView();
    }));
    $("btn-init-kb").addEventListener("click", uiAction(async () => {
      const res = await apiFetch("/api/v1/kb/init", { method: "POST" });
      $("kb-lint-output").textContent = JSON.stringify(res, null, 2);
      toast("KB starter templates created");
    }));
    $("btn-collect-kb").addEventListener("click", uiAction(async () => {
      const res = await apiFetch("/api/v1/kb/collect", { method: "POST" });
      $("kb-lint-output").textContent = JSON.stringify(res, null, 2);
      toast("KB collected");
      await loadWorkspaceView();
    }));
    $("btn-lint-kb").addEventListener("click", uiAction(async () => {
      const res = await apiFetch("/api/v1/kb/lint");
      $("kb-lint-output").textContent = JSON.stringify(res, null, 2);
      toast("KB lint complete");
    }));
    $("btn-import-kb").addEventListener("click", uiAction(async () => {
      const res = await apiFetch("/api/v1/kb/import", { method: "POST" });
      $("kb-lint-output").textContent = JSON.stringify(res, null, 2);
      toast("Imported CSV/JSON files");
      await loadWorkspaceView();
    }));
    $("btn-reset-kb").addEventListener("click", uiAction(async () => {
      if (!window.confirm("Reset compiled KB cache and mining/finalize state? Your markdown files stay intact.")) return;
      const res = await apiFetch("/api/v1/kb/reset", { method: "POST", json: { wipe_kb: false } });
      $("kb-lint-output").textContent = JSON.stringify(res, null, 2);
      toast("KB cache reset");
      await loadWorkspaceView();
    }));
    const wireDropzone = (zoneId, inputId, onFiles) => {
      const zone = $(zoneId);
      const input = $(inputId);
      if (!zone || !input) return;
      zone.addEventListener("dragover", (e) => {
        e.preventDefault();
        zone.classList.add("drag-over");
      });
      zone.addEventListener("dragleave", () => zone.classList.remove("drag-over"));
      zone.addEventListener("drop", (e) => {
        e.preventDefault();
        zone.classList.remove("drag-over");
        if (e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files.length) {
          onFiles(e.dataTransfer.files);
        }
      });
    };
    wireDropzone("stage-dropzone", "kb-stage-file", (files) => {
      $("kb-stage-file").files = files;
      $("btn-stage-upload").click();
    });
    wireDropzone("zip-dropzone", "kb-zip-file", (files) => {
      $("kb-zip-file").files = files;
      toast(`Selected ${files[0].name} — click Upload ZIP & Collect`);
    });
    $("btn-refresh-identity-summary").addEventListener("click", uiAction(async () => {
      if (await renderIdentitySummary()) toast("Identity summary refreshed");
    }));
    $("ws-settings-form").addEventListener("submit", (e) => {
      e.preventDefault();
      $("btn-save-ws-settings").click();
    });
    $("ws-ai-mode").addEventListener("change", syncPinnedModelField);
    $("btn-save-ws-settings").addEventListener("click", uiAction(saveWorkspaceSettings));
    $("btn-stage-upload").addEventListener("click", uiAction(async () => {
      const files = $("kb-stage-file").files;
      if (!files.length) return toast("Select file(s) first", true);
      for (const f of files) {
        const fd = new FormData();
        fd.append("file", f);
        fd.append("name", f.name);
        await apiFetch("/api/v1/kb/staged", { method: "POST", body: fd });
      }
      toast(`Staged ${files.length} file(s)`);
      $("kb-stage-file").value = "";
      await loadWorkspaceView();
    }));
    $("btn-stage-commit").addEventListener("click", uiAction(async () => {
      const res = await apiFetch("/api/v1/kb/staged/commit", { method: "POST" });
      $("kb-lint-output").textContent = JSON.stringify(res, null, 2);
      toast("Committed staged KB & collected");
      await loadWorkspaceView();
    }));
    $("btn-zip-upload").addEventListener("click", uiAction(async () => {
      const file = $("kb-zip-file").files[0];
      if (!file) return toast("Select a .zip file first", true);
      const fd = new FormData();
      fd.append("file", file);
      const res = await apiFetch("/api/v1/kb/upload-zip", { method: "POST", body: fd });
      $("kb-lint-output").textContent = JSON.stringify(res, null, 2);
      $("kb-zip-file").value = "";
      toast("ZIP uploaded & collected");
      await loadWorkspaceView();
    }));
    $("btn-add-fact").addEventListener("click", uiAction(async () => {
      const text = $("add-fact-text").value.trim();
      if (!text) return;
      const res = await apiFetch("/api/v1/facts", {
        method: "POST",
        json: { text, confirmed: $("add-fact-confirmed").checked },
      });
      $("add-fact-result").textContent = JSON.stringify(res, null, 2);
      $("add-fact-text").value = "";
      toast("Fact added");
      await loadWorkspaceView();
    }));
    $("btn-mine-now").addEventListener("click", uiAction(async () => {
      setInlineProgress("mine", "Starting repository mining...", 0, 0, true, true);
      const res = await apiFetch("/api/v1/portfolio/mine", { method: "POST", json: { projects: true, problems: true, async: true } });
      const out = $("mine-result");
      out.classList.remove("hidden");
      out.textContent = JSON.stringify(res, null, 2);
      toast("Portfolio mining started");
    }));
    $("project-form").addEventListener("submit", uiAction(async (e) => {
      e.preventDefault();
      const fd = new FormData(e.target);
      const stack = String(fd.get("stack") || "").split(",").map((x) => x.trim()).filter(Boolean);
      await apiFetch("/api/v1/projects", {
        method: "POST",
        json: { title: fd.get("title"), repo_url: fd.get("repo_url"), summary: fd.get("summary"), stack },
      });
      e.target.reset();
      toast("Project added");
      await loadWorkspaceView();
    }));
    $("problem-form").addEventListener("submit", uiAction(async (e) => {
      e.preventDefault();
      const fd = new FormData(e.target);
      await apiFetch("/api/v1/problems", {
        method: "POST",
        json: {
          title: fd.get("title"),
          symptom: fd.get("symptom"),
          root_cause: fd.get("root_cause"),
          solution_and_tradeoffs: fd.get("solution"),
          impact: fd.get("impact"),
        },
      });
      e.target.reset();
      toast("Problem added");
      await loadWorkspaceView();
    }));
    $("btn-test-providers").addEventListener("click", uiAction(async () => {
      const res = await apiFetch("/api/v1/providers/test", { method: "POST" });
      const out = $("providers-output");
      out.classList.remove("hidden");
      out.textContent = JSON.stringify(res, null, 2);
    }));
    $("btn-bench-providers").addEventListener("click", uiAction(async () => {
      const res = await apiFetch("/api/v1/providers/bench", { method: "POST" });
      const out = $("providers-output");
      out.classList.remove("hidden");
      out.textContent = JSON.stringify(res, null, 2);
    }));
    $("db-import-file").addEventListener("change", (e) => {
      const file = e.target.files[0];
      if (!file) return;
      const lower = file.name.toLowerCase();
      if (lower.endsWith(".json")) $("db-import-format").value = "json";
      else if (lower.endsWith(".zst") || lower.endsWith(".tar.zst")) $("db-import-format").value = "tar.zst";
    });
    async function downloadExport(format) {
      const res = await apiFetch("/api/v1/db/export", { params: { format } });
      const blob = await res.blob();
      const url = URL.createObjectURL(blob);
      const a = el("a", { href: url, download: `jobmate-${state.user}.${format}` });
      document.body.appendChild(a);
      a.click();
      a.remove();
      URL.revokeObjectURL(url);
      toast("DB export downloaded");
    }
    $("btn-export-zst").addEventListener("click", uiAction(() => downloadExport("tar.zst")));
    $("btn-export-json").addEventListener("click", uiAction(() => downloadExport("json")));
    $("btn-db-import").addEventListener("click", uiAction(async () => {
      const file = $("db-import-file").files[0];
      if (!file) return toast("Select a backup archive first", true);
      const fd = new FormData();
      fd.append("file", file);
      const res = await apiFetch("/api/v1/db/import", {
        method: "POST",
        params: { format: $("db-import-format").value, mode: $("db-import-mode").value },
        body: fd,
      });
      const out = $("db-backup-output");
      out.classList.remove("hidden");
      out.textContent = JSON.stringify(res, null, 2);
      $("db-import-file").value = "";
      toast("DB import complete");
    }));

    // Discover actions
    const runDiscoverAction = async (path, json, msg) => {
      const res = await apiFetch(path, { method: "POST", json });
      const out = $("discover-output");
      out.classList.remove("hidden");
      out.textContent = JSON.stringify(res, null, 2);
      toast(msg);
      await loadDiscoverView();
    };
    $("btn-run-discover").addEventListener("click", uiAction(async () => {
      setInlineProgress("discover", "Starting discovery...", 0, 0, true, true);
      const force = $("discover-force-poll")?.checked || false;
      const res = await apiFetch("/api/v1/discover", { method: "POST", json: { force, async: true } });
      const out = $("discover-output");
      out.classList.remove("hidden");
      out.textContent = JSON.stringify(res, null, 2);
      toast(force ? "Force discovery started" : "Discovery started");
    }));
    $("btn-run-discover-web").addEventListener("click", uiAction(async () => {
      setInlineProgress("discover", "Starting web source discovery...", 0, 0, true, true);
      const res = await apiFetch("/api/v1/sources/discover-web", { method: "POST", json: { force: true, async: true } });
      const out = $("discover-output");
      out.classList.remove("hidden");
      out.textContent = JSON.stringify(res, null, 2);
      toast("Web source discovery started");
    }));
    $("btn-pull-packs").addEventListener("click", uiAction(() => {
      const payload = {};
      const url = $("pull-packs-url").value.trim();
      const filePath = $("pull-packs-file").value.trim();
      if (url) payload.url = url;
      if (filePath) payload.file_path = filePath;
      return runDiscoverAction("/api/v1/sources/pull-packs", payload, "Registry packs pulled");
    }));
    $("btn-run-evaluate").addEventListener("click", uiAction(async () => {
      setInlineProgress("discover", "Starting evaluation...", 0, 0, true, true);
      const res = await apiFetch("/api/v1/evaluate", { method: "POST", json: { async: true } });
      const out = $("discover-output");
      out.classList.remove("hidden");
      out.textContent = JSON.stringify(res, null, 2);
      toast("Evaluation started");
    }));
    $("btn-discover-log-toggle").addEventListener("click", () => {
      state.discoverLogCollapsed = !state.discoverLogCollapsed;
      $("discover-log-box").classList.toggle("hidden", state.discoverLogCollapsed);
      $("btn-discover-log-toggle").setAttribute("aria-expanded", String(!state.discoverLogCollapsed));
      if (!state.discoverLogCollapsed) {
        state.discoverLogUnread = 0;
        $("discover-log-badge").classList.add("hidden");
      }
    });
    $("btn-discover-log-clear").addEventListener("click", () => {
      state.discoverLogEvents = [];
      state.discoverLogUnread = 0;
      $("discover-log-badge").classList.add("hidden");
      renderDiscoverLog();
    });
    $("btn-view-digest").addEventListener("click", uiAction(async () => {
      const dig = await apiFetch("/api/v1/digest", { params: { top: 10 } });
      renderDigest(dig);
      toast("Digest refreshed");
    }));
    $("btn-why-toggle-raw").addEventListener("click", () => {
      state.whyRaw = !state.whyRaw;
      $("btn-why-toggle-raw").textContent = state.whyRaw ? "Visual View" : "Raw JSON";
      renderWhyPanel();
    });
    $("btn-research-company").addEventListener("click", uiAction(async () => {
      const company = $("osint-company-input").value.trim();
      if (!company) return toast("Enter a company name", true);
      const res = await apiFetch("/api/v1/research", {
        method: "POST",
        json: { company, force_refresh: $("osint-force-refresh").checked },
      });
      renderResearchResult(res);
      toast(`Researched ${company}`);
    }));
    $("btn-inspect-form").addEventListener("click", uiAction(async () => {
      const url = $("form-inspect-url").value.trim();
      if (!url) return toast("Enter a form URL", true);
      const res = await apiFetch("/api/v1/form/inspect", {
        method: "POST",
        json: { url, canary_only: $("form-canary-only").checked },
      });
      renderFormInspectResult(res);
      toast("Form inspected");
    }));
    $("btn-process-single-job").addEventListener("click", uiAction(() => {
      const url = $("single-job-url").value.trim();
      if (!url) {
        toast("Enter a job URL", true);
        return;
      }
      return runDiscoverAction("/api/v1/job", {
        url,
        deterministic: $("single-job-deterministic").checked,
        offline_links: $("single-job-offline").checked,
      }, "Single job bundle ready");
    }));
    $("btn-add-source").addEventListener("click", uiAction(async () => {
      const url = $("add-source-url").value.trim();
      if (!url) return;
      await apiFetch("/api/v1/sources", { method: "POST", json: { url, adapter: $("add-source-adapter").value.trim() } });
      $("add-source-url").value = "";
      toast("Source added");
      await loadDiscoverView();
    }));
    $("btn-filter-jobs").addEventListener("click", uiAction(loadDiscoverView));

    // Run & deliverables actions
    $("btn-sse-collapse").addEventListener("click", () => {
      state.sseCollapsed = !state.sseCollapsed;
      $("sse-log").classList.toggle("hidden", state.sseCollapsed);
      $("btn-sse-collapse").setAttribute("aria-expanded", String(!state.sseCollapsed));
      if (!state.sseCollapsed) {
        state.sseUnread = 0;
        $("sse-unread-badge").classList.add("hidden");
      }
    });
    $("run-apply-mode").addEventListener("change", syncRunApplyModeHint);
    $("btn-start-run").addEventListener("click", uiAction(async () => {
      setInlineProgress("run", "Starting batch run...", 0, 0, true, true);
      const res = await apiFetch("/api/v1/run", {
        method: "POST",
        json: { apply_mode: $("run-apply-mode").value, unattended: true, async: true },
      });
      toast("Run started (" + res.apply_mode + ")");
    }));
    document.querySelectorAll("#sse-filter-chips button").forEach((b) => {
      b.addEventListener("click", () => {
        state.sseFilter = b.dataset.sseFilter || "all";
        document.querySelectorAll("#sse-filter-chips button").forEach((x) => x.classList.toggle("active", x === b));
        renderSSELog();
      });
    });
    $("btn-sse-clear").addEventListener("click", () => {
      state.sseEvents = [];
      renderSSELog();
    });
    $("select-bundle-state").addEventListener("change", uiAction(async (e) => {
      const nextState = e.target.value;
      if (!state.selectedSlug || !nextState) return;
      await apiFetch(`/api/v1/applications/${encodeURIComponent(state.selectedSlug)}/mark`, {
        method: "POST",
        json: { state: nextState },
      });
      e.target.value = "";
      toast(`Marked ${nextState}`);
      await loadDeliverablesView();
    }));
    document.querySelectorAll("#bucket-tabs button").forEach((b) => {
      b.addEventListener("click", () => {
        const nextBucket = b.dataset.bucket;
        if (nextBucket !== state.bucket) resetInspector();
        state.bucket = nextBucket;
        document.querySelectorAll("#bucket-tabs button").forEach((x) => x.classList.toggle("active", x === b));
        loadDeliverablesView().catch((err) => {
          if (err.message !== "Unauthorized") toast(err.message, true);
        });
      });
    });
    document.querySelectorAll("#preview-tabs button").forEach((b) => {
      b.addEventListener("click", () => {
        state.previewTab = b.dataset.tab;
        renderPreviewTab();
      });
    });
    $("btn-bundle-approve").addEventListener("click", uiAction(async () => {
      if (!state.selectedSlug) return;
      await apiFetch(`/api/v1/applications/${encodeURIComponent(state.selectedSlug)}/approve`, { method: "POST", json: { approve: true } });
      toast("Approved bundle");
      await loadDeliverablesView();
    }));
    $("btn-bundle-decline").addEventListener("click", uiAction(async () => {
      if (!state.selectedSlug) return;
      await apiFetch(`/api/v1/applications/${encodeURIComponent(state.selectedSlug)}/approve`, { method: "POST", json: { approve: false } });
      toast("Declined bundle");
      await loadDeliverablesView();
    }));
    $("btn-bundle-mark-applied").addEventListener("click", uiAction(async () => {
      if (!state.selectedSlug) return;
      await apiFetch(`/api/v1/applications/${encodeURIComponent(state.selectedSlug)}/mark`, { method: "POST", json: { state: "applied" } });
      toast("Marked applied");
      await loadDeliverablesView();
    }));
    $("btn-bundle-archive").addEventListener("click", uiAction(async () => {
      if (!state.selectedSlug) return;
      await apiFetch(`/api/v1/applications/${encodeURIComponent(state.selectedSlug)}/mark`, { method: "POST", json: { state: "archived" } });
      toast("Archived bundle");
      await loadDeliverablesView();
    }));
    $("btn-bundle-prep").addEventListener("click", uiAction(async () => {
      if (!state.selectedSlug) return;
      await apiFetch(`/api/v1/applications/${encodeURIComponent(state.selectedSlug)}/prep`, { method: "POST" });
      toast("Offline prep app generated");
      await inspectBundle(state.selectedSlug);
    }));
    $("btn-bundle-audit").addEventListener("click", uiAction(async () => {
      if (!state.selectedSlug) return;
      const audit = await apiFetch(`/api/v1/applications/${encodeURIComponent(state.selectedSlug)}/audit`);
      if (state.selectedBundle) state.selectedBundle.audit = audit;
      state.previewTab = "qa";
      renderPreviewTab();
      toast(audit.passed ? "Audit passed" : "Audit found issues", !audit.passed);
    }));

    // Workspace sub-tabs
    document.querySelectorAll("#workspace-subtabs .subtab").forEach((b) => {
      b.addEventListener("click", () => switchWorkspaceTab(b.dataset.wsTab));
    });
    switchWorkspaceTab(state.wsTab);

    // Agent sidebar & pop-out modal
    const toggleAgentRail = () => {
      const cur = document.documentElement.getAttribute("data-agent-rail") === "collapsed";
      setAgentRailCollapsed(!cur);
    };
    $("btn-agent-collapse").addEventListener("click", toggleAgentRail);
    $("topbar-agent-pill").addEventListener("click", () => {
      if (state.agentPoppedOut) {
        closeAgentModal(true);
      } else {
        toggleAgentRail();
      }
    });
    $("btn-agent-popout").addEventListener("click", openAgentModal);
    $("agent-modal-close-btn").addEventListener("click", () => closeAgentModal(true));
    $("agent-modal-dock-btn").addEventListener("click", () => closeAgentModal(true));
    $("agent-modal").addEventListener("click", (e) => {
      if (e.target === $("agent-modal")) closeAgentModal(true);
    });
    $("btn-agent-clear").addEventListener("click", () => {
      state.agentCards.clear();
      state.agentCardOrder = [];
      const list = $("agent-stream-list");
      clear(list);
      list.appendChild(el("div", { class: "muted small", text: "Agent thoughts, streaming output, token stats, and errors appear here in real time." }));
    });
    $("btn-agent-apply-model").addEventListener("click", uiAction(async () => {
      const mode = $("agent-mode-select").value;
      const pinned = $("agent-model-select").value.trim();
      const keepCheap = $("agent-keep-cheap").checked;
      if (mode === "pinned" && !pinned) {
        throw new Error("Pick a model before applying pinned mode");
      }
      const res = await apiFetch("/api/v1/providers/select", {
        method: "POST",
        json: { mode, pinned_model: mode === "pinned" ? pinned : "", force_cheap_for_trivial: keepCheap },
      });
      renderWorkspaceSettings(res);
      toast(`AI mode updated: ${mode}${mode === "pinned" ? " (" + pinned + ")" : ""}`);
    }));

    // Process Logs Explorer bindings
    $("btn-logs-refresh").addEventListener("click", uiAction(loadLogsView));
    document.querySelectorAll("#logs-level-chips button").forEach((b) => {
      b.addEventListener("click", () => {
        state.logsLevel = b.dataset.logLevel || "";
        document.querySelectorAll("#logs-level-chips button").forEach((x) => x.classList.toggle("active", x === b));
        if (state.logsRunID) loadLogRunDetail(state.logsRunID).catch(() => {});
      });
    });
    $("logs-stage-select").addEventListener("change", (e) => {
      state.logsStage = e.target.value;
      if (state.logsRunID) loadLogRunDetail(state.logsRunID).catch(() => {});
    });
    $("logs-search-input").addEventListener("input", (e) => {
      state.logsQuery = e.target.value.trim();
      if (state.logsRunID) loadLogRunDetail(state.logsRunID).catch(() => {});
    });
    $("btn-logs-copy-jsonl").addEventListener("click", async () => {
      const text = (state.logsLastEntries || []).map((e) => JSON.stringify(e)).join("\n");
      if (!text) return toast("No log entries to copy", true);
      try {
        await navigator.clipboard.writeText(text);
        toast("Copied JSONL entries");
      } catch {
        toast("Clipboard unavailable", true);
      }
    });

    // Help search
    $("catalog-search").addEventListener("input", renderCatalog);

    // Appearance customization modal
    $("customize-ui-btn").addEventListener("click", () => {
      syncAppearanceControls();
      $("customize-modal").classList.remove("hidden");
    });
    $("customize-close-btn").addEventListener("click", () => $("customize-modal").classList.add("hidden"));
    $("customize-modal").addEventListener("click", (e) => {
      if (e.target === $("customize-modal")) $("customize-modal").classList.add("hidden");
    });
    document.querySelectorAll(".segmented[data-pref]").forEach((grp) => {
      const pref = grp.dataset.pref;
      grp.querySelectorAll("button[data-val]").forEach((btn) => {
        btn.addEventListener("click", () => applyAppearancePref(pref, btn.dataset.val));
      });
    });
    document.querySelectorAll("#accent-swatches .swatch").forEach((sw) => {
      sw.addEventListener("click", () => applyAppearancePref("accent", sw.dataset.accent));
    });
    $("customize-reset-btn").addEventListener("click", () => {
      applyAppearancePref("theme", "system");
      applyAppearancePref("accent", "indigo");
      applyAppearancePref("density", "comfortable");
      applyAppearancePref("motion", "full");
      applyAppearancePref("radius", "rounded");
      toast("Appearance reset to defaults");
    });

    // Safe global keyboard shortcuts (ignored when typing in inputs/editors)
    document.addEventListener("keydown", (e) => {
      if (e.key === "Escape") {
        $("customize-modal").classList.add("hidden");
        if (state.agentPoppedOut) closeAgentModal(true);
        return;
      }
      if (e.ctrlKey || e.metaKey || e.altKey) return;
      const t = e.target;
      const tag = t && t.tagName ? t.tagName.toUpperCase() : "";
      if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || (t && t.isContentEditable)) return;
      if (e.key === "1") switchView("workspace");
      else if (e.key === "2") switchView("discover");
      else if (e.key === "3") switchView("deliverables");
      else if (e.key === "4") switchView("logs");
      else if (e.key === "5") switchView("help");
      else if (e.key === "a") {
        if (state.agentPoppedOut) closeAgentModal(true);
        else setAgentRailCollapsed(document.documentElement.getAttribute("data-agent-rail") !== "collapsed");
      }
      else if (e.key === "t") applyTheme(currentTheme() === "dark" ? "light" : "dark");
      else if (e.key === "/") {
        const searchId = state.view === "discover"
          ? "job-filter-query"
          : (state.view === "logs" ? "logs-search-input" : (state.view === "help" ? "catalog-search" : ""));
        if (searchId && $(searchId)) {
          e.preventDefault();
          $(searchId).focus();
        }
      }
    });
  }

  async function boot() {
    initTheme();
    bindEvents();
    try {
      const h = await fetch("/api/v1/health").then((r) => r.json());
      state.health = {
        allow_full_auto: Boolean(h.allow_full_auto),
        is_loopback: h.is_loopback !== false,
        log_level: h.log_level || "info",
      };
      if ($("logs-level-badge")) $("logs-level-badge").textContent = `JOBMATE_LOG_LEVEL: ${state.health.log_level}`;
      if (h.default_user) {
        state.user = h.default_user;
        $("user-slug-input").value = h.default_user;
      }
      state.authRequired = Boolean(h.auth_required);
      if (state.authRequired && !state.token) {
        showAuthModal();
        return;
      }
      $("logout-token-btn").classList.toggle("hidden", !state.token);
      connectSSE();
      refreshCurrentView();
      loadAgentModels();
    } catch (err) {
      toast("Failed to connect to server: " + err.message, true);
    }
  }

  document.addEventListener("DOMContentLoaded", boot);
})();
