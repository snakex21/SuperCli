"use strict";

sections.data = async function () {
  panelContent.innerHTML = "";
  panelContent.appendChild(i18nEl("div", "note", "data.hint"));
  var status;
  try { status = await j("/api/data/status"); }
  catch (e) { panelContent.appendChild(el("div", "note", e.message)); return; }
  var facts = el("div", "data-facts");
  [["data.sessions", status.sessions], ["data.memories", status.memory_entries], ["data.goals", status.goals]].forEach(function (item) {
    var fact = el("div", "data-fact");
    fact.appendChild(el("span", "", t(item[0])));
    fact.appendChild(el("strong", "", fmtCompactNumber(item[1] || 0)));
    facts.appendChild(fact);
  });
  panelContent.appendChild(facts);
  if (status.import_pending) panelContent.appendChild(i18nEl("div", "data-pending", "data.importPending"));

  function dataAction(title, hint, button) {
    var row = el("div", "data-action"), copy = el("div", "data-action-copy");
    copy.appendChild(el("strong", "", title)); copy.appendChild(el("span", "", hint));
    row.appendChild(copy); row.appendChild(button); return row;
  }
  var backup = el("div", "group data-group"); backup.appendChild(i18nEl("div", "g-label", "data.backup"));
  var exportBtn = i18nEl("button", "btn", "data.export"); exportBtn.type = "button";
  exportBtn.addEventListener("click", function () {
    var link = document.createElement("a"); link.href = "/api/data/export"; link.download = "";
    document.body.appendChild(link); link.click(); link.remove();
  });
  backup.appendChild(dataAction(t("data.export"), t("data.exportHint"), exportBtn));
  var fullExportBtn = i18nEl("button", "btn", "data.exportFull"); fullExportBtn.type = "button";
  fullExportBtn.addEventListener("click", function () {
    var link = document.createElement("a"); link.href = "/api/data/export/full"; link.download = "";
    document.body.appendChild(link); link.click(); link.remove();
  });
  backup.appendChild(dataAction(t("data.exportFull"), t("data.exportFullHint"), fullExportBtn));
  var importBtn = i18nEl("button", "btn", "data.import"); importBtn.type = "button";
  var importInput = document.createElement("input"); importInput.type = "file"; importInput.accept = ".zip,application/zip"; importInput.hidden = true;
  importBtn.addEventListener("click", function () { importInput.click(); });
  importInput.addEventListener("change", async function () {
    if (!importInput.files || !importInput.files[0]) return;
    var selectedFile = importInput.files[0];
    importBtn.disabled = true;
    var form = new FormData(); form.append("backup", selectedFile);
    try {
      var response = await fetch("/api/data/import", { method:"POST", body:form });
      if (!response.ok) throw new Error((await response.text()).trim() || String(response.status));
      toast(t("data.importReady")); await sections.data();
    } catch (e) { toast(e.message); importBtn.disabled = false; }
    finally { importInput.value = ""; }
  });
  var importRow = dataAction(t("data.import"), t("data.importHint"), importBtn); importRow.appendChild(importInput); backup.appendChild(importRow);
  var sessionImportBtn = i18nEl("button", "btn", "data.importSession"); sessionImportBtn.type = "button";
  var sessionImportInput = document.createElement("input"); sessionImportInput.type = "file"; sessionImportInput.accept = ".json,application/json"; sessionImportInput.hidden = true;
  sessionImportBtn.addEventListener("click", function () { sessionImportInput.click(); });
  sessionImportInput.addEventListener("change", async function () {
    if (!sessionImportInput.files || !sessionImportInput.files[0]) return;
    var sessionFile = sessionImportInput.files[0];
    sessionImportBtn.disabled = true;
    var form = new FormData(); form.append("session", sessionFile);
    try {
      var response = await fetch("/api/session/import", { method:"POST", body:form });
      if (!response.ok) throw new Error((await response.text()).trim() || String(response.status));
      var result = await response.json();
      toast(t("data.importSessionDone") + (result.title ? ": " + result.title : ""));
      if (typeof loadSessions === "function") await loadSessions();
      if (result.id && typeof resumeSession === "function") await resumeSession(result.id);
    } catch (e) { toast(e.message); }
    finally { sessionImportBtn.disabled = false; sessionImportInput.value = ""; }
  });
  var sessionImportRow = dataAction(t("data.importSession"), t("data.importSessionHint"), sessionImportBtn); sessionImportRow.appendChild(sessionImportInput); backup.appendChild(sessionImportRow);
  panelContent.appendChild(backup);

  var danger = el("div", "group data-group danger-zone"); danger.appendChild(i18nEl("div", "g-label", "data.danger"));
  // The row describes the action; the confirmation asks. Nothing to delete:
  // the button is disabled.
  function destructiveAction(labelKey, hintKey, confirmKey, action, count, after) {
    var button = el("button", "btn danger", t(labelKey)); button.type = "button"; button.disabled = streaming || count === 0;
    button.addEventListener("click", async function () {
      if (!await appConfirm(t(confirmKey), {
        title: t(labelKey), danger: true, confirmLabel: t("common.remove"),
      })) return;
      button.disabled = true;
      try { await jpost("/api/data/clear", { action:action }); toast(t("data.cleared")); if (after) after(); await sections.data(); }
      catch (e) { toast(e.message); button.disabled = false; }
    });
    danger.appendChild(dataAction(t(labelKey), t(hintKey), button));
  }
  destructiveAction("data.clearSessions", "data.clearSessionsHint", "data.confirmSessions", "sessions", status.sessions, function () { newSession(); loadSessions(); renderStats(); });
  destructiveAction("data.clearMemory", "data.clearMemoryHint", "data.confirmMemory", "memory", status.memory_entries, function () {});
  panelContent.appendChild(danger);
};

