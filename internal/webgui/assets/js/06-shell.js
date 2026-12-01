"use strict";

/* ═══ notifications ═══ */

function notifyDone(elapsed) {
  if (!appFocused || document.hidden) { unreadDone++; updateAppBadge(); }
  if (ui.notifySound) {
    try {
      var ctx = new (window.AudioContext || window.webkitAudioContext)();
      var osc = ctx.createOscillator(), gain = ctx.createGain();
      osc.connect(gain); gain.connect(ctx.destination);
      osc.frequency.value = 660; gain.gain.value = 0.04;
      osc.start(); osc.stop(ctx.currentTime + 0.12);
    } catch (e) {}
  }
  if (ui.notifyDesktop && (!appFocused || document.hidden) && window.Notification && Notification.permission === "granted") {
    try { new Notification("SuperCli", { body: t("run.done") + " · " + fmtDuration(elapsed) }); } catch (e) {}
  }
}
window.addEventListener("blur", function () { appFocused = false; });
window.addEventListener("focus", function () { appFocused = true; unreadDone = 0; updateAppBadge(); });
document.addEventListener("visibilitychange", function () {
  appFocused = !document.hidden && document.hasFocus();
  if (appFocused) { unreadDone = 0; updateAppBadge(); }
});

/* ═══ health / status ═══ */

var activeModelID = "", activeProviderID = "";
var activeWorkspacePath = "";
function workspaceDisplayName(path) {
  var clean = String(path || "").replace(/[\\/]+$/, "");
  return clean.split(/[\\/]/).pop() || clean;
}
$("#open-project-folder").addEventListener("click", function () {
  if (activeWorkspacePath) openWorkspaceFolder(activeWorkspacePath);
});
// A damaged database was moved aside at startup and a fresh one started:
// say so once per copy, with where the old data is.
var reportedStorageRecoveries = {};
function reportStorageRecoveries(list) {
  (list || []).forEach(function (r) {
    if (!r || !r.backup || reportedStorageRecoveries[r.backup]) return;
    reportedStorageRecoveries[r.backup] = true;
    var text = t("storage.recovered").replace("{file}", r.file || "").replace("{backup}", r.backup);
    // A successful recovery is information, not an error: one calm line,
    // nothing over the composer.
    if (typeof addEventLine === "function") addEventLine(text, "info-note", "info");
  });
}
async function checkHealth() {
  var dot = $("#status-dot");
  try {
    var h = await j("/api/health");
    var waiting = typeof waitingForUser === "function" && waitingForUser();
    dot.className = "status-dot ok" + (waiting ? " pending" : ((streaming && (!runFinishing || pendingImmediate)) || queueDispatching ? " busy" : ""));
    dot.title = t("status.connected") + " · " + modelDisplayName(h.model);
    activeWorkspacePath = h.home || "";
    $("#workspace").textContent = workspaceDisplayName(activeWorkspacePath);
    $("#workspace").title = activeWorkspacePath;
    $("#open-project-folder").disabled = !activeWorkspacePath;
    var model = selectedModelID(h.model);
    var modelChanged = model !== activeModelID;
    activeModelID = model;
    $("#model-name").textContent = modelDisplayName(model);
    if (modelChanged && model) loadReasoning();
    reportStorageRecoveries(h.storage_recoveries);
    return h;
  } catch (e) {
    dot.className = "status-dot err";
    dot.title = t("status.offline");
    $("#open-project-folder").disabled = !activeWorkspacePath;
    return null;
  }
}

/* ═══ side panel: tabs ═══ */

function activateSideTab(button) {
  if (!button) return;
  $$("#side-tabs button[data-tab]").forEach(function (tab) {
    var selected = tab === button;
    tab.classList.toggle("active", selected);
    tab.setAttribute("aria-selected", selected ? "true" : "false");
    tab.tabIndex = selected ? 0 : -1;
  });
  $$(".side-pane").forEach(function (pane) {
    var selected = pane.id === "tab-" + button.dataset.tab;
    pane.classList.toggle("active", selected);
    pane.hidden = !selected;
  });
  // A scrolled tab row (narrow panel, long labels) keeps the active tab visible.
  var row = $("#side-tabs");
  if (button.scrollIntoView && row.scrollWidth > row.clientWidth) {
    button.scrollIntoView({ block: "nearest", inline: "nearest" });
  }
  updateSideTabFades();
}

