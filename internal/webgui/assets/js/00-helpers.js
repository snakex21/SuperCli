// SuperCli Web GUI — front-end
// Vanilla JS, no build step, served from Go embedded assets.
// Design notes: docs/webgui.md. Talks JSON + SSE to the local server.
"use strict";

var superCliUI = window.SuperCliUI;

/* ═══ helpers ═══ */

function $(sel) { return document.querySelector(sel); }
function $$(sel) { return Array.prototype.slice.call(document.querySelectorAll(sel)); }
function el(tag, cls, text) {
  var e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text != null) e.textContent = text;
  return e;
}
function escHtml(s) {
  return String(s == null ? "" : s)
    .replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;").replace(/'/g, "&#39;");
}
function escAttr(s) { return escHtml(s); }
function clip(s, n) {
  s = String(s || "");
  return s.length > n ? s.slice(0, n - 1) + "…" : s;
}
// Seconds with one decimal in the UI language's separator: "16,2 s" in
// Polish, "16.2 s" in English (the same separator as "10,2 tys.").
function fmtDecimal1(n) {
  n = Number(n);
  if (!Number.isFinite(n)) n = 0;
  try { return statsFormatter("decimal1", { minimumFractionDigits: 1, maximumFractionDigits: 1 }).format(n); }
  catch (e) { return n.toFixed(1); }
}
// Units in the UI language ("0,3 с", "4 мин", "4,0 КБ"); plain fallbacks
// where Intl lacks unit formatting.
function fmtUnit(n, unit, digits, always) {
  try {
    // Latin-script languages keep the established "s", "KB" and "4m05s";
    // Cyrillic and Greek UIs get their own unit words ("с", "кБ").
    var lang = typeof ui === "object" && ui && typeof normalizeLanguage === "function" ? normalizeLanguage(ui.lang) : "";
    if (!always && !/^(ru|uk|bg|el)$/.test(lang)) return null;
    return statsFormatter("unit." + unit + "." + digits, { style: "unit", unit: unit, unitDisplay: "short",
      minimumFractionDigits: digits, maximumFractionDigits: digits }).format(n);
  } catch (e) { return null; }
}
function fmtDuration(ms) {
  if (ms < 59950) return fmtUnit(ms / 1000, "second", 1) || (fmtDecimal1(ms / 1000) + " s");
  var total = Math.round(ms / 1000), m = Math.floor(total / 60), s = total % 60;
  var mm = fmtUnit(m, "minute", 0), ss = fmtUnit(s, "second", 0);
  return mm && ss ? mm + " " + ss : m + "m" + (s < 10 ? "0" : "") + s + "s";
}
function fmtTok(n) {
  n = n || 0;
  if (n >= 100000) return Math.round(n / 1000) + "k";
  if (n >= 10000) return (n / 1000).toFixed(1) + "k";
  return String(n);
}
function fmtSize(b) {
  if (b >= 1048576) return fmtUnit(b / 1048576, "megabyte", 1) || (fmtDecimal1(b / 1048576) + " MB");
  if (b >= 1024) return fmtUnit(b / 1024, "kilobyte", 1) || (fmtDecimal1(b / 1024) + " KB");
  return fmtUnit(b, "byte", 0) || (b + " B");
}
function fmtWhen(iso) {
  var d = new Date(iso);
  if (isNaN(d)) return "";
  var now = new Date(), diff = now - d;
  if (diff < 3600000) { var mins = Math.max(1, Math.round(diff / 60000)); return fmtUnit(mins, "minute", 0, true) || mins + " min"; }
  if (diff < 86400000) { var hours = Math.round(diff / 3600000); return fmtUnit(hours, "hour", 0, true) || hours + " h"; }
  return d.toLocaleDateString();
}
function statsLocale() {
  return typeof ui !== "undefined" ? (normalizeLanguage(ui.lang) || "en") : "en";
}
// Keep native ICU formatters bounded and scoped to the current UI language.
var statsFormatterLocale = "";
var statsFormatterCache = Object.create(null);
var statsFormatterKeys = [];
function statsFormatter(key, options, dateTime) {
  var locale = statsLocale();
  if (statsFormatterLocale !== locale) {
    statsFormatterLocale = locale;
    statsFormatterCache = Object.create(null);
    statsFormatterKeys = [];
  }
  var formatter = statsFormatterCache[key];
  if (formatter) return formatter;
  formatter = dateTime ? new Intl.DateTimeFormat(locale, options) : new Intl.NumberFormat(locale, options);
  if (statsFormatterKeys.length >= 32) delete statsFormatterCache[statsFormatterKeys.shift()];
  statsFormatterCache[key] = formatter;
  statsFormatterKeys.push(key);
  return formatter;
}
function fmtInteger(n) {
  n = Number(n);
  if (!Number.isFinite(n)) n = 0;
  try { return statsFormatter("integer", { maximumFractionDigits: 0 }).format(Math.round(n)); }
  catch (e) { return String(Math.round(n)); }
}
function fmtCompactNumber(n) {
  n = Number(n);
  if (!Number.isFinite(n)) n = 0;
  try {
    return statsFormatter("compact:" + (Math.abs(n) >= 10000 ? 1 : 0), {
      notation: "compact", maximumFractionDigits: Math.abs(n) >= 10000 ? 1 : 0,
    }).format(n);
  } catch (e) { return fmtTok(n); }
}
function fmtMoney(n, currency, rate) {
  n = Number(n);
  if (!Number.isFinite(n)) return "—";
  var abs = Math.abs(n);
  var digits = rate ? 6 : (abs > 0 && abs < 0.0001 ? 6 : (abs > 0 && abs < 0.01 ? 4 : 2));
  try {
    return statsFormatter("money:" + (currency || "USD") + ":" + (rate ? 2 : Math.min(2, digits)) + ":" + digits, {
      style: "currency", currency: currency || "USD",
      minimumFractionDigits: rate ? 2 : Math.min(2, digits), maximumFractionDigits: digits,
    }).format(n);
  } catch (e) { return (currency || "USD") + " " + n.toFixed(digits); }
}
function fmtDateTime(iso) {
  if (!iso) return "—";
  var d = new Date(iso);
  if (isNaN(d)) return "—";
  try {
    return statsFormatter("dateTime", {
      dateStyle: "medium", timeStyle: "short",
    }, true).format(d);
  } catch (e) { return d.toLocaleString(); }
}
// Boot state (boot_state.go): index.html carries the JSON of the app's first
// GET requests; each is answered from it once, within the first minute, so
// the first render already has its data. Anything else goes to the server.
var bootResponses = (function () {
  try {
    var node = typeof document === "object" && document && document.getElementById ? document.getElementById("boot-state") : null;
    var data = node ? JSON.parse(node.textContent || "{}") : null;
    return data && typeof data === "object" ? data : {};
  } catch (e) { return {}; }
})();
var bootResponsesUntil = Date.now() + 60000;
async function j(url, opts) {
  var method = opts && opts.method ? String(opts.method).toUpperCase() : "GET";
  if (method === "GET" && Object.prototype.hasOwnProperty.call(bootResponses, url)) {
    var value = bootResponses[url];
    delete bootResponses[url];
    if (Date.now() < bootResponsesUntil) return value;
  }
  return superCliUI.requestJSON(url, opts);
}
function jpost(url, body) {
  return j(url, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
}

var toastTimer = null;
// toast(text) or toast(text, {detail, retry}): detail is shown under an
// expandable "Details" (raw server text), retry adds a button. An Error goes
// through toastError, so raw English never becomes the headline.
function toast(msg, options) {
  if (msg && typeof msg === "object" && "message" in msg && typeof toastError === "function") { toastError(msg); return; }
  options = options || {};
  var box = $("#toast");
  box.replaceChildren();
  box.appendChild(el("span", "toast-text", msg == null ? "" : String(msg)));
  var rich = !!(options.detail || options.retry);
  if (options.retry) {
    var retry = el("button", "toast-retry", t("error.retry"));
    retry.type = "button";
    retry.addEventListener("click", function () { box.classList.remove("show"); options.retry(); });
    box.appendChild(retry);
  }
  if (options.detail) {
    var details = el("details", "toast-details");
    details.appendChild(el("summary", "", t("error.details")));
    details.appendChild(el("div", "toast-detail", String(options.detail)));
    box.appendChild(details);
  }
  box.classList.toggle("rich", rich);
  box.classList.add("show");
  clearTimeout(toastTimer);
  var hide = function () {
    // An open "Details" or the pointer over the toast keeps it up.
    if (box.matches && (box.matches(":hover") || box.querySelector("details[open]"))) { toastTimer = setTimeout(hide, 1500); return; }
    box.classList.remove("show");
  };
  toastTimer = setTimeout(hide, rich ? 8000 : 2600);
}

var activeAppDialog = null;
function showAppDialog(options) {
  options = options || {};
  if (activeAppDialog) activeAppDialog(null);
  return new Promise(function (resolve) {
    var previousFocus = document.activeElement;
    var overlay = el("div", "app-dialog-overlay");
    overlay.setAttribute("role", "presentation");
    var panel = el("form", "app-dialog" + (options.danger ? " danger" : "") + (options.className ? " " + options.className : ""));
    panel.setAttribute("role", "dialog");
    panel.setAttribute("aria-modal", "true");
    var titleID = "app-dialog-title-" + Date.now();
    panel.setAttribute("aria-labelledby", titleID);
    panel.appendChild(el("div", "app-dialog-kicker", options.danger ? t("dialog.caution") : t("dialog.action")));
    var title = el("h2", "app-dialog-title", options.title || t("dialog.confirmTitle"));
    title.id = titleID;
    panel.appendChild(title);
    if (options.message) panel.appendChild(el("p", "app-dialog-message", options.message));

    var input = null;
    var error = null;
    if (options.input) {
      input = document.createElement(options.multiline ? "textarea" : "input");
      input.className = "app-dialog-input" + (options.multiline ? " multiline" : "");
      if (options.multiline) input.rows = options.rows || 6;
      else input.type = "text";
      input.value = options.value || "";
      input.maxLength = options.maxLength || (options.multiline ? 100000 : 160);
      input.autocomplete = "off";
      input.spellcheck = true;
      input.setAttribute("aria-label", options.title || t("dialog.editTitle"));
      panel.appendChild(input);
      error = el("div", "app-dialog-error");
      error.setAttribute("aria-live", "polite");
      panel.appendChild(error);
    }

    var actions = el("div", "app-dialog-actions");
    var cancel = el("button", "btn", options.cancelLabel || t("common.cancel"));
    cancel.type = "button";
    var choices = Array.isArray(options.choices) ? options.choices : [];
    var confirm = null, firstChoice = null;
    actions.appendChild(cancel);
    if (choices.length) {
      panel.classList.add("app-dialog-choices");
      choices.forEach(function (choice) {
        var button = el("button", "btn" + (choice.primary ? " primary" : ""), choice.label);
        button.type = "button";
        button.addEventListener("click", function () { finish(choice.value); });
        actions.appendChild(button);
        if (!firstChoice) firstChoice = button;
      });
    } else {
      confirm = el("button", "btn " + (options.danger ? "danger app-dialog-danger" : "primary"),
        options.confirmLabel || (options.input ? t("common.save") : t("dialog.confirm")));
      confirm.type = "submit";
      actions.appendChild(confirm);
    }
    panel.appendChild(actions);
    overlay.appendChild(panel);
    document.body.appendChild(overlay);

    var settled = false;
    function finish(value) {
      if (settled) return;
      settled = true;
      document.removeEventListener("keydown", onKeyDown, true);
      overlay.classList.add("closing");
      setTimeout(function () { overlay.remove(); }, 120);
      activeAppDialog = null;
      if (previousFocus && previousFocus.isConnected) previousFocus.focus();
      resolve(value);
    }
    function onKeyDown(event) {
      if (event.key === "Escape") {
        event.preventDefault();
        event.stopImmediatePropagation();
        finish(null);
      } else if (event.key === "Tab") {
        var controls = Array.from(panel.querySelectorAll("button:not([disabled]), input, textarea"));
        var first = controls[0], last = controls[controls.length - 1];
        if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus(); }
        else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus(); }
      }
    }
    activeAppDialog = finish;
    document.addEventListener("keydown", onKeyDown, true);
    cancel.addEventListener("click", function () { finish(null); });
    overlay.addEventListener("mousedown", function (event) { if (event.target === overlay) finish(null); });
    panel.addEventListener("submit", function (event) {
      event.preventDefault();
      if (choices.length) return;
      if (!input) { finish(true); return; }
      var value = input.value.trim();
      if (!value) {
        error.textContent = t("dialog.required");
        input.focus();
        return;
      }
      finish(value);
    });
    requestAnimationFrame(function () {
      if (settled) return;
      if (input) { input.focus(); input.select(); }
      else (firstChoice || confirm).focus();
    });
  });
}
function appConfirm(message, options) {
  options = Object.assign({}, options || {}, { message: message });
  return showAppDialog(options);
}
function appPrompt(title, value, options) {
  options = Object.assign({}, options || {}, { title: title, value: value, input: true });
  return showAppDialog(options);
}

// The backend reports a missing model as "no model": shown in the UI
// language everywhere (topbar, statistics, sessions, usage, diagnostics).
function selectedModelID(value) {
  var model = String(value || "").trim();
  return model.toLowerCase() === "no model" ? "" : model;
}
function modelDisplayName(value) { return selectedModelID(value) || t("model.none"); }