var memoryPanelSignature = "";
// opts.live: background refresh after a memory write (agent tool, another
// window) — silent, skipped for identical data, scroll preserved.
sections.memory = async function (opts) {
  var live = !!(opts && opts.live);
  var got;
  if (!live) await refreshMemoryIndicator();
  try { got = await j("/api/memory?limit=100"); } catch (e) {
    if (live) return;
    panelContent.innerHTML = '<div class="note">' + escHtml(e.message) + "</div>";
    return;
  }
  if (live) {
    if (overlay.hidden || currentSection !== "memory" || JSON.stringify(got || []) === memoryPanelSignature) return;
    preservePanelState(function () { renderMemoryPanel(got); });
    return;
  }
  renderMemoryPanel(got);
};
// Memory kinds and the tags SuperCli sets itself read in the UI language;
// anything else (a tag the model chose) stays as written.
function memoryScopeText(scope) {
  scope = String(scope || "");
  return /^(fact|decision|task-log|preference)$/.test(scope) ? t("mem.scope." + scope) : scope;
}
function memoryTagText(tag) {
  tag = String(tag || "");
  return tag === "session" || tag === "cross-session" ? t("mem.tag." + tag) : tag;
}
// A conversation summary SuperCli saves on its own (web-session-*) is stored
// for the model in English; its headings are shown in the UI language. The
// quoted conversation text stays as it was written.
function memoryDisplayContent(m) {
  var content = String((m && m.content) || "");
  if (!m || String(m.id || "").indexOf("web-session-") !== 0) return content;
  return content
    .replace(/^Conversation (\S+) — started:/m, function (_, id) { return t("mem.capsule.started").replace("{id}", id); })
    .replace(/^Conversation (\S+) — recent work:/m, function (_, id) { return t("mem.capsule.recent").replace("{id}", id); })
    .replace(/^Conversation (\S+)$/m, function (_, id) { return t("mem.capsule.title").replace("{id}", id); })
    .replace(/^User: /gm, function () { return t("mem.capsule.user") + ": "; })
    .replace(/^Assistant result: /gm, function () { return t("mem.capsule.assistant") + ": "; });
}
function renderMemoryPanel(got) {
  memoryPanelSignature = JSON.stringify(got || []);
  panelContent.innerHTML = "";
  var g = el("div", "group");
  g.appendChild(i18nEl("div", "g-label", "panel.memory"));
  if (memorySwitchState && !memorySwitchState.enabled) g.appendChild(i18nEl("div", "note memory-off-banner", "memory.offBanner"));
  var tools = el("div", "memory-tools");
  var dedupBtn = i18nEl("button", "btn", "mem.dedup");
  dedupBtn.type = "button";
  dedupBtn.addEventListener("click", async function () {
    dedupBtn.disabled = true;
    try {
      var res = await jpost("/api/memory", { action: "dedup" });
      toast((res && res.removed ? res.removed + " " : "") + t("mem.dedupDone"));
      await sections.memory();
    } catch (e) { toast(e.message); dedupBtn.disabled = false; }
  });
  tools.appendChild(dedupBtn);
  g.appendChild(tools);
  if (!got || !got.length) g.appendChild(i18nEl("div", "note", "mem.empty"));
  (got || []).forEach(function (m) {
    var row = el("div", "list-row");
    var main = el("div", "lr-main");
    var title = el("div", "lr-title", memoryDisplayContent(m));
    title.style.whiteSpace = "normal";
    main.appendChild(title);
    main.appendChild(el("div", "lr-sub", [memoryScopeText(m.scope), (m.tags || []).map(memoryTagText).join(", "), fmtWhen(m.updated_at)].filter(Boolean).join(" \u00b7 ")));
    row.appendChild(main);
    var delBtn = i18nEl("button", "btn danger mem-del", "mem.delete");
    delBtn.type = "button";
    delBtn.title = t("mem.delete");
    delBtn.addEventListener("click", async function () {
      if (!await appConfirm(t("mem.deleteConfirm"), { title: t("mem.delete"), danger: true, confirmLabel: t("common.remove") })) return;
      delBtn.disabled = true;
      try {
        await j("/api/memory?id=" + encodeURIComponent(m.id), { method: "DELETE" });
        toast(t("mem.deleted"));
        await sections.memory();
      } catch (e) { toast(e.message); delBtn.disabled = false; }
    });
    row.appendChild(delBtn);
    g.appendChild(row);
  });
  panelContent.appendChild(g);
}

