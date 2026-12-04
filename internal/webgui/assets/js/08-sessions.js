"use strict";

/* ═══ sessions ═══ */

var sessionByID = {};
var sessionRuntimeRevision = 0;
var sessionResumeSeq = 0;
var sessionListSeq = 0;
var sessionListAbortCtl = null;
var sessionListSnapshot = null;

// Background runs live in 05-chat.js; standalone pages and fixtures may not load it.
function backgroundRunIDs() {
  return typeof detachedRuns === "object" && detachedRuns ? detachedRuns : {};
}
function backgroundRunFor(id) {
  return (typeof detachedRunFor === "function" ? detachedRunFor(id) : null) ||
    (typeof syncRunFor === "function" ? syncRunFor(id) : null);
}
function failedRunIDs() {
  return typeof failedRuns === "object" && failedRuns ? failedRuns : {};
}
// A background run failed unseen: its error is not saved with the history.
function showFailedRun(id) {
  var failures = failedRunIDs(), failure = failures[id];
  if (!failure) return;
  delete failures[id];
  addEventLine(chatErrorText(failure), "error", "error");
}

function setSessionOpening(id) {
  $$("#session-list .side-item").forEach(function (item) {
    var opening = !!id && item.dataset.sessionId === id;
    item.classList.toggle("opening", opening);
    item.classList.toggle("active", opening || item.dataset.sessionId === activeSessionID);
    if (opening) item.setAttribute("aria-busy", "true");
    else item.removeAttribute("aria-busy");
  });
}

function compactSessionModel(model) {
  var value = String(model || "").replace(/\.gguf$/i, "");
  if (value.length <= 32) return value;
  return value.slice(0, 21) + "…" + value.slice(-10);
}

function sessionDateGroup(iso) {
  var date = new Date(iso);
  if (isNaN(date)) return { key: "unknown", label: "" };
  var today = new Date();
  var startToday = new Date(today.getFullYear(), today.getMonth(), today.getDate());
  var startDate = new Date(date.getFullYear(), date.getMonth(), date.getDate());
  var days = Math.round((startToday - startDate) / 86400000);
  // Today/Yesterday keep their catalog key, so a language change (or a
  // catalog that arrives after the list) relabels them in place.
  if (days === 0) return { key: "today", label: t("session.today"), i18n: "session.today" };
  if (days === 1) return { key: "yesterday", label: t("session.yesterday"), i18n: "session.yesterday" };
  var key = date.getFullYear() + "-" + date.getMonth() + "-" + date.getDate();
  var label;
  try {
    label = statsFormatter("sessionDate:" + (date.getFullYear() === today.getFullYear() ? "short" : "year"), {
      day: "numeric", month: "short", year: date.getFullYear() === today.getFullYear() ? undefined : "numeric",
    }, true).format(date);
  } catch (e) { label = date.toLocaleDateString(); }
  return { key: key, label: label };
}

async function loadSessions() {
  var list = $("#session-list");
  var runtimeRevision = sessionRuntimeRevision;
  var epoch = projectEpoch;
  var seq = ++sessionListSeq;
  if (sessionListAbortCtl) sessionListAbortCtl.abort();
  var controller = new AbortController();
  sessionListAbortCtl = controller;
  function stale() {
    return seq !== sessionListSeq || epoch !== projectEpoch || runtimeRevision !== sessionRuntimeRevision;
  }
  try {
    var rows = await j("/api/sessions?limit=40", { signal: controller.signal });
    if (stale()) return;
	sessionByID = {}; (rows || []).forEach(function(s){sessionByID[s.id]=s;});
    // Refreshing unchanged metadata should preserve rows, hover and keyboard
    // focus. Minute/locale/selection changes still refresh the visible labels.
    var snapshot = JSON.stringify([rows || [], activeSessionID, Object.keys(backgroundRunIDs()).sort(), Object.keys(failedRunIDs()).sort(), statsLocale(), Math.floor(Date.now() / 60000)]);
    if (snapshot === sessionListSnapshot) { if (typeof renderSessionBackground === "function") renderSessionBackground(); return; }
    sessionListSnapshot = snapshot;
    list.innerHTML = "";
    if (!rows || !rows.length) {
      list.appendChild(i18nEl("div", "side-empty", "side.noSessions"));
      return;
    }
    var currentDateGroup = "";
    rows.forEach(function (s) {
      var activityAt = s.updated_at || s.started_at;
      var dateGroup = sessionDateGroup(activityAt);
      if (dateGroup.key !== currentDateGroup) {
        currentDateGroup = dateGroup.key;
        if (dateGroup.i18n) list.appendChild(i18nEl("div", "session-date", dateGroup.i18n));
        else if (dateGroup.label) list.appendChild(el("div", "session-date", dateGroup.label));
      }
      var b = el("button", "side-item" + (s.id === activeSessionID ? " active" : "") + (backgroundRunIDs()[s.id] || (typeof syncRuns === "object" && syncRuns[s.id]) ? " running" : "") + (failedRunIDs()[s.id] ? " failed" : ""));
      b.type = "button";
      b.dataset.sessionId = s.id;
      var title = el("span", "t");
      var titleText = el("span", "t-scroll", s.first_user_msg || s.id);
      title.appendChild(titleText);
      b.appendChild(title);

      // Shared marquee (04-transcript.js); titles scroll only while hovered.
      function syncTitleMarquee() { syncMarquee(title, titleText, b, "title-overflow", 8); }
      b.addEventListener("pointerenter", syncTitleMarquee);
      b.addEventListener("focusin", syncTitleMarquee);

      var sessionMeta = fmtWhen(activityAt) + " · " + s.message_count;
      if (s.model) sessionMeta += " · " + compactSessionModel(modelDisplayName(s.model));
      var meta = el("span", "s", sessionMeta);
      meta.title = selectedModelID(s.model);
      b.appendChild(meta);
      b.addEventListener("click", function () { resumeSession(s.id, s); });

      var actions = el("span", "session-actions");
      var rename = el("span", "session-action rename", "\u270E");
      rename.setAttribute("role", "button");
      rename.tabIndex = 0;
      rename.title = t("session.rename");
      rename.setAttribute("aria-label", t("session.rename"));
      function doRename(e) {
        e.preventDefault();
        e.stopPropagation();
        renameSession(s);
      }
      rename.addEventListener("click", doRename);
      rename.addEventListener("keydown", function (e) { if (e.key === "Enter" || e.key === " ") doRename(e); });
      actions.appendChild(rename);

      var exportAction = el("span", "session-action export", "\u2913");
      exportAction.setAttribute("role", "button");
      exportAction.tabIndex = 0;
      exportAction.title = t("session.export");
      exportAction.setAttribute("aria-label", t("session.export"));
      function doExport(e) {
        e.preventDefault();
        e.stopPropagation();
        exportSession(s.id);
      }
      exportAction.addEventListener("click", doExport);
      exportAction.addEventListener("keydown", function (e) { if (e.key === "Enter" || e.key === " ") doExport(e); });
      actions.appendChild(exportAction);

      var remove = el("span", "session-action delete", "\u00D7");
      remove.setAttribute("role", "button");
      remove.tabIndex = 0;
      remove.title = t("session.delete");
      remove.setAttribute("aria-label", t("session.delete"));
      function doDelete(e) {
        e.preventDefault();
        e.stopPropagation();
        deleteSession(s.id);
      }
      remove.addEventListener("click", doDelete);
      remove.addEventListener("keydown", function (e) { if (e.key === "Enter" || e.key === " ") doDelete(e); });
      actions.appendChild(remove);
      b.appendChild(actions);
      list.appendChild(b);
    });
    if (typeof renderSessionBackground === "function") renderSessionBackground();
  } catch (e) {
    if (e.name === "AbortError" || stale()) return;
    sessionListSnapshot = null;
    list.innerHTML = "";
    list.appendChild(i18nEl("div", "side-empty", "common.error"));
  } finally {
    if (sessionListAbortCtl === controller) sessionListAbortCtl = null;
  }
}

