"use strict";

/* ═══ projects ═══ */
var projectDeleteCheckpointsOnRemove = false;
var projectCleanupPending = false;
// Unlike projectEpoch, this advances before a workspace change is acknowledged.
var projectTransitionSeq = 0;
// "Running now" (side panel, above the tabs): every conversation that works
// right now, in any project — its own turn (live run) or its background
// workers. Rows come from the sync stream's in-memory state (syncRuns,
// syncBackgroundCounts/syncBackgroundInfo); nothing is fetched for them.
// The list is never rebuilt: rows are added, moved or removed one by one and
// only text that changed is written, so nothing flickers.
var runningNowProjectPath = "", runningNowTimer = null, runningNowOpening = false;
var runningNowRows = Object.create(null);

function runningNowClock(ms) {
  var seconds = Math.floor(Math.max(0, ms) / 1000), h = Math.floor(seconds / 3600), m = Math.floor(seconds % 3600 / 60);
  var ss = String(seconds % 60).padStart(2, "0");
  return h > 0 ? h + ":" + String(m).padStart(2, "0") + ":" + ss : m + ":" + ss;
}

function runningNowItems() {
  var byID = Object.create(null), out = [];
  var runs = typeof syncRuns === "undefined" ? {} : syncRuns;
  var counts = typeof syncBackgroundCounts === "undefined" ? {} : syncBackgroundCounts;
  var infos = typeof syncBackgroundInfo === "undefined" ? {} : syncBackgroundInfo;
  Object.keys(runs).forEach(function (id) {
    var run = runs[id];
    if (!run) return;
    byID[id] = {id: id, run: run, project_path: run.project_path || "", project_name: run.project_name || "", title: run.title || "",
      started: run.startedAtMS || run.started_at_ms || 0, workers: counts[id] || 0};
  });
  Object.keys(counts).forEach(function (id) {
    if (!(counts[id] > 0)) return;
    if (byID[id]) return;
    var info = infos[id] || {};
    byID[id] = {id: id, run: null, project_path: info.project_path || "", project_name: info.project_name || "", title: info.title || "",
      started: info.started_at_ms || 0, workers: counts[id], info: info};
  });
  Object.keys(byID).forEach(function (id) {
    var item = byID[id];
    // A run's frames may come without a project/title (own run before its
    // details): the workers' details fill the gap.
    var info = infos[id];
    if (info) {
      if (!item.project_path) { item.project_path = info.project_path || ""; item.project_name = info.project_name || ""; }
      if (!item.title) item.title = info.title || "";
    }
    out.push(item);
  });
  return out.sort(function (a, b) { return (a.started || 0) - (b.started || 0) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0); });
}

function runningNowStatus(item) {
  var run = item.run, parts = [];
  if (run) {
    if (run.state === "waiting_answer") parts.push(t("project.waitingAnswer"));
    else if (run.tool) parts.push(t("runningNow.tool").replace("{n}", run.tool));
    else parts.push(t("runningNow.generating"));
  }
  if (item.workers > 0) parts.push(tn("runningNow.workers", item.workers));
  return parts.join(" · ");
}

function runningNowCounters(item) {
  var src = item.run || item.info || {};
  var steps = src.steps || 0, tokens = (src.tok_in || 0) + (src.tok_out || 0);
  var parts = [runningNowClock(item.started > 0 ? syncServerNow() - item.started : 0)];
  if (steps > 0) parts.push(tn("task.stepCount", steps));
  if (tokens > 0) parts.push(fmtCompactNumber(tokens) + " tok");
  return parts.join(" · ");
}

// Changes only the text node's value (one characterData mutation); the
// element and its text node stay.
function runningNowSetText(node, text) {
  if (!node || node.textContent === text) return;
  var only = node.firstChild;
  if (only && only === node.lastChild && only.nodeType === 3 && text) only.nodeValue = text;
  else node.textContent = text;
}

function runningNowRow(id) {
  var row = runningNowRows[id];
  if (row) return row;
  var button = el("button", "side-item running-now-item");
  button.type = "button";
  button.dataset.sessionId = id;
  var title = el("span", "t running-now-title");
  var meta = el("span", "s running-now-meta");
  var project = el("span", "running-now-project");
  var here = el("span", "running-now-here");
  var status = el("span", "running-now-status");
  meta.appendChild(project);
  meta.appendChild(here);
  meta.appendChild(status);
  var counters = el("span", "s running-now-counters");
  button.appendChild(title);
  button.appendChild(meta);
  button.appendChild(counters);
  button.addEventListener("click", function () { openRunningNow(id); });
  row = runningNowRows[id] = {node: button, title: title, project: project, here: here, status: status, counters: counters};
  return row;
}