/* ── Persistent memory switch ([memory] enabled) ── */

// Last effective state from /api/memory/status: {enabled, source}. Null until
// the first answer arrives; the indicator stays hidden while unknown.
var memorySwitchState = null;
function memorySourceText(source) {
  return t("memory.source." + (["flag", "env", "project", "config"].indexOf(source) >= 0 ? source : "default"));
}
async function refreshMemoryIndicator() {
  var chip = $("#memory-off-chip");
  try { memorySwitchState = await j("/api/memory/status"); } catch (e) { return memorySwitchState; }
  if (chip) {
    var off = !!memorySwitchState && memorySwitchState.enabled === false;
    chip.hidden = !off;
    if (off) {
      chip.textContent = t("memory.offChip");
      chip.title = t("memory.offChipTitle").replace("{source}", memorySourceText(memorySwitchState.source));
      chip.setAttribute("aria-label", chip.title);
    }
  }
  return memorySwitchState;
}
// Settings → Memory group: the effective state for the active project (a
// project config, env var or launch flag can differ from the global toggle)
// and the existing confirmed "clear memory" action.
function appendMemoryExtras(group) {
  var note = el("div", "note memory-status-note", "");
  group.appendChild(note);
  refreshMemoryIndicator().then(function (st) {
    if (!st) return;
    note.textContent = t("memory.effective")
      .replace("{state}", t(st.enabled ? "memory.stateOn" : "memory.stateOff"))
      .replace("{source}", memorySourceText(st.source));
  });
  var clear = el("button", "btn danger", t("data.clearMemory")); clear.type = "button";
  clear.addEventListener("click", async function () {
    if (!await appConfirm(t("data.confirmMemory"), { title: t("data.clearMemory"), danger: true, confirmLabel: t("common.remove") })) return;
    clear.disabled = true;
    try { await jpost("/api/data/clear", { action: "memory" }); toast(t("data.cleared")); }
    catch (e) { toast(e.message); }
    finally { clear.disabled = false; }
  });
  group.appendChild(clear);
}
function initMemoryIndicator() {
  var chip = $("#memory-off-chip");
  if (chip) chip.addEventListener("click", function () { openPanel("settings"); });
  refreshMemoryIndicator();
  // A project switch can carry its own [memory] override; config edits from
  // the TUI land in the same file, so a slow poll keeps the chip honest.
  var ws = $("#workspace");
  if (ws && typeof MutationObserver === "function") {
    new MutationObserver(function () { refreshMemoryIndicator(); }).observe(ws, { childList: true, characterData: true, subtree: true });
  }
  setInterval(refreshMemoryIndicator, 30000);
}

/* ── Goal ── */

function goalStatus(status) { return t("goal.status." + status); }