// Opt-in startup restore: reopen the newest listed session unless the user
// already picked a session or started a run while the list was loading.
function resumeLastSessionOnStart() {
  if (ui.resumeLastSession !== true || activeSessionID || streaming) return;
  var first = $("#session-list .side-item");
  var id = first && first.dataset.sessionId;
  if (id) return resumeSession(id, sessionByID[id] || null);
}

// rewindOverlapChoice asks what to do when the files a rewind would restore
// are being changed by another running conversation: rewind only the
// conversation ("conversation"), restore the files anyway ("force") or cancel
// (null).
function rewindOverlapChoice(overlaps) {
  var shown = (overlaps || []).slice(0, 8).map(function (o) {
    var holder = o.title || (o.session ? String(o.session).slice(0, 8) : t("workflow.rewindOverlapUnknown"));
    return "• " + o.file + " — " + holder;
  });
  var more = (overlaps || []).length - shown.length;
  if (more > 0) shown.push(tnv("workflow.rewindOverlapMore", more, null, fmtInteger(more)));
  return showAppDialog({
    className: "rewind-overlap",
    title: t("workflow.rewindOverlapTitle"),
    message: t("workflow.rewindOverlapMessage") + "\n" + shown.join("\n"),
    choices: [
      { label: t("workflow.rewindOverlapConversation"), value: "conversation", primary: true },
      { label: t("workflow.rewindOverlapForce"), value: "force" },
    ],
  });
}

async function rewindSession(id, selectedSeq, text, reason, rewindFiles, button, messageID, attachments, force) {
  if (!id || !selectedSeq || !/^[1-9][0-9]*$/.test(String(messageID || "")) || streaming) return false;
  if (button) button.disabled = true;
  try {
    var result = await jpost("/api/session/rewind", {
      session_id: id,
      selected_seq: selectedSeq,
      selected_message_id: String(messageID),
      rewind_files: !!rewindFiles,
      force: !!(rewindFiles && force),
      reason: reason || "",
    });
		forgetSentAttachments(id, selectedSeq);
		await loadSessions();
    await resumeSession(id, sessionByID[id] || null);
    // Restore the files with the text. Without them the composer kept only the
    // "📎 image.png" line and the model went looking for the file on disk.
    attachments = (attachments || []).slice();
    var restored = text || "";
    if (attachments.length) {
      restored = userMessageDisplayText(restored, attachments);
      if (restored === t("composer.inspectAttachments")) restored = "";
      addAttachmentPaths(attachments);
    }
    promptEl.value = restored;
    promptEl.dispatchEvent(new Event("input"));
    promptEl.focus();
    promptEl.setSelectionRange(promptEl.value.length, promptEl.value.length);
    toast(t("workflow.rewindDone"));
		if (result.warning) toast(localizeSystemText(result.warning));
    return true;
  } catch (e) {
    var message = null;
    var detail = null;
    try { detail = JSON.parse(e.message); } catch (ignore) {}
    if (detail && detail.error === "rewind_overlap" && rewindFiles && !force) {
      // Another running conversation is changing some of these files.
      var choice = await rewindOverlapChoice(detail.overlaps);
      if (choice === "conversation") return rewindSession(id, selectedSeq, text, reason, false, button, messageID, attachments);
      if (choice === "force") return rewindSession(id, selectedSeq, text, reason, true, button, messageID, attachments, true);
      if (button && button.isConnected) button.disabled = false;
      return false;
    }
    try {
      if (detail && detail.conflicts && detail.conflicts.length) {
        message = t("workflow.rewindConflict") + ": " + detail.conflicts.join(", ");
      }
    } catch (ignore) {}
    if (message) toast(message); else toastError(e);
    if (button && button.isConnected) button.disabled = false;
    return false;
  }
}

async function renameSession(session) {
  var current = session.first_user_msg || "";
  var title = await appPrompt(t("session.namePrompt"), current, {
    message: t("session.renameHint"), confirmLabel: t("common.save"),
  });
  if (title === null) return;
  if (!title || title === current) return;
  try {
    await j("/api/sessions", {
      method: "PATCH", headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ id: session.id, title: title }),
    });
    toast(t("session.renamed"));
    await loadSessions();
    renderStats();
  } catch (e) { toastError(e); }
}