function renderRunningNow() {
  var section = $("#running-now"), list = $("#running-now-list");
  if (!section || !list) return;
  var items = runningNowItems(), keep = Object.create(null);
  items.forEach(function (item, index) {
    keep[item.id] = true;
    var row = runningNowRow(item.id), node = row.node;
    var title = item.title || t("project.runningTitle");
    var project = item.project_name || item.project_path || "";
    var here = !!item.project_path && item.project_path === runningNowProjectPath;
    runningNowSetText(row.title, title);
    runningNowSetText(row.project, project);
    runningNowSetText(row.here, here ? t("runningNow.thisProject") : "");
    if (row.here.hidden !== !here) row.here.hidden = !here;
    runningNowSetText(row.status, runningNowStatus(item));
    runningNowSetText(row.counters, runningNowCounters(item));
    var label = t("project.openRunning") + ": " + title + (project ? " — " + project : "");
    if (node.title !== title + (project ? " — " + project : "")) node.title = title + (project ? " — " + project : "");
    if (node.getAttribute("aria-label") !== label) node.setAttribute("aria-label", label);
    if (node.classList) {
      if (node.classList.contains("current-project") !== here) node.classList.toggle("current-project", here);
      var open = typeof activeSessionID !== "undefined" && activeSessionID === item.id;
      if (node.classList.contains("active") !== open) node.classList.toggle("active", open);
    }
    // Order by start; move a row only when it is out of place.
    if (list.children[index] !== node) list.insertBefore(node, list.children[index] || null);
  });
  Object.keys(runningNowRows).forEach(function (id) {
    if (keep[id]) return;
    var node = runningNowRows[id].node;
    if (node.parentNode) node.parentNode.removeChild(node);
    delete runningNowRows[id];
  });
  if (section.hidden !== !items.length) section.hidden = !items.length;
  // The clock ticks only while something runs; each tick rewrites only text
  // that changed (the elapsed time), never the rows.
  if (items.length && runningNowTimer === null) runningNowTimer = setInterval(renderRunningNow, 1000);
  if (!items.length && runningNowTimer !== null) { clearInterval(runningNowTimer); runningNowTimer = null; }
}

async function openRunningNow(id) {
  if (runningNowOpening) return;
  var item = runningNowItems().find(function (it) { return it.id === id; });
  if (!item) return;
  runningNowOpening = true;
  try {
    // projectAction detaches the current run and resets only this view. Await
    // the switch before attaching through the ordinary history + sync path.
    if (item.project_path && item.project_path !== runningNowProjectPath && !await projectAction("use", item.project_path)) return;
    if (typeof activeSessionID !== "undefined" && activeSessionID === id) return;
    await resumeSession(id, {id: id, title: item.title});
  } finally { runningNowOpening = false; }
}

async function loadProjects() {
  var list = $("#project-list");
  try {
    var got = await j("/api/projects");
    projectDeleteCheckpointsOnRemove = got.delete_checkpoints_on_remove === true;
    list.innerHTML = "";
    var projects = got.projects || [];
    var current = projects.find(function (project) { return project.cwd; });
    runningNowProjectPath = current ? current.path : "";
    renderRunningNow();
    if (!projects.length) {
      list.appendChild(i18nEl("div", "side-empty", "side.noProjects"));
      return;
    }
    projects.forEach(function (p) {
      // running: a conversation of this project is still working, possibly
      // left going after switching here from that project.
      // workers/reports: background workers of its conversations still run,
      // or their reports wait for the user.
      var busy = p.running > 0 || p.workers > 0 || p.reports > 0;
      var b = el("div", "side-item project-item" + (p.cwd ? " active" : "") + (busy ? " running" : ""));
      var select = el("button", "project-select");
      select.type = "button";
      var tspan = el("span", "t");
      if (p.cwd) tspan.appendChild(el("span", "dot", "●"));
      tspan.appendChild(document.createTextNode(p.name || p.path));
      select.appendChild(tspan);
      var pmeta = el("span", "s", p.path);
      if (p.workers > 0) {
        var wchip = el("span", "side-bg", t("background.agents").replace("{n}", String(p.workers)));
        wchip.title = t("background.agentsHint");
        pmeta.appendChild(wchip);
      }
      if (p.reports > 0) pmeta.appendChild(el("span", "side-reports", tn("background.reportsWaiting", p.reports)));
      select.appendChild(pmeta);
      select.title = p.path;
      b.appendChild(select);
      var actions = el("span", "session-actions project-actions");
      var edit = el("button", "session-action rename", "✎");
      edit.type = "button";
      edit.title = t("project.changeFolder");
      edit.setAttribute("aria-label", t("project.changeFolder"));
      async function changeFolder(e) {
        e.stopPropagation();
        if (streaming) { toast(t("project.stopRun")); return; }
        try {
          var picked = await j("/api/folder-picker");
          if (picked && picked.path) await projectAction("relocate", p.path, "", picked.path);
        } catch (error) { toast(error.message); }
      }
      edit.addEventListener("click", changeFolder);
      actions.appendChild(edit);
      var clear = el("button", "session-action delete checkpoint-cleanup", "⌫");
      clear.type = "button";
      clear.title = t("project.clearCheckpoints");
      clear.setAttribute("aria-label", clear.title);
      clear.setAttribute("data-i18n-title", "project.clearCheckpoints");
      clear.setAttribute("data-i18n-aria", "project.clearCheckpoints");
      clear.addEventListener("click", function (e) {
        e.stopPropagation();
        projectAction("clear_checkpoints", p.path);
      });
      actions.appendChild(clear);
      var x = el("button", "session-action delete", "×");
      x.type = "button";
      x.title = t("common.remove");
      x.setAttribute("aria-label", x.title);
      x.addEventListener("click", function (e) {
        e.stopPropagation();
        projectAction("remove", p.path);
      });
      actions.appendChild(x);
      b.appendChild(actions);
      select.addEventListener("click", function () { projectAction("use", p.path); });
      list.appendChild(b);
    });
  } catch (e) {
    list.innerHTML = "";
    list.appendChild(i18nEl("div", "side-empty", "common.error"));
  }
}

