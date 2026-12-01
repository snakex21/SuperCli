"use strict";

/* ── Accounts ──
   One tab per subscription (OAuth) provider: Claude and ChatGPT (Codex).
   Each tab lists that provider's saved accounts with their state, usage and
   actions, and always offers "Add account". API keys stay in Providers.
   Refreshes patch the rows in place (data-patch-key), never re-render. */
var codexAccountsRenderSeq = 0;
var accountsLastData = null;
var accountsTabChoice = "";
var ACCOUNT_TABS = [["claude", "Claude"], ["codex", "ChatGPT (Codex)"]];
// The chosen tab is a portable UI preference (ui.accountsTab, saved with the
// other GUI settings); without it the panel opens on Claude.
function accountsTab() {
  var tab = accountsTabChoice || (typeof ui === "object" && ui && ui.accountsTab) || "";
  return tab === "codex" ? "codex" : "claude";
}
function setAccountsTab(tab) {
  accountsTabChoice = tab === "codex" ? "codex" : "claude";
  try {
    if (typeof ui === "object" && ui && ui.accountsTab !== accountsTabChoice) {
      ui.accountsTab = accountsTabChoice;
      if (typeof saveUI === "function") saveUI();
    }
  } catch (e) {}
}
// Opens the Accounts panel on one provider's tab (Providers' "Manage in
// Accounts" link).
function openAccountsTab(tab) {
  setAccountsTab(tab);
  if (typeof openPanel === "function") openPanel("accounts");
  else sections.accounts();
}
// The label of an account in the UI language: "default" and the automatic
// "account-2", "account-3"… read as "Default account", "Account 2"; a name the
// user chose stays as written.
function accountLabelText(label) {
  label = String(label || "");
  if (label === "default") return t("acct.defaultName");
  var numbered = /^account-(\d+)$/.exec(label);
  if (numbered) return t("acct.numberedName").replace("{n}", numbered[1]);
  return label;
}
function accountDisplayName(label, email) {
  return email || accountLabelText(label);
}

sections.accounts = async function () {
  var seq = ++codexAccountsRenderSeq;
  clearTimeout(codexPollTimer);
  // Both lists load before the panel changes, so a refresh never shows a
  // half-empty panel; rows and usage are then patched in place.
  var data = {claude: null, claudeError: null, codex: null, codexError: null};
  await Promise.all([
    j("/api/claude/accounts").then(function (got) { data.claude = got; }, function (error) { data.claudeError = error; }),
    j("/api/codex/accounts").then(function (got) { data.codex = got; }, function (error) { data.codexError = error; }),
  ]);
  if (seq !== codexAccountsRenderSeq || currentSection !== "accounts") return;
  accountsLastData = data;
  renderAccountsPanel(data);
};

function renderAccountsPanel(data) {
  var tab = accountsTab();
  var nodes = [renderAccountsTabs(data, tab)];
  nodes = nodes.concat(tab === "codex" ? codexAccountsNodes(data) : claudeAccountsNodes(data));
  if (typeof reconcileChildren === "function") reconcileChildren(panelContent, nodes);
  else { panelContent.innerHTML = ""; nodes.forEach(function (node) { panelContent.appendChild(node); }); }
}

function renderAccountsTabs(data, current) {
  var tabs = el("div", "model-provider-tabs accounts-tabs");
  tabs.setAttribute("data-patch-key", "accounts-tabs");
  tabs.setAttribute("role", "tablist");
  tabs.setAttribute("aria-label", t("acct.tabs"));
  ACCOUNT_TABS.forEach(function (item) {
    var id = item[0], list = id === "codex" ? data.codex : data.claude;
    var count = list && Array.isArray(list.accounts) ? list.accounts.length : 0;
    var button = el("button", id === current ? "active" : "");
    button.type = "button";
    button.setAttribute("role", "tab");
    button.setAttribute("data-patch-key", "accounts-tab|" + id);
    button.setAttribute("data-accounts-tab", id);
    button.setAttribute("aria-selected", id === current ? "true" : "false");
    button.appendChild(el("span", "", item[1]));
    button.appendChild(el("small", "", String(count)));
    button.addEventListener("click", function () {
      setAccountsTab(id);
      if (accountsLastData) renderAccountsPanel(accountsLastData);
      else sections.accounts();
    });
    tabs.appendChild(button);
  });
  return tabs;
}

