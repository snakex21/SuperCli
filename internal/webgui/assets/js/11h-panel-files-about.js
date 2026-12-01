"use strict";

/* ── Read-only skill metadata (no skill bodies or chat requests) ── */
var skillsQuery = "";
function openSkills(query) {
  skillsQuery = String(query || "").trim();
  if (!$("#panel-nav button[data-sec='skills']")) {
    var nav = i18nEl("button", "", "skills.title");
    nav.type = "button";
    nav.dataset.sec = "skills";
    $("#panel-nav").appendChild(nav);
  }
  openPanel("skills");
  $("#skills-search").focus();
}
sections.skills = function () {
  panelContent.innerHTML = "";
  var root = el("div", "group skills-panel");
  var search = el("input", "field-input");
  search.id = "skills-search";
  search.type = "search";
  search.value = skillsQuery;
  search.placeholder = t("skills.search");
  search.setAttribute("aria-label", t("skills.search"));
  search.setAttribute("data-i18n-ph", "skills.search");
  search.setAttribute("data-i18n-aria", "skills.search");
  root.appendChild(search);
  root.appendChild(i18nEl("p", "note", "skills.hint"));
  var list = el("div", "skills-list");
  root.appendChild(list);
  var status = el("p", "note");
  status.setAttribute("role", "status");
  status.setAttribute("aria-live", "polite");
  root.appendChild(status);
  var count = el("p", "note");
  root.appendChild(count);
  var more = i18nEl("button", "btn", "common.more");
  more.type = "button";
  more.hidden = true;
  root.appendChild(more);
  var retry = i18nEl("button", "btn", "common.refresh");
  retry.type = "button";
  retry.hidden = true;
  root.appendChild(retry);
  panelContent.appendChild(root);

  var revision = 0, nextOffset = 0;
  function current(seq) {
    return seq === revision && !overlay.hidden && currentSection === "skills" && root.parentNode === panelContent;
  }
  async function loadPage(append) {
    var seq = ++revision;
    var offset = append ? nextOffset : 0;
    var query = search.value.trim();
    status.textContent = t("common.loading");
    retry.hidden = true;
    more.disabled = true;
    if (!append) {
      list.innerHTML = "";
      count.textContent = "";
      nextOffset = 0;
      more.hidden = true;
    }
    try {
      var got = await j("/api/skills?q=" + encodeURIComponent(query) + "&offset=" + offset + "&limit=50");
      if (!current(seq)) return;
      var items = got.items || [];
      items.forEach(function (skill) {
        var row = el("div", "list-row");
        var main = el("div", "lr-main");
        main.appendChild(el("div", "lr-title", skill.name || ""));
        if (skill.description) main.appendChild(el("div", "lr-desc", skill.description));
        var metadata = [skill.category, (skill.tags || []).join(", "), skill.risk].filter(Boolean).join(" · ");
        if (metadata) main.appendChild(el("div", "lr-desc note", metadata));
        row.appendChild(main);
        var source = skill.source || "";
        row.appendChild(/^(project|user|builtin)$/.test(source)
          ? i18nEl("span", "note", "skills.source." + source) : el("span", "note", source));
        list.appendChild(row);
      });
      nextOffset = got.offset + items.length;
      count.textContent = nextOffset + " / " + got.total;
      status.textContent = nextOffset ? "" : t("skills.empty");
      more.hidden = !items.length || nextOffset >= got.total;
    } catch (error) {
      if (!current(seq)) return;
      setErrorText(status, error, t("common.error"));
      retry.hidden = false;
      more.hidden = true;
    } finally {
      if (current(seq)) more.disabled = false;
    }
  }
  search.addEventListener("input", function () {
    skillsQuery = search.value.trim();
    loadPage(false);
  });
  more.addEventListener("click", function () { loadPage(true); });
  retry.addEventListener("click", function () { loadPage(nextOffset > 0); });
  // Keep the section synchronous: only this mounted browser owns its responses.
  loadPage(false);
};

sections.files = function () { renderFiles(filesCwd); };

