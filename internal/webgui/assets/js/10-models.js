"use strict";

/* ═══ model palette ═══ */

var palette = $("#palette"), modelCache = [];
var modelsLoadSeq = 0;
var reasoningRevision = 0;
var lastReasoningState = null;
function togglePalette(show) {
  var want = show !== undefined ? show : palette.hidden;
  palette.hidden = !want;
  if (want) {
    toggleReasoningMenu(false);
    renderModelList($("#model-search").value.trim().toLowerCase()); // cached list: instant
    loadModels(); // then refresh quietly
    setTimeout(function () { $("#model-search").focus(); }, 30);
  } else {
    $("#model-list").innerHTML = "";
  }
}
$("#model-btn").addEventListener("click", function () { togglePalette(); });
document.addEventListener("click", function (e) {
  if (!palette.hidden && !palette.contains(e.target) && !$("#model-btn").contains(e.target)) togglePalette(false);
  var reasoningControl = $("#reasoning-control");
  if (!$("#reasoning-menu").hidden && !reasoningControl.contains(e.target)) toggleReasoningMenu(false);
});

// slimModels reduces /api/models entries to what the cached list needs.
function slimModels(models) {
  return (models || []).map(function (m) {
    return {
      id: m.id, provider: m.provider, hidden: !!m.hidden, active: !!m.active,
      context_length: m.context_length || 0, manual_context_length: m.manual_context_length || 0,
      reasoning: !!m.reasoning,
      vision: !!m.vision, tool_use: !!m.tool_use,
    };
  });
}

// The palette is a fast model picker, so it contains only selectable models.
// Hidden entries remain in modelCache for the active-context control and in
// Settings > Models, where users can make them visible again.
function paletteModels(models) {
  return (models || []).filter(function (m) { return !m.hidden; });
}

async function loadModels() {
  var seq = ++modelsLoadSeq;
  var revision = reasoningRevision;
  try {
    var got = await j("/api/models");
    if (seq !== modelsLoadSeq) return;
    var previousContext = activeContextKey();
    activeModelID = selectedModelID(got.active);
    $("#model-name").textContent = modelDisplayName(activeModelID);
    activeProviderID = got.provider || "";
    $("#model-prov").textContent = got.provider || "";
    // A successful response is authoritative, including an empty list. This
    // prevents paid models surviving after a key was removed or expired.
    modelCache = slimModels(got.models || []);
    saveBlobKey("supercli-model-cache", modelCache);
    renderModelList($("#model-search").value.trim().toLowerCase());
    if (revision === reasoningRevision) renderReasoning(got.reasoning);
    if (previousContext !== activeContextKey() && typeof renderStats === "function") renderStats();
    return got;
  } catch (e) {
    if (seq !== modelsLoadSeq) return;
    if (!modelCache.length) $("#model-list").replaceChildren(errorEl("div", "side-empty", e));
  }
}

function activeContextKey() {
  var active = activeModelEntry();
  return JSON.stringify([activeModelID, activeProviderID, active && active.context_length,
    active && active.manual_context_length]);
}

function showSelectedModel(model, provider) {
  // A catalog request issued before the successful mutation may still finish
  // afterwards. It must not restore the previous selection or manual budget.
  modelsLoadSeq++;
  activeModelID = selectedModelID(model);
  activeProviderID = provider || "";
  $("#model-name").textContent = modelDisplayName(activeModelID);
  $("#model-prov").textContent = activeProviderID;
  modelCache.forEach(function (entry) {
    entry.active = entry.id === activeModelID && entry.provider === activeProviderID;
  });
  renderActiveContextControl();
  if (typeof renderStats === "function") renderStats();
}

function contextBudgetText(tokens) {
  if (!tokens) return "auto";
  if (tokens % 1000000 === 0) return (tokens / 1000000) + "m";
  if (tokens % 1000 === 0) return (tokens / 1000) + "k";
  return String(tokens);
}

function activeModelEntry() {
  var exact = modelCache.find(function (m) {
    return m.id === activeModelID && (!activeProviderID || m.provider === activeProviderID);
  });
  if (exact) return exact;
  return modelCache.find(function (m) { return m.active; }) || null;
}