function accountsGroupLabel(key) {
  var label = i18nEl("div", "g-label", key);
  var reload = i18nEl("button", "g-act", "common.refresh");
  reload.type = "button";
  reload.addEventListener("click", function () { sections.accounts(); });
  label.appendChild(reload);
  return label;
}
function accountsErrorNote(key, error) {
  var note = el("div", "note", error && error.message || String(error));
  note.setAttribute("data-patch-key", key);
  return note;
}
function accountStateMark(state) {
  if (state === "busy") return el("span", "note", t("acct.loggingIn"));
  if (state === "in") { var dot = el("span", "acct-dot", "●"); dot.style.color = "var(--ok)"; return dot; }
  if (state === "expired") return el("span", "note claude-session-expired", t("claude.sessionExpired"));
  return el("span", "note", t("acct.loggedOut"));
}
// An account's place in the request rotation (every signed-in account is
// used in turn): in rotation, limited (until a time, when known), needs a new
// sign-in, switched off by the user, or (ChatGPT) signed out.
function accountRotationState(a, loggedIn) {
  var state = String(a.rotation || "");
  if (["rotation", "limited", "reauth", "excluded", "signed_out"].indexOf(state) >= 0) return state;
  return loggedIn ? "rotation" : "reauth";
}
function accountLimitTime(iso) {
  var d = new Date(iso);
  if (!iso || isNaN(d)) return "";
  var now = new Date(), sameDay = d.toDateString() === now.toDateString();
  try {
    return statsFormatter(sameDay ? "acctClock" : "acctClockDay", sameDay ? {timeStyle: "short"} : {dateStyle: "short", timeStyle: "short"}, true).format(d);
  } catch (e) { return sameDay ? d.toLocaleTimeString() : d.toLocaleString(); }
}
function accountRotationBadge(state, until) {
  var text = state === "rotation" ? t("acct.state.rotation")
    : state === "limited" ? (accountLimitTime(until) ? t("acct.state.limitedUntil").replace("{time}", accountLimitTime(until)) : t("acct.state.limited"))
    : state === "reauth" ? t("acct.state.reauth")
    : state === "excluded" ? t("acct.state.excluded")
    : t("acct.loggedOut");
  var badge = el("span", "acct-badge acct-state rot-" + state + (state === "reauth" ? " claude-session-expired" : ""), text);
  badge.setAttribute("data-rotation", state);
  return badge;
}
// "Take out of rotation" / "Put back in rotation" for one account.
function accountRotationToggle(state, post) {
  if (state !== "rotation" && state !== "limited" && state !== "excluded") return null;
  var exclude = state !== "excluded";
  var button = accountActionButton(exclude ? "acct.exclude" : "acct.include", "accounts-rotation-toggle", function () { return post(exclude); });
  button.setAttribute("data-exclude", exclude ? "true" : "false");
  return button;
}
function accountsRotationNote(provider, accounts) {
  if (!accounts.length) return null;
  var note = el("div", "note accounts-hint", t("acct.rotationNote"));
  note.setAttribute("data-patch-key", provider + "-rotation-note");
  return note;
}
function accountActionButton(key, cls, run) {
  var button = i18nEl("button", cls || "", key);
  button.type = "button";
  button.addEventListener("click", async function () {
    button.disabled = true;
    try { await run(); } catch (e) { toast(e.message); }
    if (button.isConnected) button.disabled = false;
  });
  return button;
}
// The always-visible "Add account" row; while a sign-in for a new account
// runs it says so (with Cancel for Claude, which signs in one at a time).
function accountsAddRow(provider, busy, onAdd, onCancel) {
  var row = el("div", "list-row accounts-add");
  row.setAttribute("data-patch-key", provider + "-add|" + (busy ? "busy" : "idle"));
  var main = el("div", "lr-main");
  if (busy) main.appendChild(el("div", "lr-title note", t("acct.newAccount") + " · " + t("acct.loggingIn")));
  row.appendChild(main);
  var act = el("div", "lr-act");
  if (busy && onCancel) {
    var cancel = i18nEl("button", "", "common.cancel");
    cancel.type = "button";
    cancel.addEventListener("click", onCancel);
    act.appendChild(cancel);
  }
  var add = el("button", "accounts-add-button", "＋ " + t("acct.add"));
  add.type = "button";
  add.disabled = !!busy && !!onCancel;
  add.addEventListener("click", onAdd);
  act.appendChild(add);
  row.appendChild(act);
  return row;
}