async function renderFiles(dir) {
  var got;
  try { got = await j("/api/files" + (dir ? "?dir=" + encodeURIComponent(dir) : "")); } catch (e) {
    panelContent.replaceChildren(errorEl("div", "note", e));
    return;
  }
  filesCwd = got.dir;
  panelContent.innerHTML = "";
  var g = el("div", "group");
  var lbl = i18nEl("div", "g-label", "panel.files");
  var up = el("button", "g-act", "↑ " + t("files.up"));
  up.addEventListener("click", function () {
    var parent = filesCwd.replace(/[\\/][^\\/]+$/, "");
    renderFiles(parent);
  });
  lbl.appendChild(up);
  g.appendChild(lbl);
  g.appendChild(el("div", "file-path", got.dir));
  if (!(got.files || []).length) g.appendChild(i18nEl("div", "note", "files.empty"));
  (got.files || []).sort(function (a, b) {
    if (a.is_dir !== b.is_dir) return a.is_dir ? -1 : 1;
    return a.name.localeCompare(b.name);
  }).forEach(function (f) {
    var b = el("button", "file-row");
    b.type = "button";
    b.appendChild(el("span", "fi", f.is_dir ? "▸" : "·"));
    b.appendChild(el("span", "", f.name));
    if (!f.is_dir) b.appendChild(el("span", "fs", fmtSize(f.size)));
    b.addEventListener("click", function () {
      var sep = filesCwd.indexOf("\\") >= 0 ? "\\" : "/";
      var p = filesCwd + sep + f.name;
      if (f.is_dir) renderFiles(p);
      else openEditor(p);
    });
    g.appendChild(b);
  });
  panelContent.appendChild(g);
}

// openFileInPanel shows a project file in the Files panel at a line.
async function openFileInPanel(path, line) {
  if (typeof openPanel === "function") openPanel("files");
  await openEditor(path, line);
}

async function openEditor(path, line) {
  var got;
  try { got = await j("/api/file/read?path=" + encodeURIComponent(path)); } catch (e) {
    toastError(e);
    return;
  }
  panelContent.innerHTML = "";
  var g = el("div", "group");
  var lbl = el("div", "g-label", path.split(/[\\/]/).pop());
  var back = el("button", "g-act", "‹ " + t("common.back"));
  back.addEventListener("click", function () { renderFiles(filesCwd); });
  lbl.appendChild(back);
  g.appendChild(lbl);
  g.appendChild(el("div", "file-path", got.path));
  var ta = el("textarea", "editor-area");
  ta.spellcheck = false;
  ta.value = got.content;
  g.appendChild(ta);
  if (line > 0) {
    // Put the caret on the line and scroll it into view.
    var lines = got.content.split("\n"), at = 0;
    for (var i = 0; i < Math.min(line - 1, lines.length); i++) at += lines[i].length + 1;
    requestAnimationFrame(function () {
      ta.focus();
      ta.setSelectionRange(at, at + (lines[line - 1] || "").length);
      var lh = parseFloat(getComputedStyle(ta).lineHeight) || 18;
      ta.scrollTop = Math.max(0, (line - 4) * lh);
    });
  }
  var save = i18nEl("button", "btn primary", "files.save");
  save.style.marginTop = "8px";
  var status = el("span", "note");
  status.style.marginLeft = "10px";
  save.addEventListener("click", async function () {
    try {
      await jpost("/api/file/write", { path: got.path, content: ta.value });
      status.textContent = t("files.saved");
    } catch (e) { setErrorText(status, e); }
  });
  g.appendChild(save);
  g.appendChild(status);
  panelContent.appendChild(g);
}

/* ── About + keybinds ── */