// Export asks where to save (native "Save as" dialog) when the browser supports
// it; otherwise it falls back to a plain download into the Downloads folder.
async function exportSession(id) {
  var url = "/api/session/export?id=" + encodeURIComponent(id);
  function download() {
    var link = document.createElement("a");
    link.href = url; link.download = "";
    document.body.appendChild(link); link.click(); link.remove();
  }
  if (typeof window.showSaveFilePicker !== "function") { download(); return; }
  var handle;
  try {
    // The picker must open first, while the click still counts as a user gesture.
    handle = await window.showSaveFilePicker({
      suggestedName: "session-" + String(id).slice(0, 16).replace(/[^A-Za-z0-9_-]/g, "") + ".supercli-session.json",
      types: [{ description: "SuperCli session", accept: { "application/json": [".json"] } }],
    });
  } catch (e) {
    if (e && e.name === "AbortError") return;
    download(); return;
  }
  try {
    var response = await fetch(url);
    if (!response.ok) throw new Error((await response.text()).trim() || String(response.status));
    var writable = await handle.createWritable();
    await writable.write(await response.blob());
    await writable.close();
    toast(t("common.save") + " ✓");
  } catch (e) { toastError(e); }
}

async function deleteSession(id) {
  // A detached run that already saw done/error only waits for its HTTP EOF;
  // the server's session gate (409) is authoritative for that short tail.
  var background = backgroundRunIDs()[id];
  if ((streaming && id === activeSessionID) || (background && !background.terminal)) {
    toast(t("session.stopRun"));
    return;
  }
  if (!await appConfirm(t("session.deleteConfirm"), {
    title: t("session.delete"), danger: true, confirmLabel: t("common.remove"),
  })) return;
  try {
    await j("/api/sessions?id=" + encodeURIComponent(id), { method: "DELETE" });
    forgetSentAttachments(id);
    delete failedRunIDs()[id];
    if (id === activeSessionID) newSession();
    else await loadSessions();
    toast(t("session.deleted"));
  } catch (e) { toastError(e); }
}

async function restoreSessionRuntime(session) {
  if (!ui.rememberSessionRuntime || !session || !session.model) return;
  try {
    await jpost("/api/model", { model: session.model, provider: session.provider || "" });
    if (session.runtime_known) {
      await jpost("/api/reasoning", { level: session.reasoning_effort || "default" });
    }
    // The runtime is ready after the two mutations above. Catalog and health
    // are presentation refreshes and must never delay opening the transcript.
    loadModels();
    checkHealth();
  } catch (e) {
    toast(t("session.runtimeFailed"));
  }
}

var transcriptAbortCtl = null;
// Older pages have their own request: a live run starting, a background run
// re-attaching or a sync rebuild must not cancel or retire the way back.
var olderTranscriptAbortCtl = null;
var loadedTranscriptMessages = [];
var transcriptHasMore = false;
// Oldest loaded message seq (the next older page ends before it).
var transcriptBeforeSeq = 0;
// Saved history shown in this view stops before this seq (0: no limit): a
// background run re-attached here replays its own messages from its events.
var transcriptHistoryEndSeq = 0;
// Edit/restore version of the rendered history (server "version"): a live
// refresh fetches only the newest turn while it is unchanged.
var transcriptHistoryVersion = "";
var transcriptSessionID = "";
// Keep the initial DOM bounded. Tool outputs and reasoning can make one
// persisted message very large; older pages remain available on demand.
var transcriptPageSize = 60;

function historyPager() {
  var button = i18nEl("button", "history-older", "session.older");
  button.type = "button";
  // Only unresolved boundary calls retain rows. Removing the pager releases
  // this index on a new session/live turn, without another global DOM cache.
  button._pendingHistoryCalls = Object.create(null);
  button._pendingHistoryImages = [];
  button.addEventListener("click", loadOlderTranscript);
  return button;
}

function resolveHistoryToolCall(entry, call) {
  var row = entry.row, message = entry.message, body = row._body;
  var nativePreview = row._mediaPreview;
  if (nativePreview && !nativePreview.classList.contains("tool-native-preview")) nativePreview = null;
  if (nativePreview && nativePreview._cancelNativeRender) nativePreview._cancelNativeRender();
  var name = call.name || message.name || "tool", args = call.arguments || "";
  row._historyArgs = args;
  var info = args ? toolHint(name, args) : {name: toolDisplayName(name), hint: clip(message.content || "", 90)};
  if (entry.task) {
    if (name === "task" || name === "send_message") {
      row._taskPrompt = info.prompt || "";
      var fullTask = row._fullOutputText && parseTaskNotification(row._fullOutputText) || entry.task;
      renderTaskResult(row, fullTask, null, row._taskPrompt, fullTask.status === "failed", true);
      return;
    }
    // A later-discovered originating call is stronger than the saved result name.
    if (row._cancelTaskReport) row._cancelTaskReport();
    row._cancelTaskReport = null;
    row.classList.remove("task-row");
    if (workerRows[entry.task.id] === row) delete workerRows[entry.task.id];
  }
  applyToolKind(row, name);
  row._tname.title = name;
  row._tname.textContent = info.name;
  row._thint.textContent = info.hint;
  var mutationLabel = mutationOutcomeLabel(name, message.content, /^error:/i.test(String(message.content || "")));
  if (mutationLabel) row._tname.textContent = t(mutationLabel);
  if (row._cancelHistoryPayload) row._cancelHistoryPayload();
  row._cancelHistoryPayload = null;
  if (row._historyPayloadRendered && row._historyName === name) {
    // An already opened boundary result keeps its expensive output viewer.
    // Only its newly discovered input needs adding ahead of the output.
    if (args && !FILE_READ_TOOLS[name]) {
      var input = document.createDocumentFragment();
      input.appendChild(i18nEl("div", "lbl", "tool.input"));
      input.appendChild(toolInputPre(args));
      body.insertBefore(input, body.firstChild);
    }
  } else {
    body.innerHTML = "";
    row._cancelHistoryPayload = appendHistoryToolPayload(row, body, args, row._fullOutputText || message.content, name);
  }
  row._historyName = name;
  if (nativePreview && toolMediaDescriptor(message.content, name, /^error:/i.test(String(message.content || "")))) {
    nativePreview._nativePaths = null;
    nativePreview.remove();
    row._mediaPreview = null;
    nativePreview = null;
  }
  appendToolMediaPreview(row, message.content, name, /^error:/i.test(String(message.content || "")));
  if (nativePreview) renderNativeToolPreview(row, nativePreview);
}