/* Claude: every signed-in account is used in turn (rotation with failover);
   there is no single active account. */
function claudeAccountsNodes(data) {
  if (data.claudeError) return [accountsErrorNote("claude-accounts-error", data.claudeError)];
  var view = data.claude || {}, accounts = Array.isArray(view.accounts) ? view.accounts : [];
  var g = el("div", "group claude-accounts");
  g.setAttribute("data-patch-key", "claude-accounts");
  g.appendChild(accountsGroupLabel("acct.claudeTitle"));
  var note = accountsRotationNote("claude", accounts);
  if (note) g.appendChild(note);
  accounts.forEach(function (a) { g.appendChild(claudeAccountRow(a)); });
  var busy = typeof claudeLogin === "object" && claudeLogin.busy;
  g.appendChild(accountsAddRow("claude", busy && claudeLogin.add, function () { startClaudeLogin({add: true}); }, function () { cancelClaudeLogin(); }));
  // Usage: the same dashboard as the ChatGPT tab (summary, one card per
  // account). Token renewal stays in the account row only.
  return [g, renderClaudeAccountsUsage(view, sections.accounts)];
}
function claudeAccountRow(a) {
  var label = String(a.account || "");
  var loginBusy = typeof claudeLogin === "object" && claudeLogin.busy;
  var busy = loginBusy && !claudeLogin.add && claudeLogin.account === label;
  var rot = accountRotationState(a, a.logged_in);
  var state = busy ? "busy" : rot;
  var row = el("div", "list-row claude-account-row");
  // Keyed by account and rotation state: a change brings fresh buttons
  // (closures); the same key only patches texts in place.
  row.setAttribute("data-patch-key", "claude-row|" + label + "|" + state);
  row.setAttribute("data-account", label);
  row.setAttribute("data-rotation", rot);
  var main = el("div", "lr-main");
  var title = el("div", "lr-title");
  title.appendChild(el("strong", "", accountDisplayName(label, a.email)));
  title.appendChild(el("span", "", " "));
  title.appendChild(busy ? accountStateMark("busy") : accountRotationBadge(rot, a.limited_until));
  main.appendChild(title);
  // When usage was read is said on its card below ("Updated …"), not here.
  var sub = a.email ? accountLabelText(label) : "";
  main.appendChild(el("div", "lr-sub", sub));
  row.appendChild(main);
  var act = el("div", "lr-act");
  if (busy) {
    var cancel = i18nEl("button", "", "common.cancel");
    cancel.type = "button";
    cancel.addEventListener("click", function () { cancelClaudeLogin(); });
    act.appendChild(cancel);
  } else {
    var toggle = a.logged_in && accountRotationToggle(rot, async function (exclude) {
      await jpost("/api/claude/rotation", {account: label, excluded: exclude});
      refreshClaudeAccountViews();
    });
    if (toggle) act.appendChild(toggle);
    if (a.logged_in) act.appendChild(accountActionButton("acct.refreshTok", "", async function () {
      var res = await jpost("/api/claude/refresh", {account: label});
      toast(res && res.ok === false && res.usage_error ? res.usage_error : t("common.ok"));
      refreshClaudeAccountViews();
    }));
    else {
      var relogin = i18nEl("button", "", a.session_expired ? "claude.relogin" : "acct.login");
      relogin.type = "button";
      relogin.disabled = loginBusy;
      relogin.addEventListener("click", function () { startClaudeLogin({account: label}); });
      act.appendChild(relogin);
    }
    act.appendChild(accountActionButton("acct.delete", "danger", async function () {
      await jpost("/api/claude/logout", {account: label});
      refreshClaudeAccountViews();
      if (typeof loadModels === "function") loadModels();
    }));
  }
  row.appendChild(act);
  return row;
}