function renderActiveContextControl() {
  var control = $("#model-context-control");
  var active = activeModelEntry();
  control.hidden = !active;
  if (!active) return;
  $("#model-context-target").textContent = (active.provider || "—") + " / " + active.id;
  $("#model-context-input").value = contextBudgetText(active.manual_context_length);
  var hint = t("model.contextHint");
  if (active.context_length) hint += " · " + t("model.contextDetected") + " " + fmtTok(active.context_length);
  $("#model-context-hint").textContent = hint;
}

function saveActiveModelContext() {
  var active = activeModelEntry();
  if (!active) return;
  var input = $("#model-context-input");
  var button = $("#model-context-save");
  var value = input.value.trim() || "auto";
  button.disabled = true;
  jpost("/api/model/context", { provider: active.provider, model: active.id, value: value })
    .then(function (result) {
      modelsLoadSeq++;
      active.manual_context_length = result.automatic ? 0 : (result.tokens || 0);
      var currentEntry = modelCache.find(function (entry) {
        return entry.id === active.id && entry.provider === active.provider;
      });
      if (currentEntry) currentEntry.manual_context_length = active.manual_context_length;
      saveBlobKey("supercli-model-cache", modelCache);
      renderModelList($("#model-search").value.trim().toLowerCase());
      toast(t("model.contextSaved") + ": " + active.provider + " / " + active.id + " = " + contextBudgetText(active.manual_context_length));
      if (active.id === activeModelID && active.provider === activeProviderID && typeof renderStats === "function") renderStats();
    })
    .catch(function (err) { toastError(err && err.message ? err : t("model.contextInvalid")); })
    .finally(function () { button.disabled = false; });
}

$("#model-context-save").addEventListener("click", saveActiveModelContext);
$("#model-context-input").addEventListener("keydown", function (event) {
  if (event.key === "Enter") {
    event.preventDefault();
    saveActiveModelContext();
  }
  if (event.key === "Escape") renderActiveContextControl();
});

function renderModelList(filter) {
  renderActiveContextControl();
  var list = $("#model-list");
  list.innerHTML = "";
  // The cached metadata is enough until the picker becomes visible.
  if (palette.hidden) return;
  paletteModels(modelCache).forEach(function (m) {
    if (filter && (m.id + " " + m.provider).toLowerCase().indexOf(filter) < 0) return;
    var isActive = m.id === activeModelID && (!activeProviderID || m.provider === activeProviderID);
    var row = el("div", "prow" + (isActive ? " active" : ""));
    row.appendChild(el("span", "state-dot on"));
    row.appendChild(el("span", "pid", m.id));
    row.appendChild(el("span", "pprov", m.provider || ""));
    if (m.context_length) row.appendChild(el("span", "pbadge", fmtTok(m.context_length)));
    if (m.manual_context_length) {
      var manualBadge = el("span", "pbadge manual-context", "ctx " + contextBudgetText(m.manual_context_length));
      manualBadge.title = t("model.contextBudget");
      row.appendChild(manualBadge);
    }
    if (m.reasoning) row.appendChild(el("span", "pbadge", t("model.think")));
    var act = el("span", "pact");
    var bd = i18nEl("button", "", "model.setDefault");
    bd.title = t("model.setDefaultHint");
    bd.addEventListener("click", function (e) {
      e.stopPropagation();
      jpost("/api/model/default", { model: m.id, provider: m.provider })
        .then(function () { toast(t("model.defaultSaved").replace("{model}", m.id)); })
        .catch(function (err) { toastError(err); });
    });
    act.appendChild(bd);
    var bh = i18nEl("button", "", "model.hide");
    bh.addEventListener("click", function (e) {
      e.stopPropagation();
      jpost("/api/model/toggle", { provider: m.provider, model: m.id }).then(function () {
        m.hidden = !m.hidden;
        saveBlobKey("supercli-model-cache", modelCache);
        renderModelList(filter);
      });
    });
    act.appendChild(bh);
    row.appendChild(act);
    row.addEventListener("click", function () {
      jpost("/api/model", { model: m.id, provider: m.provider })
        .then(function (result) {
          togglePalette(false);
          showSelectedModel(result.model || m.id, m.provider);
          loadReasoning(); loadModels(); checkHealth();
        })
        .catch(function (err) { toastError(err); });
    });
    list.appendChild(row);
  });
  // An empty palette says why and what to do, never a bare dash.
  if (!list.children.length) list.appendChild(i18nEl("div", "side-empty", modelCache.length ? "model.noMatches" : "model.noModels"));
}
$("#model-search").addEventListener("input", function () {
  renderModelList(this.value.trim().toLowerCase());
});
$("#model-scan").addEventListener("click", async function () {
  this.textContent = "…";
  try { await jpost("/api/provider/scan", {}); } catch (e) {}
  this.textContent = t("common.scan");
  loadModels();
});
function reasoningLevelLabel(level, toggleOnly) {
  if (toggleOnly) {
    if (level === "none") return t("model.reasoningOff");
    if (level) return t("model.reasoningOn");
  }
  if (!level) return t("model.auto");
  // Same level names as the TUI reasoning menu, in the UI language.
  var key = "model.level." + level;
  var label = t(key);
  return label === key ? level : label;
}