async function projectCheckpointPreview(target) {
  var preview = await jpost("/api/projects", { action: "checkpoint_preview", target: target });
  if (!preview || !Number.isSafeInteger(preview.bytes) || preview.bytes < 0 ||
      typeof preview.workspace !== "string" || !preview.workspace) {
    throw new Error(t("project.checkpointPreviewInvalid"));
  }
  return preview;
}
function projectCheckpointMessage(key, target, preview) {
  return t(key).replace(/\{(path|size)\}/g, function (_, field) {
    return field === "path" ? (preview ? preview.workspace : target) : (preview ? fmtSize(preview.bytes) : "");
  });
}
async function confirmProjectCleanup(action, target) {
  if (streaming) {
    toast(t("project.stopCheckpointCleanup"));
    return null;
  }
  var preview = await projectCheckpointPreview(target);
  if (streaming) { toast(t("project.stopCheckpointCleanup")); return null; }
  if (action === "clear_checkpoints") {
    var confirmed = await showAppDialog({
      title: t("project.clearCheckpoints"), danger: true,
      message: projectCheckpointMessage("project.confirmClearCheckpoints", target, preview),
      confirmLabel: t("project.clearCheckpoints")
    });
    return confirmed === true ? {} : null;
  }
  var clearByDefault = projectDeleteCheckpointsOnRemove;
  var keep = { value: "keep", label: t("project.removeOnly"), primary: !clearByDefault };
  var choices = [keep];
  var cleanup = { value: "cleanup", label: t("project.removeWithCheckpoints"), primary: clearByDefault };
  if (clearByDefault) choices.unshift(cleanup);
  else choices.push(cleanup);
  choices.push(clearByDefault ?
    { value: "always_keep", label: t("project.alwaysKeepCheckpoints") } :
    { value: "always", label: t("project.alwaysClearCheckpoints") });
  var choice = await showAppDialog({
    title: t("common.remove"), danger: true,
    message: projectCheckpointMessage("project.confirmRemove", target, preview),
    choices: choices
  });
  if (!choices.some(function (option) { return option.value === choice; })) return null;
  return { delete_checkpoints: choice === "cleanup" || choice === "always", remember_cleanup: choice === "always" || choice === "always_keep" };
}
async function projectAction(action, target, name, newPath) {
  // Switching keeps a running conversation going in its own project; moving
  // or removing a project still waits for the run.
  var switching = action === "use" || action === "add";
  if (streaming && (action === "relocate" || action === "remove" || (switching && !canDetachActiveRun()))) {
    toast(t("project.stopRun"));
    return;
  }
  var cleanupAction = action === "clear_checkpoints" || action === "remove";
  if (cleanupAction && projectCleanupPending) return;
  if (cleanupAction) projectCleanupPending = true;
  try {
    var body = cleanupAction ? { action: action, target: target } :
      { action: action, target: target, name: name || "", new_path: newPath || "" };
    if (cleanupAction) {
      var choice = await confirmProjectCleanup(action, target);
      if (choice === null) return;
      Object.assign(body, choice);
      if (streaming) {
        toast(t("project.stopCheckpointCleanup"));
        return;
      }
    }
    if (switching || action === "relocate") projectTransitionSeq++;
    var result = await jpost("/api/projects", body);
    if (result && typeof result.delete_checkpoints_on_remove === "boolean") {
      projectDeleteCheckpointsOnRemove = result.delete_checkpoints_on_remove;
    }
    if (switching && streaming) detachActiveRun();
    if (action === "use" || action === "add" || action === "relocate") projectEpoch++;
    await checkHealth();
    await loadProjects();
    // A conversation belongs to the workspace where it was created. Switching
    // projects starts a clean browser conversation and reloads only that
    // project's history; the old session remains stored under its project.
    if (action === "use" || action === "add" || action === "relocate") { newSession(); loadPromptQueue(); }
    if (action === "relocate") toast(t("project.changed"));
    if (action === "clear_checkpoints") toast(t("project.checkpointsCleared"));
    return true;
  } catch (e) {
    toast(e.message);
  } finally {
    if (cleanupAction) projectCleanupPending = false;
  }
}
$("#add-project").addEventListener("click", async function () {
  try {
    var got = await j("/api/folder-picker");
    if (got && got.path) projectAction("add", got.path);
  } catch (e) {
    // Headless / non-Windows fallback: register current workspace.
    projectAction("add", "");
  }
});