// Manual checks happen after a click; a background notice (update_notify,
// default on) may prefill the last result. It lives in memory.
var updateState = null;
var updateActionPending = "";
var updateAutoDownload = false;
function createUpdatePanel(currentVersion) {
  var group = el("div", "group update-panel");
  group.appendChild(i18nEl("div", "g-label", "update.title"));
  group.appendChild(i18nEl("div", "note", "update.hint"));
  var currentRow = el("div", "toggle-row");
  currentRow.appendChild(i18nEl("span", "", "update.currentVersion"));
  var current = el("span", "note update-version", currentVersion || "—");
  currentRow.appendChild(current);
  group.appendChild(currentRow);
  var latestRow = el("div", "toggle-row");
  latestRow.appendChild(i18nEl("span", "", "update.latestVersion"));
  var latest = el("span", "note update-version", "");
  latestRow.appendChild(latest);
  group.appendChild(latestRow);
  var status = el("div", "note update-status");
  status.setAttribute("role", "status");
  status.setAttribute("aria-live", "polite");
  // Download progress: updated in place (text and bar), outside the live
  // region so a screen reader is not flooded with every step.
  var progressRow = el("div", "update-progress");
  var progressBar = el("progress", "update-progress-bar");
  var progressText = el("span", "note update-progress-text", "");
  progressRow.appendChild(progressBar);
  progressRow.appendChild(progressText);
  progressRow.hidden = true;
  group.appendChild(progressRow);
  group.appendChild(status);
  var actions = el("div", "update-actions");
  var check = i18nEl("button", "btn", "update.check");
  var download = i18nEl("button", "btn", "update.download");
  var install = i18nEl("button", "btn primary", "update.install");
  var retry = i18nEl("button", "btn primary", "update.retry");
  retry.hidden = true;
  var release = i18nEl("a", "btn update-release", "update.release");
  release.target = "_blank";
  release.rel = "noopener noreferrer";
  [check, download, install, retry].forEach(function (button) { button.type = "button"; });
  actions.appendChild(check); actions.appendChild(download); actions.appendChild(install); actions.appendChild(release); actions.appendChild(retry);
  group.appendChild(actions);
  var failureCode = "", failureReason = "", failureDetail = "", failedAction = "";
  var progress = null, progressTimer = null;
  function renderProgress() {
    var show = updateActionPending === "download" && !!progress && progress.total > 0;
    progressRow.hidden = !show;
    if (!show) return;
    if (progressBar.max !== progress.total) progressBar.max = progress.total;
    progressBar.value = Math.min(progress.done, progress.total);
    progressText.textContent = progress.retrying ? t("update.progressRetrying") :
      t("update.progress").replace("{done}", fmtSize(progress.done)).replace("{total}", fmtSize(progress.total))
        .replace("{speed}", fmtSize(progress.bytes_per_second || 0));
  }
  function pollProgress() {
    fetch("/api/update/progress", {cache:"no-store"}).then(function (response) {
      return response.ok ? response.json() : null;
    }).then(function (result) {
      if (!result || updateActionPending !== "download") return;
      progress = result.active ? result : progress;
      renderProgress();
    }).catch(function () {});
  }
  function render() {
    var state = updateState || {};
    current.textContent = state.current_version || currentVersion || "—";
    latest.textContent = state.latest_version || "";
    // Until a check found a version the status line below says so; no dash row.
    latestRow.hidden = !state.latest_version;
    var key = updateActionPending ? "update." + ({check:"checking", download:"downloading", install:"installing"})[updateActionPending] :
      "update." + (state.status || "unchecked");
    var message = t(failureCode || key).replace("{version}", state.latest_version || "");
    if (failureCode && failureReason) message += " " + t(failureReason);
    status.textContent = message;
    status.title = failureDetail;
    retry.hidden = !failureCode || !failedAction || !!updateActionPending;
    renderProgress();
    check.disabled = !!updateActionPending;
    download.disabled = !!updateActionPending || !state.available || state.supported === false || state.status === "downloaded" || state.status === "installed";
    install.disabled = !!updateActionPending || state.status !== "downloaded" || state.supported === false;
    release.hidden = true;
    if (state.url) {
      try {
        var url = new URL(state.url);
        if (url.protocol === "https:") { release.href = url.href; release.hidden = false; }
      } catch (error) {}
    }
  }
  async function run(action) {
    if (updateActionPending) return;
    updateActionPending = action;
    failureCode = ""; failureReason = ""; failureDetail = ""; failedAction = "";
    progress = null;
    if (action === "download") progressTimer = setInterval(pollProgress, 500);
    render();
    var failureKey = "update." + action + "Failed";
    var reasonKey = "";
    var failure = null;
    try {
      var response = await fetch("/api/update", action === "check" ? {cache:"no-store"} : {
        method:"POST", headers:{"Content-Type":"application/json"}, body:JSON.stringify({action:action}), cache:"no-store",
      });
      var result = await response.json();
      if (!response.ok) {
        failureKey = I18N.en[result.code] ? result.code : failureKey;
        reasonKey = result.reason && I18N.en[result.reason] ? result.reason : "";
        throw new Error(result.error || "HTTP " + response.status);
      }
      updateState = result;
    } catch (error) { failure = error; }
    finally {
      updateActionPending = "";
      if (progressTimer) { clearInterval(progressTimer); progressTimer = null; }
      progress = null;
      if (failure) { failureCode = failureKey; failureReason = reasonKey; failureDetail = failure.message; failedAction = action; }
      render();
    }
  }
  check.addEventListener("click", function () { run("check"); });
  download.addEventListener("click", function () { run("download"); });
  install.addEventListener("click", function () { run("install"); });
  retry.addEventListener("click", function () { if (failedAction) run(failedAction); });
  registerLanguageRefresh(group, render);
  render();
  if (updateAutoDownload) {
    updateAutoDownload = false;
    run("download");
  }
  return group;
}