function nearestHistoryToolResult(results, seq) {
  for (var i = (results || []).length - 1; i >= 0; i--) {
    if (results[i].seq < seq) return results[i].row;
  }
  return null;
}
function addHistoryToolImages(message, results, pending) {
  var groups = Object.create(null);
  (message.tool_images || []).forEach(function (image) {
    if (!image || typeof image.source_call_id !== "string" || !image.source_call_id) return;
    if (!groups[image.source_call_id]) groups[image.source_call_id] = [];
    groups[image.source_call_id].push(image.path);
  });
  Object.keys(groups).forEach(function (callID) {
    var row = nearestHistoryToolResult(results[callID], message.seq);
    if (row) {
      appendNativeToolImages(row, groups[callID]);
      return;
    }
    // The original result may be on an older page (or pruned). Keep an owned,
    // folded preview card until a strictly preceding result is loaded.
    row = document.createElement("details");
    row.className = "tool-row done";
    row.open = toolDisclosureOpen();
    row.appendChild(i18nEl("summary", "", "attachment.preview"));
    row._body = el("div", "tbody");
    row.appendChild(row._body);
    appendNativeToolImages(row, groups[callID]);
    if (!row._mediaPreview) return;
    appendStream(row);
    if (pending) pending.push({callID: callID, seq: message.seq, row: row});
  });
}

