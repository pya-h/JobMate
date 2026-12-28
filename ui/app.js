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

  function currentTheme() {
    return document.documentElement.getAttribute("data-theme") === "dark" ? "dark" : "light";
  }

  function applyTheme(theme, persist = true) {
    document.documentElement.setAttribute("data-theme", theme);
    if (persist) {
      try { localStorage.setItem(THEME_KEY, theme); } catch {}
    }
    const btn = $("theme-toggle-btn");
    if (btn) {
      const next = theme === "dark" ? "light" : "dark";
      btn.setAttribute("aria-label", `Switch to ${next} theme`);
      btn.title = `Switch to ${next} theme`;
    }
  }

  function initTheme() {
    applyTheme(currentTheme(), false);
    const btn = $("theme-toggle-btn");
    if (btn) btn.addEventListener("click", () => applyTheme(currentTheme() === "dark" ? "light" : "dark"));
    if (window.matchMedia) {
      const mq = window.matchMedia("(prefers-color-scheme: dark)");
      const followSystem = (e) => {
        let saved = null;
        try { saved = localStorage.getItem(THEME_KEY); } catch {}
        if (!saved) applyTheme(e.matches ? "dark" : "light", false);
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
      else if (state.view === "help") await loadHelpView();
    } catch (err) {
      if (err.message !== "Unauthorized") toast(err.message, true);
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

  function appendSSELog(ev) {
    const box = $("sse-log");
    const ts = ev.timestamp ? new Date(ev.timestamp).toLocaleTimeString() : "";
    const line = `[${ts}] [${ev.kind || "event"}${ev.stage ? ":" + ev.stage : ""}] ${ev.message || ""}\n`;
    if (box.textContent === "Waiting for pipeline events...") box.textContent = "";
    box.textContent += line;
    box.scrollTop = box.scrollHeight;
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
    ]).catch((err) => {
      if (state.user !== user || seq !== state.workspaceSeq) return null;
      throw err;
    });
    if (!results || state.user !== user || seq !== state.workspaceSeq) return;
    const [status, staged, questions, projects, problems, providers] = results;
    renderIdentitySummary().catch(() => {});
    loadWorkspaceSettings();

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

    const counts = el("div", { class: "inline-row" }, [
      el("span", { class: "badge info", text: `${sum.skills_count || 0} skills` }),
      el("span", { class: "badge info", text: `${sum.experience_count || 0} experiences` }),
      el("span", { class: "badge info", text: `${sum.education_count || 0} education` }),
      el("span", { class: "badge info", text: `${sum.proud_projects_count || 0} proud projects` }),
      el("span", { class: "badge info", text: `${sum.solved_problems_count || 0} problems` }),
    ]);
    box.appendChild(counts);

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

  function renderWorkspaceSettings(s) {
    $("ws-apply-mode").value = s.apply_mode ?? "prepare_only";
    $("ws-cover-letter-policy").value = s.cover_letter_policy ?? "when_asked_or_unknown";
    $("ws-ai-mode").value = s.ai_mode ?? "auto";
    setInputValue("ws-pinned-model", s.pinned_model);
    setInputValue("ws-max-candidates", s.max_candidates_per_run ?? 15);
    setInputValue("ws-daily-apply-cap", s.daily_apply_cap ?? 10);
    setInputValue("ws-kb-refresh-hours", s.kb_refresh_interval_hours ?? 24);
    setInputValue("ws-source-refresh-hours", s.source_refresh_interval_hours ?? 12);
    setInputValue("ws-max-ai-requests", s.max_ai_requests_per_run ?? 100);
    $("ws-redact-pii").checked = s.redact_pii_for_cloud ?? true;
    $("ws-allow-training").checked = !!s.allow_training_providers;
    $("ws-respect-robots").checked = s.respect_robots ?? true;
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
    const patch = {
      apply_mode: $("ws-apply-mode").value,
      cover_letter_policy: $("ws-cover-letter-policy").value,
      ai_mode: aiMode,
      pinned_model: pinnedModel,
      max_candidates_per_run: readIntField("ws-max-candidates", "Max Candidates/Run", 1),
      daily_apply_cap: readIntField("ws-daily-apply-cap", "Daily Apply Cap", 0),
      kb_refresh_interval_hours: readIntField("ws-kb-refresh-hours", "KB Refresh", 0),
      source_refresh_interval_hours: readIntField("ws-source-refresh-hours", "Source Refresh", 0),
      max_ai_requests_per_run: readIntField("ws-max-ai-requests", "Max AI Requests/Run", 0),
      redact_pii_for_cloud: $("ws-redact-pii").checked,
      allow_training_providers: $("ws-allow-training").checked,
      respect_robots: $("ws-respect-robots").checked,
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
      tbody.appendChild(el("tr", {}, [el("td", { colspan: "4", class: "muted", text: "No providers configured." })]));
    } else {
      for (const p of list) {
        const tier = [p.cost_tier || (p.local ? "local" : "cloud"), p.local ? "local" : ""].filter((v, i, arr) => v && arr.indexOf(v) === i).join(" • ");
        const notes = [p.skipped_reason || "", p.trains_on_free_tier ? "trains on free tier" : ""].filter(Boolean).join(" • ");
        tbody.appendChild(el("tr", {}, [
          el("td", { text: p.name || "" }),
          el("td", { text: tier }),
          el("td", {}, [el("span", { class: badgeClass(p.active ? "active" : "off"), text: p.active ? "active" : "inactive" })]),
          el("td", { class: "muted", text: notes }),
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
      stbody.appendChild(el("tr", {}, [
        el("td", { text: s.id || s.endpoint_url }),
        el("td", { text: s.adapter || "" }),
        el("td", {}, [el("span", { class: badgeClass(s.status), text: s.status || "active" })]),
        el("td", { text: typeof s.health_score === "number" ? s.health_score.toFixed(2) : "-" }),
        el("td", {}, [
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
        ]),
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
          el("button", {
            class: "btn btn-sm",
            text: "Why",
            onclick: () => loadWhy(j.canonical_id || j.apply_url),
          }),
        ]),
      ]));
    }
  }

  async function loadWhy(idOrURL) {
    const panel = $("why-panel");
    panel.textContent = "Loading explanation...";
    try {
      const res = await apiFetch("/api/v1/jobs/why", { params: { id: idOrURL } });
      panel.textContent = JSON.stringify(res, null, 2);
    } catch (err) {
      panel.textContent = "Error: " + err.message;
    }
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
    document.querySelectorAll("#bundle-actions button").forEach((b) => b.classList.add("hidden"));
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
    $("btn-bundle-approve").classList.toggle("hidden", !isAwaiting);
    $("btn-bundle-decline").classList.toggle("hidden", !isAwaiting);
    $("btn-bundle-mark-applied").classList.toggle("hidden", isApplied);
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
        pane.appendChild(el("div", { class: "output-box", text: JSON.stringify({ ats_score: a.ats_score, pdf: a.pdf, humanizer: a.humanizer, issues: a.issues, provenance_count: (a.provenance || []).length }, null, 2) }));
      } else if (state.previewTab === "handoff") {
        if (s.has_receipt) {
          const path = `/api/v1/applications/${encodeURIComponent(slug)}/files/submission-receipt.png`;
          const src = state.token ? await fetchPreviewBlobURL(path, seq) : apiURL(path);
          if (!src) return;
          pane.appendChild(el("img", { class: "preview-image", src, alt: "Submission Receipt" }));
        }
        pane.appendChild(el("div", { class: "output-box", text: d.handoff ? JSON.stringify(d.handoff, null, 2) : "No handoff.json present." }));
      }
    } catch (err) {
      if (seq !== state.inspectorSeq || (err && err.message === "Unauthorized")) return;
      pane.appendChild(el("div", { class: "error-text", text: err.message }));
    }
  }

  // --- VIEW 4: HELP & CLI CATALOG ---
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
      $("sse-log").textContent = "Waiting for pipeline events...";
      clear($("staged-kb-list"));
      clear($("pending-questions-list"));
      clear($("projects-list"));
      clear($("problems-list"));
      clear($("sources-tbody"));
      clear($("jobs-tbody"));
      clear($("bundles-list"));
      $("why-panel").textContent = "Select a job to inspect score components, matched skills, disqualifiers, and flags.";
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
      const res = await apiFetch("/api/v1/portfolio/mine", { method: "POST", json: { projects: true, problems: true } });
      const out = $("mine-result");
      out.classList.remove("hidden");
      out.textContent = JSON.stringify(res, null, 2);
      toast("Portfolio mining finished");
      await loadWorkspaceView();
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
    $("btn-run-discover").addEventListener("click", uiAction(() => runDiscoverAction("/api/v1/discover", {}, "Discover finished")));
    $("btn-run-discover-web").addEventListener("click", uiAction(() => runDiscoverAction("/api/v1/sources/discover-web", { force: true }, "Web source refresh finished")));
    $("btn-pull-packs").addEventListener("click", uiAction(() => {
      const payload = {};
      const url = $("pull-packs-url").value.trim();
      const filePath = $("pull-packs-file").value.trim();
      if (url) payload.url = url;
      if (filePath) payload.file_path = filePath;
      return runDiscoverAction("/api/v1/sources/pull-packs", payload, "Registry packs pulled");
    }));
    $("btn-run-evaluate").addEventListener("click", uiAction(() => runDiscoverAction("/api/v1/evaluate", {}, "Evaluation complete")));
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
    $("btn-start-run").addEventListener("click", uiAction(async () => {
      const res = await apiFetch("/api/v1/run", {
        method: "POST",
        json: { apply_mode: $("run-apply-mode").value, unattended: true, async: true },
      });
      toast("Run started (" + res.apply_mode + ")");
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

    // Help search
    $("catalog-search").addEventListener("input", renderCatalog);
  }

  async function boot() {
    initTheme();
    bindEvents();
    try {
      const h = await fetch("/api/v1/health").then((r) => r.json());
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
    } catch (err) {
      toast("Failed to connect to server: " + err.message, true);
    }
  }

  document.addEventListener("DOMContentLoaded", boot);
})();