/* ChatGPT (Codex): every signed-in account is used in rotation (round-robin
   pool with failover); there is no single active one. */
function codexAccountsNodes(data) {
  if (data.codexError) return [accountsErrorNote("codex-accounts-error", data.codexError)];
  var got = data.codex || {}, accounts = Array.isArray(got.accounts) ? got.accounts : [];
  var g = el("div", "group codex-accounts");
  g.setAttribute("data-patch-key", "codex-accounts");
  g.appendChild(accountsGroupLabel("acct.title"));
  var note = accountsRotationNote("codex", accounts);
  if (note) g.appendChild(note);
  var known = {};
  accounts.forEach(function (a) { known[a.label] = true; g.appendChild(codexAccountRow(a)); });
  // Sign-ins of new accounts: in progress, or failed before anything was saved.
  (got.pending_logins || []).forEach(function (label) {
    if (known[label]) return;
    known[label] = true;
    g.appendChild(codexAccountRow({label: label, login_in_progress: true}));
  });
  var failures = got.login_failures || {};
  Object.keys(failures).sort().forEach(function (label) {
    if (known[label]) return;
    g.appendChild(codexAccountRow({label: label, login_error: failures[label], failed: true}));
  });
  g.appendChild(accountsAddRow("codex", false, async function () {
    try {
      var res = await jpost("/api/codex/login", {add: true});
      if (res && res.started) watchCodexLogin(res.label);
      else if (res && res.busy) toast(t("acct.loggingIn"));
    } catch (e) { toast(e.message); }
    sections.accounts();
  }));
  return [g, renderCodexUsageDashboard(got, sections.accounts)];
}
function codexAccountRow(a) {
  var state = a.login_in_progress ? "busy" : a.logged_in ? "in" : a.failed ? "failed" : "out";
  var rot = a.logged_in ? accountRotationState(a, true) : "signed_out";
  var row = el("div", "list-row codex-account-row");
  // Keyed by account, state and rotation: a patch never moves a button (and
  // its closure) to another account or another state.
  row.setAttribute("data-patch-key", "codex-row|" + a.label + "|" + state + "|" + rot);
  row.setAttribute("data-account", a.label);
  if (state === "in") row.setAttribute("data-rotation", rot);
  var main = el("div", "lr-main");
  var title = el("div", "lr-title");
  title.appendChild(el("strong", "", accountDisplayName(a.label, a.email)));
  title.appendChild(el("span", "", " "));
  title.appendChild(state === "in" ? accountRotationBadge(rot, a.limited_until) : accountStateMark(state));
  main.appendChild(title);
  var sub = [a.email ? accountLabelText(a.label) : "", a.plan_type, a.last_refresh ? t("acct.tokenRefreshed").replace("{time}", fmtDateTime(a.last_refresh)) : ""].filter(Boolean).join(" · ");
  if (a.login_error) sub = t("common.error") + ": " + a.login_error;
  main.appendChild(el("div", "lr-sub", sub));
  row.appendChild(main);
  var act = el("div", "lr-act");
  if (state === "in") {
    var toggle = accountRotationToggle(rot, async function (exclude) {
      await jpost("/api/codex/rotation", {label: a.label, excluded: exclude});
      sections.accounts();
    });
    if (toggle) act.appendChild(toggle);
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
      if (typeof loadModels === "function") loadModels();
    });
    act.appendChild(bo);
  } else if (state !== "busy") {
    var bl = i18nEl("button", "", "acct.login");
    bl.addEventListener("click", async function () {
      try {
        var res = await jpost("/api/codex/login", { label: a.label });
        if (!res || res.started !== false) watchCodexLogin(a.label);
      } catch (e) { toast(e.message); }
      sections.accounts();
    });
    act.appendChild(bl);
  }
  row.appendChild(act);
  return row;
}