function buildHistoryFragment(messages, pager, prepend) {
  var historyCalls = Object.create(null);
  var historyCallSeqs = Object.create(null);
  var taskReceipts = Object.create(null), runningTasks = Object.create(null);
  var pendingCalls = pager && pager._pendingHistoryCalls;
  var pendingImages = pager && pager._pendingHistoryImages;
  var historyResults = Object.create(null);
  var newerWorkers = prepend ? Object.assign(Object.create(null), workerRows) : null;
  var fragment = document.createDocumentFragment();
  var previousTarget = streamAppendTarget, previousLive = transcriptLiveAppend;
  streamAppendTarget = fragment;
  transcriptLiveAppend = false;
  try {
    // A reused call ID in the incoming page must resolve a newer-page result
    // against its nearest preceding call, not the first historical occurrence.
    // Do this before creating new pending rows, then render this page forward.
    if (pendingCalls) {
      for (var index = (messages || []).length - 1; index >= 0; index--) {
        var prior = messages[index];
        if (prior.role !== "assistant") continue;
        var calls = prior.tool_calls || [];
        for (var callIndex = calls.length - 1; callIndex >= 0; callIndex--) {
          var call = calls[callIndex];
          if (!pendingCalls[call.id]) continue;
          pendingCalls[call.id].forEach(function (entry) {
            resolveHistoryToolCall(entry, call);
            var saved = entry.message.worker_activity;
            if (entry.task && saved && saved.id === entry.task.id && saved.parent_call_id === call.id) {
              taskReceipts[call.id] = {row: entry.row, task: entry.task, callSeq: prior.seq};
            }
          });
          delete pendingCalls[call.id];
        }
      }
    }
    // Each top-level row remembers the message it came from (_historySeq),
    // so a rebuild can keep the reader on the same row.
    var renderHistoryMessage = function (m) {
      // A worker report is delivered to the model as a user-role turn. With
      // host provenance it is a worker card whatever else the row carries;
      // files recorded on it belong to the user's message, not to the report.
      if (m.role === "user" && m.name === "supercli_worker_notification") {
        m = Object.assign({}, m, {role: "tool", name: "task", attachments: [], message_id: ""});
      }
      if (m.role === "user") {
        if (m.tool_image_carrier === true) {
          addHistoryToolImages(m, historyResults, pendingImages);
          return;
        }
        addUserMsg(m.content, m.seq, m.attachments && m.attachments.length ? m.attachments : sentAttachmentsFor(transcriptSessionID || activeSessionID, m.seq), m.message_id, transcriptSessionID || activeSessionID);
      } else if (m.role === "assistant") {
        (m.tool_calls || []).forEach(function (call) {
          historyCalls[call.id] = call;
          historyCallSeqs[call.id] = m.seq;
          if (taskReceipts[call.id] && taskReceipts[call.id].callSeq !== m.seq) delete taskReceipts[call.id];
        });
        if (!m.content) {
          if (m.turn) { addFileChanges(m.turn.file_changes); addTurnMeta(m.turn, m.turn.elapsed_ms || 0, m.turn.tool_calls || 0, m.seq); }
          return;
        }
        var node = addAssistantMsg();
        node._raw = m.content;
        node._history = true;
        renderAssistant(node);
        if (Array.isArray(m.notes) && typeof addAnswerNote === "function") m.notes.forEach(function (n) { addAnswerNote(node, n.kind, n.detail || ""); });
        node.querySelectorAll("details[data-think-id]").forEach(function (d) { d.open = thinkingDisclosureOpen(true); });
        if (typeof addAssistantActions === "function") {
          addAssistantActions(node, {sessionID: transcriptSessionID || activeSessionID, seq: m.seq, messageID: m.message_id,
            edited: m.edited === true, modelVisible: m.edit_model_visible === true});
        }
        if (m.turn) {
          addFileChanges(m.turn.file_changes);
          addTurnMeta(m.turn, m.turn.elapsed_ms || 0, m.turn.tool_calls || 0, m.seq);
        }
      } else if (m.role === "tool") {
        var persistedCall = historyCalls[m.tool_call_id] || null;
        var persistedName = (persistedCall && persistedCall.name) || m.name || "tool";
        var task = (persistedName === "task" || persistedName === "send_message") ?
          (parseTaskNotification(m.content) || parseTaskFailure(m.content)) : null;
        if (task) {
          var newerWorker = newerWorkers && newerWorkers[task.id];
          var saved = m.worker_activity;
          var parentCall = saved && saved.version === 1 && saved.id === task.id && typeof saved.parent_call_id === "string" ? saved.parent_call_id : "";
          var receiptCall = m.tool_call_id || parentCall;
          if (!persistedCall && parentCall) persistedCall = historyCalls[parentCall] || null;
          var taskInfo = persistedCall ? toolHint(persistedName, persistedCall.arguments) : null;
          var receipt = receiptCall && taskReceipts[receiptCall];
          var acknowledgement = task.status === "running" && !task.result && !!m.tool_call_id;
          if (!receipt && !parentCall && !m.tool_call_id && workerStatusTerminal(task.status)) receipt = runningTasks[task.id];
          if (receipt && receipt.task.id === task.id) {
            if (acknowledgement && workerStatusTerminal(receipt.task.status)) {
              // A newer page already rendered this exact invocation's final
              // report. Loading its older acknowledgement must not add a card.
              return;
            }
            if (receipt.task.status === "running" && !m.tool_call_id && workerStatusTerminal(task.status)) {
              receipt.row._savedWorkerActivity = saved || null;
              bindWorkerObservations(receipt.row, m);
              renderTaskResult(receipt.row, task, null, receipt.row._taskPrompt, task.status === "failed", true);
              bindFullToolOutput(receipt.row, m);
              receipt.task = task;
              delete runningTasks[task.id];
              if (newerWorker) workerRows[task.id] = newerWorker;
              return;
            }
          }
          var taskRow = addHistoryTask(task, taskInfo && taskInfo.prompt, m.worker_activity);
          // The card of this task call: live progress of the worker it
          // started (parent_call_id) keeps updating it after the rebuild.
          taskRow._parentCallID = receiptCall || "";
          if (task.status === "running" || task.status === "created") taskRow._needsLiveJournal = true;
          bindWorkerObservations(taskRow, m);
          bindFullToolOutput(taskRow, m);
          var taskEntry = {row: taskRow, task: task, callSeq: historyCallSeqs[receiptCall]};
          if (receiptCall) taskReceipts[receiptCall] = taskEntry;
          if (acknowledgement) runningTasks[task.id] = taskEntry;
          if (!persistedCall && receiptCall && pendingCalls) {
            if (!pendingCalls[receiptCall]) pendingCalls[receiptCall] = [];
            pendingCalls[receiptCall].push({row: taskRow, message: m, task: task});
          }
          if (newerWorker) workerRows[task.id] = newerWorker;
          return;
        }
        if ((persistedName === "ctx_execute" || persistedName === "process_session") && typeof noteBackgroundCommands === "function") noteBackgroundCommands(m.content);
        var persistedArgs = persistedCall ? persistedCall.arguments : "";
        var historyInfo = persistedArgs ? toolHint(persistedName, persistedArgs) :
          { name: toolDisplayName(persistedName), hint: clip(m.content || "", 90) };
        var row = document.createElement("details");
        row.className = "tool-row done";
        row._callID = m.tool_call_id || "";
        applyToolKind(row, persistedName);
        row.open = toolDisclosureOpen();
        var sum = el("summary");
        var historyName = el("span", "tname", historyInfo.name);
        historyName.title = persistedName;
        sum.appendChild(historyName);
        var historyHint = el("span", "thint", historyInfo.hint);
        sum.appendChild(historyHint);
        var historyStat = el("span", "tstat", "");
        var historyChanges = toolChangeStats(persistedName, m.content);
        var historyMutationLabel = mutationOutcomeLabel(persistedName, m.content, /^error:/i.test(String(m.content || "")));
        if (historyMutationLabel) historyName.textContent = t(historyMutationLabel);
        if (historyChanges.added) historyStat.appendChild(el("span", "change-add", "+" + historyChanges.added));
        if (historyChanges.removed) historyStat.appendChild(el("span", "change-remove", "−" + historyChanges.removed));
        if (historyChanges.diff || historyMutationLabel) row.classList.add("has-changes");
        sum.appendChild(historyStat);
        row.appendChild(sum);
        var body = el("div", "tbody");
        row._body = body; row._tname = historyName; row._thint = historyHint;
        row._historyName = persistedName;
        row._historyArgs = persistedArgs;
        row._cancelHistoryPayload = appendHistoryToolPayload(row, body, persistedArgs, m.content, persistedName);
        bindFullToolOutput(row, m);
        if (!persistedCall && m.tool_call_id && pendingCalls) {
          if (!pendingCalls[m.tool_call_id]) pendingCalls[m.tool_call_id] = [];
          pendingCalls[m.tool_call_id].push({row: row, message: m});
        }
        row.appendChild(body);
        appendStream(row);
        if (typeof delegationRefused === "function" && delegationRefused(persistedName, m.content) && typeof applyRefusedDelegation === "function") {
          // A declined delegation call reads as a quiet note in history too.
          row._stat = historyStat;
          applyRefusedDelegation(row, persistedName, String(m.content));
        }
        appendToolMediaPreview(row, m.content, persistedName, /^error:/i.test(String(m.content || "")));
        // User-only preview thumbnails saved with the tool result record.
        if (Array.isArray(m.tool_previews) && m.tool_previews.length) appendNativeToolImages(row, m.tool_previews);
        if (m.tool_call_id) {
          if (!historyResults[m.tool_call_id]) historyResults[m.tool_call_id] = [];
          historyResults[m.tool_call_id].push({seq: m.seq, row: row});
        }
      }
    };
    (messages || []).forEach(function (m) {
      var mark = fragment.lastChild;
      renderHistoryMessage(m);
      for (var n = mark ? mark.nextSibling : fragment.firstChild; n; n = n.nextSibling) {
        if (n._historySeq == null) { n._historySeq = m.seq; n._historyMessageID = m.message_id || ""; }
      }
    });
    if (pendingImages) {
      for (var imageIndex = pendingImages.length - 1; imageIndex >= 0; imageIndex--) {
        var imageEntry = pendingImages[imageIndex];
        var origin = nearestHistoryToolResult(historyResults[imageEntry.callID], imageEntry.seq);
        if (!origin) continue;
        moveHistoryToolImages(imageEntry.row, origin);
        pendingImages.splice(imageIndex, 1);
      }
    }
  } finally {
    streamAppendTarget = previousTarget;
    transcriptLiveAppend = previousLive;
  }
  return fragment;
}