async function goalMutate(button, body) {
  if (button) button.disabled = true;
  goalMutationsPending++;
  try {
    if (!body.scope) body.scope = goalPanelScope;
    var got = await jpost("/api/goal", body);
    if (["assign", "set", "resume", "set_status"].indexOf(body.action) >= 0) {
      var catalog = await j("/api/goal?catalog=1&scope=" + encodeURIComponent(goalPanelScope));
      goalUnassigned = catalog.unassigned; goalPaused = catalog.paused;
    }
    renderGoalPanel(got);
    if ($("#side-tab-goal").classList.contains("active")) renderSideGoal(body.scope === "global" ? await j("/api/goal") : got);
    toast(t("goal.updated"));
  } catch (e) {
    toast(e.message);
    if (button) button.disabled = false;
  } finally {
    goalMutationsPending--;
  }
}

function goalInput(placeholder, multiline) {
  var input = el(multiline ? "textarea" : "input", "field-input goal-input");
  input.placeholder = placeholder;
  if (!multiline) input.type = "text";
  return input;
}

function renderGoalCreate() {
  var empty = el("div", "goal-empty");
  empty.appendChild(i18nEl("div", "goal-empty-title", "goal.none"));
  empty.appendChild(i18nEl("div", "note", "goal.noneHint"));
  var form = el("form", "goal-create-form");
  var title = goalInput(t("goal.title"), false);
  title.required = true;
  var description = goalInput(t("goal.description"), true);
  var criteria = goalInput(t("goal.criteria"), true);
  var submit = i18nEl("button", "btn primary", "goal.create");
  submit.type = "submit";
  form.appendChild(title);
  form.appendChild(description);
  form.appendChild(criteria);
  form.appendChild(submit);
  form.addEventListener("submit", function (ev) {
    ev.preventDefault();
    var value = title.value.trim();
    if (!value) { title.focus(); return; }
    goalMutate(submit, { action: "set", title: value, description: description.value.trim(),
      success_criteria: criteria.value.trim(), parent_session_id: activeSessionID });
  });
  empty.appendChild(form);
  panelContent.appendChild(empty);
  title.focus();
}

function goalTaskAction(label, task, status, goalID) {
  var button = el("button", "goal-task-action", label);
  button.type = "button";
  button.addEventListener("click", function () {
    goalMutate(button, { action: "set_task_status", goal_id: goalID, task_seq: task.seq, status: status });
  });
  return button;
}

function renderGoalVerification(got) {
  var section = el("section", "group goal-verification status-" + (got.verification_status || "pending"));
  section.appendChild(i18nEl("div", "g-label", "goal.verification"));
  var state = el("div", "goal-verification-state");
  var mark = el("span", "goal-verification-mark");
  state.appendChild(mark);
  var copy = el("div", "goal-verification-copy");
  if (!got.ready_for_verification) {
    copy.appendChild(i18nEl("div", "goal-verification-title", "goal.verificationWaiting"));
    copy.appendChild(i18nEl("div", "goal-verification-hint", "goal.finishBlocked"));
  } else if (got.verification_status === "passed") {
    copy.appendChild(i18nEl("div", "goal-verification-title", "goal.verificationPassed"));
    if (got.verification_evidence) {
      copy.appendChild(el("div", "goal-verification-evidence", got.verification_evidence));
    }
  } else {
    copy.appendChild(el("div", "goal-verification-title",
      got.verification_status === "failed" ? t("goal.verificationFailed") : t("goal.awaitingVerification")));
    copy.appendChild(i18nEl("div", "goal-verification-hint", "goal.verificationReady"));
    if (got.verification_evidence) {
      copy.appendChild(el("div", "goal-verification-evidence", got.verification_evidence));
    }
  }
  state.appendChild(copy);
  section.appendChild(state);

  if (got.ready_for_verification && got.verification_status !== "passed") {
    var form = el("form", "goal-verify-form");
    var evidence = goalInput(t("goal.verifyPlaceholder"), true);
    evidence.required = true;
    var actions = el("div", "goal-verify-actions");
    var pass = i18nEl("button", "btn primary", "goal.verifyPass");
    pass.type = "submit";
    var fail = i18nEl("button", "btn", "goal.verifyFail");
    fail.type = "button";
    actions.appendChild(pass);
    actions.appendChild(fail);
    form.appendChild(evidence);
    form.appendChild(actions);
    function verify(passed, button) {
      var value = evidence.value.trim();
      if (!value) { evidence.focus(); return; }
      goalMutate(button, { action: "verify", goal_id: got.id, passed: passed, text: value });
    }
    form.addEventListener("submit", function (ev) { ev.preventDefault(); verify(true, pass); });
    fail.addEventListener("click", function () { verify(false, fail); });
    section.appendChild(form);
  }
  return section;
}

