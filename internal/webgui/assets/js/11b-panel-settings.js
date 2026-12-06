"use strict";

sections.workflow = async function () {
  panelContent.innerHTML = "";
  panelContent.appendChild(SuperCliUI.createUserInstructionsEditor({ lang: ui.lang, className: "group", copy: instructionsCopy(), loadingText: t("common.loading") }));
  var queue = el("div", "group"); queue.appendChild(i18nEl("div", "g-label", "workflow.queue"));
  queue.appendChild(el("div", "workflow-lead", t("composer.queued") + ": " + fmtInteger(promptQueue.length)));
  queue.appendChild(el("div", "note", t("workflow.queueHint"))); panelContent.appendChild(queue);

  var profile=el("div","group");profile.appendChild(i18nEl("div", "g-label", "workflow.profile"));
  try{var p=await j("/api/prompt/profile");profile.appendChild(el("div","file-path",p.path));var openProfiles=i18nEl("button", "btn", "common.openFolder");openProfiles.addEventListener("click",function(){openWorkspaceFolder(p.path.replace(/[\\\/][^\\\/]+$/, ""));});profile.appendChild(openProfiles);var ta=el("textarea","editor-area profile-editor");ta.value=p.content||"";ta.placeholder=t("workflow.profilePlaceholder");profile.appendChild(ta);var save=i18nEl("button", "btn primary", "common.save");save.addEventListener("click",async function(){try{await jpost("/api/prompt/profile",{content:ta.value});toast(t("common.save")+" ✓");}catch(e){toastError(e);}});profile.appendChild(save);profile.appendChild(i18nEl("div", "note", "workflow.profileHint"));}catch(e){profile.appendChild(errorEl("div","note",e));}
  panelContent.appendChild(profile);

  var scratch=el("div","group");scratch.appendChild(i18nEl("div", "g-label", "workflow.scratch"));try{var sc=await j("/api/scratchpad");scratch.appendChild(el("div","file-path",sc.path));var openScratch=i18nEl("button", "btn", "common.openFolder");openScratch.addEventListener("click",function(){openWorkspaceFolder(sc.path);});scratch.appendChild(openScratch);scratch.appendChild(el("div","note",sc.notes.length?sc.notes.join(" · "):(t("workflow.scratchEmpty"))));}catch(e){scratch.appendChild(errorEl("div","note",e));}panelContent.appendChild(scratch);

  var hard=el("div","group");hard.appendChild(i18nEl("div", "g-label", "workflow.hard"));var run=i18nEl("button", "btn primary", "workflow.runHard"),output=el("pre","pre-block","");output.hidden=true;run.addEventListener("click",async function(){run.disabled=true;run.textContent=t("common.loading");output.textContent="";output.hidden=false;try{var report=await jpost("/api/test/hard",{});output.textContent=t(report.ok ? "common.pass" : "common.fail")+" · "+fmtDuration(report.duration_ms)+"\n"+(report.checks||[]).map(function(c){return(c.ok?"✓ ":"× ")+c.name+" · "+fmtDuration(c.duration_ms)+(c.ok?"":"\n"+c.output);}).join("\n");}catch(e){setErrorText(output,e);}finally{run.disabled=false;run.textContent=t("workflow.runHard");}});hard.appendChild(run);hard.appendChild(output);panelContent.appendChild(hard);
};

async function openWorkspaceFolder(path) {
  try { await jpost("/api/folder/open", { path: path }); }
  catch (e) { toastError(e); }
}

sections.settings = async function () {
  var got;
  try { got = await j("/api/config"); } catch (e) {
    panelContent.replaceChildren(errorEl("div", "note", e));
    return;
  }
  panelContent.innerHTML = "";
  (got.knobs || []).forEach(function (k) {
    if (k.key === "show_generation_speed") ui.showGenerationSpeed = k.value !== "off";
    if (k.key === "assistant_edit") ui.assistantEdit = k.value === "on";
    if (k.key === "assistant_edit_model_sees") ui.assistantEditModelSees = k.value === "on";
  });
  applyGenerationSpeedVisibility();
  if (typeof applyAssistantEditVisibility === "function") applyAssistantEditVisibility();
  // The intro keeps its distance from the first section heading.
  panelContent.appendChild(i18nEl("div", "note settings-intro", "set.hint"));
  // Run-scoped knobs live only in the Modes tab, so each knob has one home;
  // a role's fast mode lives inside its thinking select.
  indexKnobs(got);
  var knobs = (got.knobs || []).filter(function (k) { return modeKeys.indexOf(k.key) < 0 && !effortFastKey[k.key]; });
  appendKnobGroups(panelContent, knobs, got.cost_currencies);
  var reset = i18nEl("button", "btn danger", "set.resetAll");
  reset.addEventListener("click", async function () {
    await jpost("/api/config", { reset_all: true }).catch(function (e) { toastError(e); });
    if (typeof refreshMemoryIndicator === "function") refreshMemoryIndicator();
    await refreshKnobRowsInPlace().catch(function (e) { toastError(e); });
    renderStats();
    refreshCostDetails();
  });
  panelContent.appendChild(reset);
  panelContent.appendChild(el("div", "note", " "));
  panelContent.appendChild(i18nEl("div", "note", "set.resetAllHint"));
};