function transcriptViewAnchor() {
  if (!stream.children || typeof stage.getBoundingClientRect !== "function") return null;
  var top = stage.getBoundingClientRect().top, rows = stream.children;
  for (var i = 0; i < rows.length; i++) {
    var box = rows[i].getBoundingClientRect();
    if (box.bottom > top && rows[i]._historySeq != null) {
      // The n-th row of its message (an answer has its actions row, ...).
      var nth = 0;
      for (var k = i - 1; k >= 0 && rows[k]._historySeq === rows[i]._historySeq; k--) nth++;
      return {seq: rows[i]._historySeq, nth: nth, offset: box.top - top, top: stage.scrollTop};
    }
  }
  return {seq: null, offset: 0, top: stage.scrollTop};
}
// The rebuilt rows come from the same messages: the row the reader had at the
// top of the view is found again by its message and keeps its offset.
function applyTranscriptAnchor(anchor) {
  if (!anchor) return;
  var row = transcriptRowForSeq(anchor.seq, anchor.nth);
  if (row) stage.scrollTop += row.getBoundingClientRect().top - stage.getBoundingClientRect().top - anchor.offset;
  else stage.scrollTop = anchor.top;
}
function transcriptRowForSeq(seq, nth) {
  if (seq == null) return null;
  var rows = stream.children, best = null;
  for (var i = 0; i < rows.length; i++) {
    var at = rows[i]._historySeq;
    if (at == null) continue;
    if (at === seq) {
      best = rows[i];
      if (!(nth > 0)) return best;
      nth--;
    } else if (at < seq) best = rows[i];
    else break;
  }
  return best;
}
// Cards of running workers keep their live DOM across a rebuild of the same
// conversation. Their saved snapshot lags the live activity, so rebuilding them
// from it wiped the tool history on every live refresh while a worker ran.
function collectLiveTaskCards(nodes) {
  var cards = null, callIDs = Object.keys(toolRows);
  Object.keys(workerRows).forEach(function (id) {
    var row = workerRows[id];
    if (!row || row._taskStatus !== "running") return;
    var inside = nodes.some(function (n) { return n === row || (n && typeof n.contains === "function" && n.contains(row)); });
    if (!inside) return;
    cards = cards || Object.create(null);
    cards[id] = {row: row, callIDs: callIDs.filter(function (k) { return toolRows[k] === row; })};
  });
  return cards;
}
// restoreLiveTaskCards puts each preserved live card in place of its rebuilt
// copy (the newest card of that worker in the fragment), unless saved history
// already holds the worker's end.
function restoreLiveTaskCards(fragment, cards) {
  if (!cards || !fragment || typeof fragment.querySelectorAll !== "function") return;
  var rebuilt = Object.create(null);
  fragment.querySelectorAll("details.task-row").forEach(function (r) { if (r._taskID && cards[r._taskID]) rebuilt[r._taskID] = r; });
  Object.keys(rebuilt).forEach(function (id) {
    var copy = rebuilt[id], live = cards[id].row;
    if (!copy.parentNode || workerStatusTerminal(copy._taskStatus)) return;
    copy.parentNode.replaceChild(live, copy);
    workerRows[id] = live;
    cards[id].callIDs.forEach(function (k) { toolRows[k] = live; });
  });
}

// keepTop keeps the reader where they are: a rebuild of the same conversation
// (live sync refresh) while they read older history.
function renderLoadedTranscript(keepTop) {
  cancelInitialTranscriptTail();
  // Same conversation: the worker panel stays and is re-bound below.
  var keepOverview = typeof workerOverviewSession === "string" && !!workerOverviewSession &&
    workerOverviewSession === transcriptSessionID && Object.keys(workerOverview).length > 0;
  var liveCards = keepOverview ? collectLiveTaskCards([stream]) : null;
  stream.innerHTML = "";
  toolRows = {}; workerRows = {}; openToolOrder = [];
  if (keepOverview) pauseWorkerStatusSync();
  else resetWorkerOverview();
  lastTurn = null; workersSeen = [];
  hideWelcome();
  var older = transcriptHasMore ? historyPager() : null;
  if (older) stream.appendChild(older);
  var fragment = buildHistoryFragment(loadedTranscriptMessages, older);
  restoreLiveTaskCards(fragment, liveCards);
  stream.appendChild(fragment);
  if (keepOverview) rebindWorkerOverview();
  // Rows own their complete lazy payloads and unresolved boundary messages.
  // The raw page wrappers are no longer read after this successful render.
  loadedTranscriptMessages = [];
  // keepTop: the caller puts the reader back with applyTranscriptAnchor.
  if (!keepTop) settleInitialTranscriptTail();
  if (typeof resumeWorkerStatusSync === "function") resumeWorkerStatusSync();
}

