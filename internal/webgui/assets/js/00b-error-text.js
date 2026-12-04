"use strict";

// Shown errors in the UI language (audit-146 R1). Its own file, loaded right
// after 00-helpers.js, so every module that shows an error can use it, also
// in test pages that load only some modules. Needs t(); I18N, ui,
// normalizeLanguage and localizeSystemText (01-i18n.js) are used when present.
// Error texts from the server and from Go (and a few the browser makes) are
// English. Known ones read in the UI language by key; anything else shows a
// localized headline, and the raw text goes only to a details part (toast
// details, tooltip). Keep in sync with the Go messages named below.
var ERROR_TEXTS = [
  // llm/claude.go listClaudeModels, webgui/ctl_claude.go.
  { key: "error.claudeModels", re: /^(?:scan: )?Claude model discovery (?:rejected \(HTTP \d+\)|unavailable: [\s\S]*)$/ },
  { key: "error.claudeSetup", re: /^Claude login saved; provider setup failed$/ },
  // account/claudeauth ErrSessionExpired.
  { key: "claude.sessionExpired", re: /^Claude session expired(?:; sign in again \(\/login claude\))?$/ },
  // account/authnet OfflineError: a token or account request without a
  // network (the login is kept; retried when the connection is back).
  { key: "error.offline", re: /^(?:Claude|ChatGPT): no network connection; / },
  // fetch() / WebSocket failures: the local server is unreachable.
  { key: "error.network", re: /^(?:Failed to fetch|NetworkError when attempting to fetch resource\.?|Load failed|WebSocket connection failed|WebSocket disconnected \(\d+\))$/ },
];
var uiTextIndex = { lang: "", values: null };
// A message already in the UI language: a catalog value, or a catalog value
// followed by ": " and more (the caller added a localized prefix).
function errorUILanguage() {
  var lang = typeof ui === "object" && ui ? ui.lang : "en";
  return (typeof normalizeLanguage === "function" ? normalizeLanguage(lang) : String(lang || "")) || "en";
}
function isUIText(text) {
  if (typeof I18N !== "object" || !I18N) return false;
  var lang = errorUILanguage();
  if (uiTextIndex.lang !== lang || !uiTextIndex.values) {
    var values = Object.create(null), catalog = I18N[lang] || I18N.en || {};
    Object.keys(catalog).forEach(function (key) { values[catalog[key]] = true; });
    uiTextIndex = { lang: lang, values: values };
  }
  if (uiTextIndex.values[text]) return true;
  var colon = text.indexOf(": ");
  return colon > 0 && !!uiTextIndex.values[text.slice(0, colon)];
}
// {text, detail}: text in the UI language; detail is the raw English text
// when it differs (empty otherwise).
function localizeError(err) {
  var raw = String(err && typeof err === "object" && "message" in err ? err.message : (err == null ? "" : err)).trim();
  if (!raw) return { text: t("error.generic"), detail: "" };
  for (var i = 0; i < ERROR_TEXTS.length; i++) {
    if (ERROR_TEXTS[i].re.test(raw)) return { text: t(ERROR_TEXTS[i].key), detail: raw };
  }
  var system = typeof localizeSystemText === "function" ? localizeSystemText(raw) : raw;
  if (system !== raw) return { text: system, detail: raw };
  // English is the UI language: the text is already readable as it is.
  if (isUIText(raw) || errorUILanguage() === "en") return { text: raw, detail: "" };
  return { text: t("error.generic"), detail: raw };
}
// The localized text alone, for places with no room for details (the raw
// text then goes to the node's tooltip through setErrorText).
function errorText(err) { return localizeError(err).text; }
function setErrorText(node, err, prefix) {
  var shown = localizeError(err);
  node.textContent = (prefix ? prefix + ": " : "") + shown.text;
  node.title = shown.detail || "";
  return node;
}
function errorEl(tag, cls, err, prefix) {
  return setErrorText(el(tag, cls), err, prefix);
}
// A toast for an error: the localized text, the raw text under "Details" and,
// when given, a retry button.
function toastError(err, options) {
  options = options || {};
  var shown = localizeError(err);
  toast((options.prefix ? options.prefix + ": " : "") + shown.text, { detail: shown.detail, retry: options.retry });
}