function renderGoalPanel(got) {
  goalCreateOpen = false;
  goalPanelSignature = goalPanelDataSignature(got);
  panelContent.innerHTML = "";
  var controls = el("div", "goal-head-actions");
  var scope = el("select", "field-input");
  scope.setAttribute("aria-label", t("goal.scope.project"));
  ["project", "global"].forEach(function (value) {
    var option = el("option", "", t("goal.scope." + value)); option.value = value; scope.appendChild(option);
  });
  scope.value = goalPanelScope;
  scope.addEventListener("change", function () { goalPanelScope = scope.value; sections.goal(); });
  controls.appendChild(scope);
  var create = i18nEl("button", "btn", "goal.create");
  create.type = "button";
  create.addEventListener("click", function () { goalCreateOpen = true; panelContent.innerHTML = ""; panelContent.appendChild(controls); renderGoalCreate(); });
  // Without a goal the form below is already open: one "Create goal" button.
  if (got) controls.appendChild(create);
  panelContent.appendChild(controls);
  renderUnassignedGoals();
  renderPausedGoals();
  if (!got) {
    renderGoalCreate();
    return;
  }

  var head = el("section", "goal-overview");
  var copy = el("div", "goal-overview-copy");
  var eyebrow = el("div", "goal-eyebrow");
  eyebrow.appendChild(el("span", "goal-live-dot"));
  eyebrow.appendChild(document.createTextNode(goalStatus(got.status) + " · " + t("goal.scope." + got.scope)));
  copy.appendChild(eyebrow);
  copy.appendChild(el("h3", "goal-title", got.title));
  if (got.description) {
    var desc = el("div", "goal-detail");
    desc.appendChild(i18nEl("span", "goal-detail-label", "goal.descriptionLabel"));
    desc.appendChild(el("span", "", got.description));
    copy.appendChild(desc);
  }
  if (got.success_criteria) {
    var criteria = el("div", "goal-detail");
    criteria.appendChild(i18nEl("span", "goal-detail-label", "goal.criteriaLabel"));
    criteria.appendChild(el("span", "", got.success_criteria));
    copy.appendChild(criteria);
  }
  head.appendChild(copy);
  var goalActions = el("div", "goal-head-actions");
  var finish = i18nEl("button", "btn primary", "goal.finish");
	finish.disabled = !got.can_finish;
	if (!got.can_finish) finish.title = t("goal.finishBlocked");
  finish.addEventListener("click", async function () {
    if (await appConfirm(t("goal.finishConfirm"), {
      title: t("goal.finish"), confirmLabel: t("goal.finish"),
    })) goalMutate(finish, { action: "set_status", goal_id: got.id, status: "done" });
  });
  var abandon = i18nEl("button", "btn danger", "goal.abandon");
  abandon.addEventListener("click", async function () {
    if (await appConfirm(t("goal.abandonConfirm"), {
      title: t("goal.abandon"), danger: true, confirmLabel: t("goal.abandon"),
    })) goalMutate(abandon, { action: "set_status", goal_id: got.id, status: "abandoned" });
  });
  var target = got.scope === "global" ? "project" : "global";
  var assign = el("button", "btn", t("goal.assign." + target));
  assign.type = "button";
  assign.addEventListener("click", function () { goalMutate(assign, { action: "assign", goal_id: got.id, target: target }); });
  goalActions.appendChild(assign);
  goalActions.appendChild(finish);
  goalActions.appendChild(abandon);
  head.appendChild(goalActions);
  panelContent.appendChild(head);

  var tasks = got.tasks || [];
  var terminal = tasks.filter(function (task) { return task.status === "done" || task.status === "skipped"; }).length;
  var group = el("section", "group goal-task-group");
  var label = i18nEl("div", "g-label", "goal.tasks");
  label.appendChild(el("span", "g-act", tasks.length ? terminal + " / " + tasks.length : ""));
  group.appendChild(label);
  if (tasks.length) {
    var progress = el("div", "goal-progress");
    var bar = el("span");
    bar.style.width = (terminal * 100 / tasks.length) + "%";
    progress.appendChild(bar);
    progress.setAttribute("aria-label", t("goal.progress") + ": " + terminal + " / " + tasks.length);
    group.appendChild(progress);
  }
  if (!tasks.length) group.appendChild(i18nEl("div", "goal-no-tasks", "goal.noTasks"));
  tasks.forEach(function (task) {
    var row = el("div", "goal-task status-" + task.status);
    var mark = task.status === "done" ? "✓" : (task.status === "skipped" ? "—" : (task.status === "in_progress" ? "●" : "○"));
    row.appendChild(el("span", "goal-task-mark", mark));
    var taskCopy = el("div", "goal-task-copy");
    taskCopy.appendChild(el("div", "goal-task-title", task.title));
    taskCopy.appendChild(el("div", "goal-task-status", goalStatus(task.status)));
    row.appendChild(taskCopy);
    var actions = el("div", "goal-task-actions");
    if (task.status === "pending") actions.appendChild(goalTaskAction(t("goal.start"), task, "in_progress", got.id));
    if (task.status === "pending" || task.status === "in_progress") {
      actions.appendChild(goalTaskAction(t("goal.complete"), task, "done", got.id));
      actions.appendChild(goalTaskAction(t("goal.skip"), task, "skipped", got.id));
    } else {
      actions.appendChild(goalTaskAction(t("goal.reopen"), task, "pending", got.id));
    }
    row.appendChild(actions);
    group.appendChild(row);
  });
  var addForm = el("form", "goal-inline-form");
  var taskInput = goalInput(t("goal.taskPlaceholder"), false);
  var add = i18nEl("button", "btn", "goal.addTask");
  add.type = "submit";
  addForm.appendChild(taskInput);
  addForm.appendChild(add);
  addForm.addEventListener("submit", function (ev) {
    ev.preventDefault();
    var value = taskInput.value.trim();
    if (!value) { taskInput.focus(); return; }
    goalMutate(add, { action: "add_task", goal_id: got.id, title: value });
  });
  group.appendChild(addForm);
  panelContent.appendChild(group);
	panelContent.appendChild(renderGoalVerification(got));

  var notes = el("section", "group goal-notes");
  notes.appendChild(i18nEl("div", "g-label", "goal.notes"));
  if (got.notes) notes.appendChild(el("div", "goal-notes-history", got.notes));
  var noteForm = el("form", "goal-inline-form");
  var noteInput = goalInput(t("goal.notePlaceholder"), false);
  var addNote = i18nEl("button", "btn", "goal.addNote");
  addNote.type = "submit";
  noteForm.appendChild(noteInput);
  noteForm.appendChild(addNote);
  noteForm.addEventListener("submit", function (ev) {
    ev.preventDefault();
    var value = noteInput.value.trim();
    if (!value) { noteInput.focus(); return; }
    goalMutate(addNote, { action: "add_note", goal_id: got.id, text: value });
  });
  notes.appendChild(noteForm);
  panelContent.appendChild(notes);
}