// One older page at a time; a second call while one loads waits for it.
var olderTranscriptLoading = null;
function loadOlderTranscript() {
  if (olderTranscriptLoading) return olderTranscriptLoading;
  var done = olderTranscriptLoading = loadOlderTranscriptPage();
  done.then(function () { if (olderTranscriptLoading === done) olderTranscriptLoading = null; });
  return done;
}
// Resolves true when a page was added.
async function loadOlderTranscriptPage() {
  cancelInitialTranscriptTail();
  if (!transcriptHasMore || !transcriptBeforeSeq || !transcriptSessionID) return false;
  var sessionID = transcriptSessionID;
  var button = stream.querySelector(".history-older");
  if (button) {
    button.disabled = true;
    button.textContent = t("session.loadingOlder");
  }
  if (olderTranscriptAbortCtl) olderTranscriptAbortCtl.abort();
  var controller = new AbortController();
  olderTranscriptAbortCtl = controller;
  try {
    var page = await j("/api/transcript?id=" + encodeURIComponent(sessionID) +
      "&limit=" + transcriptPageSize + "&before=" + transcriptBeforeSeq, { signal: controller.signal });
    if (sessionID !== transcriptSessionID || controller !== olderTranscriptAbortCtl) return false;
    // The view was rebuilt meanwhile: its own pager continues from its cursor.
    if (button && !button.isConnected) return false;
    var olderMessages = page.messages || [];
    // Messages of a re-attached background run are replayed from its events.
    var endSeq = transcriptHistoryEndSeq;
    if (endSeq > 0) olderMessages = olderMessages.filter(function (m) { return m.seq < endSeq; });
    // A page made only of such messages is skipped, not shown as nothing.
    while (!olderMessages.length && page.has_more && page.before_seq > 0) {
      page = await j("/api/transcript?id=" + encodeURIComponent(sessionID) +
        "&limit=" + transcriptPageSize + "&before=" + page.before_seq, { signal: controller.signal });
      if (sessionID !== transcriptSessionID || controller !== olderTranscriptAbortCtl || (button && !button.isConnected)) return false;
      olderMessages = (page.messages || []).filter(function (m) { return !(endSeq > 0) || m.seq < endSeq; });
    }
    var oldHeight = stage.scrollHeight;
    var oldTop = stage.scrollTop;
    // An older page must not rebuild the existing transcript: it may contain
    // expanded results, selected text, or new messages from the active stream.
    // Older task notifications also must not replace the latest worker backlink.
    var currentWorkers = workerRows;
    var olderWorkers = Object.assign(Object.create(null), currentWorkers);
    var liveAppend = transcriptLiveAppend;
    var fragment;
    transcriptLiveAppend = false;
    workerRows = olderWorkers;
    try {
      fragment = buildHistoryFragment(olderMessages, button, true);
    } finally {
      transcriptLiveAppend = liveAppend;
      workerRows = currentWorkers;
    }
    Object.keys(olderWorkers).forEach(function (id) {
      if (!currentWorkers[id]) currentWorkers[id] = olderWorkers[id];
    });
    transcriptHasMore = !!page.has_more;
    transcriptBeforeSeq = page.before_seq || 0;
    stream.insertBefore(fragment, button ? button.nextSibling : stream.firstChild);
    if (button) {
      if (transcriptHasMore) {
        button.disabled = false;
        button.textContent = t("session.older");
      } else button.remove();
    }
    stage.scrollTop = Math.max(0, oldTop + stage.scrollHeight - oldHeight);
    return true;
  } catch (e) {
    if (e.name !== "AbortError") toastError(e, {prefix: t("common.error")});
    // An aborted or failed page never leaves the pager stuck on "loading".
    if (button && button.isConnected) {
      button.disabled = false;
      button.textContent = t("session.older");
    }
    return false;
  } finally {
    if (controller === olderTranscriptAbortCtl) olderTranscriptAbortCtl = null;
  }
}

// Loads older pages until find() returns something or the history ends.
async function loadOlderTranscriptUntil(find, maxPages) {
  var found = find();
  var misses = 0;
  for (var n = 0; !found && transcriptHasMore && n < (maxPages || 400); n++) {
    var sessionID = transcriptSessionID;
    var added = await loadOlderTranscript();
    if (sessionID !== transcriptSessionID) return null;
    found = find();
    // A page lost to a rebuild is retried from the new pager a few times.
    if (!added && ++misses > 3) break;
  }
  return found || null;
}

// refreshTranscriptTail re-renders only the newest saved turn and what came
// after it (rows newer than the last user message on screen). Returns true
// when done, false when stale, null when the view must reload in full: no
// such turn on screen, an edit or a rewind since, or too much new history.
async function refreshTranscriptTail(id, controller, keepTop, stale) {
  if (!transcriptHistoryVersion || !stream.children) return null;
  var rows = stream.children, start = null, check = null;
  for (var i = rows.length - 1; i >= 0; i--) {
    var row = rows[i];
    if (row._historySeq == null) continue;
    if (!start) {
      if (row.classList && row.classList.contains("msg-user")) start = row;
      continue;
    }
    if (row._historySeq < start._historySeq && row._historyMessageID) { check = row; break; }
  }
  if (!start || !check || !transcriptHistoryVersion) return null;
  var startSeq = start._historySeq;
  var page = await j("/api/transcript?id=" + encodeURIComponent(id) + "&limit=500&after=" + (startSeq - 1) +
    "&check_seq=" + check._historySeq + "&check_id=" + encodeURIComponent(check._historyMessageID), { signal: controller.signal });
  if (stale()) return false;
  var msgs = page.messages || [];
  if (!page.tail_ok || page.has_more || (page.version || "") !== transcriptHistoryVersion || !msgs.length || msgs[0].seq !== startSeq) return null;
  var liveRun = backgroundRunFor(id);
  if (liveRun) msgs = msgs.filter(function (m) { return m.seq < liveRun.userSeq; });
  transcriptHistoryEndSeq = liveRun && liveRun.userSeq > 0 ? liveRun.userSeq : 0;
  var openBefore = typeof snapshotOpenDisclosures === "function" ? snapshotOpenDisclosures() : null;
  var anchor = keepTop ? transcriptViewAnchor() : null;
  cancelInitialTranscriptTail();
  // Drop the newest turn and everything after it (its live replay, notices).
  var removed = [];
  for (var node = start; node; node = node.nextSibling) removed.push(node);
  var liveCards = collectLiveTaskCards(removed);
  removed.forEach(function (node) { node.remove(); });
  [toolRows, workerRows].forEach(function (rowsByID) {
    Object.keys(rowsByID).forEach(function (key) { if (rowsByID[key] && !rowsByID[key].isConnected) delete rowsByID[key]; });
  });
  openToolOrder = [];
  lastTurn = null; workersSeen = [];
  var fragment = buildHistoryFragment(msgs, null, false);
  restoreLiveTaskCards(fragment, liveCards);
  stream.appendChild(fragment);
  if (typeof rebindWorkerOverview === "function") rebindWorkerOverview();
  if (liveRun) reattachDetachedRun(id);
  else showFailedRun(id);
  if (openBefore && typeof restoreOpenDisclosures === "function") restoreOpenDisclosures(openBefore);
  if (anchor) applyTranscriptAnchor(anchor);
  else if (!keepTop && typeof smartScroll === "function") smartScroll(true);
  return true;
}

