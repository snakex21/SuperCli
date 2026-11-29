"use strict";

var codexAccountsRenderSeq = 0;
sections.accounts = async function () {
  var seq = ++codexAccountsRenderSeq;
  clearTimeout(codexPollTimer);
  var got, claude = null, claudeError = null;
  // Both requests finish before the panel changes, so a refresh never shows a
  // half-empty panel; the usage dashboards are then patched in place.
  var claudeRequest = j("/api/claude/account").then(function (data) { claude = data; }, function (error) { claudeError = error; });
  try { got = await j("/api/codex/accounts"); } catch (e) {
    if (seq === codexAccountsRenderSeq && currentSection === "accounts") panelContent.innerHTML = '<div class="note">' + escHtml(e.message) + "</div>";
    return;
  }
  await claudeRequest;
  if (seq !== codexAccountsRenderSeq || currentSection !== "accounts") return;
  var nodes = [];
  var g = el("div", "group codex-accounts");
  g.setAttribute("data-patch-key", "codex-accounts");
  var accountsLabel = i18nEl("div", "g-label", "acct.title");
  var reloadAccounts = i18nEl("button", "g-act", "common.refresh");
  reloadAccounts.type = "button";
  reloadAccounts.addEventListener("click", sections.accounts);
  accountsLabel.appendChild(reloadAccounts);
  g.appendChild(accountsLabel);
  (got.accounts || []).forEach(function (a) {
    var row = el("div", "list-row");
    // Keyed by account and state: a patch never moves a button (and its
    // closure) to another account or another state.
    row.setAttribute("data-patch-key", "codex-row|" + a.label + "|" + (a.login_in_progress ? "busy" : a.logged_in ? "in" : "out"));
    var main = el("div", "lr-main");
    var title = el("div", "lr-title");
    title.innerHTML = "<strong>" + escHtml(a.label) + "</strong> " +
      (a.login_in_progress ? '<span class="note">' + escHtml(t("acct.loggingIn")) + "</span>"
        : a.logged_in ? '<span style="color:var(--ok)">●</span>'
        : '<span class="note">' + escHtml(t("acct.loggedOut")) + "</span>");
    main.appendChild(title);
    var sub = [a.email, a.plan_type, a.last_refresh ? t("acct.usage.captured").replace("{time}", fmtWhen(a.last_refresh)) : ""].filter(Boolean).join(" · ");
    if (a.login_error) sub = t("common.error") + ": " + a.login_error;
    main.appendChild(el("div", "lr-sub", sub));
    row.appendChild(main);
    var act = el("div", "lr-act");
    if (a.logged_in) {
      var br = i18nEl("button", "", "acct.refreshTok");
      br.addEventListener("click", async function () {
        try { await jpost("/api/codex/refresh", { label: a.label }); toast(t("common.ok")); } catch (e) { toast(e.message); }
        sections.accounts();
      });
      act.appendChild(br);
      var bo = i18nEl("button", "danger", "acct.delete");
      bo.addEventListener("click", async function () {
        try { await jpost("/api/codex/logout", { label: a.label }); } catch (e) { toast(e.message); }
        sections.accounts();
      });
      act.appendChild(bo);
    } else if (!a.login_in_progress) {
      var bl = i18nEl("button", "", "acct.login");
      bl.addEventListener("click", async function () {
        try { await jpost("/api/codex/login", { label: a.label }); watchCodexLogin(a.label); } catch (e) { toast(e.message); }
        sections.accounts();
      });
      act.appendChild(bl);
    }
    row.appendChild(act);
    g.appendChild(row);
  });
  nodes.push(g);
  // The Claude login has its own group ("Claude accounts"), placed like its
  // usage section below the ChatGPT one: "refresh token" and sign-out, sign
  // in when logged out, and "sign in again" once the session can't be renewed.
  if (claude) {
    var cg = el("div", "group claude-accounts");
    cg.setAttribute("data-patch-key", "claude-accounts");
    cg.appendChild(i18nEl("div", "g-label", "acct.claudeTitle"));
    var cstate = claude.logged_in ? "in" : claude.session_expired ? "expired" : "out";
    var crow = el("div", "list-row");
    // The state is in the key: a state change brings fresh buttons/listeners;
    // the same state only patches the texts in place.
    crow.setAttribute("data-patch-key", "claude-row|" + cstate);
    var cmain = el("div", "lr-main");
    var ctitle = el("div", "lr-title");
    ctitle.appendChild(el("strong", "", "Claude"));
    ctitle.appendChild(document.createTextNode(" "));
    if (claude.logged_in) { var dot = el("span", "", "●"); dot.style.color = "var(--ok)"; ctitle.appendChild(dot); }
    else if (claude.session_expired) ctitle.appendChild(el("span", "note claude-session-expired", t("claude.sessionExpired")));
    else ctitle.appendChild(el("span", "note", t("acct.loggedOut")));
    cmain.appendChild(ctitle);
    var csub = claude.usage && claude.usage.captured_at ? t("acct.usage.captured").replace("{time}", fmtWhen(claude.usage.captured_at)) : "";
    cmain.appendChild(el("div", "lr-sub", csub));
    crow.appendChild(cmain);
    var cact = el("div", "lr-act");
    if (claude.logged_in) {
      var ctok = i18nEl("button", "", "acct.refreshTok");
      ctok.addEventListener("click", async function () {
        ctok.disabled = true;
        try {
          var res = await jpost("/api/claude/refresh", {});
          toast(res && res.ok === false && res.usage_error ? res.usage_error : t("common.ok"));
        } catch (e) { toast(e.message); }
        sections.accounts();
        if (typeof renderStats === "function") renderStats();
      });
      cact.appendChild(ctok);
      var cout = i18nEl("button", "danger", "claude.logout");
      cout.addEventListener("click", async function () {
        try { await jpost("/api/claude/logout", {}); } catch (e) { toast(e.message); }
        sections.accounts();
        if (typeof renderStats === "function") renderStats();
      });
      cact.appendChild(cout);
    } else {
      var clog = i18nEl("button", "", claude.session_expired ? "claude.relogin" : "acct.login");
      clog.addEventListener("click", function () { renderClaudeLogin([]); });
      cact.appendChild(clog);
    }
    crow.appendChild(cact);
    cg.appendChild(crow);
    nodes.push(cg);
  }
  nodes.push(renderCodexUsageDashboard(got, sections.accounts));
  if (claude && typeof renderClaudeUsageDashboard === "function") nodes.push(renderClaudeUsageDashboard(claude, sections.accounts));
  else if (claudeError) nodes.push(el("div", "usage-caption", "Claude: " + claudeError.message));
  if (typeof reconcileChildren === "function") reconcileChildren(panelContent, nodes);
  else { panelContent.innerHTML = ""; nodes.forEach(function (node) { panelContent.appendChild(node); }); }
};