// Knobs grouped by topic in both Settings and Modes (display only; keys and storage unchanged).
function appendKnobGroups(parent, knobs, currencies, section) {
  liveKnobRows = [];
  var placed = Object.create(null);
  function addGroup(label, rows) {
    if (!rows.length) return;
    var group = el("div", "group settings-group");
    group.appendChild(i18nEl("div", "g-label", label));
    rows.forEach(function (k) { placed[k.key] = true; group.appendChild(knobRow(k, currencies, section)); });
    if (label === "set.group.memory" && typeof appendMemoryExtras === "function") appendMemoryExtras(group);
    if (label === "set.group.startup") group.appendChild(resumeLastSessionRow());
    if (label === "set.group.workdirs") group.appendChild(workdirCleanRow());
    parent.appendChild(group);
  }
  settingGroups.forEach(function (g) {
    addGroup(g[0], g[1].map(function (key) { return knobs.find(function (k) { return k.key === key; }); }).filter(Boolean));
  });
  // Knobs not listed above (added later) stay visible instead of disappearing.
  addGroup("set.group.other", knobs.filter(function (k) { return !placed[k.key]; }));
}
var settingGroups = [
  ["set.group.display", ["show_generation_speed", "assistant_edit", "assistant_edit_model_sees", "cost_currency", "update_notify"]],
  ["set.group.memory", ["memory"]],
  ["set.group.agent", ["queue_merge", "orchestrator", "navigator", "orchestrator_model", "task_model", "task_reasoning_effort",
    "task_parallel", "task_max_steps", "task_max_minutes", "task_max_tokens", "max_parallel_agents", "max_parallel_agents_per_provider", "background_wake_delegate", "background_wake_max_auto", "worker_idle_minutes", "worker_max_hours", "auto_resume_workers", "auto_resume_per_day", "bench_slot_max_minutes", "bg_command_max_hours", "bg_hang_minutes", "bg_hang_min_minutes", "bg_busy_minutes", "bg_quiet_factor", "bg_idle_cpu_percent", "bg_busy_cpu_percent", "bg_anomaly_factor", "bg_anomaly_min_runs", "loop_escalation_resumes", "loop_window_steps", "loop_window_distinct", "loop_error_share_percent", "auto_resume_failed_per_day", "auto_stop_per_day", "bench_slot_wait_minutes", "bench_slot_idle_minutes", "advisor_model", "advisor_reasoning_effort", "review_model", "review_reasoning_effort", "consult_fast_mode"]],
  ["set.group.context", ["thinking", "discard_previous_reasoning", "context_policy", "context_window", "prune_protect_tokens",
    "memory_briefing_tokens", "compact_model", "compact_fast_mode", "stable_toolset", "cache_prompt", "preflight_repo"]],
  ["set.group.darwin", ["darwin", "darwin_parallel", "darwin_models", "darwin_judge_model", "darwin_pool_size", "darwin_max_steps", "darwin_max_minutes", "darwin_reasoning_effort", "darwin_auto_merge"]],
  ["set.group.safety", ["allow_all", "draft_verify", "draft_verify_max_rounds", "verify_commands", "fallback_models", "fallback_cooldown_seconds", "max_retries", "retry_unknown_errors", "fast_mode_retry_minutes", "requests_per_minute", "auto_reset_credits", "auto_reset_threshold", "noop_gate"]],
  ["set.group.workdirs", ["workdir_cleanup", "workdir_max_age_days"]],
  ["set.group.startup", ["default_model", "default_provider"]]
];