// Background new-release notice: the server checks at most once a day and
// never downloads on its own. Asks once per start: Download or Later, and
// keeps a dot on the About tab either way.
function checkUpdateNotice() {
  if (typeof fetch !== "function") return;
  fetch("/api/update/notice", {cache:"no-store"}).then(function (response) {
    return response.ok ? response.json() : null;
  }).then(function (state) {
    if (!state || !state.available || !state.latest_version) return;
    if (!updateState) updateState = state;
    var about = document.querySelector('[data-sec="about"]');
    if (about) about.classList.add("has-update");
    return showAppDialog({
      title: t("update.notifyTitle"),
      message: t("update.notifyMessage").replace("{version}", state.latest_version)
        .replace("{current}", state.current_version || "—"),
      cancelLabel: t("update.later"),
      choices: [{label: t("update.download"), value: "download", primary: true}],
    }).then(function (choice) {
      if (choice !== "download") return;
      updateAutoDownload = true;
      openPanel("about");
    });
  }).catch(function () {});
}
if (typeof setTimeout === "function") setTimeout(checkUpdateNotice, 5000);



// Names are stable report identifiers, separate from raw runtime details.
// Explicit ID fields take precedence when the backend supplies them.
function doctorCheckLabel(check) {
  var name = String(check.Name || check.name || "");
  var identity = String(check.ID || check.id || name).toLowerCase().replace(/[_-]/g, " ");
  var key = ({binary:"doctor.binary", runtime:"doctor.runtime", home:"about.workspace", "data dir":"doctor.dataDir",
    "storage db":"doctor.storageDB", "sessions db":"doctor.sessionsDB", "memory db":"doctor.memoryDB",
    sessions:"side.sessions", model:"stats.model", provider:"stats.provider", "provider config":"doctor.providerConfig", tools:"context.tools"})[identity];
  if (key) return t(key);
  var command = identity.match(/^(git|rg) command$/);
  if (command) return t("doctor.command").replace("{name}", command[1]);
  var server = identity.match(/^(ollama|lmstudio) server$/);
  if (server) return t("doctor.server").replace("{name}", server[1] === "ollama" ? "Ollama" : "LM Studio");
  if (identity.indexOf("provider ") === 0) return t("stats.provider") + " · " + name.slice("provider ".length);
  return name;
}
function createDoctorRow(check) {
  var row = el("div", "toggle-row doctor-row " + String(check.Status || check.status || ""));
  var label = el("span", "", doctorCheckLabel(check));
  registerLanguageRefresh(label, function () { label.textContent = doctorCheckLabel(check); });
  row.appendChild(label);
  var detail = check.Detail || check.detail || "";
  // Values wrap (paths included) and known server texts read in the UI
  // language; the raw text stays as the tooltip.
  // The tooltip repeats the shown (translated) value; it never brings the
  // English text back.
  function valueText() { return typeof localizeSystemText === "function" ? localizeSystemText(detail) : detail; }
  var value = el("span", "note", valueText());
  value.title = value.textContent;
  registerLanguageRefresh(value, function () { value.textContent = valueText(); value.title = value.textContent; });
  row.appendChild(value);
  return row;
}