/* Browser sign-in finishes outside the GUI. Watch only that login (not usage),
   then confirm it, reload the model list and redraw the open accounts panel. */
var codexLoginWatch = null, codexLoginTimer = null;
function watchCodexLogin(label) {
  codexLoginWatch = { label: label, until: Date.now() + 5 * 60 * 1000 };
  clearTimeout(codexLoginTimer);
  codexLoginTimer = setTimeout(pollCodexLogin, 2000);
}
async function pollCodexLogin() {
  var watch = codexLoginWatch;
  if (!watch) return;
  var got = null;
  try { got = await j("/api/codex/accounts"); } catch (e) {}
  if (watch !== codexLoginWatch) return;
  var account = got && (got.accounts || []).find(function (a) { return a.label === watch.label; });
  if (account && !account.login_in_progress) {
    codexLoginWatch = null;
    if (account.logged_in) {
      toast(t("acct.loginDone"));
      if (typeof loadModels === "function") loadModels();
      if (typeof renderStats === "function") renderStats();
      // Same next step as Claude: a connected screen with model choice and "chat".
      if (currentSection === "accounts" && !overlay.hidden) { renderCodexConnected(account, got); return; }
    } else if (account.login_error) toast(t("common.error") + ": " + account.login_error);
    if (currentSection === "accounts" && !overlay.hidden) sections.accounts();
    return;
  }
  if (Date.now() > watch.until) { codexLoginWatch = null; return; }
  codexLoginTimer = setTimeout(pollCodexLogin, 2000);
}
// Mirrors renderClaudeLogin's connected state (same classes, same flow).
function renderCodexConnected(account, data) {
  data = data || {};
  panelContent.innerHTML = "";
  var root = el("section", "group claude-auth codex-auth");
  var head = el("div", "claude-auth-head");
  var back = el("button", "g-act", "\u2039 " + t("common.back"));
  back.type = "button";
  back.addEventListener("click", function () { sections.accounts(); });
  head.appendChild(back);
  head.appendChild(el("span", "claude-auth-brand", "SuperCli / ChatGPT"));
  root.appendChild(head);
  var content = el("div", "claude-auth-content");
  root.appendChild(content);
  if (typeof claudeStatusIcon === "function") content.appendChild(claudeStatusIcon(true));
  content.appendChild(el("div", "claude-auth-eyebrow", "ChatGPT" + (account && account.email ? " \u00b7 " + account.email : "")));
  content.appendChild(el("h2", "claude-auth-title", t("acct.loginDone")));
  content.appendChild(el("p", "claude-auth-copy", t("codex.auth.body")));
  var status = el("div", "claude-auth-status");
  status.setAttribute("role", "status");
  status.setAttribute("aria-live", "polite");
  content.appendChild(status);
  var models = Array.isArray(data.models) ? data.models : [];
  var selected = document.createElement("select");
  selected.className = "field-select";
  selected.setAttribute("aria-label", t("stats.model"));
  models.forEach(function (name) {
    var option = el("option", "", name); option.value = name;
    option.selected = name === data.active_model; selected.appendChild(option);
  });
  if (models.length) {
    var modelLabel = el("label", "claude-auth-model");
    modelLabel.appendChild(el("span", "", t("stats.model")));
    modelLabel.appendChild(selected); content.appendChild(modelLabel);
  }
  var actions = el("div", "claude-auth-actions");
  var chat = el("button", "claude-auth-primary", t("codex.auth.chat") + " \u2192");
  chat.type = "button";
  chat.addEventListener("click", async function () {
    chat.disabled = true;
    try {
      if (models.length && data.provider) {
        await jpost("/api/model", {provider: data.provider, model: selected.value});
        await loadModels();
        if (typeof renderStats === "function") await renderStats();
        closePanel();
        var prompt = document.getElementById("prompt"); if (prompt) prompt.focus();
      } else openPanel("models");
    } catch (e) {
      chat.disabled = false;
      status.classList.add("error"); status.setAttribute("role", "alert"); status.textContent = e.message;
    }
  });
  actions.appendChild(chat);
  var accounts = el("button", "claude-auth-secondary", t("acct.title"));
  accounts.type = "button";
  accounts.addEventListener("click", function () { sections.accounts(); });
  actions.appendChild(accounts);
  content.appendChild(actions);
  panelContent.appendChild(root);
  if (chat.focus) chat.focus();
}