// "Clean now": the first click shows the dry run (how many folders, how much
// space), the second deletes exactly what the server finds old at that
// moment. The button and note change in place; the panel is not rebuilt.
function workdirCleanRow() {
  var row = el("div", "workdir-clean");
  var button = el("button", "btn", t("set.workdirs.cleanNow"));
  button.type = "button";
  var note = el("div", "note", t("set.workdirs.hint"));
  note.setAttribute("role", "status");
  var armed = false;
  function idle(text) {
    armed = false;
    button.disabled = false;
    button.textContent = t("set.workdirs.cleanNow");
    button.classList.remove("danger");
    if (text !== undefined) note.textContent = text;
  }
  function busyResult(e) {
    try { return JSON.parse(e.message).busy === true; } catch (err) { return false; }
  }
  button.addEventListener("click", async function () {
    button.disabled = true;
    if (!armed) {
      button.textContent = t("common.loading");
      try {
        var p = await j("/api/housekeeping/workdirs");
        var n = (p.entries || []).length;
        if (p.disabled) return idle(t("set.workdirs.disabled"));
        if (!n) return idle(t("set.workdirs.nothing"));
        var text = tnv("set.workdirs.preview", n, { size: fmtSize(p.total_bytes || 0) }, fmtInteger(n));
        if (p.busy) text += " " + t("set.workdirs.busy");
        note.textContent = text;
        note.title = (p.entries || []).map(function (x) { return x.path; }).join("\n");
        armed = true;
        button.disabled = false;
        button.classList.add("danger");
        button.textContent = t("set.workdirs.confirm");
      } catch (e) { idle(errorText(e)); }
      return;
    }
    button.textContent = t("common.loading");
    try {
      var r = await jpost("/api/housekeeping/workdirs", {});
      var done = tnv("set.workdirs.done", r.removed || 0, { size: fmtSize(r.freed_bytes || 0) }, fmtInteger(r.removed || 0));
      if (r.errors) done += " " + tn("set.workdirs.errors", r.errors, fmtInteger(r.errors));
      note.title = "";
      idle(done);
    } catch (e) {
      idle(busyResult(e) ? t("set.workdirs.busy") : errorText(e));
    }
  });
  row.appendChild(button);
  row.appendChild(note);
  return row;
}

// Mirrors config.ParallelAgentsHigh: unlimited (0) or above 8 warns.
function parallelAgentsHigh(raw) {
  var v = String(raw == null ? "" : raw).trim().toLowerCase();
  if (!v) return false;
  if (v === "0" || v === "unlimited" || v === "bez limitu" || v === "inf" || v === "∞") return true;
  var n = Number(v);
  return Number.isFinite(n) && n > 8;
}
function knobDisplayValue(k) {
  var key = ({on:"set.value.on", off:"set.value.off", auto:"set.state.auto", "default (main model's effort)":"setting.value.mainEffort", parallel:"setting.value.parallel", sequential:"setting.value.sequential",
    "default (700/300 by tier)":"setting.value.memoryBudget", "default (spec or 10)":"setting.value.workerSteps", "default (no cap)":"setting.value.noCap",
    "default (coordinator's model)":"setting.value.coordinator", "unlimited":"setting.value.unlimited", "default (none)":"setting.value.none", "default (main model)":"setting.value.main", "default (active model)":"setting.value.active", "default (worker model)":"setting.value.worker",
    "off (no automatic paid fallback)":"setting.value.noFallback", "none (diff-only verdict)":"setting.value.diffOnly"})[k.value];
  if (key) return t(key);
  // The startup model/provider not chosen yet: say where it is chosen.
  if ((k.key === "default_model" || k.key === "default_provider") && (!k.value || k.value === "—")) return t("set.value.notSet");
  // "default (on|off|auto)": a state in the UI language, never English.
  var state = String(k.value || "").match(/^default \((auto|on|off)\)$/);
  if (state) return t("setting.value.number").replace("{n}", t(state[1] === "auto" ? "set.state.auto" : "set.value." + state[1]));
  var number = String(k.value || "").match(/^default \((\d+|∞)\)$/);
  if (number) return t("setting.value.number").replace("{n}", number[1]);
  // Reasoning levels and on/off in the UI language; other values as stored.
  return typeof knobValueLabel === "function" ? knobValueLabel(k.value) : k.value;
}
// A field's placeholder stays short enough to read in the field ("default
// (2)"); a long default description is the field's tooltip instead.
function knobPlaceholder(k, full) {
  return String(full || "").length <= 24 ? full : t("set.state.default");
}
function knobSourceLabel(k) {
  var key = ({"set via model picker":"set.source.modelPicker", "set via providers":"set.source.modelPicker"})[k.source];
  return t(key || "set.source." + k.source);
}

