"use strict";

// English and language metadata are served from the embedded JSON catalog by
// /locales/en.js. Only the selected additional catalog is loaded on demand.
var languageLoads = Object.create(null);
// The server inlines the active catalog (boot_locale.go), so the first
// render is already in the user's language, with no fetch and no English frame.
var BOOT_LANG = (function () {
  if (typeof document === "undefined" || typeof document.getElementById !== "function") return "";
  var node = document.getElementById("boot-locale");
  if (!node) return "";
  try {
    var catalog = JSON.parse(node.textContent), code = node.getAttribute("data-lang");
    var safe = Object.create(null);
    Object.keys(I18N.en).forEach(function (key) {
      if (typeof catalog[key] === "string" && catalog[key]) safe[key] = catalog[key];
    });
    I18N[code] = safe;
    return code;
  } catch (e) { return ""; }
})();
// Store dynamic refreshers on their DOM owner, so removed panels and their
// captured report data become collectible without waiting for a language change.
function registerLanguageRefresh(node, refresh) {
  node._languageRefresh = refresh;
  node.setAttribute("data-i18n-refresh", "");
}
function normalizeLanguage(value) {
  var locale = String(value || "").trim().replace(/_/g, "-").split(/[:.@]/)[0].toLowerCase();
  if (locale === "no" || locale.indexOf("no-") === 0) locale = "nb";
  var language = locale.split("-")[0];
  var exact = UI_LANGUAGES.find(function (item) { return item.code.toLowerCase() === locale; });
  if (exact) return exact.code;
  var match = UI_LANGUAGES.find(function (item) { return item.code.toLowerCase().split("-")[0] === language; });
  return match ? match.code : "";
}
function detectedLanguage() {
  var candidates = (navigator.languages || []).concat([navigator.language || ""]);
  for (var i = 0; i < candidates.length; i++) {
    var language = normalizeLanguage(candidates[i]);
    if (language) return language;
  }
  return "en";
}
async function loadLanguage(value) {
  var code = normalizeLanguage(value) || "en";
  if (I18N[code]) return code;
  if (!languageLoads[code]) {
    languageLoads[code] = fetch("/locales/" + encodeURIComponent(code) + ".json", { cache: "no-store" })
      .then(function (response) {
        if (!response.ok) throw new Error("Locale HTTP " + response.status);
        return response.json();
      }).then(function (catalog) {
        if (!catalog || Array.isArray(catalog) || typeof catalog !== "object") throw new Error("Invalid locale catalog");
        var safe = Object.create(null);
        Object.keys(I18N.en).forEach(function (key) {
          if (typeof catalog[key] === "string" && catalog[key]) safe[key] = catalog[key];
        });
        I18N[code] = safe;
        return code;
      }).catch(function (error) { delete languageLoads[code]; throw error; });
  }
  return languageLoads[code];
}
function i18nEl(tag, className, key) {
  var node = el(tag, className, t(key));
  node.dataset.i18nText = key;
  node.i18nTextNode = node.firstChild;
  return node;
}
function t(key) {
  var lang = normalizeLanguage(ui.lang) || "en";
  return (I18N[lang] && I18N[lang][key]) || I18N.en[key] || key;
}
// Plural messages use one catalog key with CLDR forms, e.g.
// "one {# tool} few {# tools} other {# tools}" ("#" is the number). The form
// is picked by Intl.PluralRules for the UI language; "other" is the fallback.
// Go uses the same format (uilang.Plural), so TUI and GUI agree.
var pluralRulesCache = Object.create(null);
function pluralCategory(lang, n) {
  try {
    if (!pluralRulesCache[lang]) pluralRulesCache[lang] = new Intl.PluralRules(lang);
    return pluralRulesCache[lang].select(n);
  } catch (e) {
    return n === 1 ? "one" : "other";
  }
}
// A form may hold {name} placeholders the caller fills after the form is
// picked ("one {Limit reset (# window). Resets left: {left}.} other {...}").
function pluralForms(text) {
  var forms = Object.create(null), re = /(zero|one|two|few|many|other)\s*\{((?:[^{}]|\{[a-z_]+\})*)\}/g, m;
  while ((m = re.exec(text))) forms[m[1]] = m[2];
  return forms;
}
// shown, when given, replaces "#" instead of the raw number, so callers keep
// their locale digit grouping ("1 234 modele") while n still picks the form.
function tn(key, n, shown) {
  var lang = normalizeLanguage(ui.lang) || "en";
  var text = shown === undefined ? String(n) : String(shown);
  var forms = pluralForms(t(key));
  var form = forms[pluralCategory(lang, Math.abs(Number(n) || 0))];
  if (form === undefined) form = forms.other;
  if (form === undefined) return text + " " + t(key);
  return form.replace(/#/g, text);
}
// tnv: a counted sentence with more placeholders: picks the form for n and
// fills {name} from vars. A catalog value without plural forms (an old
// translation) gets {count} replaced the old way.
function tnv(key, n, vars, shown, countName) {
  var message = pluralForms(t(key)).other !== undefined ? tn(key, n, shown) :
    t(key).replace("{" + (countName || "n") + "}", shown === undefined ? String(n) : String(shown));
  return message.replace(/\{([a-z_]+)\}/g, function (all, name) {
    return vars && Object.prototype.hasOwnProperty.call(vars, name) ? String(vars[name]) : all;
  });
}

// The agent loop still emits a few fixed English notices and stop messages.
// Known ones are shown in the UI language by key (named groups fill {args});
// anything unknown stays as received. The original text is kept for title=.
var SYSTEM_TEXTS = [
  // Keep in sync with agent.autoResumeRefusal.
  { key: "notice.autoResume", re: /^auto-resume: (worker-\d+) resumed automatically \(stopped by (.+?)\), (\d+)\/(\d+) today$/, args: ["worker", "reason", "n", "max"] },
  // Keep in sync with doctor.go (provider config check).
  { key: "doctor.noProviders", re: /^no configured providers · (\d+) known model\(s\)$/, args: ["n"] },
  // Doctor details (doctor.go): known values read in the UI language; paths,
  // sizes and URLs stay as reported.
  { key: "doctor.dbOk", re: /^([\s\S]+) · (\S+) · quick_check ok$/, args: ["path", "size"] },
  { key: "doctor.notConfigured", re: /^not configured$/, args: [] },
  { key: "doctor.notCreated", re: /^([\s\S]+) not created yet$/, args: ["path"] },
  { key: "doctor.sessionsVisible", re: /^(\d+) recent session\(s\) visible$/, args: ["n"] },
  { key: "doctor.providersKnown", re: /^(\d+) provider\(s\) · (\d+) known model\(s\)$/, args: ["p", "m"] },
  { key: "doctor.toolsCount", re: /^(\d+) registered · (\d+) visible$/, args: ["r", "v"] },
  { key: "doctor.foundInPath", re: /^found in PATH$/, args: [] },
  { key: "doctor.notFoundInPath", re: /^not found in PATH$/, args: [] },
  { key: "doctor.optionalNotFound", re: /^optional · not found$/, args: [] },
  { key: "doctor.notRunning", re: /^not running$/, args: [] },
  { key: "doctor.reachableModels", re: /^reachable · (\d+) model\(s\) · (\S+)$/, args: ["n", "url"] },
  { key: "doctor.echoOffline", re: /^echo provider \(offline\)$/, args: [] },
  { key: "doctor.codexAuth", re: /^ChatGPT-subscription auth \(token in auth\.json in supercli-data\)$/, args: [] },
  { key: "doctor.claudeAuth", re: /^Claude account login saved in portable claude-auth\.json$/, args: [] },
  { key: "doctor.claudeSignedOut", re: /^Claude account is not signed in$/, args: [] },
  { key: "doctor.urlReachable", re: /^(\S+) · reachable$/, args: ["url"] },
  { key: "model.none", re: /^no model$/i, args: [] },
  // Keep in sync with agent.WorkerQueuedNotice.
  { key: "notice.workerQueued", re: /^(worker-\d+) is waiting for a free slot \((\d+) running, limit (\d+)\)$/, args: ["worker", "running", "max"] },
  // Keep in sync with llm.FastUnavailableNotice.
  { key: "notice.fastUnavailable", re: /^fast mode temporarily unavailable for (.+) until (\d\d:\d\d)$/, args: ["model", "time"] },
  // Keep in sync with darwin's pool notice.
  { key: "notice.darwinPoolCapped", re: /^darwin: requested pool size (\d+) is above the limit of (\d+); running \d+$/, args: ["n", "max"] },
  // Keep in sync with agent.benchWaitText.
  { key: "bench.waiting", re: /^waiting for the bench slot of (worker-\d+) \((\d+:\d\d)\)$/, args: ["worker", "time"] },
  // Keep in sync with agent.SleepPollNotice.
  { key: "notice.sleepPolling", re: /^sleep polling: loop warning injected$/, args: [] },
  { key: "notice.preflight", re: /^preflight: repo context ~(\d+) tok \(project turn\)$/, args: ["n"] },
  { key: "notice.loopWarning", re: /^repeated tool evidence: loop warning injected$/, args: [] },
  // Keep in sync with agent.ReviewNoChanges / reviewVerifyFailedF.
  { key: "task.reviewNoChanges", re: /^review: no file changes were recorded in this run$/, args: [] },
  { key: "task.reviewVerifyFailed", re: /^review: verify command failed: (.+?) \(exit (-?\d+)\)(?: — [\s\S]*)?$/, args: ["command", "code"] },
  // Keep in sync with agent.EmptyReplyNotice.
  { key: "notice.emptyReply", re: /^empty reply: the model returned no answer; ask again or choose another model$/, args: [] },
  // Keep in sync with the automatic continuations in agent/loop_step.go.
  { key: "notice.cutOffContinue", re: /^reply cut off by the output limit: continuing automatically \((\d+)\/(\d+)\)$/, args: ["attempt", "max"] },
  { key: "notice.emptyReplyContinue", re: /^empty reply: asking the model to continue \(1\/1\)$/, args: [] },
  { key: "error.contextCompact", re: /^summarize context: ([\s\S]+)$/, args: ["detail"] },
  // Keep in sync with agent.CompactChunkedNotice.
  { key: "notice.compactChunked", re: /^context compaction: the history is larger than the model window, summarizing it in (\d+) parts$/, args: ["n"] },
  // Retry progress is "3/5" or "12/∞" (max_retries = -1); keep in sync with llm.rateLimitNotice and the TUI localizeNotice.
  { key: "notice.rateLimitRetry", re: /^(.+): rate limited \(HTTP 429\) — retrying in (\S+) \(retry (\d+)\/(\d+|∞)\)$/, args: ["model", "wait", "attempt", "max"] },
  { key: "notice.providerRetry", re: /^(.+): (?:temporary )?provider error \(HTTP (\d+)\) — retrying in (\S+) \(retry (\d+)\/(\d+|∞)\)$/, args: ["model", "status", "wait", "attempt", "max"] },
  // The raw transport error is shown only in the line's details (detail: 1).
  { key: "notice.connectionRetry", re: /^connection to the model dropped \(([\s\S]*)\) — retrying in (\S+) \(retry (\d+)\/(\d+|∞)\)$/, args: ["reason", "wait", "attempt", "max"], detail: 1 },
  { key: "notice.connectionWait", re: /^Model connection unavailable — waiting (\S+) before retry (\d+)\/(\d+|∞)\.$/, args: ["wait", "attempt", "max"] },
  { key: "notice.requestLimit", re: /^(.+): request limit (\d+)\/min reached — waiting (\S+)$/, args: ["host", "n", "wait"] },
  { key: "notice.toolsUnsupported", re: /^model "(.+)" does not support tool calling on this endpoint; continuing without tools \(answers only\) — pick a function-calling model for agent work$/, args: ["model"] },
  // Context housekeeping and run status (agent loop, webgui stream.go). The
  // numbers and settings behind them are under the line's details (detail: 0
  // is the whole original text).
  { key: "notice.pruned", re: /^pruned (\d+) old tool result\(s\), reclaimed ~(\d+) tokens \(trigger=[^)]*\)$/, args: ["n", "tokens"], plural: "tokens", detail: 0, format: { tokens: "compact" } },
  { key: "notice.shorterContext", re: /^Preparing a shorter context for this model…$/, args: [] },
  { key: "notice.compacted", re: /^context compacted \([^)]*\): removed \d+, [\s\S]*$/, args: [], detail: 0 },
  { key: "notice.messagesHidden", re: /^hid (\d+) old message\(s\) from the model's view \([\s\S]*\)$/, args: ["n"], detail: 0 },
  { key: "notice.draftVerify", re: /^draft-verify: [\s\S]*$/, args: [], detail: 0 },
  { key: "notice.consultFailed", re: /^consult: all candidates failed$/, args: [] },
  { key: "notice.consult", re: /^consult: \d+ candidate\(s\), winner (.+)$/, args: ["winner"], detail: 0 },
  { key: "notice.serverTruncated", re: /^The server reported \d+ prompt tokens for a longer request than the previous one: [\s\S]*$/, args: [], detail: 0 },
  { key: "notice.workersRunning", re: /^(\d+) background agent\(s\) still running; their results will start an automatic turn\.$/, args: ["n"] },
  { key: "notice.waitingWorkers", re: /^Waiting for delegated tasks to finish; their results will be handled automatically\.$/, args: [] },
  { key: "notice.forceAnswer", re: /^empty reply after tools: forcing a user-facing answer \((\d+)\/(\d+)\)$/, args: ["attempt", "max"] },
  { key: "notice.runawayRetry", re: /^runaway \S+ call stopped \([\s\S]*\); asking the model to send it again \((\d+)\/(\d+)\)$/, args: ["attempt", "max"], detail: 0 },
  { key: "notice.reviewAccepted", re: /^review \((.+?)\): accepted$/, args: ["model"] },
  { key: "notice.reviewNoVerdict", re: /^review \((.+?)\): no readable verdict — finished without review$/, args: ["model"] },
  { key: "notice.reviewLimit", re: /^review \((.+?)\): .+ — round limit reached \((\d+)\), finishing$/, args: ["model", "n"], detail: 0 },
  { key: "notice.reviewNotes", re: /^review \((.+?)\): .+ — notes sent back to the main model \((\d+)\/(\d+)\)$/, args: ["model", "round", "max"], detail: 0 },
  { key: "notice.completionCheck", re: /^completion check: the reply admits unfinished work; asking to finish the possible parts$/, args: [] },
  { key: "notice.streamIdle", re: /^(?:.+) for (\S+); retrying in (\S+) \(retry (\d+)\/(\d+|∞)\)$/, args: ["idle", "wait", "attempt", "max"] },
  { key: "notice.workerFallback", re: /^task: worker model "(.+?)" unreachable \([\s\S]*\) — falling back to "(.+)"$/, args: ["model", "fallback"], detail: 0 },
  { key: "notice.parallelLocal", re: /^running (\d+) task workers in parallel on a local backend[\s\S]*$/, args: ["n"], detail: 0 },
  { key: "notice.persistFailed", re: /^session persistence failed \([\s\S]*$/, args: [], detail: 0 },
  { key: "notice.persistRecovered", re: /^session persistence recovered after \d+ failed write\(s\)[\s\S]*$/, args: [], detail: 0 },
  { key: "notice.checkCycleStop", re: /^SuperCli stopped the edit loop: the edited files went back (\d+) times to a version that had already failed the same check with the same output\.$/, args: ["n"] },
  // Keep in sync with agent.deadEndStopText and the max-steps error in loop.go.
  { key: "task.deadEnd", re: /^SuperCli stopped this worker: (\d+) file changes in a row failed with the same error[\s\S]*$/, args: ["n"], detail: 0 },
  { key: "task.maxSteps", re: /^agent: max steps safety net \((\d+)\) tripped[\s\S]*$/, args: ["n"], detail: 0 },
  { key: "notice.steeringRejected", re: /^\[Steering \S* rejected: [^\]]*\]\nUndelivered instruction: "([\s\S]*)"$/, args: ["text"], detail: 0 },
  { key: "error.loopUnchanged", re: /^agent: stopped — the last (\d+) consecutive tool rounds returned only previously observed successful results/, args: ["n"] },
  { key: "error.loopSource", re: /^agent: stopped — the last (\d+) source-reading rounds only revisited unchanged lines/, args: ["n"] },
  // Keep in sync with agent.BudgetError and agent.LoopError (run_budget.go,
  // loop_window.go): a budget pauses, it is not a failure.
  { key: "task.budgetSteps", re: /^agent: paused at the (?:internal safety backstop|step budget) of (\d+) steps[\s\S]*$/, args: ["n"], detail: 0 },
  { key: "task.budgetTokens", re: /^agent: paused at the token budget of (\d+) tokens[\s\S]*$/, args: ["n"], detail: 0 },
  { key: "task.budgetTime", re: /^agent: paused at the time budget of (\d+) minutes[\s\S]*$/, args: ["min"], detail: 0 },
  { key: "error.loopWindow", re: /^agent: stopped — loop: ([\s\S]*?)\. The work so far is kept in this conversation$/, args: ["what"], detail: 0 },
  { key: "error.loopFailure", re: /^agent: stopped — the same tool call failed (\d+) consecutive times/, args: ["n"] },
];
// systemTextDetail returns the raw technical part of a known backend text
// that the translated line leaves out (shown only when expanded), or "".
function systemTextDetail(text) {
  text = String(text || "");
  for (var i = 0; i < SYSTEM_TEXTS.length; i++) {
    var entry = SYSTEM_TEXTS[i], m = entry.re.exec(text);
    if (!m) continue;
    return typeof entry.detail === "number" ? m[entry.detail] || "" : "";
  }
  return "";
}
// Arguments shown in human form: "compact" makes 757123 read "757 tys.".
function systemTextArg(entry, name, value) {
  var kind = entry.format && entry.format[name];
  if (kind === "compact" && typeof fmtCompactNumber === "function") return fmtCompactNumber(Number(value));
  // Sizes reported by the backend ("4.0KB") read like every other size.
  var size = name === "size" && /^([0-9.]+)\s*(B|KB|MB|GB)$/.exec(String(value));
  if (size && typeof fmtSize === "function") return fmtSize(Number(size[1]) * ({B: 1, KB: 1024, MB: 1048576, GB: 1073741824})[size[2]]);
  return value;
}
function localizeSystemText(text) {
  text = String(text || "");
  for (var i = 0; i < SYSTEM_TEXTS.length; i++) {
    var entry = SYSTEM_TEXTS[i], m = entry.re.exec(text);
    if (!m) continue;
    var message = t(entry.key);
    if (message === entry.key) return text;
    var args = {};
    entry.args.forEach(function (name, index) { args[name] = systemTextArg(entry, name, m[index + 1]); });
    // A counted notice picks its plural form by the count ("n" unless the
    // entry names another argument); "#" shows it as formatted above.
    var count = entry.plural || "n", forms = pluralForms(message);
    if (forms.other !== undefined && entry.args.indexOf(count) >= 0) {
      var lang = normalizeLanguage(ui.lang) || "en";
      var form = forms[pluralCategory(lang, Math.abs(Number(m[entry.args.indexOf(count) + 1]) || 0))];
      message = (form === undefined ? forms.other : form).replace(/#/g, args[count]);
    }
    return message.replace(/\{([a-z_]+)\}/g, function (all, name) {
      return Object.prototype.hasOwnProperty.call(args, name) ? args[name] : all;
    });
  }
  return text;
}

function refreshModelFallback() {
  if (typeof $ !== "function") return;
  if (typeof activeModelID !== "undefined" && selectedModelID(activeModelID)) return;
  var name = $("#model-name");
  if (name) name.textContent = t("model.none");
}

function uiWarningText(warnings) {
  return (warnings || []).map(function (warning) {
    return t(warning.code).replace("{n}", warning.name || "").replace("{c}", warning.count || "");
  }).join(" ");
}
function settingCopy(k) {
  var labelKey = "setting." + k.key + ".label", descKey = "setting." + k.key + ".desc";
  return [I18N.en[labelKey] ? t(labelKey) : (k.label || k.key), I18N.en[descKey] ? t(descKey) : (k.desc || "")];
}
function instructionsCopy() {
  var copy = {};
  Object.keys(I18N.en).filter(function (key) { return key.indexOf("instructions.") === 0; }).forEach(function (key) {
    copy[key.slice("instructions.".length)] = t(key);
  });
  return copy;
}
// After a language switch, views whose numbers, sizes, dates and durations
// were formatted for the previous language are drawn again: the statistics,
// the conversation list and the open control-panel section (its scroll
// position kept). Small labels use registerLanguageRefresh instead.
var i18nAppliedLanguage = "";
// Set once start-up has loaded its views (12-keyboard-init.js): a language
// settled during start-up needs no second load.
var uiBootDone = false;
function refreshLocaleFormattedViews() {
  // A newer load may abort these; that is not an error.
  if (typeof renderStatsForLocale === "function") Promise.resolve(renderStatsForLocale()).catch(function () {});
  if (typeof loadSessions === "function") Promise.resolve(loadSessions()).catch(function () {});
  if (typeof refreshOpenPanelSection === "function") refreshOpenPanelSection();
}
// Change text nodes in place so active inputs, icons and streamed content survive.
function applyI18n() {
  var language = normalizeLanguage(ui.lang) || "en";
  var switched = !!i18nAppliedLanguage && i18nAppliedLanguage !== language;
  i18nAppliedLanguage = language;
  document.documentElement.lang = I18N[language] ? language : "en";
  document.documentElement.dir = "ltr";
  refreshModelFallback();
  $$("[data-i18n-text]").forEach(function (n) {
    if (n.i18nTextNode && n.i18nTextNode.parentNode === n) n.i18nTextNode.nodeValue = t(n.dataset.i18nText);
  });
  $$("[data-i18n]").forEach(function (n) { n.textContent = t(n.dataset.i18n); });
  $$("[data-i18n-ph]").forEach(function (n) { n.placeholder = t(n.dataset.i18nPh); });
  $$("[data-i18n-title]").forEach(function (n) { n.title = t(n.dataset.i18nTitle); });
  $$("[data-i18n-aria]").forEach(function (n) { n.setAttribute("aria-label", t(n.dataset.i18nAria)); });
  $$("[data-i18n-refresh]").forEach(function (node) {
    if (typeof node._languageRefresh === "function") node._languageRefresh();
  });
  // Tab labels change width with the language; refresh the scroll fades.
  if (typeof updateSideTabFades === "function") updateSideTabFades();
  // The reasoning button ("auto", levels) and its menu follow the language.
  if (typeof renderReasoning === "function" && typeof lastReasoningState !== "undefined" && lastReasoningState) renderReasoning(lastReasoningState);
  if (switched && uiBootDone) refreshLocaleFormattedViews();
}