/* Codex limits are account-scoped. Missing/stale windows are not zero usage. */
function codexUsagePercent(value) {
  return typeof value === "number" && Number.isFinite(value) ? Math.max(0, Math.min(100, value)) : null;
}
function codexUsagePercentText(value) {
  var percent = codexUsagePercent(value);
  if (percent === null) return "—";
  return statsFormatter("codexUsagePercent", {maximumFractionDigits: 1}).format(percent) + "%";
}
// The ChatGPT backend reports a placeholder window (used 0 %, no duration, no
// reset) on plans with a single limit. It carries no information: hidden.
function codexUsageWindowInformative(window) {
  if (!window) return false;
  var seconds = window.window_seconds, used = window.used_percent, reset = window.resets_at;
  return (typeof seconds === "number" && seconds > 0) || (typeof reset === "number" && reset > 0) ||
    (typeof used === "number" && Number.isFinite(used) && used > 0);
}
function codexUsageWindowLabel(seconds, slot) {
  if (typeof seconds !== "number" || !Number.isFinite(seconds) || seconds <= 0)
    return t(slot === "secondary" ? "acct.usage.windowAdditional" : "acct.usage.windowUnknown");
  var key = "acct.usage.durationSeconds", n = seconds;
  if (seconds % 86400 === 0) { key = "acct.usage.durationDays"; n = seconds / 86400; }
  else if (seconds % 3600 === 0) { key = "acct.usage.durationHours"; n = seconds / 3600; }
  else if (seconds % 60 === 0) { key = "acct.usage.durationMinutes"; n = seconds / 60; }
  return t("acct.usage.period").replace("{duration}", t(key).replace("{n}", fmtInteger(n)));
}
// The Accounts panel's snapshot as the account shape the shared reset row
// reads (label, count, windows with ISO reset times).
function codexResetCreditAccount(account, usage) {
  var windows = [];
  (usage.rate_limits || []).forEach(function (limit) {
    [limit.primary, limit.secondary].forEach(function (w) {
      if (!w) return;
      windows.push({window_seconds: w.window_seconds, used_percent: w.used_percent, remaining_percent: w.remaining_percent, stale: !!w.stale,
        resets_at: typeof w.resets_at === "number" && w.resets_at > 0 ? new Date(w.resets_at * 1000).toISOString() : ""});
    });
  });
  return {account: account.label || "default", provider_type: "codex", reset_credits: usage.reset_credits, windows: windows};
}
function codexUsageAccountState(account) {
  var usage = account.usage;
  if (!usage) return "unknown";
  if (usage.availability === "available" || usage.availability === "exhausted") return usage.availability;
  if (usage.availability === "unknown") return usage.stale ? "stale" : "unknown";
  // Only the general bucket establishes account availability. A model-specific
  // bucket cannot exhaust every model; allowed=true may include paid credits.
  var limit = (usage.rate_limits || []).find(function (item) { return item.id === "codex"; });
  if (!limit) return usage.stale ? "stale" : "unknown";
  var windows = [limit.primary, limit.secondary].filter(Boolean);
  if (windows.some(function (window) { return window.stale === true; }) ||
      (!windows.length && usage.stale)) return "stale";
  if (typeof limit.allowed === "boolean") return limit.allowed ? "available" : "exhausted";
  if (limit.limit_reached === true) return "exhausted";
  var known = false, exhausted = false;
  windows.forEach(function (window) {
    var used = codexUsagePercent(window.used_percent);
    if (used !== null) { known = true; exhausted = exhausted || used === 100; }
  });
  return known ? (exhausted ? "exhausted" : "available") : "unknown";
}
function codexUsageReset(value) {
  if (typeof value !== "number" || !Number.isFinite(value) || value <= 0) return "—";
  var date = new Date(value * 1000);
  return isNaN(date) ? "—" : fmtDateTime(date.toISOString());
}
function renderCodexUsageDashboard(data, onUpdated) {
  data = data || {};
  var root = el("section", "usage-section codex-usage");
  root.setAttribute("data-patch-key", "codex-usage");
  var head = el("div", "usage-section-head");
  head.appendChild(i18nEl("h3", "usage-section-title", "acct.usage.title"));
  function refreshButton(label, body) {
    var button = i18nEl("button", "btn", label); button.type = "button";
    button.addEventListener("click", async function () {
      button.disabled = true;
      try {
        var updated = await jpost("/api/codex/usage", body);
        if (updated.ok === false) toast(updated.error || t("common.error"));
        if (root.isConnected) {
          if (onUpdated) await onUpdated();
          else if (typeof patchDomInPlace === "function") patchDomInPlace(root, renderCodexUsageDashboard(updated));
          else root.replaceWith(renderCodexUsageDashboard(updated));
        }
      } catch (error) {
        if (root.isConnected) { toast(error.message); button.disabled = false; }
      }
    });
    return button;
  }
  head.appendChild(refreshButton("acct.usage.refreshAll", {all: true}));
  root.appendChild(head);
  var summary = data.usage_summary || {}, summaryLine = el("div", "codex-usage-summary");
  [["accounts", "accounts"], ["available", "available"], ["exhausted", "exhausted"], ["unknown", "unknown"], ["stale", "stale"]].forEach(function (field) {
    var count = summary[field[0]];
    summaryLine.appendChild(el("span", "codex-usage-count " + field[0], t("acct.usage." + field[1]) + ": " +
      (typeof count === "number" && Number.isFinite(count) && count >= 0 ? fmtInteger(count) : "—")));
  });
  root.appendChild(summaryLine);
  root.appendChild(i18nEl("p", "usage-caption", "acct.usage.aggregateHint"));
  var accounts = (data.accounts || []).filter(function (account) { return account.logged_in; });
  if (!accounts.length) root.appendChild(i18nEl("div", "usage-empty", "acct.usage.noAccounts"));
  accounts.forEach(function (account) {
    var state = codexUsageAccountState(account), usage = account.usage || {};
    var card = el("article", "codex-usage-account " + state);
    card.setAttribute("data-patch-key", "codex|" + (account.label || ""));
    var title = el("div", "codex-usage-account-head");
    title.appendChild(el("strong", "", account.label || ""));
    title.appendChild(el("span", "codex-usage-state", t("acct.usage." + state)));
    title.appendChild(refreshButton("acct.usage.refresh", {label: account.label}));
    card.appendChild(title);
    var meta = [account.email, usage.plan_type || account.plan_type].filter(Boolean).join(" · ");
    if (meta) card.appendChild(el("div", "codex-usage-meta", meta));
    if (usage.captured_at) card.appendChild(el("div", "codex-usage-meta", t("acct.usage.captured").replace("{time}", fmtDateTime(usage.captured_at))));
    if (account.usage_error) card.appendChild(el("div", "codex-usage-error", account.usage_error));
    var windows = 0;
    (usage.rate_limits || []).forEach(function (limit) {
      [limit.primary, limit.secondary].forEach(function (window, slot) {
        if (!codexUsageWindowInformative(window)) return;
        windows++;
        var row = el("div", "codex-usage-window" + (window.stale ? " stale" : ""));
        var label = codexUsageWindowLabel(window.window_seconds, slot ? "secondary" : "primary");
        if (limit.name || limit.id) label = (limit.name || limit.id) + " · " + label;
        row.appendChild(el("div", "codex-usage-window-label", label));
        var metrics = el("div", "codex-usage-window-values");
        metrics.appendChild(el("strong", "", t("acct.usage.remaining") + " " + codexUsagePercentText(window.remaining_percent)));
        metrics.appendChild(el("span", "", t("acct.usage.used") + " " + codexUsagePercentText(window.used_percent)));
        row.appendChild(metrics);
        var remaining = window.stale ? null : codexUsagePercent(window.remaining_percent);
        if (remaining !== null) {
          var meter = el("div", "codex-usage-meter remaining");
          meter.setAttribute("role", "progressbar"); meter.setAttribute("aria-label", label + " · " + t("acct.usage.remaining"));
          meter.setAttribute("aria-valuemin", "0"); meter.setAttribute("aria-valuemax", "100"); meter.setAttribute("aria-valuenow", String(remaining));
          var fill = el("span", ""); fill.style.width = remaining + "%"; meter.appendChild(fill); row.appendChild(meter);
        }
        row.appendChild(el("div", "codex-usage-meta", t("acct.usage.reset") + ": " + codexUsageReset(window.resets_at) +
          (window.stale ? " · " + t("acct.usage.stale") : "")));
        card.appendChild(row);
      });
    });
    if (!windows) card.appendChild(i18nEl("div", "usage-caption", "acct.usage.noSnapshot"));
    if (usage.credits) {
      var credits = usage.credits, value = credits.unlimited === true ? t("acct.usage.unlimited") :
        credits.balance !== null && credits.balance !== undefined && String(credits.balance) !== "" ? String(credits.balance) :
        credits.has_credits === false ? t("acct.usage.noCredits") : t("acct.usage.unknown");
      card.appendChild(el("div", "codex-usage-meta", t("acct.usage.credits") + ": " + value));
    }
    // Banked limit resets (not the paid credits above): the same row and
    // button as the cost dialog, statistics, limit plaque and worker card.
    if (typeof renderResetCredits === "function") {
      var resets = renderResetCredits(codexResetCreditAccount(account, usage));
      if (resets) card.appendChild(resets);
    }
    root.appendChild(card);
  });
  return root;
}