function currencyDisplayNames() {
  try {
    if (typeof Intl.DisplayNames === "function") return new Intl.DisplayNames([ui.lang || "en"], {type: "currency"});
  } catch (e) { /* Older browsers or unsupported locales retain the ISO code. */ }
  return null;
}
function currencyOptionLabel(code, names) {
  var label = names && names.of(code);
  if (label && label !== code) return code + " · " + label;
  return code;
}
// Modes are run-scoped config knobs; live display/provider preferences stay in Settings.
var modeKeys = [
  "queue_merge",
  "orchestrator", "navigator", "orchestrator_model", "task_model", "task_reasoning_effort", "task_parallel",
  "task_max_steps", "task_max_minutes", "task_max_tokens", "max_parallel_agents", "max_parallel_agents_per_provider", "background_wake_delegate", "background_wake_max_auto", "advisor_model", "advisor_reasoning_effort", "review_model", "review_reasoning_effort", "darwin_reasoning_effort", "consult_fast_mode",
  "darwin", "darwin_parallel", "darwin_models", "darwin_judge_model", "darwin_auto_merge",
  "draft_verify", "draft_verify_max_rounds", "verify_commands", "compact_model", "compact_fast_mode",
  "context_policy", "context_window", "prune_protect_tokens", "memory_briefing_tokens",
  "stable_toolset", "preflight_repo", "fallback_models", "fallback_cooldown_seconds", "noop_gate"
];
var modesRenderID = 0;
sections.modes = async function () {
  var id = ++modesRenderID;
  panelContent.innerHTML = "";
  panelContent.appendChild(i18nEl("div", "note settings-intro", "modes.hint"));
  try {
    // No settings/config event exists on the sync hub: always reload on open.
    var got = await j("/api/config");
    if (id !== modesRenderID || currentSection !== "modes") return;
    var wrap = el("div", "modes-panel");
    indexKnobs(got);
    var knobs = modeKeys.map(function (key) { return (got.knobs || []).find(function (row) { return row.key === key; }); }).filter(Boolean);
    appendKnobGroups(wrap, knobs, got.cost_currencies, "modes");
    panelContent.appendChild(wrap);
  } catch (e) {
    if (id === modesRenderID && currentSection === "modes") panelContent.appendChild(errorEl("div", "note", e));
  }
};

function setTextIfChanged(node, text) {
  if (node.textContent !== text) node.textContent = text;
}
// After a change the rows update in place from the saved config: no section
// rebuild, no scroll jump, focus and open pickers survive.
// The rows of the open Settings/Modes section (renewed when one renders).
var liveKnobRows = [];
// Every knob of the last /api/config answer by key: a role's thinking select
// also shows that role's fast mode (effortFastKey).
var knobIndex = Object.create(null);
function indexKnobs(got) {
  knobIndex = Object.create(null);
  ((got && got.knobs) || []).forEach(function (k) { knobIndex[k.key] = k; });
}
// <role>_fast_mode keys shown inside the role's thinking select, never as a
// row of their own (like "Tryb szybki" in the main model's reasoning menu).
var effortFastKey = { task_fast_mode: "task_reasoning_effort", advisor_fast_mode: "advisor_reasoning_effort",
  review_fast_mode: "review_reasoning_effort", darwin_fast_mode: "darwin_reasoning_effort" };
// The POST already answers with the saved knobs; read them again only when it
// did not (an older server).
async function refreshKnobRowsInPlace(got) {
  if (!got || !Array.isArray(got.knobs)) got = await j("/api/config");
  indexKnobs(got);
  var byKey = knobIndex;
  liveKnobRows.forEach(function (row) {
    var k = byKey[row._knobKey];
    if (k) row._applyKnob(k);
    if (row._fastKey && byKey[row._fastKey] && row._applyFast) row._applyFast(byKey[row._fastKey]);
  });
  return got;
}