function renderReasoning(r) {
  lastReasoningState = r;
  var control = $("#reasoning-control");
  var btn = $("#reasoning-btn");
  var configured = (r && r.configured) || "";
  var selected = r && typeof r.selected === "string" ? r.selected : configured;
  if (r && r.toggle_only && selected && selected !== "none") selected = "high";
  // The control is a stable part of the model cluster. Do not hide it while
  // model discovery is pending (or when a provider omitted capability
  // metadata); the backend negotiates/omits unsupported parameters safely.
  control.hidden = false;

  $("#reasoning-level").textContent = configured ?
    (r && r.effective ? reasoningLevelLabel(r.effective, r.toggle_only) : t("model.reasoningNotSent")) : t("model.auto");
  btn.classList.toggle("active", !!configured);
  btn.title = t("model.reasoning") + ": " + (configured ? reasoningLevelLabel(configured, r && r.toggle_only) : t("model.default")) +
    (r && r.adjusted && !r.toggle_only ? " → " + r.effective : "");

  var options = $("#reasoning-options");
  options.innerHTML = "";
  if (r && r.supported === false) options.appendChild(i18nEl("div", "reasoning-note", "model.reasoningUnsupported"));
  else if (r && r.toggle_only) options.appendChild(i18nEl("div", "reasoning-note", "model.reasoningToggleOnly"));
  [{ value: "", label: t("model.default") }].concat((r && r.levels ? r.levels : []).map(function (lv) {
    return { value: lv, label: reasoningLevelLabel(lv, r && r.toggle_only) };
  })).forEach(function (item) {
    var option = el("button", "reasoning-option" + (item.value === selected ? " selected" : ""));
    option.type = "button";
    option.dataset.level = item.value;
    option.setAttribute("role", "menuitemradio");
    option.setAttribute("aria-checked", item.value === selected ? "true" : "false");
    option.tabIndex = item.value === selected ? 0 : -1;
    option.appendChild(el("span", "reasoning-check", "◆"));
    option.appendChild(el("span", "", item.label));
    options.appendChild(option);
  });
  renderFastMode(r && r.fast);
}

// Codex fast mode (service_tier "priority"): a per-model switch in the same
// menu for a Codex model; a model whose catalog lists no priority tier shows
// a greyed "not available" line instead of nothing. The toolbar shows ⚡
// while it is on. It uses the plan's usage limits faster; the catalog's
// speed multiplier (per model, e.g. 1.5×) is shown when it names one.
function fastSpeedText(multiplier) {
  var lang = normalizeLanguage(ui.lang) || "en", x;
  try { x = Number(multiplier).toLocaleString(lang, {maximumFractionDigits: 2}); } catch (e) { x = String(multiplier); }
  return t("model.fastSpeed").replace("{x}", x);
}
function renderFastMode(fast) {
  var badge = $("#fast-badge");
  if (badge) badge.hidden = !(fast && fast.supported && fast.on);
  if (!fast) return;
  var options = $("#reasoning-options");
  options.appendChild(i18nEl("div", "reasoning-title fast-title", "model.fastMode"));
  if (!fast.supported) {
    var off = i18nEl("div", "reasoning-option fast-unavailable", "model.fastUnavailable");
    off.setAttribute("role", "menuitem");
    off.setAttribute("aria-disabled", "true");
    options.appendChild(off);
    return;
  }
  var toggle = el("button", "reasoning-option fast-toggle" + (fast.on ? " selected" : ""));
  toggle.type = "button";
  toggle.dataset.fast = fast.on ? "off" : "on";
  toggle.setAttribute("role", "menuitemcheckbox");
  toggle.setAttribute("aria-checked", fast.on ? "true" : "false");
  toggle.tabIndex = -1;
  toggle.appendChild(el("span", "reasoning-check", "◆"));
  toggle.appendChild(el("span", "", t(fast.on ? "model.fastOn" : "model.fastOff")));
  options.appendChild(toggle);
  if (fast.multiplier > 0) options.appendChild(el("div", "reasoning-note fast-speed", fastSpeedText(fast.multiplier)));
  var note = i18nEl("div", "reasoning-note fast-note", fast.unconfirmed ? "model.fastUnconfirmed" : "model.fastNote");
  if (fast.description) note.title = fast.description;
  options.appendChild(note);
}