/* ── MCP ── */

sections.mcp = function () { renderMcpList(); };

async function renderMcpList() {
  var got;
  try { got = await j("/api/mcp/servers"); } catch (e) {
    panelContent.innerHTML = '<div class="note">' + escHtml(e.message) + "</div>";
    return;
  }
  panelContent.innerHTML = "";
  var portable = el("div", "group");
  var portableLabel = i18nEl("div", "g-label", "mcp.portable");
  var openPackages = i18nEl("button", "g-act", "mcp.openPackages");
  openPackages.addEventListener("click", async function () {
    try { await jpost("/api/mcp/folder", {}); }
    catch (e) { toast(e.message); }
  });
  portableLabel.appendChild(openPackages);
  portable.appendChild(portableLabel);
  portable.appendChild(i18nEl("div", "note mcp-portable-hint", "mcp.portableHint"));
  var packages = got.packages || [];
  if (!packages.length) portable.appendChild(i18nEl("div", "note", "mcp.noPackages"));
  packages.forEach(function (p) {
    var row = el("div", "list-row mcp-package-row");
    var main = el("div", "lr-main");
    var title = el("div", "lr-title");
    title.innerHTML = "<strong>" + escHtml(p.name || p.id) + "</strong>" +
      (p.version ? " <small>" + escHtml(p.version) + "</small>" : "");
    main.appendChild(title);
    if (p.description) main.appendChild(el("div", "lr-desc", p.description));
    main.appendChild(el("div", "lr-sub", p.manifest || "manifest.toml"));
    if (p.error) main.appendChild(el("div", "mcp-package-error", p.error));
    row.appendChild(main);
    var state = p.running ? t("mcp.running") : (p.available ? t("mcp.ready") : (p.enabled ? t("mcp.unavailable") : t("mcp.disabled")));
    var badge = el("span", "mcp-state " + (p.running ? "running" : (p.available ? "ready" : "error")), state);
    badge.title = p.running ? ((p.tools || 0) + " tools") : (p.available ? t("mcp.lazy") : (p.error || ""));
    row.appendChild(badge);
    portable.appendChild(row);
  });
  panelContent.appendChild(portable);

  // Global MCP image visibility: the same segmented buttons as other settings.
  var imageGroup = el("div", "group mcp-image-mode");
  imageGroup.appendChild(i18nEl("div", "g-label", "mcp.imageMode"));
  var imageRow = el("div", "knob-row");
  var imageName = el("span", "k-name");
  imageName.appendChild(i18nEl("span", "", "mcp.imageMode"));
  imageName.appendChild(i18nEl("small", "", "mcp.imageModeHint"));
  imageRow.appendChild(imageName);
  var imageSeg = el("span", "seg");
  ["model", "preview", "file"].forEach(function (mode) {
    var b = i18nEl("button", mode === (got.image_mode || "model") ? "on" : "", "mcp.imageMode." + mode);
    b.type = "button";
    b.dataset.mode = mode;
    b.addEventListener("click", async function () {
      try { await jpost("/api/mcp/image_mode", { mode: mode }); }
      catch (e) { toast(e.message); return; }
      renderMcpList();
    });
    imageSeg.appendChild(b);
  });
  imageRow.appendChild(imageSeg);
  imageGroup.appendChild(imageRow);
  panelContent.appendChild(imageGroup);

  var g = el("div", "group");
  var lbl = i18nEl("div", "g-label", "mcp.servers");
  var jb = i18nEl("button", "g-act", "mcp.editJson");
  jb.addEventListener("click", function () { renderMcpJSON(got.servers || []); });
  lbl.appendChild(jb);
  g.appendChild(lbl);
  var servers = got.servers || [];
  if (!servers.length) g.appendChild(i18nEl("div", "note", "mcp.none"));
  servers.forEach(function (s) {
    var row = el("div", "list-row");
    var main = el("div", "lr-main");
    var title = el("div", "lr-title");
    title.innerHTML = "<strong>" + escHtml(s.name) + "</strong>";
    main.appendChild(title);
    main.appendChild(el("div", "lr-sub", s.command + " " + (s.args || []).join(" ")));
    row.appendChild(main);
    var act = el("div", "lr-act");
    var bx = i18nEl("button", "danger", "common.remove");
    bx.addEventListener("click", async function () {
      try { await jpost("/api/mcp/remove", { name: s.name }); } catch (e) { toast(e.message); }
      renderMcpList();
    });
    act.appendChild(bx);
    row.appendChild(act);
    g.appendChild(row);
  });
  panelContent.appendChild(g);

  var ga = el("div", "group");
  ga.appendChild(i18nEl("div", "g-label", "mcp.addServer"));
  var form = el("form", "form-grid");
  form.autocomplete = "off";
  function fld(labelText, ph, full, tag) {
    var lab = el("label", full ? "fw" : "");
    lab.appendChild(el("span", "", labelText));
    var inp = document.createElement(tag || "input");
    inp.className = "field-input";
    inp.placeholder = ph || "";
    if (tag === "textarea") { inp.rows = 3; inp.style.fontFamily = "var(--mono)"; }
    lab.appendChild(inp);
    form.appendChild(lab);
    return inp;
  }
  var nameI = fld(t("prov.name"), "context7");
  var cmdI = fld(t("mcp.command"), "npx");
  var argsI = fld(t("mcp.args"), "-y, @upstash/context7-mcp", true);
  var envI = fld(t("mcp.env"), "KEY=value", true, "textarea");
  var submit = i18nEl("button", "btn primary fw", "common.add");
  submit.type = "submit";
  form.appendChild(submit);
  form.addEventListener("submit", async function (e) {
    e.preventDefault();
    var env = {};
    envI.value.split("\n").forEach(function (line) {
      var eq = line.indexOf("=");
      if (eq > 0) env[line.slice(0, eq).trim()] = line.slice(eq + 1).trim();
    });
    try {
      await jpost("/api/mcp/add", {
        name: nameI.value.trim(),
        command: cmdI.value.trim(),
        args: argsI.value.split(",").map(function (s) { return s.trim(); }).filter(Boolean),
        env: env,
      });
      renderMcpList();
    } catch (err) { toast(err.message); }
  });
  ga.appendChild(form);
  panelContent.appendChild(ga);
}