function knobRow(k, currencyCodes, section) {
  var row = el("div", "knob-row" + (k.kind === "currency" ? " knob-row-currency" : ""));
  row.dataset.knob = k.key;
  var cur = k;
  var copy = settingCopy(k);
  var effortLabels = { advisor_reasoning_effort: "effort.advisor", review_reasoning_effort: "effort.review", darwin_reasoning_effort: "effort.darwin" };
  var effortHints = { advisor_reasoning_effort: "effort.hint.advisor", review_reasoning_effort: "effort.hint.review", darwin_reasoning_effort: "effort.hint.darwin" };
  if (effortLabels[k.key]) copy = [t(effortLabels[k.key]), t(effortHints[k.key])];
  else if (section === "modes") copy = [k.key === "review_model" ? t("modes.review") : copy[0], t("modes.desc." + k.key)];
  var name = el("div", "k-name", copy[0]);
  name.title = "config.toml · " + k.key;
  var d = el("small", "", copy[1]);
  name.appendChild(d);
  row.appendChild(name);
  // In Modes every row keeps the hint column (empty for read-only rows), so
  // the "(next run)" hints line up.
  if (section === "modes") row.appendChild(el("span", "k-next", k.kind !== "readonly" ? "(" + t("modes.nextRun") + ")" : ""));
  else if (k.next_session) row.appendChild(el("span", "k-next", "(" + t("set.nextSession") + ")"));

  async function post(value) {
	if (k.key === "allow_all" && value === "on" && !await appConfirm(t("sandbox.allowConfirm"), {
      title: t("sandbox.allowTitle"), danger: true, confirmLabel: t("dialog.confirm"),
    })) return;
    jpost("/api/config", { key: k.key, value: value })
      .then(function (saved) {
        if (k.key === "cost_currency") { renderStats(); refreshCostDetails(); }
        if (k.key === "memory" && typeof refreshMemoryIndicator === "function") refreshMemoryIndicator();
        return refreshKnobRowsInPlace(saved);
      })
      .catch(function (e) { toastError(e); });
  }

  var apply = function () {};
  if (k.kind === "tri" || k.kind === "tri_auto" || k.kind === "nav") {
    var states = k.kind === "tri" ? ["default", "on", "off"] : ["auto", "on", "off"];
    var seg = el("span", "seg");
    var segButtons = states.map(function (st) {
      var label = t("set.state." + st);
      if (k.key === "orchestrator") {
        label = st === "default" ? t("stats.orchAuto") : (st === "on" ? t("stats.orchOn") : t("stats.orchOff"));
      } else if (/_fast_mode$/.test(k.key) && st === "default") {
        // Default follows the main chat's per-model fast mode.
        label = t("setting.task_fast_mode.inherit");
      } else if (st === "default" && k.default) {
        // A state, not an action: "domyślnie (włączone)", not "(włącz)".
        label += " (" + t(k.default === "on" || k.default === "off" ? "set.value." + k.default : "set.state." + k.default) + ")";
      }
      var b = el("button", "", label);
      b.type = "button";
      b.dataset.state = st;
      b.addEventListener("click", function () { post(st === "auto" ? "default" : st); });
      seg.appendChild(b);
      return b;
    });
    var triVal = el("span", "k-val", "");
    row.appendChild(triVal);
    row.appendChild(seg);
    apply = function (k) {
      var state = k.state || "default";
      segButtons.forEach(function (b) {
        var st = b.dataset.state;
        b.classList.toggle("on", st === state || (st === "auto" && state === "default"));
      });
      // A fast-mode row's default button already reads "same as main": no
      // second copy beside it (it also kept the row height stable).
      setTextIfChanged(triVal, k.source === "default" && !/_fast_mode$/.test(k.key) ? knobDisplayValue(k) : "");
    };
  } else if (k.kind === "queue_merge") {
    // Two choices: the same segmented buttons as the other settings, no dropdown.
    var mergeSeg = el("span", "seg");
    var mergeButtons = ["off", "auto"].map(function (value) {
      var b = el("button", "", t("set.state." + value));
      b.type = "button";
      b.dataset.state = value;
      b.addEventListener("click", function () { post(value); if (typeof queueMergeMode !== "undefined") queueMergeMode = value; });
      mergeSeg.appendChild(b);
      return b;
    });
    row.appendChild(el("span", "k-val", ""));
    row.appendChild(mergeSeg);
    apply = function (k) {
      mergeButtons.forEach(function (b) { b.classList.toggle("on", b.dataset.state === (k.raw || "off")); });
    };
  } else if (k.kind === "currency") {
    var currency = el("select", "field-select k-currency");
    currency.setAttribute("aria-label", copy[0]);
    var selected = k.raw || k.value || "USD";
    var codes = Array.isArray(currencyCodes) ? currencyCodes.filter(function (code, index, values) {
      return typeof code === "string" && /^[A-Z]{3}$/.test(code) && values.indexOf(code) === index;
    }) : [];
    if (codes.indexOf(selected) < 0) codes.push(selected);
    var currencyNames = currencyDisplayNames();
    codes.forEach(function (code) {
      var option = el("option", "", currencyOptionLabel(code, currencyNames)); option.value = code; currency.appendChild(option);
    });
    currency.addEventListener("change", function () { post(currency.value); });
    row.appendChild(currency);
    apply = function (k) { currency.value = k.raw || k.value || "USD"; };
  } else if (k.key === "orchestrator_model") {
    // Compact model-palette-style picker — pick, never type a model id.
    var wrap = el("span", "k-edit-wrap");
    supercliOrchPicker(wrap, k, function (v) { post(v); });
    row.appendChild(wrap);
    var pickedRaw = k.raw || "";
    apply = function (k) {
      if ((k.raw || "") === pickedRaw) return;
      pickedRaw = k.raw || "";
      // Only this picker's own contents change; the row stays.
      wrap.textContent = "";
      supercliOrchPicker(wrap, k, function (v) { post(v); });
    };
  } else if (/_reasoning_effort$/.test(k.key)) {
    // A reasoning level is picked from the same levels as the main model
    // selector, never typed; the stored value stays the English level.
    var effort = el("select", "field-select k-effort");
    effort.setAttribute("aria-label", copy[0]);
    ["", "none", "minimal", "low", "medium", "high", "xhigh", "max"].forEach(function (level) {
      var option = el("option", "", level ? (typeof knobValueLabel === "function" ? knobValueLabel(level) : level) : t("stats.effortInherit"));
      option.value = level;
      effort.appendChild(option);
    });
    // The role's fast mode is a "Tryb szybki" group under the levels; the
    // select keeps showing the level, the dot marks the fast state.
    var fastKey = Object.keys(effortFastKey).find(function (key) { return effortFastKey[key] === k.key; });
    var fastOptions = [];
    if (fastKey && knobIndex[fastKey]) {
      var group = el("optgroup");
      group.label = t("model.fastMode");
      ["default", "on", "off"].forEach(function (state) {
        var option = el("option");
        option.value = "fast:" + state;
        option.dataset.state = state;
        group.appendChild(option);
        fastOptions.push(option);
      });
      effort.appendChild(group);
      row._fastKey = fastKey;
      row._applyFast = function (fk) {
        var state = fk.state === "on" || fk.state === "off" ? fk.state : "default";
        fastOptions.forEach(function (option) {
          var label = t(option.dataset.state === "default" ? "setting.task_fast_mode.inherit" : "set.value." + option.dataset.state);
          option.textContent = (option.dataset.state === state ? "● " : "○ ") + label;
        });
        row.dataset.fast = state;
      };
      row._applyFast(knobIndex[fastKey]);
    }
    effort.addEventListener("change", function () {
      var value = effort.value;
      if (value.indexOf("fast:") === 0) {
        effort.value = cur.raw || "";
        jpost("/api/config", { key: fastKey, value: value.slice(5) })
          .then(function (saved) { return refreshKnobRowsInPlace(saved); })
          .catch(function (e) { toastError(e); });
        return;
      }
      post(value);
    });
    row.appendChild(effort);
    apply = function (k) { effort.value = k.raw || ""; };
  } else if (k.kind === "int" || k.kind === "text") {
    var input = el("input", "k-edit");
    input.setAttribute("aria-label", copy[0]);
    input.addEventListener("keydown", function (e) {
      if (e.key === "Enter") { e.preventDefault(); post(input.value.trim()); }
      if (e.key === "Escape") { input.value = cur.raw || ""; input.blur(); }
    });
    input.addEventListener("blur", function () {
      if (input.value.trim() !== (cur.raw || "")) post(input.value.trim());
    });
    row.appendChild(input);
    // Many parallel agents: rate limits (429), cost, local servers serialize.
    // The note exists only while the value is high.
    var warn = null, why = null;
    apply = function (k) {
      // A field the user is typing in keeps its text.
      if (document.activeElement !== input) input.value = k.raw || "";
      var full = k.source === "default" ? knobDisplayValue(k) : "";
      input.placeholder = k.source === "default" ? knobPlaceholder(k, full) : "";
      // The full default stays readable on hover where the field is narrow.
      input.title = k.source === "default" ? full : (k.raw || "");
      var high = k.key === "max_parallel_agents" && parallelAgentsHigh(k.raw);
      if (high && !warn) {
        warn = el("div", "k-warn", t("setting.max_parallel_agents.warn"));
        warn.setAttribute("role", "note");
        name.appendChild(warn);
      } else if (!high && warn) {
        name.removeChild(warn);
        warn = null;
      }
      // The auto limit's facts (free memory, commands, 429s), from the
      // server: one line, kept in place (hidden for a set number) so the
      // rows below never move; the full text on hover.
      if (k.key === "max_parallel_agents") {
        if (!why) {
          why = el("div", "k-why", "");
          why.setAttribute("role", "note");
          name.appendChild(why);
        }
        var reasons = k.source === "default" && k.reasons && k.reasons.length ? autoLimitReasonsText(k.reasons) : "";
        setTextIfChanged(why, reasons || "\u00a0");
        why.title = reasons;
        why.style.visibility = reasons ? "" : "hidden";
      }
    };
  } else {
    var plainVal = el("span", "k-val", "");
    row.appendChild(plainVal);
    apply = function (k) { setTextIfChanged(plainVal, knobDisplayValue(k)); };
  }
  var src = el("span", "k-src", "");
  row.appendChild(src);
  row._applyKnob = function (k) {
    cur = k;
    apply(k);
    setTextIfChanged(src, knobSourceLabel(k));
    src.classList.toggle("manual", k.source !== "default");
  };
  row._applyKnob(k);
  row._knobKey = k.key;
  liveKnobRows.push(row);
  return row;
}