async function loadReasoning() {
  var revision = reasoningRevision;
  var modelSeq = modelsLoadSeq;
  var contextKey = activeContextKey();
  try {
    var got = await j("/api/reasoning");
    if (revision === reasoningRevision && modelSeq === modelsLoadSeq && contextKey === activeContextKey()) renderReasoning(got);
  } catch (e) {
    // Keep the always-visible default control; health status already reports
    // connectivity and a transient request failure must not move the toolbar.
  }
}

function toggleReasoningMenu(show) {
  var menu = $("#reasoning-menu");
  var want = show !== undefined ? show : menu.hidden;
  menu.hidden = !want;
  $("#reasoning-btn").setAttribute("aria-expanded", want ? "true" : "false");
  if (want) {
    togglePalette(false);
    setTimeout(function () {
      var selected = $("#reasoning-options .selected") || $("#reasoning-options .reasoning-option");
      if (selected) selected.focus();
    }, 0);
  }
}

var reasoningSaving = false;
$("#reasoning-btn").addEventListener("click", function () {
  if (!reasoningSaving) toggleReasoningMenu();
});
$("#reasoning-options").addEventListener("click", async function (e) {
  var fastToggle = e.target.closest("button[data-fast]");
  if (fastToggle && !reasoningSaving) {
    reasoningSaving = true;
    reasoningRevision++;
    toggleReasoningMenu(false);
    try {
      var got = await jpost("/api/model/fast", { on: fastToggle.dataset.fast === "on" });
      renderReasoning(got);
      if (got.warning) toast(localizeSystemText(got.warning));
      else toast(t(got.fast && got.fast.on ? "model.fastSavedOn" : "model.fastSavedOff"));
    } catch (err) {
      toastError(err);
    } finally {
      reasoningSaving = false;
    }
    return;
  }
  var option = e.target.closest("button[data-level]");
  if (!option || reasoningSaving) return;
  var btn = $("#reasoning-btn");
  reasoningSaving = true;
  reasoningRevision++;
  toggleReasoningMenu(false);
  btn.setAttribute("aria-busy", "true");
  btn.focus();
  var sessionID = activeSessionID;
  var epoch = projectEpoch;
  var ready = sessionRuntimeReady;
  var saving = Promise.resolve(ready).then(async function () {
    if (epoch !== projectEpoch || sessionID !== activeSessionID) return;
    var got = await jpost("/api/reasoning", { level: option.dataset.level || "default", session_id: sessionID || "" });
    if (got.session) {
      sessionRuntimeRevision++;
      var saved = sessionByID[got.session.id];
      if (saved) Object.assign(saved, got.session);
    }
    if (epoch === projectEpoch && sessionID === activeSessionID) renderReasoning(got);
    if (got.warning) toast(localizeSystemText(got.warning));
  });
  // Sending a prompt or restoring another session waits for this mutation;
  // it must not use the previous effort while the click is still being saved.
  sessionRuntimeReady = saving.catch(function () {});
  try {
    await saving;
  } catch (err) {
    toastError(err);
    await loadModels();
  } finally {
    reasoningSaving = false;
    btn.removeAttribute("aria-busy");
  }
});
$("#reasoning-menu").addEventListener("keydown", function (e) {
  var options = $$("#reasoning-options .reasoning-option");
  if (!options.length) return;
  var index = options.indexOf(document.activeElement);
  if (e.key === "Escape") {
    e.preventDefault();
    e.stopPropagation();
    toggleReasoningMenu(false);
    $("#reasoning-btn").focus();
    return;
  }
  if (e.key === "Home" || e.key === "End" || e.key === "ArrowDown" || e.key === "ArrowUp") {
    e.preventDefault();
    if (e.key === "Home") index = 0;
    else if (e.key === "End") index = options.length - 1;
    else if (e.key === "ArrowDown") index = (index + 1) % options.length;
    else index = (index <= 0 ? options.length : index) - 1;
    options[index].focus();
  }
});