function renderMcpJSON(servers) {
  panelContent.innerHTML = "";
  var g = el("div", "group");
  var lbl = i18nEl("div", "g-label", "mcp.editJson");
  var back = el("button", "g-act", "‹ " + t("mcp.backToList"));
  back.addEventListener("click", renderMcpList);
  lbl.appendChild(back);
  g.appendChild(lbl);
  var obj = {};
  servers.forEach(function (s) { obj[s.name] = { command: s.command, args: s.args || [], env: s.env || {} }; });
  var ta = el("textarea", "editor-area");
  ta.spellcheck = false;
  ta.value = JSON.stringify(obj, null, 2);
  g.appendChild(ta);
  var save = i18nEl("button", "btn primary", "mcp.saveJson");
  save.style.marginTop = "8px";
  var status = el("span", "note");
  status.style.marginLeft = "10px";
  save.addEventListener("click", async function () {
    var parsed;
    try { parsed = JSON.parse(ta.value); } catch (e) { status.textContent = "JSON: " + e.message; return; }
    try {
      // Remove servers not present anymore, then upsert the rest.
      var names = Object.keys(parsed);
      for (var i = 0; i < servers.length; i++) {
        if (names.indexOf(servers[i].name) < 0) await jpost("/api/mcp/remove", { name: servers[i].name });
      }
      for (var n = 0; n < names.length; n++) {
        var sc = parsed[names[n]] || {};
        await jpost("/api/mcp/add", { name: names[n], command: sc.command || "", args: sc.args || [], env: sc.env || {} });
      }
      status.textContent = t("common.ok");
      renderMcpList();
    } catch (e) { status.textContent = e.message; }
  });
  g.appendChild(save);
  g.appendChild(status);
  panelContent.appendChild(g);
}

/* ── Memory ── */