/* ── Appearance ── */

sections.appearance = function () {
  panelContent.innerHTML = "";
  var g = el("div", "group");
  g.appendChild(i18nEl("div", "g-label", "app.theme"));
  var seg = el("span", "seg");
  [["dark", t("app.dark")], ["midnight", t("app.midnight")], ["light", t("app.light")]].forEach(function (pair) {
    var b = el("button", ui.theme === pair[0] ? "on" : "", pair[1]);
    b.type = "button";
    b.addEventListener("click", function () {
      ui.theme = pair[0]; applyUI(); saveUI(); sections.appearance();
    });
    seg.appendChild(b);
  });
  g.appendChild(seg);
  panelContent.appendChild(g);

  function selectRow(label, key, options) {
    var gg = el("div", "group");
    var tr = el("label", "toggle-row");
    tr.appendChild(el("span", "", label));
    var sel = el("select", "field-select");
    options.forEach(function (o) {
      var opt = el("option", "", o[1]);
      opt.value = o[0];
      sel.appendChild(opt);
    });
    sel.value = ui[key];
    sel.addEventListener("change", async function () {
      ui[key] = sel.value;
      if (key === "lang") {
        var selectedLanguage = ui.lang;
        try { await loadLanguage(selectedLanguage); } catch (e) { toast(t("common.error")); }
        if (ui.lang !== selectedLanguage) return;
      }
      applyUI();
      saveUI();
      if (key === "lang") {
        $("#panel-title").textContent = t("panel." + currentSection);
        renderActiveContextControl();
        if (lastReasoningState) renderReasoning(lastReasoningState);
        sections.appearance();
      }
    });
    tr.appendChild(sel);
    gg.appendChild(tr);
    return gg;
  }
  panelContent.appendChild(selectRow(t("app.lang"), "lang", UI_LANGUAGES.map(function (language) { return [language.code, language.name]; })));
  // Font rows: a select (embedded fonts, installed Windows fonts, "Custom…"),
  // a name field shown for "Custom…" and one shared live preview.
  var fontPreview = null;
  function renderFontPreview() {
    if (!fontPreview) return;
    fontPreview.querySelector(".font-preview-text").style.fontFamily = uiFontFamily();
    fontPreview.querySelector(".font-preview-code").style.fontFamily = codeFontFamily();
  }
  function fontRow(label, key, customKey, options) {
    var gg = selectRow(label, key, options.concat([["custom", t("app.customFont")]]));
    var sel = gg.querySelector("select");
    sel.classList.add("font-select");
    sel.dataset.fontKey = key;
    var nameRow = el("label", "toggle-row font-custom-row");
    nameRow.appendChild(el("span", "", t("app.customFontName")));
    var input = el("input", "field-input font-custom-input");
    input.type = "text";
    input.maxLength = 64;
    input.spellcheck = false;
    input.value = ui[customKey] || "";
    input.dataset.fontKey = customKey;
    input.addEventListener("input", function () {
      ui[customKey] = input.value;
      applyUI();
      saveUI();
      renderFontPreview();
    });
    nameRow.appendChild(input);
    var hint = el("div", "font-custom-hint", t("app.customFontHint"));
    function syncCustom() {
      var on = sel.value === "custom";
      nameRow.hidden = !on;
      hint.hidden = !on;
    }
    sel.addEventListener("change", function () { syncCustom(); renderFontPreview(); });
    gg.appendChild(nameRow);
    gg.appendChild(hint);
    syncCustom();
    return gg;
  }
  panelContent.appendChild(fontRow(t("app.uiFont"), "uiFont", "uiFontCustom",
    [["system", t("app.systemFont")], ["inter", "Inter"], ["plex", "IBM Plex Sans"], ["atkinson", "Atkinson Hyperlegible (" + t("app.fontLatinOnly") + ")"], ["noto", "Noto Sans"],
      ["segoe", "Segoe UI"], ["aptos", "Aptos"], ["arial", "Arial"], ["tahoma", "Tahoma"], ["verdana", "Verdana"], ["trebuchet", "Trebuchet MS"], ["georgia", "Georgia"]]));
  panelContent.appendChild(fontRow(t("app.codeFont"), "codeFont", "codeFontCustom",
    [["system", t("app.systemCodeFont")], ["jetbrains", "JetBrains Mono"], ["fira", "Fira Code"], ["firalig", "Fira Code (" + t("app.fontLigatures") + ")"], ["cascadiacode", "Cascadia Code"],
      ["plexmono", "IBM Plex Mono"], ["sourcecode", "Source Code Pro"], ["cascadia", "Cascadia Mono"], ["consolas", "Consolas"], ["courier", "Courier New"], ["lucida", "Lucida Console"]]));
  fontPreview = el("div", "group font-preview");
  fontPreview.appendChild(i18nEl("div", "g-label", "app.fontPreview"));
  fontPreview.appendChild(el("p", "font-preview-text", "Zażółć gęślą jaźń · Съешь же ещё этих булок · The quick brown fox 0123456789"));
  fontPreview.appendChild(el("pre", "font-preview-code", "func main() {\n\tif a != b && n >= 0 { return \"0O 1lI → ok\" }\n}"));
  panelContent.appendChild(fontPreview);
  renderFontPreview();
  panelContent.appendChild(selectRow(t("app.scale"), "uiScale", [["auto", t("app.auto")], ["compact", "90%"], ["normal", "100%"], ["large", "110%"], ["xlarge", "125%"], ["huge", "140%"]]));

  var gn = el("div", "group");
  gn.appendChild(i18nEl("div", "g-label", "app.notify"));
  [["notifySound", t("app.sound")], ["notifyDesktop", t("app.desktop")], ["appBadge", t("app.badge")]].forEach(function (pair) {
    var tr = el("label", "toggle-row");
    tr.appendChild(el("span", "", pair[1]));
    var cb = document.createElement("input");
    cb.type = "checkbox";
    cb.checked = !!ui[pair[0]];
    cb.addEventListener("change", function () {
      ui[pair[0]] = cb.checked;
      saveUI();
      if (pair[0] === "appBadge") updateAppBadge();
      if (pair[0] === "notifyDesktop" && cb.checked && window.Notification && Notification.permission === "default") {
        Notification.requestPermission();
      }
    });
    tr.appendChild(cb);
    gn.appendChild(tr);
  });
  panelContent.appendChild(gn);
};