// The five tabs stay on one row: when the upper-case labels would wrap
// (German, Russian, French… in a 310 px panel) the row switches to compact
// sentence-case labels, which fit every language. Wrapping stays the last
// resort for a panel narrower than that.
function sideTabRows(tabs) {
  var tops = Object.create(null), n = 0;
  Array.prototype.forEach.call(tabs.querySelectorAll("button[data-tab]"), function (b) {
    if (!b.getClientRects().length || tops[b.offsetTop]) return;
    tops[b.offsetTop] = true; n++;
  });
  return n;
}
// Wider system fonts (DejaVu Sans on Linux) can still wrap the compact row:
// the labels then step down in size, never below 9 px, before wrapping.
var SIDE_TAB_FONT_STEPS = [10.5, 10, 9.5, 9];
function fitSideTabs(tabs) {
  tabs.classList.remove("compact");
  tabs.style.removeProperty("--side-tab-fs");
  if (sideTabRows(tabs) <= 1) return;
  tabs.classList.add("compact");
  for (var i = 0; i < SIDE_TAB_FONT_STEPS.length && sideTabRows(tabs) > 1; i++) {
    tabs.style.setProperty("--side-tab-fs", SIDE_TAB_FONT_STEPS[i] + "px");
  }
}
// Faded edges show that the tab row scrolls when its labels do not fit.
function updateSideTabFades() {
  var tabs = $("#side-tabs");
  if (!tabs) return;
  fitSideTabs(tabs);
  var max = tabs.scrollWidth - tabs.clientWidth;
  tabs.classList.toggle("fade-l", max > 1 && tabs.scrollLeft > 1);
  tabs.classList.toggle("fade-r", max > 1 && tabs.scrollLeft < max - 1);
}
$("#side-tabs").addEventListener("scroll", updateSideTabFades, { passive: true });
window.addEventListener("resize", updateSideTabFades);
if (window.ResizeObserver) new ResizeObserver(updateSideTabFades).observe($("#side-tabs"));
(function initSideTabs() {
  var tabs = $("#side-tabs");
  tabs.setAttribute("role", "tablist");
  $$("#side-tabs button[data-tab]").forEach(function (button) {
    var pane = $("#tab-" + button.dataset.tab);
    button.id = "side-tab-" + button.dataset.tab;
    button.setAttribute("role", "tab");
    button.setAttribute("aria-controls", pane.id);
    pane.setAttribute("role", "tabpanel");
    pane.setAttribute("aria-labelledby", button.id);
  });
  activateSideTab($("#side-tabs button.active") || $("#side-tabs button[data-tab]"));
})();
$("#side-tabs").addEventListener("click", function (e) {
  var b = e.target.closest("button[data-tab]");
  if (!b) return;
  activateSideTab(b);
  if (b.dataset.tab === "stats") renderStats();
  if (b.dataset.tab === "sessions") loadSessions();
  if (b.dataset.tab === "projects") loadProjects();
	if (b.dataset.tab === "tasks") { loadPromptQueue(); loadWorkers(); }
  if (b.dataset.tab === "goal") loadSideGoal();
});
$("#side-tabs").addEventListener("keydown", function (e) {
  if (["ArrowLeft", "ArrowRight", "Home", "End"].indexOf(e.key) < 0) return;
  var tabs = $$("#side-tabs button[data-tab]");
  var index = tabs.indexOf(document.activeElement);
  if (index < 0) return;
  e.preventDefault();
  if (e.key === "Home") index = 0;
  else if (e.key === "End") index = tabs.length - 1;
  else index = (index + (e.key === "ArrowRight" ? 1 : -1) + tabs.length) % tabs.length;
  tabs[index].focus();
  tabs[index].click();
});
function toggleSidebar() {
  ui.sidebarHidden = !ui.sidebarHidden;
  applyUI();
  saveUI();
  if (!ui.sidebarHidden) renderStats();
}
function closeSidebar() {
  if (ui.sidebarHidden) return;
  ui.sidebarHidden = true;
  applyUI();
  saveUI();
}
$("#toggle-sidebar").addEventListener("click", toggleSidebar);
$("#close-sidebar").addEventListener("click", closeSidebar);
$("#sidebar-backdrop").addEventListener("click", closeSidebar);
sidebarCompactMQ.addEventListener("change", function (event) {
  if (event.matches) closeSidebar();
});