/* Browser sign-in finishes outside the GUI. Watch only that login (not usage),
   then confirm it, reload the model list and redraw the open accounts panel.
   A new account (added with "Add account") has no saved row until it is
   done: it is listed in pending_logins, and a failed one in login_failures. */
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
  var pending = !!got && (got.pending_logins || []).indexOf(watch.label) >= 0;
  var failure = got && got.login_failures && got.login_failures[watch.label];
  if (account && !account.login_in_progress) {
    codexLoginWatch = null;
    if (account.logged_in) {
      toast(t("acct.loginDone"));
      if (typeof loadModels === "function") loadModels();
      if (typeof renderStats === "function") renderStats();
      // Its limits are fetched right away (as after a Claude sign-in), then
      // the list and bars are patched in place.
      try { await jpost("/api/codex/usage", {label: watch.label}); } catch (e) {}
      // Done: the account appears in the list (no separate screen or model
      // picker; the model is chosen in the model picker as usual).
    } else if (account.login_error) toast(t("common.error") + ": " + account.login_error);
    if (currentSection === "accounts" && !overlay.hidden) sections.accounts();
    return;
  }
  if (!account && failure && !pending) {
    codexLoginWatch = null;
    toast(t("common.error") + ": " + failure);
    if (currentSection === "accounts" && !overlay.hidden) sections.accounts();
    return;
  }
  if (Date.now() > watch.until) { codexLoginWatch = null; return; }
  codexLoginTimer = setTimeout(pollCodexLogin, 2000);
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
  return t("acct.usage.period").replace("{duration}", tnv(key, n, null, fmtInteger(n)));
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
/* One usage dashboard for every subscription provider (Accounts tabs Claude
   and ChatGPT): "Refresh all accounts" (more than one account), the summary
   line (accounts / available / limit exhausted / unknown / stale), the note
   that every account has its own windows, then one card per account: label
   and state, e-mail and plan, "Updated", window bars with their reset, and
   "Refresh usage". Provider extras (ChatGPT credits and banked resets,
   Claude extra usage) are passed in as nodes. The caller normalizes:
   spec = {provider, title, empty, summary, accounts: [{label, email, plan,
   state, captured_at, error, notice, windows: [{label, used, remaining,
   reset, stale}], extras: [node], refresh: async fn}], refreshAll: async fn,
   onUpdated, rerender}. Cards are keyed by provider and account, so a
   refresh patches them in place (data-patch-key). */
