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
    sseLastEventID: "",
    sseConnectedOnce: false,
    discoverLogEvents: [],
    discoverLogCollapsed: true,
    discoverLogUnread: 0,
    agentPoppedOut: false,
    agentModalTab: "all",
    agentCards: new Map(),
    agentCardOrder: [],
    agentRunningCount: 0,
    health: { allow_full_auto: false, is_loopback: true, log_level: "info" },
    wsApplyMode: "prepare_only",
    questionsScope: "open",
    selectedJobID: null,
    progressTimers: {},
    progressStarts: {},
    logsFieldsExpanded: false,
    paletteIndex: 0,
    activeOps: new Set(),
    opAborts: new Map(),
    workspaces: [],
    kbFilesExpanded: false,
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
    discoverSeq: 0,
    logsRunsSeq: 0,
    logsDetailSeq: 0,
    logsSearchTimer: null,
    allSources: [],
    sourcesPageSize: 40,
    allJobs: [],
    jobsPageSize: 40,
    allKBFiles: [],
    allBundles: [],
    lastDigest: null,
    lastStatus: null,
    lastAIStats: null,
    modelScope: "free",
    executionMode: "single",
    batchSize: 3,
    unfilteredJobsCounts: null,
    settingsDirty: false,
    answersDirty: false,
    activeRun: false,
    lastFocusEl: null,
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
        if (err && err.name !== "AbortError" && err.message !== "Unauthorized") toast(err.message || String(err), true);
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

  function formatScore(val) {
    const n = typeof val === "number" && Number.isFinite(val) ? val : Number(val || 0);
    return Number.isFinite(n) ? n.toFixed(1) : "0.0";
  }

  function scoreBadgeClass(val) {
    const n = Number(val || 0);
    if (n >= 70) return "badge ok";
    if (n >= 50) return "badge warn";
    return "badge err";
  }

  function renderResultSummary(container, title, chips = [], lines = [], rawObj = null, tone = "ok", actions = []) {
    if (!container) return;
    clear(container);
    container.classList.remove("hidden");
    const card = el("div", { class: "result-summary" }, [
      el("div", { class: "result-summary-head" }, [
        el("strong", { text: title }),
        el("span", { class: badgeClass(tone), text: tone }),
      ]),
    ]);
    if (chips.length) {
      card.appendChild(el("div", { class: "chip-wrap" }, chips.filter(Boolean).map((c) => {
        if (c instanceof Node) return c;
        return el("span", { class: "chip", text: String(c) });
      })));
    }
    const cleanLines = (lines || []).filter(Boolean);
    if (cleanLines.length) {
      card.appendChild(el("div", { class: "result-summary-lines" }, cleanLines.map((ln) => el("div", { text: String(ln) }))));
    }
    if (Array.isArray(actions) && actions.length) {
      card.appendChild(el("div", { class: "result-summary-actions" }, actions.map((a) => el("button", {
        class: a.primary ? "btn btn-sm btn-primary" : "btn btn-sm",
        type: "button",
        text: a.label,
        onclick: a.onClick,
      }))));
    }
    if (rawObj !== null && rawObj !== undefined) {
      card.appendChild(el("details", { class: "raw-json-toggle" }, [
        el("summary", { text: "Raw JSON" }),
        el("pre", { text: typeof rawObj === "string" ? rawObj : JSON.stringify(rawObj, null, 2) }),
      ]));
    }
    container.appendChild(card);
  }

  function summarizeKBResult(label, res) {
    if (!res || typeof res !== "object") return { title: label, chips: [], lines: [], tone: "ok" };
    const chips = [];
    const lines = [];
    let tone = "ok";
    const sum = (res.summary && typeof res.summary === "object") ? res.summary : res;
    if (typeof res.score === "number") chips.push(`Score ${res.score}/100`);
    if (typeof sum.files_scanned === "number") chips.push(`${sum.files_scanned} files`);
    else if (Array.isArray(res.files)) chips.push(`${res.files.length} file(s)`);
    if (typeof sum.files_rehashed === "number" && sum.files_rehashed > 0) chips.push(`${sum.files_rehashed} updated`);
    if (typeof sum.chunks_total === "number") chips.push(`${sum.chunks_total} chunks`);
    if (typeof sum.chunks_reparsed === "number" && sum.chunks_reparsed > 0) chips.push(`${sum.chunks_reparsed} reparsed`);
    if (typeof sum.answer_bank_synced === "number" && sum.answer_bank_synced > 0) chips.push(`${sum.answer_bank_synced} answers synced`);
    if (sum.warm_load === true) chips.push("Warm cache");
    if (typeof sum.duration_ms === "number" && sum.duration_ms > 0) chips.push(`${sum.duration_ms}ms`);
    if (Array.isArray(res.converted)) chips.push(`${res.converted.length} converted`);
    if (Array.isArray(res.skipped) && res.skipped.length) chips.push(`${res.skipped.length} skipped`);
    if (res.counts && typeof res.counts === "object") {
      if (typeof res.counts.skills === "number") chips.push(`${res.counts.skills} skills`);
      if (typeof res.counts.experiences === "number") chips.push(`${res.counts.experiences} exp`);
      if (typeof res.counts.proud_projects === "number") chips.push(`${res.counts.proud_projects} projects`);
      if (typeof res.counts.solved_problems === "number") chips.push(`${res.counts.solved_problems} problems`);
    }
    if (res.db_state) chips.push(`DB: ${res.db_state}`);
    if (Array.isArray(res.errors) && res.errors.length) {
      tone = "err";
      chips.push(`${res.errors.length} error(s)`);
      res.errors.slice(0, 6).forEach((e) => lines.push(`Error: ${e}`));
    }
    if (Array.isArray(res.warnings) && res.warnings.length) {
      if (tone === "ok") tone = "warn";
      chips.push(`${res.warnings.length} warning(s)`);
      res.warnings.slice(0, 6).forEach((w) => lines.push(`Warning: ${w}`));
    }
    if (res.message) lines.push(res.message);
    if (res.workspace_dir) lines.push(`Workspace: ${res.workspace_dir}`);
    if (res.config_file) lines.push(`Config: ${res.config_file}`);
    return { title: label, chips, lines, tone };
  }

  function renderProvidersResult(title, res, kind) {
    const out = $("providers-output");
    if (!out) return;
    if (kind === "test") {
      const list = Array.isArray(res?.results) ? res.results : (Array.isArray(res) ? res : []);
      const okCount = list.filter((p) => p.ok || p.healthy).length;
      const chips = [`${okCount}/${list.length} healthy`];
      const lines = list.map((p) => {
        const st = (p.ok || p.healthy) ? "OK" : "FAIL";
        const lat = p.latency_ms ? ` (${p.latency_ms}ms)` : "";
        const models = p.model_count ? ` [${p.model_count} models]` : "";
        const errTxt = p.error_detail || p.error || "";
        const errKind = p.error_kind ? ` (${p.error_kind})` : "";
        const err = errTxt ? ` — ${errTxt}${errKind}` : "";
        return `${st} ${p.provider || p.name}${models}${lat}${err}`;
      });
      renderResultSummary(out, title, chips, lines, res, okCount === list.length ? "ok" : "warn");
      return;
    }
    if (kind === "bench") {
      const list = Array.isArray(res?.results) ? res.results : (Array.isArray(res) ? res : []);
      const chips = list.map((b) => `${b.provider}: ${b.passed}/${b.total} (${b.latency_ms || 0}ms)`);
      const lines = list.filter((b) => b.error).map((b) => `${b.provider}: ${b.error}`);
      renderResultSummary(out, title, chips, lines, res, lines.length ? "warn" : "ok");
      return;
    }
    renderResultSummary(out, title, [], [], res, "info");
  }

  function renderDiscoverActionResult(title, res, actions = []) {
    const out = $("discover-output");
    if (!out || !res || typeof res !== "object") return;
    const chips = [];
    const lines = [];
    let tone = "ok";
    if (res.started) {
      chips.push("Running in background");
      tone = "info";
    }
    if (typeof res.sources_polled === "number") chips.push(`${res.sources_polled} polled`);
    if (typeof res.sources_skipped === "number" && res.sources_skipped > 0) chips.push(`${res.sources_skipped} skipped`);
    if (typeof res.not_modified === "number" && res.not_modified > 0) chips.push(`${res.not_modified} unchanged`);
    if (typeof res.raw_jobs_fetched === "number") chips.push(`${res.raw_jobs_fetched} fetched`);
    if (typeof res.unique_jobs_saved === "number") chips.push(`${res.unique_jobs_saved} saved`);
    if (typeof res.unique_saved === "number") chips.push(`${res.unique_saved} saved`);
    if (typeof res.jobs_fetched === "number") chips.push(`${res.jobs_fetched} fetched`);
    if (typeof res.duplicates_merged === "number" && res.duplicates_merged > 0) chips.push(`${res.duplicates_merged} deduped`);
    if (typeof res.snowball_added === "number" && res.snowball_added > 0) chips.push(`${res.snowball_added} snowballed`);
    if (typeof res.jobs_found === "number") chips.push(`${res.jobs_found} found`);
    if (typeof res.new_jobs === "number") chips.push(`${res.new_jobs} new`);
    if (typeof res.candidates_found === "number") chips.push(`${res.candidates_found} candidates`);
    if (typeof res.promoted_count === "number") chips.push(`${res.promoted_count} promoted`);
    if (typeof res.rejected_count === "number") chips.push(`${res.rejected_count} rejected`);
    if (typeof res.pruned_count === "number") chips.push(`${res.pruned_count} pruned`);
    if (Array.isArray(res.promoted)) chips.push(`${res.promoted.length} promoted`);
    if (Array.isArray(res.pruned)) chips.push(`${res.pruned.length} pruned`);
    if (res.pack_id) chips.push(`Pack: ${res.pack_id}${res.version ? " v" + res.version : ""}`);
    if (typeof res.sources_added === "number") chips.push(`${res.sources_added} sources added`);
    if (typeof res.ai_tells_loaded === "number" && res.ai_tells_loaded > 0) chips.push(`${res.ai_tells_loaded} AI tells`);
    if (typeof res.applied_packs === "number") chips.push(`${res.applied_packs} packs`);
    if (typeof res.status_code === "number" && res.status_code > 0) chips.push(`HTTP ${res.status_code}`);
    if (res.robots_allowed === false) chips.push("robots.txt disallowed");
    if (res.drift_detected === true) { chips.push("selector drift detected"); tone = "warn"; }
    if (typeof res.jobs_evaluated === "number") chips.push(`${res.jobs_evaluated} evaluated`);
    if (typeof res.eligible_count === "number") chips.push(`${res.eligible_count} eligible`);
    if (typeof res.needs_research_count === "number") chips.push(`${res.needs_research_count} review`);
    if (typeof res.ineligible_count === "number") chips.push(`${res.ineligible_count} ineligible`);
    if (typeof res.scam_count === "number" && res.scam_count > 0) chips.push(`${res.scam_count} scam`);
    if (typeof res.agency_count === "number" && res.agency_count > 0) chips.push(`${res.agency_count} agency`);
    if (res.slug) chips.push(`Bundle: ${res.slug}`);
    if (typeof res.ok === "boolean") tone = res.ok ? "ok" : "err";
    const samples = Array.isArray(res.sample_jobs) && res.sample_jobs.length ? res.sample_jobs : (Array.isArray(res.sample_titles) ? res.sample_titles : []);
    if (samples.length) {
      lines.push("Sample jobs: " + samples.slice(0, 5).join(" • "));
    }
    if (res.error) { tone = "err"; lines.push(`Error: ${res.error}`); }
    if (Array.isArray(res.errors) && res.errors.length) {
      tone = "warn";
      res.errors.slice(0, 5).forEach((e) => lines.push(`Error: ${e}`));
    }
    if (Array.isArray(res.warnings) && res.warnings.length) {
      if (tone === "ok") tone = "warn";
      res.warnings.slice(0, 5).forEach((w) => lines.push(`Warning: ${w}`));
    }
    if (res.message) lines.push(res.message);
    renderResultSummary(out, title, chips, lines, res, tone, actions);
  }

  function renderRunOutcomeSummary(title, data, tone = "ok") {
    const out = $("run-output");
    if (!out) return;
    const chips = [];
    const lines = [];
    if (typeof data.applied === "number") chips.push(`Applied: ${data.applied}`);
    if (typeof data.pending === "number") chips.push(`Pending: ${data.pending}`);
    if (typeof data.awaiting_approval === "number" && data.awaiting_approval > 0) chips.push(`Awaiting approval: ${data.awaiting_approval}`);
    if (typeof data.rejected_count === "number" && data.rejected_count > 0) chips.push(`Rejected: ${data.rejected_count}`);
    if (data.blocker_breakdown && typeof data.blocker_breakdown === "object") {
      for (const [k, v] of Object.entries(data.blocker_breakdown)) {
        if (v > 0) lines.push(`${k}: ${v}`);
      }
    }
    if (data.error) {
      tone = "err";
      lines.push(`Error: ${data.error}`);
    } else if (data.message) {
      lines.push(data.message);
    }
    const actions = [
      { label: "View Pending", onClick: () => { state.bucket = "pending"; document.querySelectorAll("#bucket-tabs button").forEach((b) => b.classList.toggle("active", b.dataset.bucket === "pending")); loadDeliverablesView().catch(() => {}); } },
      { label: "View Applied", onClick: () => { state.bucket = "applied"; document.querySelectorAll("#bucket-tabs button").forEach((b) => b.classList.toggle("active", b.dataset.bucket === "applied")); loadDeliverablesView().catch(() => {}); } },
      { label: "View Reports", onClick: () => { state.bucket = "reports"; document.querySelectorAll("#bucket-tabs button").forEach((b) => b.classList.toggle("active", b.dataset.bucket === "reports")); loadDeliverablesView().catch(() => {}); } },
    ];
    renderResultSummary(out, title, chips, lines, data, tone, actions);
  }

  const COLLAPSE_KEY = "jobmate_collapsed_cards";
  function readCollapsedCards() {
    try { return JSON.parse(localStorage.getItem(COLLAPSE_KEY) || "{}") || {}; } catch { return {}; }
  }
  function saveCollapsedCards(map) {
    try { localStorage.setItem(COLLAPSE_KEY, JSON.stringify(map)); } catch {}
  }
  function setCardCollapsed(card, collapsed, persist = true) {
    if (!card) return;
    card.classList.toggle("is-collapsed", collapsed);
    const btn = card.querySelector(":scope > .card-head .card-collapse-btn");
    if (btn) {
      btn.setAttribute("aria-expanded", String(!collapsed));
      btn.title = collapsed ? "Expand section" : "Collapse section";
      btn.setAttribute("aria-label", collapsed ? "Expand section" : "Collapse section");
    }
    const id = card.dataset.collapsible;
    if (persist && id) {
      const saved = readCollapsedCards();
      saved[id] = collapsed;
      saveCollapsedCards(saved);
    }
  }
  function initCollapsibleCards() {
    const saved = readCollapsedCards();
    const svgNS = "http://www.w3.org/2000/svg";
    document.querySelectorAll(".card[data-collapsible]").forEach((card) => {
      const head = card.querySelector(":scope > .card-head");
      if (!head || head.querySelector(".card-collapse-btn")) return;
      const id = card.dataset.collapsible;
      const initial = Object.prototype.hasOwnProperty.call(saved, id)
        ? Boolean(saved[id])
        : card.dataset.collapsedDefault === "true";

      const svg = document.createElementNS(svgNS, "svg");
      svg.setAttribute("viewBox", "0 0 24 24");
      svg.setAttribute("aria-hidden", "true");
      const poly = document.createElementNS(svgNS, "polyline");
      poly.setAttribute("points", "6 9 12 15 18 9");
      svg.appendChild(poly);

      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "card-collapse-btn";
      btn.appendChild(svg);
      btn.addEventListener("click", (ev) => {
        ev.stopPropagation();
        setCardCollapsed(card, !card.classList.contains("is-collapsed"));
      });
      head.appendChild(btn);
      setCardCollapsed(card, initial, false);
    });
  }

  function badgeClass(val) {
    const s = String(val || "").toUpperCase();
    if (s === "OK" || s === "ELIGIBLE" || s === "APPLIED" || s === "HEALTHY" || s === "ACTIVE" || s === "TRUE" || s === "OFFER" || s === "COMPLETED") return "badge ok";
    if (s === "WITHDRAWN" || s === "ARCHIVED" || s === "EXPIRED" || s === "SKIPPED" || s === "OFF" || s === "INACTIVE") return "badge muted";
    if (s.includes("WARN") || s.includes("NEED") || s.includes("PENDING") || s.includes("DEGRADED") || s.includes("AWAITING") || s.includes("UNCONF")) return "badge warn";
    if (s.includes("ERR") || s.includes("INELIG") || s.includes("BLOCK") || s.includes("FAIL") || s.includes("PRUN") || s.includes("DEAD") || s.includes("UNREACH") || s.includes("REJECT")) return "badge err";
    return "badge info";
  }

  function relativeTime(ts) {
    if (!ts) return "-";
    const d = new Date(ts);
    if (Number.isNaN(d.getTime())) return "-";
    const sec = Math.max(0, Math.round((Date.now() - d.getTime()) / 1000));
    if (sec < 60) return `${sec}s ago`;
    if (sec < 3600) return `${Math.round(sec / 60)}m ago`;
    if (sec < 86400) return `${Math.round(sec / 3600)}h ago`;
    return `${Math.round(sec / 86400)}d ago`;
  }

  function daysSince(ts) {
    if (!ts) return 0;
    const d = new Date(ts);
    if (Number.isNaN(d.getTime())) return 0;
    return Math.max(0, Math.floor((Date.now() - d.getTime()) / 86400000));
  }

  function isNearBottom(node, threshold = 64) {
    if (!node) return true;
    return node.scrollHeight - node.scrollTop - node.clientHeight <= threshold;
  }

  async function copyWithToast(text, label = "text") {
    try {
      await navigator.clipboard.writeText(text);
      toast(`Copied ${label}`);
    } catch {
      toast("Clipboard unavailable", true);
    }
  }

  function saveURLHash() {
    const parts = [state.view];
    if (state.view === "deliverables") {
      parts.push(state.bucket || "pending");
      if (state.selectedSlug) parts.push(encodeURIComponent(state.selectedSlug));
      if (state.previewTab && state.previewTab !== "resume") parts.push(state.previewTab);
    } else if (state.view === "workspace" && state.wsTab) {
      parts.push(state.wsTab);
    }
    const next = "#" + parts.join("/");
    if (window.location.hash !== next) {
      try { history.replaceState(null, "", next); } catch {}
    }
  }

  function restoreURLHash() {
    const raw = (window.location.hash || "").replace(/^#/, "");
    if (!raw) return;
    const parts = raw.split("/").filter(Boolean);
    const v = parts[0];
    if (!VIEW_META[v]) return;
    state.view = v;
    if (v === "workspace" && parts[1]) state.wsTab = parts[1];
    if (v === "deliverables") {
      if (parts[1]) state.bucket = parts[1];
      if (parts[2]) {
        try { state.selectedSlug = decodeURIComponent(parts[2]); } catch { state.selectedSlug = parts[2]; }
      }
      if (parts[3]) state.previewTab = parts[3];
    }
  }

  function confirmDiscardUnsaved(nextCtx) {
    if (state.answersDirty && !window.confirm("You have unsaved answer edits. Discard changes and continue?")) return false;
    if (nextCtx === "view" && state.settingsDirty && !window.confirm("You have unsaved Workspace Settings. Discard changes and leave?")) return false;
    if (state.answersDirty) state.answersDirty = false;
    if (nextCtx === "view" && state.settingsDirty) {
      state.settingsDirty = false;
      $("ws-settings-dirty")?.classList.add("hidden");
    }
    return true;
  }

  function switchView(name, skipHash = false) {
    if (name !== state.view && !confirmDiscardUnsaved("view")) return;
    if (state.view === "logs" && name !== "logs") clearLogsPollTimer();
    state.view = name;
    document.querySelectorAll(".nav-item").forEach((b) => b.classList.toggle("active", b.dataset.view === name));
    document.querySelectorAll(".view").forEach((v) => v.classList.toggle("active", v.id === `view-${name}`));
    const [title, sub] = VIEW_META[name] || VIEW_META.workspace;
    $("view-title").textContent = title;
    $("view-subtitle").textContent = sub;
    if (!skipHash) saveURLHash();
    const reduced = document.documentElement.getAttribute("data-motion") === "reduced";
    window.scrollTo({ top: 0, behavior: reduced ? "auto" : "smooth" });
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

  function formatElapsed(ms) {
    const sec = Math.max(0, Math.floor(ms / 1000));
    if (sec < 60) return `${sec}s`;
    const m = Math.floor(sec / 60);
    const s = sec % 60;
    return `${m}:${String(s).padStart(2, "0")}`;
  }

  function setInlineProgress(prefix, label, current, total, show = true, indeterminate = false, tone = "") {
    const wrap = $(`${prefix}-progress`);
    const lbl = $(`${prefix}-progress-label`);
    const pctEl = $(`${prefix}-progress-pct`);
    const fill = $(`${prefix}-progress-fill`);
    const dismissBtn = $(`${prefix}-progress-dismiss`);
    if (!wrap || !lbl || !pctEl || !fill) return;
    if (state.progressTimers[prefix]) {
      clearTimeout(state.progressTimers[prefix]);
      delete state.progressTimers[prefix];
    }
    wrap.classList.remove("tone-ok", "tone-warn", "tone-err");
    if (!show) {
      wrap.classList.add("hidden");
      delete state.progressStarts[prefix];
      if (prefix === "discover" && $("discover-live-stats")) $("discover-live-stats").textContent = "";
      return;
    }
    if (!state.progressStarts[prefix]) state.progressStarts[prefix] = Date.now();
    if (tone) wrap.classList.add(`tone-${tone}`);
    wrap.classList.remove("hidden");
    lbl.textContent = label || "";
    const elapsed = formatElapsed(Date.now() - state.progressStarts[prefix]);
    const isTerminal = tone === "ok" || tone === "warn" || tone === "err";
    dismissBtn?.classList.toggle("hidden", !isTerminal);

    if (indeterminate || !total || total <= 0) {
      fill.classList.add("indeterminate");
      fill.removeAttribute("value");
      fill.max = 100;
      const parts = [];
      if (current > 0) parts.push(String(current));
      if (!isTerminal) parts.push(elapsed);
      pctEl.textContent = parts.join(" • ");
    } else {
      fill.classList.remove("indeterminate");
      const pct = Math.max(0, Math.min(100, Math.round((current / total) * 100)));
      fill.max = 100;
      fill.value = pct;
      const base = total === 100 ? `${pct}%` : `${current}/${total} (${pct}%)`;
      pctEl.textContent = isTerminal ? `${base} • ${elapsed}` : `${base} • ${elapsed}`;
    }
    if (tone === "ok") {
      delete state.progressStarts[prefix];
      state.progressTimers[prefix] = setTimeout(() => {
        wrap.classList.add("hidden");
        delete state.progressTimers[prefix];
      }, 4500);
    } else if (isTerminal) {
      delete state.progressStarts[prefix];
    }
  }

  function hideAllInlineProgress() {
    for (const prefix of ["kb", "mine", "discover", "run"]) {
      setInlineProgress(prefix, "", 0, 0, false);
    }
  }

  function setDiscoverLogOpen(open) {
    state.discoverLogCollapsed = !open;
    $("discover-log-box")?.classList.toggle("hidden", !open);
    $("btn-discover-log-toggle")?.setAttribute("aria-expanded", String(open));
    if (open) {
      state.discoverLogUnread = 0;
      $("discover-log-badge")?.classList.add("hidden");
    }
  }

  function syncOperationButtons() {
    const ops = state.activeOps;
    const hasCollect = ops.has("collect");
    const hasMining = ops.has("mining") || ops.has("portfolio_mine");
    const hasDiscover = ops.has("discover") || ops.has("discover_web") || ops.has("evaluate");
    const hasRun = ops.has("run") || state.activeRun;
    const hasJob = ops.has("job");
    const hasInspector = ops.has("research") || ops.has("form_inspect");
    const hasProviders = ops.has("providers_test") || ops.has("providers_bench");

    $("btn-cancel-collect")?.classList.toggle("hidden", !hasCollect);
    $("btn-cancel-mine")?.classList.toggle("hidden", !hasMining);
    $("btn-cancel-discover")?.classList.toggle("hidden", !hasDiscover);
    $("btn-cancel-run")?.classList.toggle("hidden", !hasRun);
    $("btn-cancel-single-job")?.classList.toggle("hidden", !hasJob);
    $("btn-cancel-inspector")?.classList.toggle("hidden", !hasInspector);
    $("btn-cancel-providers")?.classList.toggle("hidden", !hasProviders);

    const anyActive = state.agentRunningCount > 0 || hasCollect || hasMining || hasDiscover || hasRun || hasJob || hasInspector || hasProviders;
    $("btn-agent-stop")?.classList.toggle("hidden", !anyActive);
  }

  function applyAgentModalFilter() {
    const tabs = $("agent-filter-tabs");
    const list = $("agent-stream-list");
    let total = 0;
    let working = 0;
    for (const key of state.agentCardOrder) {
      const entry = state.agentCards.get(key);
      if (!entry || !entry.card) continue;
      total += 1;
      const isErr = entry.card.classList.contains("error");
      if (!isErr) working += 1;
      const hide = state.agentModalTab === "working" && isErr;
      entry.card.classList.toggle("agent-card-filtered", hide);
    }
    if (tabs) {
      tabs.querySelectorAll("button[data-agent-tab]").forEach((btn) => {
        const isWorking = btn.dataset.agentTab === "working";
        btn.textContent = isWorking ? `Working (${working})` : `All (${total})`;
        const active = btn.dataset.agentTab === state.agentModalTab;
        btn.classList.toggle("active", active);
        btn.setAttribute("aria-selected", String(active));
      });
    }
    if (list) {
      const prevHint = list.querySelector(".agent-modal-empty-hint");
      if (state.agentModalTab === "working" && working === 0 && total > 0) {
        if (!prevHint) {
          list.appendChild(el("div", {
            class: "agent-modal-empty-hint muted small",
            text: "No successful model responses yet — switch to All to inspect errors.",
          }));
        }
      } else if (prevHint) {
        prevHint.remove();
      }
    }
  }

  async function cancelOperation(opName, label = "operation") {
    for (const k of [opName, ...opName.split(",")]) {
      const key = k.trim();
      const ctrl = state.opAborts.get(key);
      if (ctrl) {
        ctrl.abort();
        state.opAborts.delete(key);
      }
      state.activeOps.delete(key);
    }
    if (opName === "run") state.activeRun = false;
    syncOperationButtons();
    try {
      const names = opName.split(",").map((s) => s.trim()).filter(Boolean);
      let cancelledAny = false;
      for (const n of names) {
        const res = await apiFetch("/api/v1/operations/cancel", { method: "POST", json: { operation: n } });
        if (res && res.cancelled) cancelledAny = true;
      }
      toast(cancelledAny ? `Cancelled ${label}` : `Stop requested for ${label}`);
    } catch (err) {
      if (err && err.name !== "AbortError" && err.message !== "Unauthorized") toast(err.message, true);
    }
  }

  async function loadWorkspacesList() {
    const sel = $("workspace-select");
    if (!sel) return;
    try {
      const res = await apiFetch("/api/v1/workspaces");
      const list = Array.isArray(res?.workspaces) ? res.workspaces : [];
      state.workspaces = list;
      clear(sel);
      const seen = new Set();
      for (const ws of list) {
        if (!ws || !ws.slug) continue;
        seen.add(ws.slug);
        sel.appendChild(el("option", { value: ws.slug, text: ws.is_default ? `${ws.slug} (default)` : ws.slug }));
      }
      if (state.user && !seen.has(state.user)) {
        sel.appendChild(el("option", { value: state.user, text: `${state.user} (new)` }));
      }
      sel.value = state.user;
    } catch {}
  }

  function switchWorkspaceUser(nextUser) {
    const val = (nextUser || "").trim() || "default";
    state.user = val;
    if ($("user-slug-input")) $("user-slug-input").value = val;
    if ($("workspace-select")) {
      const exists = Array.from($("workspace-select").options).some((o) => o.value === val);
      if (!exists) $("workspace-select").appendChild(el("option", { value: val, text: `${val} (new)` }));
      $("workspace-select").value = val;
    }
    state.workspaceSeq += 1;
    state.deliverablesSeq += 1;
    state.discoverSeq += 1;
    state.logsRunsSeq += 1;
    state.logsDetailSeq += 1;
    state.activeOps.clear();
    state.activeRun = false;
    state.sseLastEventID = "";
    state.sseConnectedOnce = false;
    hideAllInlineProgress();
    for (const ctrl of state.opAborts.values()) ctrl.abort();
    state.opAborts.clear();
    clearLogsPollTimer();
    resetWorkspaceUserState();
    resetInspector();
    state.sseEvents = [];
    state.sseUnread = 0;
    renderSSELog();
    state.discoverLogEvents = [];
    state.discoverLogUnread = 0;
    renderDiscoverLog();
    state.agentCards.clear();
    state.agentCardOrder = [];
    state.agentRunningCount = 0;
    const asl = $("agent-stream-list");
    if (asl) {
      clear(asl);
      asl.appendChild(el("div", { class: "muted small", text: "Agent thoughts, streaming output, token stats, and errors appear here in real time." }));
    }
    applyAgentModalFilter();
    syncOperationButtons();
    state.lastWhy = null;
    renderWhyPanel();
    state.logsCategory = "";
    state.logsRunID = "";
    state.logsLastEntries = [];
    for (const id of [
      "kb-lint-output", "add-fact-result", "mine-result",
      "providers-output", "db-backup-output", "discover-output", "inspector-tool-output", "run-output",
    ]) {
      const node = $(id);
      if (node) {
        clear(node);
        node.classList.add("hidden");
      }
    }
    clear($("staged-kb-list"));
    clear($("pending-questions-list"));
    clear($("projects-list"));
    clear($("problems-list"));
    clear($("kb-files-list"));
    clear($("providers-tbody"));
    clear($("sources-tbody"));
    clear($("jobs-tbody"));
    clear($("bundles-list"));
    clear($("logs-categories-list"));
    clear($("logs-runs-list"));
    clear($("logs-entries-list"));
    connectSSE();
    refreshCurrentView();
    loadAgentModels();
    loadWorkspacesList();
    toast(`Switched workspace to ${state.user}`);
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
    syncOperationButtons();
  }

  function setAgentRailCollapsed(collapsed, persist = true) {
    const val = collapsed ? "collapsed" : "expanded";
    document.documentElement.setAttribute("data-agent-rail", val);
    if (persist) writePref("jobmate_agent_rail", val);
    const btn = $("btn-agent-collapse");
    if (btn) btn.setAttribute("aria-expanded", String(!collapsed));
  }

  function openAgentModal() {
    if (state.agentPoppedOut) return;
    state.lastFocusEl = document.activeElement;
    const body = $("agent-stream-body");
    const target = $("agent-modal-body");
    if (!body || !target) return;
    setAgentRailCollapsed(true, false);
    target.appendChild(body);
    $("agent-modal").classList.remove("hidden");
    state.agentPoppedOut = true;
    state.agentModalTab = "working";
    applyAgentModalFilter();
    $("agent-modal-close-btn")?.focus();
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
    applyAgentModalFilter();
    if (expandSidebar) setAgentRailCollapsed(false);
    if (state.lastFocusEl && typeof state.lastFocusEl.focus === "function") {
      try { state.lastFocusEl.focus(); } catch {}
      state.lastFocusEl = null;
    }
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
    const copyBtn = el("button", {
      class: "btn btn-sm",
      type: "button",
      text: "Copy",
      onclick: () => {
        const parts = [];
        if (entry.thought) parts.push("[Thinking]\n" + entry.thought);
        if (entry.output) parts.push(entry.output);
        if (entry.errDiv.textContent) parts.push("[Error]\n" + entry.errDiv.textContent);
        const text = parts.join("\n\n").trim();
        if (!text) return toast("Nothing to copy yet", true);
        copyWithToast(text, "agent output");
      },
    });
    const card = el("div", { class: "agent-card running" }, [
      el("div", { class: "agent-card-head" }, [title, el("div", { class: "inline-row" }, [copyBtn, badge])]),
      sub,
      thinkBox,
      outPre,
      errDiv,
      foot,
    ]);
    entry = { card, badge, title, sub, thinkBox, thinkPre, outPre, errDiv, foot, thought: "", output: "" };
    state.agentCards.set(key, entry);
    state.agentCardOrder.push(key);
    let evicted = false;
    while (state.agentCardOrder.length > 40) {
      const oldKey = state.agentCardOrder.shift();
      const old = state.agentCards.get(oldKey);
      if (old && old.card && old.card.parentNode) old.card.parentNode.removeChild(old.card);
      state.agentCards.delete(oldKey);
      evicted = true;
    }
    if (evicted) applyAgentModalFilter();
    if (list) {
      const stick = isNearBottom(list);
      list.appendChild(card);
      if (stick) list.scrollTop = list.scrollHeight;
    }
    return entry;
  }

  function handleAgentEvent(ev) {
    const d = ev.data || {};
    const callID = d.call_id || d.id || "";
    const modelLabel = [d.provider, d.model].filter(Boolean).join(":");
    if (ev.kind === "agent_config") {
      const mode = d.ai_mode || "";
      const pinned = d.pinned_model || "";
      if (d.model_scope) state.modelScope = d.model_scope;
      if (d.execution_mode) state.executionMode = d.execution_mode;
      if (typeof d.batch_size === "number" && d.batch_size >= 2) state.batchSize = d.batch_size;
      if (mode && $("agent-mode-select")) $("agent-mode-select").value = mode;
      if (typeof d.force_cheap_for_trivial === "boolean" && $("agent-keep-cheap")) {
        $("agent-keep-cheap").checked = d.force_cheap_for_trivial;
      }
      if ($("ws-pinned-model") && typeof d.pinned_model === "string") {
        $("ws-pinned-model").value = pinned;
      }
      if ($("ws-model-scope") && d.model_scope) $("ws-model-scope").value = d.model_scope;
      if ($("ws-exec-mode") && d.execution_mode) $("ws-exec-mode").value = d.execution_mode;
      if ($("ws-batch-size") && d.batch_size) $("ws-batch-size").value = String(d.batch_size);
      syncAgentRoutingControls(mode, pinned);
      syncAgentModelSelectValue(pinned);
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
      applyAgentModalFilter();
      updateAgentStatusUI(modelLabel || d.task || "running", true, false);
      return;
    }
    if (ev.kind === "agent_thinking") {
      const entry = ensureAgentCard(callID, d);
      const chunk = d.delta || d.text || ev.message || "";
      if (chunk) {
        const list = $("agent-stream-list");
        const stick = isNearBottom(list);
        entry.thought += chunk;
        entry.thinkPre.textContent = entry.thought;
        entry.thinkBox.classList.remove("hidden");
        if (list && stick) list.scrollTop = list.scrollHeight;
      }
      return;
    }
    if (ev.kind === "agent_delta") {
      const entry = ensureAgentCard(callID, d);
      const chunk = d.delta || d.text || ev.message || "";
      if (chunk) {
        const list = $("agent-stream-list");
        const stick = isNearBottom(list);
        entry.output += chunk;
        entry.outPre.textContent = entry.output;
        entry.outPre.classList.remove("hidden");
        if (list && stick) list.scrollTop = list.scrollHeight;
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
      applyAgentModalFilter();
      updateAgentStatusUI(state.agentRunningCount > 0 ? "running" : "idle", state.agentRunningCount > 0, false);
      return;
    }
    if (ev.kind === "agent_error") {
      state.agentRunningCount = Math.max(0, state.agentRunningCount - 1);
      if (!callID) {
        // Synthetic stop notification without a specific call_id: update existing running cards instead of spawning a bogus card.
        for (const key of state.agentCardOrder) {
          const cur = state.agentCards.get(key);
          if (cur && cur.card && cur.card.classList.contains("running")) {
            cur.card.className = "agent-card";
            cur.badge.className = "badge warn";
            cur.badge.textContent = "stopped";
          }
        }
        applyAgentModalFilter();
        updateAgentStatusUI("stopped", false, false);
        return;
      }
      const entry = ensureAgentCard(callID, d);
      const isCancelled = String(d.error_kind || "").toLowerCase() === "cancelled";
      entry.card.className = isCancelled ? "agent-card" : "agent-card error";
      entry.badge.className = isCancelled ? "badge warn" : "badge err";
      entry.badge.textContent = isCancelled ? "stopped" : "error";
      entry.errDiv.textContent = d.error || ev.message || "Agent call failed";
      entry.errDiv.classList.remove("hidden");
      applyAgentModalFilter();
      updateAgentStatusUI(isCancelled ? "stopped" : "error", false, !isCancelled);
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

  function syncWSFullAutoWarning() {
    const box = $("ws-full-auto-warning");
    if (!box) return;
    const val = $("ws-apply-mode")?.value || state.wsApplyMode;
    if (val !== "full_auto") {
      box.classList.add("hidden");
      box.textContent = "";
      return;
    }
    box.classList.remove("hidden");
    if (state.health.allow_full_auto) {
      box.textContent = "full_auto is enabled by server flag/env (--allow-full-auto / JOBMATE_ALLOW_FULL_AUTO=1). Automated submission will skip confirmation prompts.";
    } else if (state.health.is_loopback) {
      box.textContent = "On loopback, saving Apply Mode = full_auto opts this workspace into automated submission. For remote/non-loopback binds, you must also start the server with --allow-full-auto or JOBMATE_ALLOW_FULL_AUTO=1.";
    } else {
      box.textContent = "Server is bound to a non-loopback host without --allow-full-auto / JOBMATE_ALLOW_FULL_AUTO=1. Batch runs in full_auto will be refused with 403 until the server is restarted with explicit opt-in.";
    }
  }

  function syncRunApplyModeHint() {
    const sel = $("run-apply-mode");
    const row = $("run-apply-mode-hint-row");
    const hint = $("run-apply-mode-hint");
    const enableBtn = $("btn-enable-full-auto-ws");
    if (!sel || !hint) return;
    const isFull = sel.value === "full_auto";
    if (!isFull) {
      row?.classList.add("hidden");
      hint.classList.add("hidden");
      hint.textContent = "";
      enableBtn?.classList.add("hidden");
      return;
    }
    row?.classList.remove("hidden");
    hint.classList.remove("hidden");
    if (state.health.allow_full_auto) {
      hint.textContent = "full_auto enabled by server flag/env.";
      enableBtn?.classList.add("hidden");
      return;
    }
    if (state.health.is_loopback) {
      const optedIn = state.wsApplyMode === "full_auto" || $("ws-apply-mode")?.value === "full_auto";
      if (optedIn) {
        hint.textContent = "full_auto enabled by loopback config.toml.";
        enableBtn?.classList.add("hidden");
      } else {
        hint.textContent = "On loopback, full_auto requires Workspace Settings Apply Mode = full_auto (or --allow-full-auto / JOBMATE_ALLOW_FULL_AUTO=1).";
        enableBtn?.classList.remove("hidden");
      }
    } else {
      hint.textContent = "full_auto on non-loopback requires restarting with --allow-full-auto or JOBMATE_ALLOW_FULL_AUTO=1.";
      enableBtn?.classList.add("hidden");
    }
  }

  function syncAgentRoutingControls(modeArg, pinnedArg) {
    const scope = state.modelScope === "all" ? "all" : "free";
    const exec = state.executionMode === "batch" ? "batch" : "single";
    const bSize = Math.min(5, Math.max(2, Number(state.batchSize) || 3));
    document.querySelectorAll("#agent-scope-group button[data-scope]").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.scope === scope);
    });
    document.querySelectorAll("#agent-exec-group button[data-exec]").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.exec === exec);
    });
    const bsSel = $("agent-batch-size");
    if (bsSel) {
      bsSel.value = String(bSize);
      bsSel.classList.toggle("hidden", exec !== "batch");
    }
    const mode = modeArg || $("agent-mode-select")?.value || "auto";
    const pinned = pinnedArg !== undefined ? pinnedArg : ($("ws-pinned-model")?.value?.trim() || "");
    const pill = $("agent-active-model-pill");
    if (pill) {
      if (mode === "pinned" && pinned) {
        pill.textContent = pinned;
      } else {
        pill.textContent = `${mode} • ${scope} • ${exec === "batch" ? `batch(${bSize})` : "single"}`;
      }
    }
  }

  function switchWorkspaceTab(tab, skipHash = false) {
    state.wsTab = tab || "kb";
    try { sessionStorage.setItem("jobmate_ws_tab", state.wsTab); } catch {}
    document.querySelectorAll("#workspace-subtabs .subtab").forEach((b) => {
      const active = b.dataset.wsTab === state.wsTab;
      b.classList.toggle("active", active);
      b.setAttribute("aria-selected", String(active));
    });
    document.querySelectorAll(".ws-panel").forEach((p) => {
      p.classList.toggle("active", p.dataset.wsPanel === state.wsTab);
    });
    if (!skipHash && state.view === "workspace") saveURLHash();
  }

  function syncAgentModelSelectValue(pinned) {
    const sel = $("agent-model-select");
    if (!sel || !pinned) return;
    const exists = Array.from(sel.options).some((o) => o.value === pinned);
    if (!exists) {
      sel.appendChild(el("option", { value: pinned, text: `${pinned} (saved)` }));
    }
    sel.value = pinned;
  }

  async function loadAgentModels() {
    const sel = $("agent-model-select");
    if (!sel) return;
    try {
      const res = await apiFetch("/api/v1/providers/models", { params: { scope: state.modelScope || "free" } });
      const groups = res.providers || [];
      clear(sel);
      sel.appendChild(el("option", { value: "", text: state.modelScope === "free" ? "(auto best free)" : "(auto best model)" }));
      for (const g of groups) {
        const suffix = !g.active ? " (inactive)" : (g.local && g.reachable === false ? " (offline)" : "");
        const og = el("optgroup", { label: `${g.provider}${suffix}` });
        const rawModels = (g.models && g.models.length) ? g.models : [];
        for (const m of rawModels) {
          const id = typeof m === "string" ? m : (m && m.id ? m.id : "");
          if (!id) continue;
          const meta = [];
          if (m && typeof m === "object") {
            if (m.is_free) meta.push("free");
            if (m.context_window && m.context_window > 0) {
              meta.push(m.context_window >= 1000 ? `${Math.round(m.context_window / 1000)}k` : String(m.context_window));
            }
          }
          const label = meta.length ? `${id} (${meta.join(", ")})` : id;
          og.appendChild(el("option", { value: `${g.provider}:${id}`, text: label }));
        }
        if (og.children.length === 0 && g.error) {
          og.appendChild(el("option", { value: "", text: `(${g.error})`, disabled: true }));
        }
        if (og.children.length) sel.appendChild(og);
      }
      const curPinned = $("ws-pinned-model")?.value?.trim() || "";
      syncAgentModelSelectValue(curPinned);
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

  async function reconcileActiveOps() {
    try {
      const resp = await fetch(apiURL("/api/v1/health"), { headers: authHeaders() });
      if (!resp.ok) return;
      const h = await resp.json();
      if (h.auth_required && !state.token) return;
      state.activeRun = Boolean(h.active_run);
      state.activeOps.clear();
      if (state.activeRun) state.activeOps.add("run");
      for (const op of (h.active_operations || [])) {
        if (op && (op.operation || op.stage)) state.activeOps.add(op.operation || op.stage);
      }
      syncOperationButtons();
    } catch {}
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
      const sseParams = state.sseConnectedOnce
        ? (state.sseLastEventID ? { replay: "1", last_event_id: state.sseLastEventID } : { replay: "0" })
        : { replay: "0" };
      const headers = authHeaders();
      if (state.sseConnectedOnce && state.sseLastEventID) {
        headers["Last-Event-ID"] = state.sseLastEventID;
      }
      const res = await fetch(apiURL("/api/v1/events", sseParams), {
        headers,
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
      const wasReconnect = state.sseConnectedOnce;
      state.sseConnectedOnce = true;
      $("sse-dot").className = "status-dot on";
      $("sse-label").textContent = "Stream connected";
      if (wasReconnect) reconcileActiveOps();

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
          const lines = block.split("\n");
          for (const l of lines) {
            if (l.startsWith("id:")) {
              const idVal = l.slice(3).trim();
              if (idVal) state.sseLastEventID = idVal;
            }
          }
          const dataLines = lines
            .filter((l) => l.startsWith("data:"))
            .map((l) => l.slice(5).replace(/^ /, ""));
          if (!dataLines.length) continue;
          try {
            const ev = JSON.parse(dataLines.join("\n"));
            if (ev.user_slug && ev.user_slug !== state.user) continue;
            if (ev.kind && ev.kind.startsWith("agent_")) {
              handleAgentEvent(ev);
              continue;
            }
            const d = ev.data || {};
            if (ev.stage === "agent" && d.phase === "stopped") {
              state.agentRunningCount = 0;
              updateAgentStatusUI("stopped", false, false);
              continue;
            }
            if (ev.stage === "discover" || ev.stage === "discover_web" || ev.stage === "discover-web" || ev.stage === "evaluate") {
              appendDiscoverLog(ev);
              const opKey = d.operation || (ev.stage === "discover-web" ? "discover_web" : ev.stage);
              if (d.phase === "done" || d.phase === "error" || d.phase === "cancelled") {
                state.activeOps.delete("discover");
                state.activeOps.delete("discover_web");
                state.activeOps.delete("evaluate");
                syncOperationButtons();
                if (d.phase === "done") {
                  const doneTotal = (typeof d.total === "number" && d.total > 0) ? d.total : 100;
                  setInlineProgress("discover", ev.message || `${opKey} complete`, doneTotal, doneTotal, true, false, "ok");
                  toast(ev.message || `${opKey} finished`);
                  const title = opKey === "evaluate"
                    ? "Evaluation Complete"
                    : (opKey === "discover_web" ? "Web Source Discovery Complete" : "Discovery Complete");
                  const actions = [];
                  if (opKey === "discover") {
                    actions.push({ label: "Evaluate Now", primary: true, onClick: () => $("btn-run-evaluate")?.click() });
                  } else if (opKey === "evaluate") {
                    actions.push({ label: "View Digest", primary: true, onClick: () => $("btn-view-digest")?.click() });
                  }
                  const hasFilters = Boolean($("job-filter-query")?.value.trim() || $("job-filter-elig")?.value || $("job-filter-minscore")?.value.trim() || $("job-filter-scam")?.checked || $("job-filter-agency")?.checked);
                  if (hasFilters) {
                    actions.push({ label: "Clear Job Filters", onClick: () => $("btn-clear-job-filters")?.click() });
                  }
                  actions.push({ label: "Scroll to Candidates", onClick: () => $("discover-candidates-section")?.scrollIntoView({ behavior: "smooth", block: "start" }) });
                  renderDiscoverActionResult(title, { ...d, message: ev.message }, actions);
                } else if (d.phase === "cancelled") {
                  setInlineProgress("discover", ev.message || `${opKey} cancelled`, 0, 0, true, false, "warn");
                  toast(ev.message || `${opKey} cancelled`);
                  renderDiscoverActionResult(`${opKey} Cancelled`, { ok: false, message: ev.message });
                } else {
                  setInlineProgress("discover", ev.message || `${opKey} failed`, 0, 0, true, false, "err");
                  toast(ev.message || `${opKey} failed`, true);
                  renderDiscoverActionResult(`${opKey} Failed`, { ok: false, error: d.error || ev.message });
                }
                if (state.view === "discover") loadDiscoverView().catch(() => {});
              } else {
                state.activeOps.add(opKey);
                syncOperationButtons();
                const liveStats = $("discover-live-stats");
                if (liveStats) {
                  const statParts = [];
                  if (typeof d.jobs_fetched === "number") statParts.push(`${d.jobs_fetched} fetched`);
                  if (typeof d.errors === "number" && d.errors > 0) statParts.push(`${d.errors} err`);
                  liveStats.textContent = statParts.join(" • ");
                }
                if (typeof d.total === "number" && d.total > 0) {
                  setInlineProgress("discover", ev.message || "Working...", d.current || 0, d.total, true, false);
                } else {
                  setInlineProgress("discover", ev.message || "Working...", 0, 0, true, true);
                }
              }
            }
            if (ev.stage === "mining") {
              if (d.phase === "done" || d.phase === "error" || d.phase === "cancelled") {
                state.activeOps.delete("mining");
                state.activeOps.delete("portfolio_mine");
                syncOperationButtons();
                if (d.phase === "done") {
                  setInlineProgress("mine", ev.message || "Portfolio mining complete", 100, 100, true, false, "ok");
                  const chips = [];
                  if (typeof d.projects_added === "number") chips.push(`+${d.projects_added} project(s)`);
                  if (typeof d.problems_added === "number") chips.push(`+${d.problems_added} problem(s)`);
                  if (typeof d.projects_removed === "number" && d.projects_removed > 0) chips.push(`-${d.projects_removed} low-value removed`);
                  if (typeof d.warnings === "number" && d.warnings > 0) chips.push(`${d.warnings} warning(s)`);
                  renderResultSummary($("mine-result"), "Portfolio Mining Complete", chips, [ev.message || "Mining finished"], d, d.warnings > 0 ? "warn" : "ok");
                  toast(ev.message || "Mining finished");
                } else if (d.phase === "cancelled") {
                  setInlineProgress("mine", ev.message || "Mining cancelled", 0, 0, true, false, "warn");
                  renderResultSummary($("mine-result"), "Portfolio Mining Cancelled", [], [ev.message || "Cancelled"], d, "warn");
                  toast(ev.message || "Mining cancelled");
                } else {
                  setInlineProgress("mine", ev.message || "Mining failed", 0, 0, true, false, "err");
                  renderResultSummary($("mine-result"), "Portfolio Mining Failed", [], [d.error || ev.message || "Failed"], d, "err");
                  toast(ev.message || "Mining failed", true);
                }
                if (state.view === "workspace") loadWorkspaceView().catch(() => {});
              } else if (typeof d.total === "number" && d.total > 0) {
                state.activeOps.add("mining");
                syncOperationButtons();
                setInlineProgress("mine", ev.message || "Mining...", d.current || 0, d.total, true, false);
              } else {
                state.activeOps.add("mining");
                syncOperationButtons();
                setInlineProgress("mine", ev.message || "Mining...", 0, 0, true, true);
              }
            }
            if (ev.stage === "collect" || ev.stage === "kb" || ev.stage === "kb_finalize") {
              if (d.phase === "done" || d.phase === "error" || d.phase === "cancelled") {
                state.activeOps.delete("collect");
                syncOperationButtons();
                if (d.phase === "done") {
                  setInlineProgress("kb", ev.message || "KB collection complete", 100, 100, true, false, "ok");
                  const s = summarizeKBResult("KB Collection Complete", d);
                  renderResultSummary($("kb-lint-output"), s.title || "KB Collection Complete", s.chips, s.lines, d, s.tone || "ok");
                  toast("KB collection complete");
                  if (state.view === "workspace") loadWorkspaceView().catch(() => {});
                } else {
                  const tone = d.phase === "cancelled" ? "warn" : "err";
                  setInlineProgress("kb", ev.message || "KB collection stopped", 0, 0, true, false, tone);
                  renderResultSummary(
                    $("kb-lint-output"),
                    d.phase === "cancelled" ? "KB Collection Cancelled" : "KB Collection Failed",
                    [],
                    [ev.message || d.error || "Stopped"],
                    d,
                    tone
                  );
                  toast(ev.message || "KB collection stopped", d.phase === "error");
                }
              } else if (d.phase === "ai_finalize" && typeof d.step === "number" && typeof d.steps === "number" && d.steps > 0) {
                state.activeOps.add("collect");
                syncOperationButtons();
                const pct = 20 + Math.round((d.step / d.steps) * 45);
                setInlineProgress("kb", ev.message || "AI reviewing KB...", pct, 100, true, false);
              } else if (typeof d.total === "number" && d.total > 0) {
                state.activeOps.add("collect");
                syncOperationButtons();
                const pct = Math.round(((d.current || 0) / d.total) * 100);
                setInlineProgress("kb", ev.message || "Processing KB...", pct, 100, true, false);
              } else {
                state.activeOps.add("collect");
                syncOperationButtons();
                setInlineProgress("kb", ev.message || "Processing KB...", 0, 0, true, true);
              }
            }
            if (ev.stage === "run") {
              if (d.phase === "done" || d.phase === "error" || d.phase === "cancelled" || ev.kind === "run_summary") {
                state.activeRun = false;
                state.activeOps.delete("run");
                syncOperationButtons();
                const isErr = d.phase === "error" || (ev.kind === "warning" && String(ev.message || "").includes("failed"));
                const isCancel = d.phase === "cancelled";
                const tone = isCancel ? "warn" : (isErr ? "err" : "ok");
                setInlineProgress("run", ev.message || "Batch complete", isErr || isCancel ? 0 : 100, isErr || isCancel ? 0 : 100, true, false, tone);
                renderRunOutcomeSummary(
                  isCancel ? "Batch Run Cancelled" : (isErr ? "Batch Run Failed" : "Batch Run Complete"),
                  { ...d, message: ev.message },
                  tone
                );
              } else if (typeof d.total === "number" && d.total > 0) {
                state.activeRun = true;
                state.activeOps.add("run");
                syncOperationButtons();
                setInlineProgress("run", ev.message || "Running batch...", d.current || 0, d.total, true, false);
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
      apiFetch("/api/v1/questions", { params: state.questionsScope === "all" ? { all: "1" } : {} }),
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
    state.lastStatus = status;
    state.lastAIStats = aiStats;
    state.allKBFiles = kbFiles?.files || [];
    renderIdentitySummary().catch(() => {});
    loadWorkspaceSettings();
    renderKBFiles(state.allKBFiles);
    renderAIStats(aiStats);
    renderWarningBanner(status);
    renderWorkspaceDoctor(status, aiStats);
    renderOnboardingCard(status);
    renderPreflightStrip();

    const kpis = $("status-kpis");
    clear(kpis);
    const items = [
      ["Workspace", status.workspace_exists ? "Ready" : "Missing", status.user_slug],
      ["Database", status.db_state, status.schema_version ? `v${status.schema_version}` : (status.db_error || "offline mode")],
      ["Jobs Discovered", String(status.discovered_jobs_count || 0), `${status.eligible_jobs_count || 0} eligible • ${status.needs_research_count || 0} review`],
      ["Pending Bundles", String(status.pending_count || 0), `${status.awaiting_approval_count || 0} awaiting approval`],
      ["Applied", String(status.applied_count || 0), "output/applied"],
      ["Active Providers", String(status.active_providers_count || 0), `${status.active_sources_count || 0}/${status.sources_count || 0} sources • ${status.pending_questions_count || 0} q`],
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
              if (!window.confirm(`Remove staged file "${f}"?`)) return;
              await apiFetch(`/api/v1/kb/staged/${f.split("/").map(encodeURIComponent).join("/")}`, { method: "DELETE" });
              toast("Removed staged file");
              await loadWorkspaceView();
            }),
          }),
        ]));
      }
    }

    renderQuestionsList(questions.questions || []);

    renderProjects(projects.projects || []);
    renderProblems(problems.problems || []);
    renderProviders(providers.providers || [], providers.warnings || []);
  }

  function renderWorkspaceDoctor(status, aiStats) {
    const strip = $("workspace-doctor-strip");
    if (!strip) return;
    clear(strip);
    if (!status) {
      strip.classList.add("hidden");
      return;
    }
    strip.classList.remove("hidden");
    const lintScore = typeof status.kb_lint_score === "number" ? status.kb_lint_score : null;
    const impaired = (aiStats?.quota_entries || []).filter((q) => q.disabled_reason || q.cooldown_until).length;
    const items = [
      ["DB", status.db_state || "unknown", status.db_state === "ok" ? "ok" : (status.db_state === "unconfigured" ? "info" : "warn")],
      ["Chromium", status.chromium_available ? "ready" : "missing", status.chromium_available ? "ok" : "warn"],
      ["AI", `${status.active_providers_count || 0} active${impaired ? ` (${impaired} limited)` : ""}`, (status.active_providers_count || 0) > 0 ? (impaired ? "warn" : "ok") : "warn"],
      ["Sources", `${status.active_sources_count || 0}/${status.sources_count || 0} active`, (status.active_sources_count || 0) > 0 ? "ok" : "warn"],
    ];
    if (lintScore !== null) {
      items.push(["KB Lint", `${lintScore}/100`, lintScore >= 80 ? "ok" : (lintScore >= 60 ? "warn" : "err")]);
    }
    if (status.config_error) {
      items.push(["Config", "error", "err"]);
    }
    strip.appendChild(el("span", { class: "field-label", text: "Doctor:" }));
    for (const [k, v, tone] of items) {
      strip.appendChild(el("span", { class: badgeClass(tone), text: `${k}: ${v}` }));
    }
  }

  function renderQuestionsList(qs) {
    const ql = $("pending-questions-list");
    if (!ql) return;
    clear(ql);
    if (!qs.length) {
      ql.appendChild(el("div", {
        class: "muted small",
        text: state.questionsScope === "all" ? "No recorded questions yet." : "No open questions.",
      }));
      return;
    }
    for (const q of qs) {
      const answered = q.status === "answered" || Boolean(q.answer);
      if (answered) {
        ql.appendChild(el("div", { class: "list-card q-answered-card" }, [
          el("div", { class: "inline-row space-between" }, [
            el("strong", { text: q.question }),
            el("span", { class: "badge ok", text: "answered" }),
          ]),
          el("div", { class: "small", text: q.answer || "" }),
          q.context ? el("div", { class: "muted small", text: q.context }) : null,
        ]));
        continue;
      }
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
      const grid = el("div", { class: "kv-grid" });
      for (const [label, val] of rows) {
        const valNode = /^https?:\/\//i.test(val)
          ? el("a", { href: val, target: "_blank", rel: "noopener noreferrer", text: val.replace(/^https?:\/\//i, "") })
          : el("div", { class: "small", text: val });
        grid.appendChild(el("div", { class: "kv-cell" }, [
          el("span", { class: "field-label", text: label }),
          valNode,
        ]));
      }
      box.appendChild(grid);
    }

    const counts = el("div", { class: "inline-row wrap" }, [
      sum.compiled_at ? el("span", { class: "badge ok", text: `Compiled ${relativeTime(sum.compiled_at)}` }) : el("span", { class: "badge warn", text: "Not compiled" }),
      typeof sum.lint_score === "number" ? el("span", { class: badgeClass(sum.lint_score >= 80 ? "ok" : (sum.lint_score >= 60 ? "warn" : "err")), text: `Lint ${sum.lint_score}/100` }) : null,
      el("span", { class: "badge info", text: `${sum.skills_count || 0} skills` }),
      el("span", { class: "badge info", text: `${sum.experience_count || 0} experiences` }),
      el("span", { class: "badge info", text: `${sum.education_count || 0} education` }),
      el("span", { class: "badge info", text: `${sum.proud_projects_count || 0} proud projects` }),
      el("span", { class: "badge info", text: `${sum.solved_problems_count || 0} problems` }),
      sum.never_claims_count ? el("span", { class: "chip", text: `${sum.never_claims_count} never-claims` }) : null,
      sum.answer_bank_count ? el("span", { class: "chip", text: `${sum.answer_bank_count} answers` }) : null,
      sum.preferences_count ? el("span", { class: "chip", text: `${sum.preferences_count} prefs` }) : null,
      sum.star_stories_count ? el("span", { class: "chip", text: `${sum.star_stories_count} STAR stories` }) : null,
    ]);
    box.appendChild(counts);
    const linksObj = sum.identity?.links || {};
    const extraLinks = [...new Set([...(linksObj.githubs || []), ...(linksObj.custom || [])].filter(Boolean))];
    if (extraLinks.length) {
      box.appendChild(el("div", { class: "chip-wrap" }, extraLinks.map((u) => el("span", { class: "chip", text: u }))));
    }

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
        qbox.appendChild(el("li", {}, [
          el("span", { text: q.question }),
          el("button", {
            class: "btn btn-sm",
            type: "button",
            text: "Answer",
            onclick: () => {
              $("pending-questions-list")?.scrollIntoView({ behavior: "smooth", block: "center" });
            },
          }),
        ]));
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
    input.placeholder = pinned ? "provider:model (required)" : "provider:model (used when AI mode is pinned)";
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

  function renderWarningBanner(status) {
    const banner = $("status-warning-banner");
    if (!banner) return;
    clear(banner);
    const msgs = [];
    if (status?.config_error) msgs.push(`Config error: ${status.config_error}`);
    for (const w of (status?.warnings || [])) msgs.push(`Warning: ${w}`);
    if (!msgs.length) {
      banner.classList.add("hidden");
      return;
    }
    banner.classList.remove("hidden");
    for (const m of msgs) banner.appendChild(el("div", { text: m }));
  }

  function renderOnboardingCard(status) {
    const card = $("onboarding-card");
    const box = $("onboarding-steps");
    if (!card || !box) return;
    const starterName = !status?.identity_name || /your name/i.test(status.identity_name);
    const hasKB = (state.allKBFiles || []).length > 0;
    const collected = Boolean(status?.kb_compiled_at) && !starterName;
    if (status?.workspace_exists && hasKB && collected) {
      card.classList.add("hidden");
      return;
    }
    clear(box);
    card.classList.remove("hidden");
    const steps = [
      ["1. Init Workspace", Boolean(status?.workspace_exists), () => $("btn-init-ws")?.click(), "Init"],
      ["2. Add / Upload KB", hasKB, () => switchWorkspaceTab("kb"), "Upload"],
      ["3. Collect & Verify", collected, () => $("btn-collect-kb")?.click(), "Collect"],
    ];
    for (const [label, done, act, btnTxt] of steps) {
      box.appendChild(el("div", { class: "onboarding-step" + (done ? " done" : "") }, [
        el("span", { text: (done ? "✓ " : "") + label }),
        done ? el("span", { class: "badge ok", text: "Done" }) : el("button", { class: "btn btn-sm btn-primary", type: "button", text: btnTxt, onclick: act }),
      ]));
    }
  }

  function renderPreflightStrip() {
    const box = $("preflight-strip");
    if (!box) return;
    clear(box);
    const st = state.lastStatus || {};
    const ai = state.lastAIStats || {};
    const mode = $("run-apply-mode")?.value || "prepare_only";
    const budget = ai.daily_cloud_token_budget || 0;
    const used = ai.cloud_tokens_today || 0;
    const budgetTxt = budget > 0 ? `${Math.round((used / budget) * 100)}% budget` : `${used} cloud tok`;
    const chips = [
      el("span", { class: badgeClass(st.db_state || "off"), text: `DB: ${st.db_state || "unknown"}` }),
      el("span", { class: badgeClass((st.active_providers_count || 0) > 0 ? "ok" : "warn"), text: `AI: ${st.active_providers_count || 0} active` }),
      el("span", { class: "chip", text: budgetTxt }),
      el("span", { class: "chip", text: `Eligible: ${st.eligible_jobs_count || 0}` }),
      el("span", { class: "chip", text: `Needs Research: ${st.needs_research_count || 0}` }),
      el("span", { class: badgeClass(st.chromium_available ? "ok" : "warn"), text: st.chromium_available ? "Chromium: Ready" : "Chromium: Missing" }),
      el("span", { class: badgeClass(mode === "full_auto" ? "warn" : "info"), text: `Mode: ${mode}` }),
    ];
    for (const c of chips) box.appendChild(c);
  }

  function renderAgentTelemetryBar(stats) {
    const bar = $("agent-telemetry-bar");
    if (!bar) return;
    clear(bar);
    if (!stats) return;
    const budget = stats.daily_cloud_token_budget || 0;
    const used = stats.cloud_tokens_today || 0;
    const pct = budget > 0 ? `${Math.min(100, Math.round((used / budget) * 100))}%` : `${used}t`;
    const impaired = (stats.quota_entries || []).filter((q) => q.disabled_reason || q.cooldown_until);
    bar.appendChild(el("span", { text: `${stats.active_providers || 0}/${stats.total_providers || 0} prov • cache ${stats.cache_hits || 0} • cloud ${pct}` }));
    if (impaired.length > 0) {
      bar.appendChild(el("button", {
        class: "gap-mini-btn warn",
        type: "button",
        text: `Reset (${impaired.length})`,
        title: impaired.map((q) => `${q.provider}: ${q.disabled_reason || "cooldown"}`).join("\n"),
        onclick: uiAction(async () => {
          await apiFetch("/api/v1/providers/reset-quota", { method: "POST", json: { provider: "" } });
          toast("Provider quotas reset");
          await loadWorkspaceView();
        }),
      }));
    }
  }

  async function openKBFileModal(relPath) {
    state.lastFocusEl = document.activeElement;
    const modal = $("kb-file-modal");
    const title = $("kb-file-modal-title");
    const meta = $("kb-file-modal-meta");
    const pre = $("kb-file-modal-content");
    if (!modal || !title || !meta || !pre) return;
    title.textContent = relPath;
    meta.textContent = "Loading...";
    pre.textContent = "";
    modal.classList.remove("hidden");
    try {
      const res = await apiFetch("/api/v1/kb/file", { params: { path: relPath } });
      const kbSize = res.size_bytes >= 1024 ? `${(res.size_bytes / 1024).toFixed(1)} KB` : `${res.size_bytes} B`;
      meta.textContent = `${res.path || relPath} • ${kbSize}${res.truncated ? " (truncated preview)" : ""}`;
      pre.textContent = res.content || "(empty file)";
    } catch (err) {
      meta.textContent = "Failed to read file";
      pre.textContent = err.message || String(err);
    }
  }

  function closeKBFileModal() {
    $("kb-file-modal")?.classList.add("hidden");
    if (state.lastFocusEl && typeof state.lastFocusEl.focus === "function") {
      try { state.lastFocusEl.focus(); } catch {}
      state.lastFocusEl = null;
    }
  }

  function renderKBFiles(files) {
    const box = $("kb-files-list");
    const cnt = $("kb-files-count");
    if (!box || !cnt) return;
    const q = ($("kb-files-search")?.value || "").trim().toLowerCase();
    const filtered = q ? files.filter((f) => String(f.path || "").toLowerCase().includes(q)) : files;
    clear(box);
    cnt.textContent = q ? `${filtered.length}/${files.length} files` : `${files.length} file${files.length === 1 ? "" : "s"}`;
    if (!filtered.length) {
      box.appendChild(el("span", { class: "muted small", text: q ? "No KB files match that filter." : "No KB documents yet. Upload files or initialize starter templates." }));
      return;
    }
    const maxCollapsed = 6;
    const shouldClamp = !q && !state.kbFilesExpanded && filtered.length > maxCollapsed;
    const shown = shouldClamp ? filtered.slice(0, maxCollapsed) : filtered;
    for (const f of shown) {
      const kbSize = f.size_bytes >= 1024 ? `${(f.size_bytes / 1024).toFixed(1)} KB` : `${f.size_bytes} B`;
      box.appendChild(el("button", {
        class: "chip chip-btn",
        type: "button",
        title: `Preview ${f.path}`,
        text: `${f.path} (${kbSize})`,
        onclick: () => openKBFileModal(f.path),
      }));
    }
    if (!q && filtered.length > maxCollapsed) {
      box.appendChild(el("button", {
        class: "btn btn-sm",
        type: "button",
        text: state.kbFilesExpanded ? "Show fewer" : `Show all ${filtered.length} files`,
        onclick: () => {
          state.kbFilesExpanded = !state.kbFilesExpanded;
          renderKBFiles(state.allKBFiles);
        },
      }));
    }
  }

  function renderAIStats(stats) {
    const box = $("ai-stats-strip");
    renderAgentTelemetryBar(stats);
    if (!box) return;
    clear(box);
    if (!stats) return;
    const items = [
      ["Mode", stats.ai_mode || "auto"],
      ["Scope", stats.model_scope || "free"],
      ["Execution", stats.execution_mode === "batch" ? `batch(${stats.batch_size || 3})` : "single"],
      ["Providers", `${stats.active_providers || 0}/${stats.total_providers || 0}`],
      ["Council", stats.council_enabled ? (stats.council_trigger || "on") : "off"],
      ["Cache Hits", String(stats.cache_hits || 0)],
      ["Calls Today", stats.db_connected ? String(stats.calls_today || 0) : "n/a"],
      ["Cloud Tokens", stats.db_connected ? (stats.daily_cloud_token_budget ? `${stats.cloud_tokens_today || 0}/${stats.daily_cloud_token_budget}` : String(stats.cloud_tokens_today || 0)) : "n/a"],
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
    state.wsApplyMode = s.apply_mode ?? "prepare_only";
    $("ws-apply-mode").value = state.wsApplyMode;
    syncWSFullAutoWarning();
    $("ws-cover-letter-policy").value = s.cover_letter_policy ?? "when_asked_or_unknown";
    $("ws-ai-mode").value = s.ai_mode ?? "auto";
    state.modelScope = s.model_scope === "all" ? "all" : "free";
    state.executionMode = s.execution_mode === "batch" ? "batch" : "single";
    state.batchSize = Math.min(5, Math.max(2, Number(s.batch_size) || 3));
    if ($("ws-model-scope")) $("ws-model-scope").value = state.modelScope;
    if ($("ws-exec-mode")) $("ws-exec-mode").value = state.executionMode;
    if ($("ws-batch-size")) $("ws-batch-size").value = String(state.batchSize);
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
    if ($("ws-plan-b-titles")) setInputValue("ws-plan-b-titles", (s.plan_b_titles || []).join(", "));
    if ($("ws-excluded-terms")) setInputValue("ws-excluded-terms", (s.excluded_terms || []).join(", "));
    if ($("ws-allowed-regions")) setInputValue("ws-allowed-regions", (s.allowed_regions || []).join(", "));
    if ($("ws-company-cooldown")) setInputValue("ws-company-cooldown", s.per_company_cooldown_days ?? 0);
    if ($("ws-cloud-token-budget")) setInputValue("ws-cloud-token-budget", s.daily_cloud_token_budget ?? 0);
    if ($("ws-tz-overlap")) setInputValue("ws-tz-overlap", s.min_timezone_overlap_hours ?? 0);
    if ($("ws-comp-floor")) setInputValue("ws-comp-floor", s.comp_min_floor ?? 0);
    if ($("ws-resume-max-pages")) setInputValue("ws-resume-max-pages", s.resume_max_pages ?? 1);
    if ($("ws-requires-eor")) $("ws-requires-eor").checked = Boolean(s.requires_eor_or_contractor);
    if ($("ws-deep-country")) $("ws-deep-country").checked = Boolean(s.deep_country_restriction_check);
    if ($("ws-snowball")) $("ws-snowball").checked = s.snowball ?? true;
    state.settingsDirty = false;
    $("ws-settings-dirty")?.classList.add("hidden");
    if ($("agent-mode-select")) $("agent-mode-select").value = s.ai_mode ?? "auto";
    if ($("agent-keep-cheap")) $("agent-keep-cheap").checked = s.force_cheap_for_trivial ?? true;
    syncAgentRoutingControls(s.ai_mode ?? "auto", s.pinned_model || "");
    if (s.pinned_model) syncAgentModelSelectValue(s.pinned_model);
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
      model_scope: $("ws-model-scope")?.value || "free",
      execution_mode: $("ws-exec-mode")?.value || "single",
      batch_size: Number($("ws-batch-size")?.value || 3),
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
      plan_b_titles: splitCommaList("ws-plan-b-titles"),
      excluded_terms: splitCommaList("ws-excluded-terms"),
      allowed_regions: splitCommaList("ws-allowed-regions"),
      per_company_cooldown_days: readIntField("ws-company-cooldown", "Company Cooldown", 0),
      daily_cloud_token_budget: readIntField("ws-cloud-token-budget", "Daily Cloud Token Budget", 0),
      min_timezone_overlap_hours: readIntField("ws-tz-overlap", "Min TZ Overlap", 0),
      comp_min_floor: readFloatField("ws-comp-floor", "Comp Min Floor", 0),
      resume_max_pages: readIntField("ws-resume-max-pages", "Resume Max Pages", 1),
      requires_eor_or_contractor: Boolean($("ws-requires-eor")?.checked),
      deep_country_restriction_check: Boolean($("ws-deep-country")?.checked),
      snowball: Boolean($("ws-snowball")?.checked),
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
    if ($("projects-count-badge")) $("projects-count-badge").textContent = String(list.length);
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
              if (!window.confirm(`Delete project "${p.title || p.id}"?`)) return;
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
    if ($("problems-count-badge")) $("problems-count-badge").textContent = String(list.length);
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
              if (!window.confirm(`Delete problem "${p.title || p.id}"?`)) return;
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
    const quotaByProv = new Map();
    for (const q of (state.lastAIStats?.quota_entries || [])) {
      const key = String(q.provider || "").toLowerCase();
      if (!key) continue;
      if (!quotaByProv.has(key)) quotaByProv.set(key, []);
      quotaByProv.get(key).push(q);
    }
    if (!list.length) {
      tbody.appendChild(el("tr", {}, [el("td", { colspan: "5", class: "muted", text: "No providers configured." })]));
    } else {
      for (const p of list) {
        const tier = [p.cost_tier || (p.local ? "local" : "cloud"), p.local ? "local" : ""].filter((v, i, arr) => v && arr.indexOf(v) === i).join(" • ");
        const qList = quotaByProv.get(String(p.name || "").toLowerCase()) || [];
        const rpdSum = qList.reduce((acc, x) => acc + (x.rpd_used_today || 0), 0);
        const tokSum = qList.reduce((acc, x) => acc + (x.tokens_used_day || 0), 0);
        const impairedEntry = qList.find((x) => x.disabled_reason || x.cooldown_until);
        const notesParts = [p.skipped_reason || "", p.trains_on_free_tier ? "trains on free tier" : ""];
        if (rpdSum > 0 || tokSum > 0) notesParts.push(`today: ${rpdSum} req / ${tokSum} tok`);
        if (impairedEntry?.disabled_reason) notesParts.push(`limited: ${impairedEntry.disabled_reason}`);
        else if (impairedEntry?.cooldown_until) notesParts.push(`cooldown until ${new Date(impairedEntry.cooldown_until).toLocaleTimeString()}`);
        if (Array.isArray(p.configured_models) && p.configured_models.length) {
          notesParts.push(`models: ${p.configured_models.slice(0, 3).join(", ")}${p.configured_models.length > 3 ? "…" : ""}`);
        }
        const notes = notesParts.filter(Boolean).join(" • ");
        const reasonLower = String(p.skipped_reason || "").toLowerCase();
        const isDisabledInConfig = reasonLower.includes("disabled");
        const isKeyMissing = !p.active && !isDisabledInConfig && (reasonLower.includes("key") || reasonLower.includes("account_id") || reasonLower.includes("base_url"));
        const isPolicyBlocked = !p.active && !isDisabledInConfig && !isKeyMissing && reasonLower.includes("blocked");
        const actionGroup = [];
        if (p.active) {
          actionGroup.push(el("button", {
            class: "btn btn-sm",
            text: "Disable",
            onclick: uiAction(async () => {
              await apiFetch("/api/v1/providers/toggle", {
                method: "POST",
                json: { provider: p.name, enabled: false },
              });
              toast(`${p.name} disabled`);
              await loadWorkspaceView();
              loadAgentModels();
            }),
          }));
        } else if (isDisabledInConfig) {
          actionGroup.push(el("button", {
            class: "btn btn-sm btn-primary",
            text: "Enable",
            onclick: uiAction(async () => {
              await apiFetch("/api/v1/providers/toggle", {
                method: "POST",
                json: { provider: p.name, enabled: true },
              });
              toast(`${p.name} enabled`);
              await loadWorkspaceView();
              loadAgentModels();
            }),
          }));
        } else {
          actionGroup.push(el("button", {
            class: "btn btn-sm",
            text: isKeyMissing ? "Needs key" : (isPolicyBlocked ? "Blocked" : "Unavailable"),
            disabled: true,
            title: p.skipped_reason || "Configure environment variable or policy to enable",
          }));
        }
        if (impairedEntry) {
          actionGroup.push(el("button", {
            class: "btn btn-sm",
            text: "Reset",
            title: `Reset cooldown/disable state for ${p.name}`,
            onclick: uiAction(async () => {
              await apiFetch("/api/v1/providers/reset-quota", { method: "POST", json: { provider: p.name } });
              toast(`Reset quota state for ${p.name}`);
              await loadWorkspaceView();
              loadAgentModels();
            }),
          }));
        }
        const isOfflineLocal = p.active && p.local && p.reachable === false;
        const statusTone = isOfflineLocal ? "warn" : (impairedEntry ? "warn" : (p.active ? "active" : "off"));
        const statusText = isOfflineLocal ? "offline" : (impairedEntry ? "limited" : (p.active ? "active" : "inactive"));
        tbody.appendChild(el("tr", {}, [
          el("td", { text: p.name || "" }),
          el("td", { text: tier }),
          el("td", {}, [el("span", { class: badgeClass(statusTone), text: statusText })]),
          el("td", { class: "muted", text: notes }),
          el("td", {}, [el("div", { class: "btn-group" }, actionGroup)]),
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
    const seq = ++state.discoverSeq;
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
    if (seq !== state.discoverSeq) return;
    state.allSources = sources.sources || [];
    state.allJobs = jobs.jobs || [];
    const activeFilters = Boolean(
      $("job-filter-query").value.trim() ||
      $("job-filter-elig").value ||
      $("job-filter-minscore").value.trim() ||
      $("job-filter-scam").checked ||
      $("job-filter-agency").checked
    );
    if (!activeFilters) {
      const cnt = { all: state.allJobs.length, ELIGIBLE: 0, NEEDS_DEEP_RESEARCH: 0, INELIGIBLE: 0, UNSCORED: 0 };
      for (const item of state.allJobs) {
        const st = item.evaluation?.eligibility_status || "UNSCORED";
        if (cnt[st] !== undefined) cnt[st] += 1;
        else cnt.UNSCORED += 1;
      }
      state.unfilteredJobsCounts = cnt;
    }
    const srcBadge = $("sources-head-badge");
    if (srcBadge) {
      const activeSrc = state.allSources.filter((s) => (s.status || "active") === "active").length;
      srcBadge.textContent = `${activeSrc}/${state.allSources.length}`;
      srcBadge.classList.remove("hidden");
    }
    renderSourcesTable();
    renderJobQuickFilters();
    renderJobsTable();
  }

  function renderJobQuickFilters() {
    const strip = $("job-quick-filters");
    if (!strip) return;
    clear(strip);
    const cnt = state.unfilteredJobsCounts || { all: state.allJobs.length, ELIGIBLE: 0, NEEDS_DEEP_RESEARCH: 0, INELIGIBLE: 0, UNSCORED: 0 };
    const cur = $("job-filter-elig")?.value || "";
    const pills = [
      ["", `All (${cnt.all})`],
      ["ELIGIBLE", `Eligible (${cnt.ELIGIBLE})`],
      ["NEEDS_DEEP_RESEARCH", `Needs Research (${cnt.NEEDS_DEEP_RESEARCH})`],
      ["INELIGIBLE", `Ineligible (${cnt.INELIGIBLE})`],
    ];
    for (const [val, label] of pills) {
      strip.appendChild(el("button", {
        class: "qf-chip" + (cur === val ? " active" : ""),
        type: "button",
        text: label,
        onclick: () => {
          $("job-filter-elig").value = val;
          loadDiscoverView().catch(() => {});
        },
      }));
    }
  }

  function renderSourcesTable() {
    const q = ($("sources-search")?.value || "").trim().toLowerCase();
    const stFilter = ($("sources-status-filter")?.value || "").trim().toLowerCase();
    const filtered = (state.allSources || []).filter((s) => {
      if (stFilter && String(s.status || "active").toLowerCase() !== stFilter) return false;
      if (q) {
        const hay = `${s.id || ""} ${s.name || ""} ${s.endpoint_url || ""} ${s.adapter || ""} ${s.origin || ""}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
    const shown = filtered.slice(0, state.sourcesPageSize);
    $("sources-summary").textContent = `${filtered.length} matching source(s) (showing ${shown.length})`;
    $("btn-sources-more")?.classList.toggle("hidden", shown.length >= filtered.length);
    const stbody = $("sources-tbody");
    clear(stbody);
    if (!shown.length) {
      stbody.appendChild(el("tr", {}, [el("td", { colspan: "6", class: "muted", text: "No sources match filter." })]));
      return;
    }
    for (const s of shown) {
      const actions = [
        el("button", {
          class: "btn btn-sm",
          text: "Test",
          onclick: uiAction(async () => {
            const res = await apiFetch("/api/v1/sources/test", { method: "POST", json: { id_or_url: s.id || s.endpoint_url } });
            renderDiscoverActionResult(`Source Test: ${s.id || s.endpoint_url}`, res);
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
      const healthTxt = typeof s.health_score === "number" ? s.health_score.toFixed(2) : "-";
      const failTxt = s.failure_count ? ` (${s.failure_count}f)` : "";
      stbody.appendChild(el("tr", {}, [
        el("td", { title: s.endpoint_url || "" }, [
          el("div", { text: s.name || s.id || s.endpoint_url }),
          el("div", { class: "muted small", text: [s.origin || "", s.endpoint_url ? s.endpoint_url.slice(0, 48) : ""].filter(Boolean).join(" • ") }),
        ]),
        el("td", { text: s.adapter || "" }),
        el("td", {}, [el("span", { class: badgeClass(s.status), text: s.status || "active" })]),
        el("td", { text: healthTxt + failTxt }),
        el("td", { class: "muted small", text: relativeTime(s.last_polled_at) }),
        el("td", {}, [el("div", { class: "btn-group" }, actions)]),
      ]));
    }
  }

  function renderJobsTable() {
    const sortBy = $("job-sort-select")?.value || "score";
    const list = [...(state.allJobs || [])];
    list.sort((a, b) => {
      if (sortBy === "company") return String(a.job?.company || "").localeCompare(String(b.job?.company || ""));
      if (sortBy === "reposts") return (b.job?.repost_count || 0) - (a.job?.repost_count || 0);
      if (sortBy === "freshness") {
        const ta = new Date(a.job?.posted_at || a.job?.last_seen_at || 0).getTime();
        const tb = new Date(b.job?.posted_at || b.job?.last_seen_at || 0).getTime();
        return tb - ta;
      }
      return (b.evaluation?.score_total || 0) - (a.evaluation?.score_total || 0);
    });
    const shown = list.slice(0, state.jobsPageSize);
    if ($("jobs-count-label")) $("jobs-count-label").textContent = `Showing ${shown.length} of ${list.length} candidate(s)`;
    $("btn-jobs-more")?.classList.toggle("hidden", shown.length >= list.length);
    const activeFilters = Boolean(
      $("job-filter-query")?.value.trim() ||
      $("job-filter-elig")?.value ||
      $("job-filter-minscore")?.value.trim() ||
      $("job-filter-scam")?.checked ||
      $("job-filter-agency")?.checked
    );
    $("jobs-empty-filter-banner")?.classList.toggle("hidden", !(shown.length === 0 && activeFilters));
    const jtbody = $("jobs-tbody");
    clear(jtbody);
    if (!shown.length) {
      jtbody.appendChild(el("tr", {}, [el("td", { colspan: "5", class: "muted", text: "No matching jobs. Run Discover or add a single URL." })]));
      return;
    }
    for (const item of shown) {
      const j = item.job || {};
      const ev = item.evaluation || null;
      const flags = [];
      if (ev && ev.track) flags.push(el("span", { class: "chip", text: ev.track }));
      if (ev && ev.agency_flag) flags.push(el("span", { class: "badge warn", text: "agency" }));
      if (ev && ev.scam_flags && ev.scam_flags.length) flags.push(el("span", { class: "badge err", text: `scam:${ev.scam_flags.length}` }));
      if (j.repost_count > 0) flags.push(el("span", { class: "chip", text: `repost:${j.repost_count}` }));
      const compTxt = j.compensation_parsed && j.compensation_parsed.max ? `${j.compensation_parsed.currency || ""} ${j.compensation_parsed.min || ""}-${j.compensation_parsed.max}`.trim() : "";
      const meta = [
        j.company || "Unknown",
        j.location_raw || j.work_mode || "",
        j.timezone_bounds || "",
        compTxt,
        j.ats_type || "",
        relativeTime(j.posted_at || j.last_seen_at),
      ].filter(Boolean).join(" • ");

      const rowKey = j.canonical_id || j.apply_url;
      jtbody.appendChild(el("tr", { class: state.selectedJobID && state.selectedJobID === rowKey ? "selected-row" : "" }, [
        el("td", {}, [
          el("button", {
            class: "job-title-btn",
            type: "button",
            text: j.title || "(untitled)",
            title: "Open full job description & actions",
            onclick: () => openJobDetailModal(item),
          }),
          el("div", { class: "muted small", text: meta }),
        ]),
        el("td", {}, [ev ? el("span", { class: scoreBadgeClass(ev.score_total), text: formatScore(ev.score_total) }) : el("span", { class: "muted", text: "-" })]),
        el("td", {}, [ev ? el("span", { class: badgeClass(ev.eligibility_status), text: ev.eligibility_status }) : el("span", { class: "badge", text: "UNSCORED" })]),
        el("td", {}, flags.length ? flags : [el("span", { class: "muted", text: "-" })]),
        el("td", {}, [
          el("div", { class: "btn-group" }, [
            el("button", { class: "btn btn-sm", text: "Why", onclick: () => loadWhy(rowKey) }),
            el("button", { class: "btn btn-sm", text: "Details", onclick: () => openJobDetailModal(item) }),
            j.apply_url && /^https?:\/\//i.test(j.apply_url) ? el("a", { class: "btn btn-sm", href: j.apply_url, target: "_blank", rel: "noopener noreferrer", text: "↗", title: "Open posting" }) : null,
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
                renderDiscoverActionResult("Single Job Bundle Ready", res);
                toast(`Tailored bundle ${res.slug || ""} ready`);
              }),
            }) : null,
          ]),
        ]),
      ]));
    }
  }

  function openJobDetailModal(item) {
    state.lastFocusEl = document.activeElement;
    const j = item?.job || {};
    const ev = item?.evaluation || null;
    const modal = $("job-detail-modal");
    const title = $("job-detail-title");
    const meta = $("job-detail-meta");
    const body = $("job-detail-body");
    const postLink = $("job-detail-link");
    const tailorBtn = $("job-detail-tailor-btn");
    if (!modal || !title || !meta || !body) return;
    title.textContent = j.title || j.canonical_id || "Job Details";
    const metaParts = [
      j.company || "Unknown company",
      j.location_raw || j.work_mode || "",
      j.timezone_bounds || "",
      j.ats_type || "",
      ev ? `Score ${formatScore(ev.score_total)} (${ev.eligibility_status})` : "UNSCORED",
    ].filter(Boolean);
    meta.textContent = metaParts.join(" • ");
    if (j.apply_url && /^https?:\/\//i.test(j.apply_url)) {
      postLink.setAttribute("href", j.apply_url);
      postLink.classList.remove("hidden");
    } else {
      postLink.classList.add("hidden");
    }
    tailorBtn.disabled = !j.apply_url;
    tailorBtn.onclick = uiAction(async () => {
      if (!j.apply_url) return;
      closeJobDetailModal();
      const res = await apiFetch("/api/v1/job", {
        method: "POST",
        json: {
          url: j.apply_url,
          deterministic: $("single-job-deterministic").checked,
          offline_links: $("single-job-offline").checked,
        },
      });
      renderDiscoverActionResult("Single Job Bundle Ready", res);
      toast(`Tailored bundle ${res.slug || ""} ready`);
    });
    clear(body);
    const quickBar = el("div", { class: "btn-group" }, [
      el("button", {
        class: "btn btn-sm",
        type: "button",
        text: "Inspect Why",
        onclick: () => {
          closeJobDetailModal();
          loadWhy(j.canonical_id || j.apply_url);
        },
      }),
      j.company ? el("button", {
        class: "btn btn-sm",
        type: "button",
        text: "Research Company",
        onclick: () => {
          closeJobDetailModal();
          const card = document.querySelector('[data-collapsible="disc-osint-form"]');
          if (card) setCardCollapsed(card, false);
          $("osint-company-input").value = j.company;
          $("btn-research-company").click();
        },
      }) : null,
      j.apply_url ? el("button", {
        class: "btn btn-sm",
        type: "button",
        text: "Inspect Form",
        onclick: () => {
          closeJobDetailModal();
          const card = document.querySelector('[data-collapsible="disc-osint-form"]');
          if (card) setCardCollapsed(card, false);
          $("form-inspect-url").value = j.apply_url;
          $("btn-inspect-form").click();
        },
      }) : null,
    ]);
    body.appendChild(quickBar);
    const reqSkills = j.required_skills || [];
    if (reqSkills.length) {
      body.appendChild(el("div", { class: "field-label", text: "Required Skills" }));
      body.appendChild(el("div", { class: "chip-wrap" }, reqSkills.map((s) => el("span", { class: "chip skill", text: s }))));
    }
    const optSkills = j.optional_skills || j.preferred_skills || [];
    if (optSkills.length) {
      body.appendChild(el("div", { class: "field-label", text: "Preferred Skills" }));
      body.appendChild(el("div", { class: "chip-wrap" }, optSkills.map((s) => el("span", { class: "chip", text: s }))));
    }
    if ((j.assessment_signals || []).length) {
      body.appendChild(el("div", { class: "field-label", text: "Assessment Signals" }));
      body.appendChild(el("div", { class: "chip-wrap" }, j.assessment_signals.map((s) => el("span", { class: "chip gap", text: s }))));
    }
    const desc = (j.description_clean || j.raw_description || "").trim();
    body.appendChild(el("div", { class: "field-label", text: "Job Description" }));
    body.appendChild(desc ? renderMarkdownSafe(desc) : el("div", { class: "muted small", text: "No description text stored for this posting." }));
    modal.classList.remove("hidden");
  }

  function closeJobDetailModal() {
    $("job-detail-modal")?.classList.add("hidden");
    if (state.lastFocusEl && typeof state.lastFocusEl.focus === "function") {
      try { state.lastFocusEl.focus(); } catch {}
      state.lastFocusEl = null;
    }
  }

  function renderMeterRow(label, value, maxVal, tone = "") {
    const num = typeof value === "number" && Number.isFinite(value) ? value : 0;
    const bounded = Math.max(0, Math.min(maxVal || 1, num));
    const fillCls = tone ? `meter-progress ${tone}` : "meter-progress";
    return el("div", { class: "meter-row" }, [
      el("span", { text: label }),
      el("progress", { class: fillCls, max: String(maxVal || 1), value: String(bounded) }),
      el("span", { class: "meter-val", text: num.toFixed(maxVal > 1 ? 1 : 2) }),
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
          const card = document.querySelector('[data-collapsible="disc-osint-form"]');
          if (card) setCardCollapsed(card, false);
          $("form-inspect-url").value = j.apply_url;
          $("btn-inspect-form").click();
          card?.scrollIntoView({ behavior: "smooth", block: "nearest" });
        },
      }));
    }
    if (j.company) {
      actions.appendChild(el("button", {
        class: "btn btn-sm",
        text: "Research Co.",
        onclick: () => {
          const card = document.querySelector('[data-collapsible="disc-osint-form"]');
          if (card) setCardCollapsed(card, false);
          $("osint-company-input").value = j.company;
          $("btn-research-company").click();
          card?.scrollIntoView({ behavior: "smooth", block: "nearest" });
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
      panel.appendChild(el("div", { class: "field-label", text: "Skill Gaps (quick actions)" }));
      panel.appendChild(el("div", { class: "chip-wrap" }, data.gap_flags.map((s) => el("div", { class: "gap-chip-row" }, [
        el("span", { text: s }),
        el("button", {
          class: "gap-mini-btn",
          type: "button",
          text: "+ Have",
          title: `Add ${s} to your KB`,
          onclick: uiAction(async () => {
            await apiFetch("/api/v1/facts", { method: "POST", json: { text: `I have hands-on experience with ${s}.`, confirmed: true } });
            toast(`Added ${s} to KB`);
          }),
        }),
        el("button", {
          class: "gap-mini-btn warn",
          type: "button",
          text: "Exclude",
          title: `Add ${s} as an exclusion preference`,
          onclick: uiAction(async () => {
            await apiFetch("/api/v1/facts", { method: "POST", json: { text: `pref: avoid roles requiring ${s}`, confirmed: true } });
            toast(`Added exclusion for ${s}`);
          }),
        }),
      ]))));
    }
    const extraMeta = [];
    if (ev.track) extraMeta.push(`Track: ${ev.track}`);
    if (ev.detected_language) extraMeta.push(`Lang: ${ev.detected_language}`);
    if (br.ghost_job_penalty) extraMeta.push(`Ghost penalty: -${Number(br.ghost_job_penalty).toFixed(2)}`);
    if (br.ucb_exploration_bonus) extraMeta.push(`Exploration: +${Number(br.ucb_exploration_bonus).toFixed(2)}`);
    if ((data.propagated_skills || []).length) extraMeta.push(`DAG inferred: ${data.propagated_skills.join(", ")}`);
    if ((ev.risk_flags || []).length) extraMeta.push(`Risk flags: ${ev.risk_flags.join(", ")}`);
    if ((j.assessment_signals || []).length) extraMeta.push(`Assessments: ${j.assessment_signals.join(", ")}`);
    if (extraMeta.length) {
      panel.appendChild(el("div", { class: "chip-wrap" }, extraMeta.map((t) => el("span", { class: "chip", text: t }))));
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
    state.selectedJobID = idOrURL;
    renderJobsTable();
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
    state.lastDigest = dig;
    const box = $("digest-panel");
    clear(box);
    box.classList.remove("hidden");
    box.appendChild(el("div", { class: "inline-row space-between wrap" }, [
      el("h3", { text: `Digest (${dig.total_evaluated || 0} evaluated)` }),
      el("div", { class: "btn-group" }, [
        el("span", { class: "badge ok", text: `Top Eligible: ${(dig.top_eligible || []).length}` }),
        el("span", { class: "badge warn", text: `Needs Research: ${(dig.needs_research || []).length}` }),
        el("span", { class: "badge err", text: `Scam: ${dig.scam_count || 0}` }),
        el("span", { class: "badge info", text: `Agency: ${dig.agency_count || 0}` }),
        el("button", {
          class: "btn btn-sm",
          type: "button",
          text: "Copy Markdown Brief",
          onclick: () => {
            const lines = [`# JobMate Digest (${dig.total_evaluated || 0} evaluated)`, "", "## Top Eligible"];
            for (const e of (dig.top_eligible || [])) {
              lines.push(`- **${e.title}** @ ${e.company} — ${formatScore(e.score)} (${e.track || ""})`);
            }
            if ((dig.needs_research || []).length) {
              lines.push("", "## Needs Research");
              for (const n of dig.needs_research) lines.push(`- **${n.title}** @ ${n.company} — ${formatScore(n.score)}`);
            }
            copyWithToast(lines.join("\n"), "digest brief");
          },
        }),
      ]),
    ]));
    const grid = el("div", { class: "card-grid two-col" });
    const topCol = el("div", { class: "stack-list" }, [el("div", { class: "field-label", text: "Top Eligible" })]);
    for (const e of (dig.top_eligible || []).slice(0, 10)) {
      topCol.appendChild(el("div", { class: "list-card clickable", onclick: () => loadWhy(e.job_id) }, [
        el("div", { class: "inline-row space-between" }, [
          el("strong", { text: e.title }),
          el("span", { class: scoreBadgeClass(e.score), text: formatScore(e.score) }),
        ]),
        el("div", { class: "muted small", text: `${e.company} • ${e.track || ""}` }),
      ]));
    }
    if ((dig.needs_research || []).length) {
      topCol.appendChild(el("div", { class: "field-label", text: "Needs Research" }));
      for (const e of dig.needs_research.slice(0, 8)) {
        topCol.appendChild(el("div", { class: "list-card clickable", onclick: () => loadWhy(e.job_id) }, [
          el("div", { class: "inline-row space-between" }, [
            el("strong", { text: e.title }),
            el("span", { class: "badge warn", text: formatScore(e.score) }),
          ]),
          el("div", { class: "muted small", text: e.company || "" }),
        ]));
      }
    }
    const rejEntries = Object.entries(dig.rejected_by_reason || {}).sort((a, b) => b[1] - a[1]);
    const maxRej = rejEntries.length ? rejEntries[0][1] : 1;
    const rejCol = el("div", { class: "stack-list" }, [el("div", { class: "field-label", text: "Rejection Reasons" })]);
    if (!rejEntries.length) {
      rejCol.appendChild(el("div", { class: "muted small", text: "No rejections recorded." }));
    } else {
      for (const [reason, count] of rejEntries.slice(0, 8)) {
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
      b.researched_at ? el("div", { class: "muted small", text: `Researched ${relativeTime(b.researched_at)}${b.ttl_expires_at ? " • TTL exp " + new Date(b.ttl_expires_at).toLocaleDateString() : ""}` }) : null,
      (res.used_council || res.search_backend || res.from_cache) ? el("div", { class: "chip-wrap" }, [
        res.used_council ? el("span", { class: "badge info", text: "AI Council" }) : null,
        res.search_backend ? el("span", { class: "chip", text: `Search: ${res.search_backend}` }) : null,
        res.from_cache ? el("span", { class: "chip", text: "Cached" }) : null,
      ]) : null,
      b.us_eu_nexus_risk ? el("div", { class: "small", text: `US/EU nexus risk: ${b.us_eu_nexus_risk}` }) : null,
      b.legal_jurisdiction ? el("div", { class: "small", text: `Jurisdiction: ${b.legal_jurisdiction}` }) : null,
      b.parent_entity ? el("div", { class: "small", text: `Parent: ${b.parent_entity}` }) : null,
      b.product_summary ? el("div", { class: "muted small", text: b.product_summary }) : null,
      b.interview_process_notes ? el("div", { class: "small", text: `Interviews: ${b.interview_process_notes}` }) : null,
      b.comp_benchmarks ? el("div", { class: "small", text: `Comp: ${b.comp_benchmarks}` }) : null,
    ]);
    if ((b.verified_tech_stack || []).length) {
      card.appendChild(el("div", { class: "chip-wrap" }, b.verified_tech_stack.map((t) => el("span", { class: "chip skill", text: t }))));
    }
    if ((b.eor_partners_seen || []).length) {
      card.appendChild(el("div", { class: "chip-wrap" }, b.eor_partners_seen.map((e) => el("span", { class: "chip skill", text: `EOR: ${e}` }))));
    }
    if ((b.assessment_hints || []).length) {
      card.appendChild(el("div", { class: "chip-wrap" }, b.assessment_hints.map((h) => el("span", { class: "chip gap", text: h }))));
    }
    const sent = b.employee_sentiment || {};
    if ((sent.positives || []).length || (sent.warnings || []).length) {
      card.appendChild(el("div", { class: "small muted", text: [sent.positives?.length ? `+ ${sent.positives.join("; ")}` : "", sent.warnings?.length ? `⚠ ${sent.warnings.join("; ")}` : ""].filter(Boolean).join(" | ") }));
    }
    box.appendChild(card);
  }

  function renderFormInspectResult(res) {
    const box = $("inspector-tool-output");
    clear(box);
    const cap = res.capture || {};
    const schema = cap.schema || {};
    const fields = schema.fields || [];
    const card = el("div", { class: "list-card" }, [
      el("div", { class: "inline-row space-between" }, [
        el("strong", { text: `Form (${cap.ats_vendor || "generic"})` }),
        el("span", { class: badgeClass(cap.primary_blocker ? "warn" : "ok"), text: cap.primary_blocker || "CLEAN" }),
      ]),
      el("div", { class: "chip-wrap" }, [
        el("span", { class: "chip", text: `Layer: ${schema.capture_layer || "none"}` }),
        el("span", { class: "chip", text: `Fields: ${fields.length}` }),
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
    if (fields.length) {
      const fDetails = el("details", { class: "raw-json-toggle" }, [
        el("summary", { text: `Show ${fields.length} captured field(s)` }),
        el("div", { class: "stack-list" }, fields.slice(0, 40).map((f) => el("div", {
          class: "small",
          text: `${f.label || f.name || f.id || "field"} [${f.input_type || "text"}]${f.required ? " *" : ""}`,
        }))),
      ]);
      card.appendChild(fDetails);
    }
    box.appendChild(card);
  }

  // --- VIEW 3: RUN & DELIVERABLES ---
  function syncBundleSelection() {
    document.querySelectorAll("#bundles-list .list-card[data-slug]").forEach((card) => {
      card.classList.toggle("selected", card.dataset.slug === state.selectedSlug);
    });
  }

  function hideBundleActions() {
    document.querySelectorAll("#bundle-actions button, #bundle-actions a, #bundle-actions select").forEach((b) => b.classList.add("hidden"));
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
    hideBundleActions();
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
      state.allBundles = res.applications || [];
      renderBundlesList();
      if (state.selectedSlug && state.allBundles.some((a) => a.slug === state.selectedSlug)) {
        await inspectBundle(state.selectedSlug);
      } else if (state.selectedSlug || state.selectedBundle) {
        resetInspector();
      }
      renderPreflightStrip();
    } catch (err) {
      if (seq !== state.deliverablesSeq || (err && err.message === "Unauthorized")) return;
      clear(listBox);
      listBox.appendChild(el("div", { class: "error-text", text: "Failed to load deliverables: " + err.message }));
      throw err;
    }
  }

  function renderBundlesList() {
    const listBox = $("bundles-list");
    if (!listBox) return;
    clear(listBox);
    const q = ($("bundles-search")?.value || "").trim().toLowerCase();
    const apps = (state.allBundles || []).filter((a) => {
      if (!q) return true;
      const hay = `${a.slug || ""} ${a.role || ""} ${a.company || ""} ${a.blocker || ""} ${a.blocker_note || ""} ${a.state || ""}`.toLowerCase();
      return hay.includes(q);
    });
    if (!apps.length) {
      listBox.appendChild(el("div", { class: "muted small", text: q ? "No bundles match filter." : `No bundles in ${state.bucket}/.` }));
      return;
    }
    for (const a of apps) {
      const ageDays = daysSince(a.updated_at);
      const chips = [];
      if (a.qa_passed === true) chips.push(el("span", { class: "badge ok", text: "QA" }));
      else if (a.qa_passed === false && a.ats_score) chips.push(el("span", { class: "badge err", text: "QA!" }));
      if (state.bucket === "applied" && ageDays >= 7 && a.state === "applied") {
        chips.push(el("span", { class: badgeClass(ageDays >= 14 ? "err" : "warn"), text: `Follow-up ${ageDays}d` }));
        chips.push(el("button", {
          class: "gap-mini-btn",
          type: "button",
          text: "Copy draft",
          onclick: (ev) => {
            ev.stopPropagation();
            const draft = `Hi team,\n\nI applied for the ${a.role || "open"} role at ${a.company || "your company"} about ${ageDays} days ago and wanted to briefly check in on next steps. Happy to share any additional details.\n\nBest,`;
            copyWithToast(draft, "follow-up draft");
          },
        }));
      }
      const meta = [a.company || "", a.ats_score ? `ATS ${a.ats_score}/100` : "", a.blocker || "", relativeTime(a.updated_at)].filter(Boolean).join(" • ");
      listBox.appendChild(el("div", {
        class: "list-card clickable" + (state.selectedSlug === a.slug ? " selected" : ""),
        "data-slug": a.slug,
        onclick: () => {
          if (!confirmDiscardUnsaved("bundle")) return;
          inspectBundle(a.slug);
          saveURLHash();
        },
      }, [
        el("div", { class: "inline-row space-between" }, [
          el("strong", { text: a.role || a.slug }),
          el("span", { class: badgeClass(a.state), text: a.state }),
        ]),
        el("div", { class: "muted small", text: meta }),
        a.blocker_note ? el("div", { class: "small muted", text: a.blocker_note }) : null,
        chips.length ? el("div", { class: "chip-wrap" }, chips) : null,
      ]));
    }
  }

  function renderInlineMarkdown(text) {
    const frag = document.createDocumentFragment();
    const parts = String(text || "").split(/(`[^`]+`|\*\*[^*]+\*\*)/g);
    for (const part of parts) {
      if (!part) continue;
      if (part.startsWith("`") && part.endsWith("`") && part.length > 2) {
        frag.appendChild(el("code", { text: part.slice(1, -1) }));
      } else if (part.startsWith("**") && part.endsWith("**") && part.length > 4) {
        frag.appendChild(el("strong", { text: part.slice(2, -2) }));
      } else {
        frag.appendChild(document.createTextNode(part));
      }
    }
    return frag;
  }

  function renderMarkdownSafe(md) {
    const doc = el("div", { class: "md-doc" });
    const lines = String(md || "").replace(/\r\n/g, "\n").split("\n");
    let ul = null;
    const flushList = () => {
      if (ul) {
        doc.appendChild(ul);
        ul = null;
      }
    };
    for (const raw of lines) {
      const trimmed = raw.trim();
      if (!trimmed) {
        flushList();
        continue;
      }
      if (trimmed.startsWith("### ")) {
        flushList();
        doc.appendChild(el("h4", { text: trimmed.slice(4) }));
      } else if (trimmed.startsWith("## ") || trimmed.startsWith("# ")) {
        flushList();
        doc.appendChild(el("h3", { text: trimmed.replace(/^#+\s+/, "") }));
      } else if (trimmed.startsWith("- ") || trimmed.startsWith("* ")) {
        if (!ul) ul = el("ul");
        const li = el("li");
        li.appendChild(renderInlineMarkdown(trimmed.slice(2)));
        ul.appendChild(li);
      } else {
        flushList();
        const p = el("p");
        p.appendChild(renderInlineMarkdown(trimmed));
        doc.appendChild(p);
      }
    }
    flushList();
    return doc;
  }

  async function downloadFileBlob(filePath, fileName) {
    const res = await fetchFileResponse(filePath);
    const blob = await res.blob();
    const url = URL.createObjectURL(blob);
    const a = el("a", { href: url, download: fileName });
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 10000);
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
    hideBundleActions();
    const pane = $("preview-pane");
    clear(pane);
    try {
      const resp = await apiFetch(`/api/v1/reports/files/${encodeURIComponent(fileName)}`);
      if (seq !== state.inspectorSeq) return;
      const text = await resp.text();
      if (seq !== state.inspectorSeq) return;
      pane.appendChild(el("div", { class: "preview-toolbar" }, [
        el("span", { class: "muted small", text: fileName }),
        el("div", { class: "btn-group" }, [
          el("button", { class: "btn btn-sm", type: "button", text: "Copy Report", onclick: () => copyWithToast(text, "report") }),
          el("button", { class: "btn btn-sm", type: "button", text: "Download", onclick: () => downloadFileBlob(`/api/v1/reports/files/${encodeURIComponent(fileName)}`, fileName) }),
        ]),
      ]));
      pane.appendChild(renderMarkdownSafe(text));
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
      hideBundleActions();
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
        pane.appendChild(el("div", { class: "preview-toolbar" }, [
          el("span", { class: "muted small", text: file }),
          el("div", { class: "btn-group" }, [
            el("button", { class: "btn btn-sm", type: "button", text: "Open in Tab", onclick: () => openFileBlob(path) }),
            el("button", { class: "btn btn-sm", type: "button", text: "Download", onclick: () => downloadFileBlob(path, `${slug}-${file}`) }),
          ]),
        ]));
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
        pane.appendChild(el("div", { class: "preview-toolbar" }, [
          el("span", { class: "muted small", text: file }),
          el("div", { class: "btn-group" }, [
            el("button", { class: "btn btn-sm", type: "button", text: "Open in Tab", onclick: () => openFileBlob(path) }),
            el("button", { class: "btn btn-sm", type: "button", text: "Download", onclick: () => downloadFileBlob(path, `${slug}-${file}`) }),
          ]),
        ]));
        const frameAttrs = { class: "preview-frame", src, title: "Cover Letter Preview" };
        if (file.endsWith(".html")) frameAttrs.sandbox = "";
        pane.appendChild(el("iframe", frameAttrs));
      } else if (state.previewTab === "answers") {
        const ta = el("textarea", { id: "answers-editor", class: "textarea", rows: 16 });
        ta.value = d.answers_md || "";
        state.answersDirty = false;
        const dirtyBadge = el("span", { class: "badge warn hidden", text: "Unsaved" });
        ta.addEventListener("input", () => {
          state.answersDirty = true;
          dirtyBadge.classList.remove("hidden");
        });
        const learnOut = el("div", { class: "output-box muted small", text: "Edit answers above and click Save & Learn to feed your edits back into the self-improving Humanizer." });
        pane.appendChild(ta);
        pane.appendChild(el("div", { class: "inline-row space-between" }, [
          dirtyBadge,
          el("button", {
            id: "btn-save-answers",
            class: "btn btn-primary",
            text: "Save & Learn",
            onclick: uiAction(async () => {
              const res = await apiFetch(`/api/v1/applications/${encodeURIComponent(slug)}/answers`, {
                method: "POST",
                json: { text: ta.value, model: "" },
              });
              d.answers_md = ta.value;
              state.answersDirty = false;
              dirtyBadge.classList.add("hidden");
              const pats = res.learned_patterns || [];
              learnOut.textContent = pats.length
                ? `Saved. Humanizer learned ${pats.length} pattern(s): ${pats.map((p) => p.pattern || p.Pattern || p).join(", ")}`
                : "Saved. No new AI tells detected in your edit.";
              toast(pats.length ? `Saved — learned ${pats.length} new style rule(s)` : "Answers saved");
            }),
          }),
        ]));
        pane.appendChild(learnOut);
      } else if (state.previewTab === "notes") {
        const notesText = d.notes_md || "";
        if (!notesText) {
          pane.appendChild(el("div", { class: "muted", text: "No notes.md present." }));
        } else {
          pane.appendChild(el("div", { class: "preview-toolbar" }, [
            el("span", { class: "muted small", text: "notes.md" }),
            el("button", { class: "btn btn-sm", type: "button", text: "Copy Notes", onclick: () => copyWithToast(notesText, "notes") }),
          ]));
          pane.appendChild(renderMarkdownSafe(notesText));
        }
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
          pane.appendChild(el("div", { class: "output-box", text: JSON.stringify({ ats_score: a.ats_score, pdf: a.pdf, humanizer: a.humanizer, issues: a.issues, links: a.links, provenance: a.provenance }, null, 2) }));
        } else {
          if ((a.issues || []).length) {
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
          if ((a.links || []).length) {
            pane.appendChild(el("details", { class: "raw-json-toggle" }, [
              el("summary", { text: `Link Checks (${a.links.length})` }),
              el("div", { class: "stack-list" }, a.links.map((lk) => el("div", {
                class: "small",
                text: `${lk.ok ? "OK" : "FAIL"} ${lk.url || ""}${lk.status ? " (" + lk.status + ")" : ""}${lk.error ? " — " + lk.error : ""}`,
              }))),
            ]));
          }
          if ((a.provenance || []).length) {
            pane.appendChild(el("details", { class: "raw-json-toggle" }, [
              el("summary", { text: `Provenance Refs (${a.provenance.length})` }),
              el("div", { class: "stack-list" }, a.provenance.slice(0, 40).map((pv) => el("div", {
                class: "small muted",
                text: typeof pv === "string" ? pv : `${pv.ref || pv.kb_ref || ""} → ${pv.file || pv.source || ""}`,
              }))),
            ]));
          }
        }
      } else if (state.previewTab === "handoff") {
        const files = s.files || [];
        if (files.length) {
          pane.appendChild(el("div", { class: "inline-row space-between wrap" }, [
            el("div", { class: "chip-wrap" }, files.map((fn) => {
              const filePath = `/api/v1/applications/${encodeURIComponent(slug)}/files/${fn}`;
              return el("button", {
                class: "chip chip-btn",
                type: "button",
                text: fn,
                onclick: () => openFileBlob(filePath),
              });
            })),
            el("button", {
              class: "btn btn-sm",
              type: "button",
              text: "Copy Slug",
              onclick: () => copyWithToast(slug, "bundle slug"),
            }),
          ]));
        }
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
    const seq = ++state.logsRunsSeq;
    $("logs-runs-heading").textContent = `Runs (${category})`;
    const res = await apiFetch("/api/v1/logs/runs", { params: { category, limit: 50 } });
    if (seq !== state.logsRunsSeq) return;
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
    const seq = ++state.logsDetailSeq;
    const res = await apiFetch(`/api/v1/logs/runs/${encodeURIComponent(runID)}`, {
      params: {
        level: state.logsLevel,
        stage: state.logsStage,
        q: state.logsQuery,
        limit: 500,
      },
    });
    if (seq !== state.logsDetailSeq) return;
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
          const det = el("details", { class: "log-entry-fields" }, [
            el("summary", { class: "muted small", text: "fields" }),
            el("pre", { text: JSON.stringify(e.fields, null, 2) }),
          ]);
          if (state.logsFieldsExpanded) det.open = true;
          children.push(det);
        }
        list.appendChild(el("div", { class: `log-entry level-${lvl}` }, children));
      }
    }
    const isRunning = meta.status === "running";
    $("logs-live-pill")?.classList.toggle("hidden", !isRunning);
    if (isRunning && state.view === "logs" && state.logsRunID === runID) {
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
          onclick: () => copyWithToast(cmd, "command"),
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
            onclick: () => copyWithToast(c.path, c.path),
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
      switchWorkspaceUser($("user-slug-input").value);
    });
    $("workspace-select")?.addEventListener("change", (e) => {
      const next = e.target.value;
      if (next && next !== state.user) switchWorkspaceUser(next);
    });
    $("btn-new-workspace")?.addEventListener("click", uiAction(async () => {
      const raw = ($("user-slug-input")?.value || "").trim();
      if (!raw) {
        $("user-slug-input")?.focus();
        toast("Enter a new workspace name first", true);
        return;
      }
      const res = await apiFetch("/api/v1/init", { method: "POST", json: { name: raw } });
      await loadWorkspacesList();
      switchWorkspaceUser(res.user_slug || raw);
      toast(`Initialized workspace "${res.user_slug || raw}"`);
    }));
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
        restoreURLHash();
        connectSSE();
        loadWorkspacesList();
        loadAgentModels();
        refreshCurrentView();
      } catch (err) {
        showAuthModal(err.message);
      }
    });

    // Workspace actions
    $("btn-init-ws").addEventListener("click", uiAction(async () => {
      const res = await apiFetch("/api/v1/init", { method: "POST" });
      const s = summarizeKBResult("Workspace Initialized", res);
      renderResultSummary($("kb-lint-output"), s.title, s.chips, s.lines, res, s.tone);
      toast("Workspace initialized");
      await loadWorkspacesList();
      await loadWorkspaceView();
    }));
    $("btn-init-kb").addEventListener("click", uiAction(async () => {
      const res = await apiFetch("/api/v1/kb/init", { method: "POST" });
      const s = summarizeKBResult("KB Starter Templates Created", res);
      renderResultSummary($("kb-lint-output"), s.title, s.chips, s.lines, res, s.tone);
      toast("KB starter templates created");
    }));
    for (const prefix of ["kb", "mine", "discover", "run"]) {
      $(`${prefix}-progress-dismiss`)?.addEventListener("click", () => setInlineProgress(prefix, "", 0, 0, false));
    }
    $("kb-file-close-btn")?.addEventListener("click", closeKBFileModal);
    $("kb-file-modal")?.addEventListener("click", (e) => { if (e.target === $("kb-file-modal")) closeKBFileModal(); });
    $("kb-file-copy-btn")?.addEventListener("click", () => {
      const txt = $("kb-file-modal-content")?.textContent || "";
      if (txt) copyWithToast(txt, $("kb-file-modal-title")?.textContent || "KB file");
    });
    $("job-detail-close-btn")?.addEventListener("click", closeJobDetailModal);
    $("job-detail-modal")?.addEventListener("click", (e) => { if (e.target === $("job-detail-modal")) closeJobDetailModal(); });
    document.querySelectorAll("#questions-filter-group button[data-q-scope]").forEach((btn) => {
      btn.addEventListener("click", uiAction(async () => {
        const next = btn.dataset.qScope || "open";
        if (next === state.questionsScope) return;
        state.questionsScope = next;
        document.querySelectorAll("#questions-filter-group button[data-q-scope]").forEach((b) => b.classList.toggle("active", b.dataset.qScope === next));
        const res = await apiFetch("/api/v1/questions", { params: next === "all" ? { all: "1" } : {} });
        renderQuestionsList(res.questions || []);
      }));
    });
    $("btn-collect-kb").addEventListener("click", uiAction(async () => {
      setInlineProgress("kb", "Starting knowledge base collection...", 0, 100, true, true);
      state.activeOps.add("collect");
      syncOperationButtons();
      try {
        const res = await apiFetch("/api/v1/kb/collect", { method: "POST", json: { async: true } });
        renderResultSummary($("kb-lint-output"), "KB Collection Started", res.started ? ["Running in background"] : [], [], res, "info");
        toast("KB collection started");
      } catch (err) {
        state.activeOps.delete("collect");
        syncOperationButtons();
        setInlineProgress("kb", "", 0, 0, false);
        throw err;
      }
    }));
    $("btn-cancel-collect")?.addEventListener("click", () => {
      setInlineProgress("kb", "Cancelling KB collection...", 0, 0, true, true, "warn");
      cancelOperation("collect", "KB collection");
    });
    $("btn-lint-kb").addEventListener("click", uiAction(async () => {
      const res = await apiFetch("/api/v1/kb/lint");
      const s = summarizeKBResult("KB Lint Report", res);
      renderResultSummary($("kb-lint-output"), s.title, s.chips, s.lines, res, s.tone);
      toast("KB lint complete");
    }));
    $("btn-import-kb").addEventListener("click", uiAction(async () => {
      const res = await apiFetch("/api/v1/kb/import", { method: "POST" });
      const s = summarizeKBResult("KB Import Complete", res);
      renderResultSummary($("kb-lint-output"), s.title, s.chips, s.lines, res, s.tone);
      toast("Imported CSV/JSON files");
      await loadWorkspaceView();
    }));
    $("btn-reset-kb").addEventListener("click", uiAction(async () => {
      if (!window.confirm("Reset compiled KB cache and mining/finalize state? Your markdown files stay intact.")) return;
      const res = await apiFetch("/api/v1/kb/reset", { method: "POST", json: { wipe_kb: false } });
      const s = summarizeKBResult("KB Cache Reset", res);
      renderResultSummary($("kb-lint-output"), s.title, s.chips, s.lines, res, s.tone);
      toast("KB cache reset");
      await loadWorkspaceView();
    }));
    $("btn-wipe-kb")?.addEventListener("click", uiAction(async () => {
      if (!window.confirm(`WIPE all KB documents and caches for workspace "${state.user}"? This cannot be undone.`)) return;
      if (!window.confirm("Final confirmation: permanently delete all uploaded KB files in this workspace?")) return;
      const res = await apiFetch("/api/v1/kb/reset", { method: "POST", json: { wipe_kb: true } });
      const s = summarizeKBResult("KB Wiped & Reset", res);
      renderResultSummary($("kb-lint-output"), s.title, s.chips, s.lines, res, "warn");
      toast("KB wiped and reset");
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
    $("ws-apply-mode")?.addEventListener("change", syncWSFullAutoWarning);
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
      const s = summarizeKBResult("Staged KB Committed", res);
      renderResultSummary($("kb-lint-output"), s.title, s.chips, s.lines, res, s.tone);
      toast("Committed staged KB & collected");
      await loadWorkspaceView();
    }));
    $("btn-zip-upload").addEventListener("click", uiAction(async () => {
      const file = $("kb-zip-file").files[0];
      if (!file) return toast("Select a .zip file first", true);
      const fd = new FormData();
      fd.append("file", file);
      const res = await apiFetch("/api/v1/kb/upload-zip", { method: "POST", body: fd });
      const s = summarizeKBResult("ZIP Uploaded & Collected", res);
      renderResultSummary($("kb-lint-output"), s.title, s.chips, s.lines, res, s.tone);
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
      const r = res.result || res;
      const chips = [];
      if (r.category || res.kind) chips.push(`Category: ${r.category || res.kind}`);
      if (r.target_file || res.target_file) chips.push(r.target_file || res.target_file);
      if (res.kb_synced) chips.push("KB synced");
      if (res.db_synced) chips.push("DB synced");
      const line = r.text || res.summary || "";
      renderResultSummary($("add-fact-result"), "Fact Recorded", chips, line ? [line] : [], res, "ok");
      $("add-fact-text").value = "";
      toast("Fact added");
      await loadWorkspaceView();
    }));
    $("btn-mine-now").addEventListener("click", uiAction(async () => {
      const mineProj = $("mine-opt-projects") ? $("mine-opt-projects").checked : true;
      const mineProb = $("mine-opt-problems") ? $("mine-opt-problems").checked : true;
      if (!mineProj && !mineProb) return toast("Select Projects and/or Problems to mine", true);
      setInlineProgress("mine", "Starting repository mining...", 0, 0, true, true);
      state.activeOps.add("mining");
      syncOperationButtons();
      try {
        const res = await apiFetch("/api/v1/portfolio/mine", { method: "POST", json: { projects: mineProj, problems: mineProb, async: true } });
        renderResultSummary($("mine-result"), "Portfolio Mining Started", res.started ? ["Running in background"] : [], [], res, "info");
        toast("Portfolio mining started");
      } catch (err) {
        state.activeOps.delete("mining");
        syncOperationButtons();
        setInlineProgress("mine", "", 0, 0, false);
        throw err;
      }
    }));
    $("btn-cancel-mine")?.addEventListener("click", () => {
      setInlineProgress("mine", "Cancelling mining...", 0, 0, true, true, "warn");
      cancelOperation("mining,portfolio_mine", "portfolio mining");
    });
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
      const ctrl = new AbortController();
      state.opAborts.set("providers_test", ctrl);
      state.activeOps.add("providers_test");
      syncOperationButtons();
      try {
        const res = await apiFetch("/api/v1/providers/test", { method: "POST", signal: ctrl.signal });
        renderProvidersResult("Provider Health Check", res, "test");
      } finally {
        state.opAborts.delete("providers_test");
        state.activeOps.delete("providers_test");
        syncOperationButtons();
      }
    }));
    $("btn-bench-providers").addEventListener("click", uiAction(async () => {
      const ctrl = new AbortController();
      state.opAborts.set("providers_bench", ctrl);
      state.activeOps.add("providers_bench");
      syncOperationButtons();
      try {
        const res = await apiFetch("/api/v1/providers/bench", { method: "POST", signal: ctrl.signal });
        renderProvidersResult("Provider Benchmark Suite", res, "bench");
      } finally {
        state.opAborts.delete("providers_bench");
        state.activeOps.delete("providers_bench");
        syncOperationButtons();
      }
    }));
    $("btn-cancel-providers")?.addEventListener("click", () => cancelOperation("providers_test,providers_bench", "provider check"));
    $("btn-reset-quotas")?.addEventListener("click", uiAction(async () => {
      await apiFetch("/api/v1/providers/reset-quota", { method: "POST", json: { provider: "" } });
      toast("Cleared AI provider cooldowns and disable flags");
      await loadWorkspaceView();
      loadAgentModels();
    }));
    $("kb-files-search")?.addEventListener("input", () => renderKBFiles(state.allKBFiles));
    $("sources-search")?.addEventListener("input", renderSourcesTable);
    $("sources-status-filter")?.addEventListener("change", renderSourcesTable);
    $("btn-sources-more")?.addEventListener("click", () => {
      state.sourcesPageSize += 40;
      renderSourcesTable();
    });
    $("job-sort-select")?.addEventListener("change", renderJobsTable);
    $("btn-jobs-more")?.addEventListener("click", () => {
      state.jobsPageSize += 40;
      renderJobsTable();
    });
    $("bundles-search")?.addEventListener("input", renderBundlesList);
    $("ws-settings-form")?.addEventListener("input", () => {
      state.settingsDirty = true;
      $("ws-settings-dirty")?.classList.remove("hidden");
    });
    $("ws-settings-form")?.addEventListener("change", () => {
      state.settingsDirty = true;
      $("ws-settings-dirty")?.classList.remove("hidden");
    });
    $("btn-cancel-run")?.addEventListener("click", uiAction(async () => {
      const res = await apiFetch("/api/v1/run/cancel", { method: "POST" });
      state.activeRun = false;
      state.activeOps.delete("run");
      syncOperationButtons();
      setInlineProgress("run", res.cancelled ? "Batch run cancelled" : "", 0, 0, Boolean(res.cancelled), false, "warn");
      toast(res.cancelled ? "Batch run cancelled" : "No active run to cancel", !res.cancelled);
    }));
    const bindEnter = (inputId, actionId) => {
      $(inputId)?.addEventListener("keydown", (e) => {
        if (e.key === "Enter") {
          e.preventDefault();
          $(actionId)?.click();
        }
      });
    };
    bindEnter("user-slug-input", "user-apply-btn");
    bindEnter("add-source-url", "btn-add-source");
    bindEnter("single-job-url", "btn-process-single-job");
    bindEnter("osint-company-input", "btn-research-company");
    bindEnter("form-inspect-url", "btn-inspect-form");
    bindEnter("job-filter-query", "btn-filter-jobs");
    bindEnter("auth-token-input", "auth-token-submit");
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
      const mode = $("db-import-mode").value;
      if (mode === "replace" && !window.confirm("REPLACE mode overwrites all existing data for this workspace. Are you sure you want to continue?")) {
        return;
      }
      const fd = new FormData();
      fd.append("file", file);
      const res = await apiFetch("/api/v1/db/import", {
        method: "POST",
        params: { format: $("db-import-format").value, mode },
        body: fd,
      });
      const chips = [`Mode: ${$("db-import-mode").value}`, `Format: ${$("db-import-format").value}`];
      const loaded = res.rows_loaded && typeof res.rows_loaded === "object" ? res.rows_loaded : null;
      if (loaded) {
        const tblCount = Object.keys(loaded).length;
        const rowCount = Object.values(loaded).reduce((acc, v) => acc + (Number(v) || 0), 0);
        chips.push(`${tblCount} tables`, `${rowCount} rows`);
      } else {
        if (typeof res.tables_imported === "number") chips.push(`${res.tables_imported} tables`);
        if (typeof res.rows_imported === "number") chips.push(`${res.rows_imported} rows`);
      }
      renderResultSummary($("db-backup-output"), "Database Import Complete", chips, [], res, "ok");
      $("db-import-file").value = "";
      toast("DB import complete");
    }));

    // Discover actions
    const runDiscoverAction = async (path, json, msg) => {
      const res = await apiFetch(path, { method: "POST", json });
      renderDiscoverActionResult(msg, res);
      toast(msg);
      await loadDiscoverView();
    };
    $("btn-run-discover").addEventListener("click", uiAction(async () => {
      setDiscoverLogOpen(true);
      setInlineProgress("discover", "Starting discovery...", 0, 0, true, true);
      state.activeOps.add("discover");
      syncOperationButtons();
      try {
        const force = $("discover-force-poll")?.checked || false;
        const res = await apiFetch("/api/v1/discover", { method: "POST", json: { force, async: true } });
        renderDiscoverActionResult(force ? "Force Discovery Started" : "Discovery Started", res);
        toast(force ? "Force discovery started" : "Discovery started");
      } catch (err) {
        state.activeOps.delete("discover");
        syncOperationButtons();
        setInlineProgress("discover", "", 0, 0, false);
        throw err;
      }
    }));
    $("btn-run-discover-web").addEventListener("click", uiAction(async () => {
      setDiscoverLogOpen(true);
      setInlineProgress("discover", "Starting web source discovery...", 0, 0, true, true);
      state.activeOps.add("discover_web");
      syncOperationButtons();
      try {
        const rawQueries = ($("discover-web-queries")?.value || "").split(",").map((s) => s.trim()).filter(Boolean);
        const pruneOnly = Boolean($("discover-web-prune-only")?.checked);
        const payload = { force: true, async: true, prune_only: pruneOnly };
        if (rawQueries.length) payload.queries = rawQueries;
        const res = await apiFetch("/api/v1/sources/discover-web", { method: "POST", json: payload });
        renderDiscoverActionResult(pruneOnly ? "Dead-Source Pruning Started" : "Web Source Discovery Started", res);
        toast(pruneOnly ? "Dead-source pruning started" : "Web source discovery started");
      } catch (err) {
        state.activeOps.delete("discover_web");
        syncOperationButtons();
        setInlineProgress("discover", "", 0, 0, false);
        throw err;
      }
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
      setDiscoverLogOpen(true);
      setInlineProgress("discover", "Starting evaluation...", 0, 0, true, true);
      state.activeOps.add("evaluate");
      syncOperationButtons();
      try {
        const lim = Number($("evaluate-limit-input")?.value || 0);
        const payload = { async: true };
        if (Number.isFinite(lim) && lim > 0) payload.limit = Math.floor(lim);
        const res = await apiFetch("/api/v1/evaluate", { method: "POST", json: payload });
        renderDiscoverActionResult("Evaluation Started", res);
        toast("Evaluation started");
      } catch (err) {
        state.activeOps.delete("evaluate");
        syncOperationButtons();
        setInlineProgress("discover", "", 0, 0, false);
        throw err;
      }
    }));
    $("btn-cancel-discover")?.addEventListener("click", () => {
      setInlineProgress("discover", "Cancelling discovery...", 0, 0, true, true, "warn");
      cancelOperation("discover,discover_web,evaluate", "discovery");
    });
    $("btn-discover-log-toggle").addEventListener("click", () => setDiscoverLogOpen(state.discoverLogCollapsed));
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
      const ctrl = new AbortController();
      state.opAborts.set("research", ctrl);
      state.activeOps.add("research");
      syncOperationButtons();
      try {
        const res = await apiFetch("/api/v1/research", {
          method: "POST",
          json: {
            company,
            force_refresh: $("osint-force-refresh").checked,
            ambiguous_elig: Boolean($("osint-ambiguous-elig")?.checked),
          },
          signal: ctrl.signal,
        });
        renderResearchResult(res);
        toast(`Researched ${company}`);
      } finally {
        state.opAborts.delete("research");
        state.activeOps.delete("research");
        syncOperationButtons();
      }
    }));
    $("btn-inspect-form").addEventListener("click", uiAction(async () => {
      const url = $("form-inspect-url").value.trim();
      if (!url) return toast("Enter a form URL", true);
      const ctrl = new AbortController();
      state.opAborts.set("form_inspect", ctrl);
      state.activeOps.add("form_inspect");
      syncOperationButtons();
      try {
        const res = await apiFetch("/api/v1/form/inspect", {
          method: "POST",
          json: {
            url,
            canary_only: $("form-canary-only").checked,
            no_browser: Boolean($("form-no-browser")?.checked),
            force_refresh: Boolean($("form-force-refresh")?.checked),
          },
          signal: ctrl.signal,
        });
        renderFormInspectResult(res);
        toast("Form inspected");
      } finally {
        state.opAborts.delete("form_inspect");
        state.activeOps.delete("form_inspect");
        syncOperationButtons();
      }
    }));
    $("btn-cancel-inspector")?.addEventListener("click", () => cancelOperation("research,form_inspect", "inspection"));
    $("btn-process-single-job").addEventListener("click", uiAction(async () => {
      const url = $("single-job-url").value.trim();
      if (!url) {
        toast("Enter a job URL", true);
        return;
      }
      const ctrl = new AbortController();
      state.opAborts.set("job", ctrl);
      state.activeOps.add("job");
      syncOperationButtons();
      try {
        const res = await apiFetch("/api/v1/job", {
          method: "POST",
          json: {
            url,
            deterministic: $("single-job-deterministic").checked,
            offline_links: $("single-job-offline").checked,
          },
          signal: ctrl.signal,
        });
        renderDiscoverActionResult("Single job bundle ready", res);
        toast("Single job bundle ready");
        await loadDiscoverView();
      } finally {
        state.opAborts.delete("job");
        state.activeOps.delete("job");
        syncOperationButtons();
      }
    }));
    $("btn-cancel-single-job")?.addEventListener("click", () => cancelOperation("job", "single job processing"));
    $("btn-add-source").addEventListener("click", uiAction(async () => {
      const url = $("add-source-url").value.trim();
      if (!url) return;
      await apiFetch("/api/v1/sources", { method: "POST", json: { url, adapter: $("add-source-adapter").value.trim() } });
      $("add-source-url").value = "";
      toast("Source added");
      await loadDiscoverView();
    }));
    $("btn-filter-jobs").addEventListener("click", uiAction(loadDiscoverView));
    $("btn-clear-job-filters")?.addEventListener("click", uiAction(async () => {
      $("job-filter-query").value = "";
      $("job-filter-elig").value = "";
      $("job-filter-minscore").value = "";
      $("job-filter-scam").checked = false;
      $("job-filter-agency").checked = false;
      await loadDiscoverView();
    }));

    // Run & deliverables actions
    $("btn-enable-full-auto-ws")?.addEventListener("click", uiAction(async () => {
      const res = await apiFetch("/api/v1/workspace/settings", {
        method: "PUT",
        json: { apply_mode: "full_auto" },
      });
      renderWorkspaceSettings(res.settings || {});
      syncRunApplyModeHint();
      toast("Enabled full_auto in Workspace Settings");
    }));
    $("btn-sse-collapse").addEventListener("click", () => {
      state.sseCollapsed = !state.sseCollapsed;
      $("sse-log").classList.toggle("hidden", state.sseCollapsed);
      $("sse-filter-chips")?.classList.toggle("hidden", state.sseCollapsed);
      $("btn-sse-clear")?.classList.toggle("hidden", state.sseCollapsed);
      $("btn-sse-collapse").setAttribute("aria-expanded", String(!state.sseCollapsed));
      if (!state.sseCollapsed) {
        state.sseUnread = 0;
        $("sse-unread-badge").classList.add("hidden");
      }
    });
    $("run-apply-mode").addEventListener("change", syncRunApplyModeHint);
    $("btn-start-run").addEventListener("click", uiAction(async () => {
      setInlineProgress("run", "Starting batch run...", 0, 0, true, true);
      state.activeRun = true;
      state.activeOps.add("run");
      syncOperationButtons();
      try {
        const res = await apiFetch("/api/v1/run", {
          method: "POST",
          json: { apply_mode: $("run-apply-mode").value, unattended: true, async: true },
        });
        toast("Run started (" + res.apply_mode + ")");
      } catch (err) {
        state.activeRun = false;
        state.activeOps.delete("run");
        syncOperationButtons();
        setInlineProgress("run", "", 0, 0, false);
        throw err;
      }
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
      state.sseUnread = 0;
      $("sse-unread-badge")?.classList.add("hidden");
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
        if (nextBucket !== state.bucket && !confirmDiscardUnsaved("bundle")) return;
        if (nextBucket !== state.bucket) resetInspector();
        state.bucket = nextBucket;
        document.querySelectorAll("#bucket-tabs button").forEach((x) => x.classList.toggle("active", x === b));
        saveURLHash();
        loadDeliverablesView().catch((err) => {
          if (err.message !== "Unauthorized") toast(err.message, true);
        });
      });
    });
    document.querySelectorAll("#preview-tabs button").forEach((b) => {
      b.addEventListener("click", () => {
        if (b.dataset.tab !== state.previewTab && !confirmDiscardUnsaved("bundle")) return;
        state.previewTab = b.dataset.tab;
        saveURLHash();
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
      if (!window.confirm(`Decline bundle "${state.selectedSlug}"?`)) return;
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
      if (!window.confirm(`Archive bundle "${state.selectedSlug}"?`)) return;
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
    if ($("agent-backdrop")) {
      $("agent-backdrop").addEventListener("click", () => setAgentRailCollapsed(true));
    }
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
      applyAgentModalFilter();
    });
    $("btn-agent-stop")?.addEventListener("click", uiAction(async () => {
      for (const ctrl of state.opAborts.values()) ctrl.abort();
      state.opAborts.clear();
      state.activeOps.clear();
      state.activeRun = false;
      state.agentRunningCount = 0;
      for (const key of state.agentCardOrder) {
        const entry = state.agentCards.get(key);
        if (entry && entry.card && entry.card.classList.contains("running")) {
          entry.card.className = "agent-card";
          entry.badge.className = "badge warn";
          entry.badge.textContent = "stopped";
        }
      }
      applyAgentModalFilter();
      updateAgentStatusUI("stopped", false, false);
      try {
        await apiFetch("/api/v1/agent/stop", { method: "POST" });
      } catch {}
      toast("Stopped active agent operations");
    }));
    document.querySelectorAll("#agent-filter-tabs button[data-agent-tab]").forEach((btn) => {
      btn.addEventListener("click", () => {
        state.agentModalTab = btn.dataset.agentTab || "all";
        applyAgentModalFilter();
      });
    });
    document.querySelectorAll("#agent-scope-group button[data-scope]").forEach((btn) => {
      btn.addEventListener("click", uiAction(async () => {
        const nextScope = btn.dataset.scope;
        if (nextScope === state.modelScope) return;
        const res = await apiFetch("/api/v1/providers/select", {
          method: "POST",
          json: { model_scope: nextScope },
        });
        state.modelScope = res.model_scope || nextScope;
        if ($("ws-model-scope")) $("ws-model-scope").value = state.modelScope;
        syncAgentRoutingControls(res.ai_mode, res.pinned_model);
        toast(`Agent scope: ${state.modelScope === "free" ? "Free Only" : "All Models"}`);
        loadAgentModels();
      }));
    });
    document.querySelectorAll("#agent-exec-group button[data-exec]").forEach((btn) => {
      btn.addEventListener("click", uiAction(async () => {
        const nextExec = btn.dataset.exec;
        if (nextExec === state.executionMode) return;
        const res = await apiFetch("/api/v1/providers/select", {
          method: "POST",
          json: { execution_mode: nextExec, batch_size: Number($("agent-batch-size")?.value || state.batchSize || 3) },
        });
        state.executionMode = res.execution_mode || nextExec;
        state.batchSize = res.batch_size || state.batchSize;
        if ($("ws-exec-mode")) $("ws-exec-mode").value = state.executionMode;
        if ($("ws-batch-size")) $("ws-batch-size").value = String(state.batchSize);
        syncAgentRoutingControls(res.ai_mode, res.pinned_model);
        toast(`Execution mode: ${state.executionMode}${state.executionMode === "batch" ? ` (${state.batchSize} models)` : ""}`);
      }));
    });
    $("agent-batch-size")?.addEventListener("change", uiAction(async (e) => {
      const nextSize = Number(e.target.value || 3);
      const res = await apiFetch("/api/v1/providers/select", {
        method: "POST",
        json: { execution_mode: "batch", batch_size: nextSize },
      });
      state.executionMode = res.execution_mode || "batch";
      state.batchSize = res.batch_size || nextSize;
      if ($("ws-batch-size")) $("ws-batch-size").value = String(state.batchSize);
      syncAgentRoutingControls(res.ai_mode, res.pinned_model);
      toast(`Batch size set to ${state.batchSize} models`);
    }));
    $("btn-agent-apply-model").addEventListener("click", uiAction(async () => {
      const mode = $("agent-mode-select").value;
      const pinned = $("agent-model-select").value.trim();
      const keepCheap = $("agent-keep-cheap").checked;
      if (mode === "pinned" && !pinned) {
        throw new Error("Pick a model before applying pinned mode");
      }
      const res = await apiFetch("/api/v1/providers/select", {
        method: "POST",
        json: {
          mode,
          pinned_model: mode === "pinned" ? pinned : "",
          force_cheap_for_trivial: keepCheap,
          model_scope: state.modelScope || "free",
          execution_mode: state.executionMode || "single",
          batch_size: Number(state.batchSize || 3),
        },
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
      if (state.logsSearchTimer) clearTimeout(state.logsSearchTimer);
      state.logsSearchTimer = setTimeout(() => {
        state.logsSearchTimer = null;
        if (state.logsRunID) loadLogRunDetail(state.logsRunID).catch(() => {});
      }, 220);
    });
    $("btn-logs-toggle-fields")?.addEventListener("click", () => {
      state.logsFieldsExpanded = !state.logsFieldsExpanded;
      $("btn-logs-toggle-fields").textContent = state.logsFieldsExpanded ? "Collapse Fields" : "Expand Fields";
      document.querySelectorAll("#logs-entries-list details.log-entry-fields").forEach((d) => {
        d.open = state.logsFieldsExpanded;
      });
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

    // Command palette (Ctrl+K / Cmd+K)
    const paletteCommands = [
      { label: "View: Workspace & KB", run: () => switchView("workspace") },
      { label: "View: Discover & Jobs", run: () => switchView("discover") },
      { label: "View: Run & Deliverables", run: () => switchView("deliverables") },
      { label: "View: Process Logs", run: () => switchView("logs") },
      { label: "View: Help & CLI Catalog", run: () => switchView("help") },
      { label: "Tab: KB & Uploads", run: () => { switchView("workspace"); switchWorkspaceTab("kb"); } },
      { label: "Tab: Identity & Memory", run: () => { switchView("workspace"); switchWorkspaceTab("identity"); } },
      { label: "Tab: Projects & Problems", run: () => { switchView("workspace"); switchWorkspaceTab("portfolio"); } },
      { label: "Tab: AI & Settings", run: () => { switchView("workspace"); switchWorkspaceTab("ai"); } },
      { label: "Tab: DB Backup", run: () => { switchView("workspace"); switchWorkspaceTab("backup"); } },
      { label: "Action: Collect KB", run: () => { switchView("workspace"); $("btn-collect-kb")?.click(); } },
      { label: "Action: Run Discovery", run: () => { switchView("discover"); $("btn-run-discover")?.click(); } },
      { label: "Action: Evaluate Jobs", run: () => { switchView("discover"); $("btn-run-evaluate")?.click(); } },
      { label: "Action: Mine Portfolio", run: () => { switchView("workspace"); switchWorkspaceTab("portfolio"); $("btn-mine-now")?.click(); } },
      { label: "Action: Start Batch Run", run: () => { switchView("deliverables"); $("btn-start-run")?.click(); } },
      { label: "Action: Cancel Active Run", run: () => $("btn-cancel-run")?.click() },
      { label: "Action: Reset AI Quotas", run: () => $("btn-reset-quotas")?.click() },
      { label: "UI: Toggle Agent Sidebar", run: () => setAgentRailCollapsed(document.documentElement.getAttribute("data-agent-rail") !== "collapsed") },
      { label: "UI: Toggle Light / Dark Theme", run: () => applyTheme(currentTheme() === "dark" ? "light" : "dark") },
    ];
    const renderCmdPalette = () => {
      const list = $("cmd-palette-list");
      const q = ($("cmd-palette-input")?.value || "").trim().toLowerCase();
      if (!list) return;
      clear(list);
      const matches = paletteCommands.filter((c) => !q || c.label.toLowerCase().includes(q));
      if (!matches.length) {
        state.paletteIndex = 0;
        list.appendChild(el("div", { class: "muted small", text: "No matching commands." }));
        return;
      }
      if (state.paletteIndex >= matches.length) state.paletteIndex = 0;
      if (state.paletteIndex < 0) state.paletteIndex = matches.length - 1;
      matches.forEach((item, idx) => {
        list.appendChild(el("button", {
          class: "cmd-palette-item" + (idx === state.paletteIndex ? " active" : ""),
          type: "button",
          text: item.label,
          onclick: () => {
            closeCmdPalette();
            item.run();
          },
        }));
      });
    };
    const openCmdPalette = () => {
      state.lastFocusEl = document.activeElement;
      state.paletteIndex = 0;
      $("cmd-palette-modal")?.classList.remove("hidden");
      const inp = $("cmd-palette-input");
      if (inp) { inp.value = ""; inp.focus(); }
      renderCmdPalette();
    };
    const closeCmdPalette = () => {
      $("cmd-palette-modal")?.classList.add("hidden");
      if (state.lastFocusEl && typeof state.lastFocusEl.focus === "function") {
        try { state.lastFocusEl.focus(); } catch {}
        state.lastFocusEl = null;
      }
    };
    $("cmd-palette-btn")?.addEventListener("click", openCmdPalette);
    $("cmd-palette-close")?.addEventListener("click", closeCmdPalette);
    $("cmd-palette-modal")?.addEventListener("click", (e) => { if (e.target === $("cmd-palette-modal")) closeCmdPalette(); });
    $("cmd-palette-input")?.addEventListener("input", () => {
      state.paletteIndex = 0;
      renderCmdPalette();
    });
    $("cmd-palette-input")?.addEventListener("keydown", (e) => {
      if (e.key === "ArrowDown") {
        e.preventDefault();
        state.paletteIndex += 1;
        renderCmdPalette();
        return;
      }
      if (e.key === "ArrowUp") {
        e.preventDefault();
        state.paletteIndex -= 1;
        renderCmdPalette();
        return;
      }
      if (e.key === "Enter") {
        const items = $("cmd-palette-list")?.querySelectorAll(".cmd-palette-item");
        const target = items && items[state.paletteIndex] ? items[state.paletteIndex] : items?.[0];
        if (target) { e.preventDefault(); target.click(); }
      }
    });

    // Safe global keyboard shortcuts (ignored when typing in inputs/editors)
    document.addEventListener("keydown", (e) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        if ($("cmd-palette-modal")?.classList.contains("hidden")) openCmdPalette();
        else closeCmdPalette();
        return;
      }
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "s") {
        if (state.view === "deliverables" && state.previewTab === "answers" && $("btn-save-answers")) {
          e.preventDefault();
          $("btn-save-answers").click();
          return;
        }
        if (state.view === "workspace" && state.wsTab === "ai" && $("btn-save-ws-settings")) {
          e.preventDefault();
          $("btn-save-ws-settings").click();
          return;
        }
      }
      if (e.key === "Escape") {
        $("customize-modal").classList.add("hidden");
        if (!$("kb-file-modal")?.classList.contains("hidden")) closeKBFileModal();
        if (!$("job-detail-modal")?.classList.contains("hidden")) closeJobDetailModal();
        if (!$("cmd-palette-modal")?.classList.contains("hidden")) closeCmdPalette();
        if (state.agentPoppedOut) closeAgentModal(true);
        else if (window.innerWidth <= 1200 && document.documentElement.getAttribute("data-agent-rail") === "expanded") {
          setAgentRailCollapsed(true);
        }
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
    initCollapsibleCards();
    bindEvents();
    try {
      const resp = await fetch("/api/v1/health", { headers: authHeaders() });
      if (!resp.ok) throw new Error(`Health check failed (${resp.status})`);
      const h = await resp.json();
      state.health = {
        allow_full_auto: Boolean(h.allow_full_auto),
        is_loopback: h.is_loopback !== false,
        log_level: h.log_level || "info",
      };
      state.activeRun = Boolean(h.active_run);
      state.activeOps.clear();
      if (state.activeRun) state.activeOps.add("run");
      for (const op of (h.active_operations || [])) {
        if (op && (op.operation || op.stage)) state.activeOps.add(op.operation || op.stage);
      }
      syncOperationButtons();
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
      restoreURLHash();
      switchWorkspaceTab(state.wsTab, true);
      if (state.view !== "workspace") {
        try {
          const wsRes = await apiFetch("/api/v1/workspace/settings");
          const ws = wsRes?.settings || {};
          if (ws.apply_mode) state.wsApplyMode = ws.apply_mode;
          if (ws.model_scope) state.modelScope = ws.model_scope === "all" ? "all" : "free";
          if (ws.execution_mode) state.executionMode = ws.execution_mode === "batch" ? "batch" : "single";
          if (ws.batch_size) state.batchSize = Math.min(5, Math.max(2, Number(ws.batch_size) || 3));
          syncAgentRoutingControls(ws.ai_mode || "auto", ws.pinned_model || "");
          syncRunApplyModeHint();
        } catch {}
      }
      switchView(state.view, true);
      connectSSE();
      loadWorkspacesList();
      loadAgentModels();
    } catch (err) {
      toast("Failed to connect to server: " + err.message, true);
    }
  }

  document.addEventListener("DOMContentLoaded", boot);
})();