async function resumeSession(id, session, fromQueue, fromSync) {
  if (fromSync && activeRun && activeRun.remote) syncReleaseView(activeRun);
  if (streaming && id === activeSessionID) return true;
  // Opening another conversation leaves a running one going in the background.
  if ((streaming && !detachActiveRun()) || (queueDispatching && !fromQueue)) {
    toast(t("session.switchWait"));
    return false;
  }
  cancelInitialTranscriptTail();
  var resumeSeq = ++sessionResumeSeq;
  var epoch = projectEpoch;
  var releaseRuntimeReady;
  var previousRuntimeReady = sessionRuntimeReady;
  var runtimeQueued = false;
  sessionRuntimeReady = new Promise(function (resolve) { releaseRuntimeReady = resolve; });
  if (transcriptAbortCtl) transcriptAbortCtl.abort();
  var controller = new AbortController();
  transcriptAbortCtl = controller;
  // A rebuild of the conversation on screen keeps the older pages the reader
  // already loaded and their scroll position; another conversation starts at
  // its latest page.
  var sameView = !!fromSync && transcriptSessionID === id && activeSessionID === id;
  var keepFromSeq = sameView && transcriptBeforeSeq > 0 ? transcriptBeforeSeq : 0;
  // (A position saved while the page was hidden is restored by its own code.)
  var keepTop = sameView && typeof transcriptFollowTail === "boolean" && !transcriptFollowTail &&
    !(typeof savedTranscriptScroll === "function" && savedTranscriptScroll());
  if (!sameView && olderTranscriptAbortCtl) { olderTranscriptAbortCtl.abort(); olderTranscriptAbortCtl = null; }
  setSessionOpening(id);
  try {
    if (typeof syncWatchSession === "function") await syncWatchSession(id);
    if (epoch !== projectEpoch || resumeSeq !== sessionResumeSeq) return false;
    var fetchStartedAt = Date.now();
    // A live refresh of the view on screen fetches only the newest turn and
    // what follows it, never the whole loaded history again.
    if (sameView) {
      var tail = await refreshTranscriptTail(id, controller, keepTop, function () {
        return epoch !== projectEpoch || resumeSeq !== sessionResumeSeq;
      });
      if (tail !== null) {
        if (tail && typeof syncAfterHistoryRender === "function") syncAfterHistoryRender(id, fetchStartedAt);
        if (tail && typeof refreshAutoResumeGrant === "function") refreshAutoResumeGrant(id);
        return tail;
      }
    }
    var page = await j("/api/transcript?id=" + encodeURIComponent(id) + "&limit=" + transcriptPageSize,
      { signal: controller.signal });
    var msgs = page.messages || [];
    if (epoch !== projectEpoch || resumeSeq !== sessionResumeSeq) return false;
    transcriptHistoryVersion = page.version || "";
    // Catch up to the oldest page this view already showed (bounded).
    for (var catchUp = 0; keepFromSeq && page.has_more && page.before_seq > keepFromSeq && catchUp < 40; catchUp++) {
      page = await j("/api/transcript?id=" + encodeURIComponent(id) + "&limit=500&before=" + page.before_seq,
        { signal: controller.signal });
      if (epoch !== projectEpoch || resumeSeq !== sessionResumeSeq) return false;
      msgs = (page.messages || []).concat(msgs);
    }
    // Exactly the rows shown before (a 500-row page may reach further back).
    if (keepFromSeq && msgs.length && msgs[0].seq < keepFromSeq) {
      msgs = msgs.filter(function (m) { return m.seq >= keepFromSeq; });
      page = {has_more: true, before_seq: keepFromSeq};
    }
    // A background run of this conversation is replayed from its own events;
    // saved history stops before its first message to avoid duplicates.
    var liveRun = backgroundRunFor(id);
    if (liveRun) msgs = msgs.filter(function (m) { return m.seq < liveRun.userSeq; });
    transcriptHistoryEndSeq = liveRun && liveRun.userSeq > 0 ? liveRun.userSeq : 0;
    activeSessionID = id;
    composerDraftStore.restore("session:" + id);
    transcriptSessionID = id;
    if (typeof restorePendingQuestions === "function") restorePendingQuestions(id);
    // A sync refresh of the conversation already on screen rebuilds it (each
    // event of a run started elsewhere, e.g. busy workers). Cards the user
    // opened stay open across the rebuild.
    var openBefore = fromSync && transcriptSessionID === id && typeof snapshotOpenDisclosures === "function" ? snapshotOpenDisclosures() : null;
    loadedTranscriptMessages = msgs;
    transcriptHasMore = !!page.has_more;
    transcriptBeforeSeq = page.before_seq || 0;
    var anchor = keepTop ? transcriptViewAnchor() : null;
    renderLoadedTranscript(keepTop);
    if (liveRun) reattachDetachedRun(id);
    else showFailedRun(id);
    if (openBefore && typeof restoreOpenDisclosures === "function") restoreOpenDisclosures(openBefore);
    if (anchor) {
      applyTranscriptAnchor(anchor);
      // Again once lazy content has its painted size, unless the reader
      // scrolled meanwhile.
      var placedTop = stage.scrollTop;
      requestAnimationFrame(function () {
        if (resumeSeq === sessionResumeSeq && !transcriptFollowTail && Math.abs(stage.scrollTop - placedTop) < 1) applyTranscriptAnchor(anchor);
      });
    }
    // A run that started elsewhere and is not shown yet keeps its message.
    if (typeof syncAfterHistoryRender === "function") syncAfterHistoryRender(id, fetchStartedAt);
    if (typeof refreshAutoResumeGrant === "function") refreshAutoResumeGrant(id);
    loadSessions();
    renderStats();
    promptEl.focus();
    // Remembered provider/model restoration continues after the conversation
    // is already usable. Errors retain the current model and are surfaced by
    // restoreSessionRuntime without rolling back the opened transcript.
    runtimeQueued = true;
    Promise.resolve(previousRuntimeReady).then(function () {
      if (epoch !== projectEpoch || resumeSeq !== sessionResumeSeq || backgroundRunFor(id)) return;
      return restoreSessionRuntime(sessionByID[id] || session);
    }).then(releaseRuntimeReady, releaseRuntimeReady);
    return true;
  } catch (e) {
    if (e.name !== "AbortError") toastError(e, {prefix: t("common.error")});
    return false;
  } finally {
    if (!runtimeQueued) releaseRuntimeReady();
    streamAppendTarget = null;
    if (controller === transcriptAbortCtl) transcriptAbortCtl = null;
    if (resumeSeq === sessionResumeSeq) {
      setSessionOpening("");
      if (typeof syncSessionOpened === "function") syncSessionOpened(id);
    }
  }
}
$("#reload-sessions").addEventListener("click", loadSessions);