function accountUsageStateKey(state) {
  return ["available", "exhausted", "unknown", "stale"].indexOf(state) >= 0 ? state : "unknown";
}
function renderAccountUsageDashboard(spec) {
  var provider = spec.provider;
  var cls = spec.cls || provider + "-usage";
  var root = el("section", "usage-section account-usage " + cls);
  root.setAttribute("data-patch-key", cls);
  root.setAttribute("data-usage-provider", provider);
  var head = el("div", "usage-section-head");
  head.appendChild(el("h3", "usage-section-title", spec.title));
  function refreshButton(label, run, key) {
    var button = i18nEl("button", "btn", label); button.type = "button";
    button.setAttribute("data-usage-refresh", key);
    button.addEventListener("click", async function () {
      button.disabled = true;
      // The section this button is in now: a card added by an in-place patch
      // carries a button created with another (detached) render's root.
      var live = (button.closest && button.closest("[data-usage-provider]")) || root;
      try {
        var updated = await run();
        if (updated && updated.ok === false) toast(updated.error || updated.usage_error || t("common.error"));
        if (live.isConnected) {
          if (spec.onUpdated) await spec.onUpdated();
          else if (spec.rerender && typeof patchDomInPlace === "function") patchDomInPlace(live, spec.rerender(updated));
          else if (spec.rerender) live.replaceWith(spec.rerender(updated));
        }
      } catch (error) { if (live.isConnected) toast(error.message); }
      if (button.isConnected) button.disabled = false;
    });
    return button;
  }
  var accounts = spec.accounts || [];
  // "Refresh all accounts" only when there is more than one: a single
  // account has its own "Refresh usage" on its card.
  if (accounts.length > 1 && spec.refreshAll) {
    var all = refreshButton("acct.usage.refreshAll", spec.refreshAll, "all");
    // Keyed by the accounts it refreshes: an in-place patch after an account
    // was added or removed brings a fresh button (closure), never an old one.
    all.setAttribute("data-patch-key", "usage-refresh-all|" + accounts.map(function (a) { return a.label; }).join("|"));
    head.appendChild(all);
  }
  root.appendChild(head);
  if (!accounts.length) {
    // Nothing to refresh or count before an account is signed in: one line
    // says what to do (the sign-in button is in the account list above).
    root.appendChild(i18nEl("p", "usage-empty", spec.empty));
    return root;
  }
  var summary = spec.summary || {}, summaryLine = el("div", "codex-usage-summary account-usage-summary");
  ["accounts", "available", "exhausted", "unknown", "stale"].forEach(function (field) {
    var count = summary[field];
    summaryLine.appendChild(el("span", "codex-usage-count " + field, t("acct.usage." + field) + ": " +
      (typeof count === "number" && Number.isFinite(count) && count >= 0 ? fmtInteger(count) : "—")));
  });
  root.appendChild(summaryLine);
  root.appendChild(i18nEl("p", "usage-caption", "acct.usage.aggregateHint"));
  accounts.forEach(function (account) {
    var state = accountUsageStateKey(account.state);
    var card = el("article", "codex-usage-account account-usage-card " + state);
    card.setAttribute("data-patch-key", provider + "|" + (account.label || ""));
    card.setAttribute("data-account", account.label || "");
    card.setAttribute("data-usage-state", state);
    var title = el("div", "codex-usage-account-head");
    // Named like its row in the account list above: the e-mail, with the
    // label ("Default account", "account-2") and plan underneath.
    title.appendChild(el("strong", "", accountDisplayName(account.label, account.email)));
    title.appendChild(el("span", "codex-usage-state", t("acct.usage." + state)));
    if (account.refresh) title.appendChild(refreshButton("acct.usage.refresh", account.refresh, "account"));
    card.appendChild(title);
    var label = accountLabelText(account.label);
    var meta = [account.email ? label : "", account.plan].filter(Boolean).join(" · ");
    if (meta) card.appendChild(el("div", "codex-usage-meta", meta));
    if (account.captured_at) card.appendChild(el("div", "codex-usage-meta account-usage-captured", t("acct.usage.captured").replace("{time}", fmtDateTime(account.captured_at))));
    if (account.notice) card.appendChild(account.notice);
    if (account.error) card.appendChild(el("div", "codex-usage-error", account.error));
    (account.windows || []).forEach(function (window) {
      var row = el("div", "codex-usage-window" + (window.stale ? " stale" : ""));
      row.appendChild(el("div", "codex-usage-window-label", window.label));
      var metrics = el("div", "codex-usage-window-values");
      metrics.appendChild(el("strong", "", t("acct.usage.remaining") + " " + codexUsagePercentText(window.remaining)));
      metrics.appendChild(el("span", "", t("acct.usage.used") + " " + codexUsagePercentText(window.used)));
      row.appendChild(metrics);
      var remaining = window.stale ? null : codexUsagePercent(window.remaining);
      if (remaining !== null) {
        var meter = el("div", "codex-usage-meter remaining");
        meter.setAttribute("role", "progressbar"); meter.setAttribute("aria-label", window.label + " · " + t("acct.usage.remaining"));
        meter.setAttribute("aria-valuemin", "0"); meter.setAttribute("aria-valuemax", "100"); meter.setAttribute("aria-valuenow", String(remaining));
        var fill = el("span", ""); fill.style.width = remaining + "%"; meter.appendChild(fill); row.appendChild(meter);
      }
      row.appendChild(el("div", "codex-usage-meta", t("acct.usage.reset") + ": " + (window.reset || "—") +
        (window.stale ? " · " + t("acct.usage.stale") : "")));
      card.appendChild(row);
    });
    if (!(account.windows || []).length) card.appendChild(i18nEl("div", "usage-caption", "acct.usage.noSnapshot"));
    (account.extras || []).forEach(function (node) { if (node) card.appendChild(node); });
    root.appendChild(card);
  });
  return root;
}
function renderCodexUsageDashboard(data, onUpdated) {
  data = data || {};
  var accounts = (data.accounts || []).filter(function (account) { return account.logged_in; });
  return renderAccountUsageDashboard({
    provider: "codex", title: t("acct.usage.title"), empty: "acct.usage.noAccounts",
    summary: data.usage_summary, onUpdated: onUpdated,
    rerender: function (updated) { return renderCodexUsageDashboard(updated); },
    refreshAll: function () { return jpost("/api/codex/usage", {all: true}); },
    accounts: accounts.map(function (account) {
      var usage = account.usage || {}, windows = [], extras = [];
      // A limit is named ("codex · 5 h window") only when the account has
      // several; a single one reads like the Claude cards ("5 h window").
      var named = (usage.rate_limits || []).length > 1;
      (usage.rate_limits || []).forEach(function (limit) {
        [limit.primary, limit.secondary].forEach(function (window, slot) {
          if (!codexUsageWindowInformative(window)) return;
          var label = codexUsageWindowLabel(window.window_seconds, slot ? "secondary" : "primary");
          if (named && (limit.name || limit.id)) label =(limit.name || limit.id) + " · " + label;
          windows.push({label: label, used: window.used_percent, remaining: window.remaining_percent,
            reset: codexUsageReset(window.resets_at), stale: !!window.stale});
        });
      });
      if (usage.credits) {
        var credits = usage.credits, value = credits.unlimited === true ? t("acct.usage.unlimited") :
          credits.balance !== null && credits.balance !== undefined && String(credits.balance) !== "" ? String(credits.balance) :
          credits.has_credits === false ? t("acct.usage.noCredits") : t("acct.usage.unknown");
        extras.push(el("div", "codex-usage-meta", t("acct.usage.credits") + ": " + value));
      }
      // Banked limit resets (not the paid credits above): the same row and
      // button as the cost dialog, statistics, limit plaque and worker card.
      if (typeof renderResetCredits === "function") extras.push(renderResetCredits(codexResetCreditAccount(account, usage)));
      return {label: account.label || "", email: account.email, plan: usage.plan_type || account.plan_type,
        state: codexUsageAccountState(account), captured_at: usage.captured_at, error: account.usage_error,
        windows: windows, extras: extras,
        refresh: function () { return jpost("/api/codex/usage", {label: account.label}); }};
    }),
  });
}