sections.about = async function () {
  panelContent.innerHTML = "";
  var g = el("div", "group");
  g.appendChild(el("div", "g-label", "SuperCli"));
  g.appendChild(i18nEl("div", "note", "about.desc"));
  panelContent.appendChild(g);

  var gi = el("div", "group");
  var h = await checkHealth();
  panelContent.appendChild(createUpdatePanel(h && (h.version || h.current_version)));
  [["about.workspace", h ? h.home : "—"], ["about.model", h ? h.model : "—"]].forEach(function (pair) {
    var row = el("div", "toggle-row");
    row.appendChild(i18nEl("span", "", pair[0]));
    var v = el("span", "note about-value", pair[0] === "about.model" ? modelDisplayName(pair[1]) : pair[1]);
    if (pair[0] === "about.model") registerLanguageRefresh(v, function () { v.textContent = modelDisplayName(pair[1]); });
    v.style.fontFamily = "var(--mono)";
    row.appendChild(v);
    gi.appendChild(row);
  });
  panelContent.appendChild(gi);

  var gd = el("div", "group");
  var doctorHead = i18nEl("div", "g-label", "about.doctor");
  var refreshDoctor = i18nEl("button", "btn small", "about.doctorAgain");
  doctorHead.appendChild(refreshDoctor);
  gd.appendChild(doctorHead);
  var doctorBody = el("div", "doctor-report");
  gd.appendChild(doctorBody);
  async function runDoctor() {
    doctorBody.innerHTML = "";
    doctorBody.appendChild(i18nEl("div", "note", "about.checking"));
    try {
      var report = await j("/api/doctor"); doctorBody.innerHTML = "";
      var s = report.summary || {};
      var summary = el("div", "note");
      function refreshSummary() {
        summary.textContent = t("about.doctorSummary").replace("{ok}", fmtInteger(s.ok || 0)).replace("{warn}", fmtInteger(s.warn || 0))
          .replace("{fail}", fmtInteger(s.fail || 0)).replace("{skip}", fmtInteger(s.skip || 0));
      }
      refreshSummary();
      doctorBody.appendChild(summary);
      registerLanguageRefresh(summary, refreshSummary);
      (report.checks || []).forEach(function (check) { doctorBody.appendChild(createDoctorRow(check)); });
    } catch (e) { doctorBody.innerHTML = ""; doctorBody.appendChild(errorEl("div", "note", e)); }
  }
  refreshDoctor.addEventListener("click", runDoctor);
  panelContent.appendChild(gd);
  runDoctor();

  var gk = el("div", "group");
  gk.appendChild(i18nEl("div", "g-label", "about.shortcuts"));
  gk.appendChild(i18nEl("div", "note", "about.rebindHint"));
  var fixed = [["Enter", "kb.send"], ["Shift+Enter", "kb.newline"], ["Esc", "kb.close"]];
  fixed.forEach(function (pair) {
    var row = el("div", "toggle-row");
    row.appendChild(i18nEl("span", "", pair[1]));
    var k = el("kbd", "", pair[0]);
    k.style.cursor = "default";
    row.appendChild(k);
    gk.appendChild(row);
  });
  [["focus", "kb.focus"], ["panel", "kb.panel"], ["sidebar", "kb.sidebar"], ["thinking", "kb.thinking"], ["tools", "kb.tools"]].forEach(function (pair) {
    var row = el("div", "toggle-row");
    row.appendChild(i18nEl("span", "", pair[1]));
    var k = el("kbd", "", ui.keybinds[pair[0]] || "—");
    k.title = t("about.rebindHint");
    k.addEventListener("click", function () {
      k.classList.add("recording");
      k.textContent = "…";
      function capture(e) {
        e.preventDefault();
        e.stopPropagation();
        if (e.key === "Shift" || e.key === "Control" || e.key === "Alt" || e.key === "Meta") return;
        var combo = comboOf(e);
        ui.keybinds[pair[0]] = combo;
        saveUI();
        k.classList.remove("recording");
        k.textContent = combo;
        document.removeEventListener("keydown", capture, true);
      }
      document.addEventListener("keydown", capture, true);
    });
    row.appendChild(k);
    gk.appendChild(row);
  });
  panelContent.appendChild(gk);
};