function sessionRuntimePreferenceGroup() {
  var gs = el("div", "group");
  gs.appendChild(i18nEl("div", "g-label", "session.runtime"));
  var sr = el("label", "toggle-row");
  var sc = el("span");
  sc.appendChild(i18nEl("span", "", "session.runtime"));
  sc.appendChild(i18nEl("span", "toggle-hint", "session.runtimeHint"));
  sr.appendChild(sc);
  var sessionRuntime = document.createElement("input");
  sessionRuntime.type = "checkbox";
  sessionRuntime.checked = !!ui.rememberSessionRuntime;
  sessionRuntime.addEventListener("change", function () {
    ui.rememberSessionRuntime = sessionRuntime.checked;
    saveUI();
  });
  sr.appendChild(sessionRuntime);
  gs.appendChild(sr);
  return gs;
}

// "Reopen the last conversation" is a browser-side preference, drawn like the
// other switches (state buttons and a source column) in the startup group.
function resumeLastSessionRow() {
  var row = el("div", "knob-row");
  var name = i18nEl("div", "k-name", "session.resumeLast");
  name.appendChild(i18nEl("small", "", "session.resumeLastHint"));
  row.appendChild(name);
  // Like the other switches: the value column names the default state.
  var val = el("span", "k-val", "");
  row.appendChild(val);
  var seg = el("span", "seg");
  var src = el("span", "k-src", "");
  var buttons = [true, false].map(function (value) {
    var b = i18nEl("button", "", value ? "set.state.on" : "set.state.off");
    b.type = "button";
    b.addEventListener("click", function () {
      ui.resumeLastSession = value;
      saveUI();
      apply();
    });
    seg.appendChild(b);
    return b;
  });
  function apply() {
    var on = ui.resumeLastSession === true;
    buttons[0].classList.toggle("on", on);
    buttons[1].classList.toggle("on", !on);
    setTextIfChanged(src, t(on ? "set.source.manual" : "set.source.default"));
    setTextIfChanged(val, on ? "" : t("set.value.off"));
    src.classList.toggle("manual", on);
  }
  registerLanguageRefresh(src, apply);
  apply();
  row.appendChild(seg);
  row.appendChild(src);
  return row;
}

/* ── Models (visibility management) ── */

var modelProviderTab = "";
var modelSettingsSearch = "";

// "memory: 2.0 GB free beyond the 2.0 GB reserve, ...; at most 32" in the UI
// language: one catalog line per reason code, {name} filled from its facts.
function autoLimitReasonsText(reasons) {
  return reasons.map(function (r) {
    var key = "setting.max_parallel_agents.reason." + r.code;
    var text = t(key);
    if (text === key) return r.code;
    var args = r.args || {};
    Object.keys(args).forEach(function (name) { text = text.split("{" + name + "}").join(String(args[name])); });
    return text;
  }).join("; ");
}