function renderUnassignedGoals() {
  if (!goalUnassigned.length) return;
  var group = el("section", "group");
  group.appendChild(i18nEl("div", "g-label", "goal.unassigned"));
  goalUnassigned.forEach(function (goal) {
    var row = el("div", "goal-task");
    row.appendChild(el("div", "goal-task-copy", goal.title));
    ["project", "global"].forEach(function (target) {
      var button = el("button", "btn", t("goal.assign." + target));
      button.type = "button";
      button.addEventListener("click", function () { goalMutate(button, { action: "assign", goal_id: goal.id, target: target }); });
      row.appendChild(button);
    });
    group.appendChild(row);
  });
  panelContent.appendChild(group);
}

function renderPausedGoals() {
  if (!goalPaused.length) return;
  var group = el("section", "group");
  group.appendChild(el("div", "g-label", goalStatus("paused")));
  goalPaused.forEach(function (goal) {
    var row = el("div", "goal-task");
    row.appendChild(el("div", "goal-task-copy", goal.title + " · " + t("goal.scope." + goal.scope)));
    var button = i18nEl("button", "btn", "goal.start");
    button.type = "button";
    button.addEventListener("click", function () { goalMutate(button, { action: "resume", goal_id: goal.id }); });
    row.appendChild(button);
    group.appendChild(row);
  });
  panelContent.appendChild(group);
}