/* Claude in the same dashboard. An account's state comes from its own
   snapshot: limited in the rotation or a fresh window at 100 % is "limit
   exhausted"; an old or expired window is "stale"; no snapshot (or a session
   that needs a new sign-in) is "unknown". */
function claudeUsageWindowShown(w) {
  return typeof subscriptionWindowInformative === "function" ? subscriptionWindowInformative(w) : codexUsageWindowInformative(w);
}
function claudeUsageWindowExpired(w) {
  return typeof subscriptionWindowExpired === "function" && subscriptionWindowExpired(w);
}
function claudeUsageAccountState(account) {
  if (!account.logged_in) return "unknown";
  if (account.rotation === "limited") return "exhausted";
  var windows = ((account.usage || {}).windows || []).filter(claudeUsageWindowShown);
  if (!windows.length) return "unknown";
  if (windows.some(function (w) { return !w.stale && !claudeUsageWindowExpired(w) && codexUsagePercent(w.used_percent) === 100; })) return "exhausted";
  if (windows.some(function (w) { return w.stale || claudeUsageWindowExpired(w); })) return "stale";
  return "available";
}
function claudeUsageWindows(usage) {
  return ((usage || {}).windows || []).filter(claudeUsageWindowShown).map(function (w) {
    // A window whose reset passed has unknown usage: its old numbers are not shown.
    var expired = claudeUsageWindowExpired(w);
    // "Okno 5 h", "Opus · Okno 7 dni": the ChatGPT tab's window wording.
    var family = {seven_day_opus: "Opus", seven_day_sonnet: "Sonnet", seven_day_oauth_apps: "OAuth"}[w.id];
    var label = codexUsageWindowLabel(w.window_seconds, "primary");
    return {label: family ? family + " · " + label : label,
      used: expired ? null : w.used_percent, remaining: expired ? null : w.remaining_percent,
      reset: w.resets_at ? fmtDateTime(w.resets_at) : "—", stale: !!w.stale || expired};
  });
}
function renderClaudeAccountsUsage(view, onUpdated) {
  var shown = ((view || {}).accounts || []).filter(function (a) { return a.logged_in || a.session_expired; });
  var summary = {accounts: shown.length, available: 0, exhausted: 0, unknown: 0, stale: 0};
  var cards = shown.map(function (a) {
    var state = claudeUsageAccountState(a), usage = a.usage || {}, extras = [], notice = null;
    summary[state]++;
    if (usage.extra_usage && usage.extra_usage.enabled)
      extras.push(el("div", "codex-usage-meta", t("claude.usage.extra") + ": " + codexUsagePercentText(usage.extra_usage.used_percent)));
    if (!a.logged_in) {
      // The sign-in again is in the account row above; here only the reason.
      notice = el("div", "codex-usage-error claude-session-expired", t("claude.sessionExpired"));
      notice.setAttribute("role", "alert");
    }
    var label = String(a.account || "");
    return {label: label, email: a.email, plan: usage.plan || a.plan || "", state: state,
      captured_at: usage.captured_at, error: a.logged_in ? a.usage_error : "", notice: notice,
      windows: claudeUsageWindows(usage), extras: extras,
      refresh: a.logged_in ? function () { return jpost("/api/claude/usage", {account: label}); } : null};
  });
  var live = shown.filter(function (a) { return a.logged_in; });
  return renderAccountUsageDashboard({
    provider: "claude", cls: "claude-accounts-usage", title: t("claude.usage.title"), empty: "claude.usage.noAccount",
    summary: summary, accounts: cards, onUpdated: onUpdated,
    rerender: function () { return renderClaudeAccountsUsage(view, onUpdated); },
    // One POST per signed-in account, in turn, then one in-place refresh.
    refreshAll: live.length ? async function () {
      var failed = null;
      for (var i = 0; i < live.length; i++) {
        var res = await jpost("/api/claude/usage", {account: String(live[i].account || "")});
        if (res && res.ok === false && !failed) failed = res;
      }
      return failed || {ok: true};
    } : null,
  });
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
  var envI = fld(t("mcp.env"), "DEBUG=1", true, "textarea");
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
