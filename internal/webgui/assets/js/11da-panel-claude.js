"use strict";

function claudeStatusIcon(connected) {
  var icon = el("span", "claude-auth-icon" + (connected ? " connected" : ""));
  icon.setAttribute("aria-hidden", "true");
  icon.innerHTML = connected
    ? '<svg viewBox="0 0 24 24" fill="none"><path d="m6 12 4 4 8-9" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/></svg>'
    : '<svg viewBox="0 0 24 24" fill="none"><path d="M12 3v18M3 12h18M5.6 5.6l12.8 12.8M5.6 18.4 18.4 5.6" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"/></svg>';
  return icon;
}

async function renderClaudeLogin(templates) {
  panelContent.innerHTML = "";
  var root = el("section", "group claude-auth");
  var head = el("div", "claude-auth-head");
  var back = el("button", "g-act", "‹ " + t("common.back"));
  back.type = "button";
  head.appendChild(back);
  head.appendChild(el("span", "claude-auth-brand", "SuperCli / Claude"));
  root.appendChild(head);
  var content = el("div", "claude-auth-content");
  root.appendChild(content);
  panelContent.appendChild(root);
  var controller = null, data = {logged_in: false};
  function active() { return root.isConnected; }
  back.addEventListener("click", function () {
    if (controller) controller.abort();
    renderProvidersList();
  });
  function draw(error, waiting) {
    if (!active()) return;
    content.innerHTML = "";
    content.appendChild(claudeStatusIcon(!!data.logged_in && !error));
    content.appendChild(el("div", "claude-auth-eyebrow", "Claude"));
    var expired = !data.logged_in && !!data.session_expired;
    content.appendChild(el("h2", "claude-auth-title", t(data.logged_in ? "claude.auth.title" : expired ? "claude.sessionExpired" : "claude.login")));
    content.appendChild(el("p", "claude-auth-copy", t(data.logged_in ? "claude.auth.body" : "claude.hint")));
    var status = el("div", "claude-auth-status" + (error ? " error" : ""));
    status.setAttribute("role", error ? "alert" : "status");
    status.setAttribute("aria-live", "polite");
    status.textContent = error || (waiting ? t(waiting === "loading" ? "common.loading" : "claude.waiting") : "");
    content.appendChild(status);
    var actions = el("div", "claude-auth-actions");
    if (data.logged_in && !waiting) {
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
      var chat = el("button", "claude-auth-primary", t("claude.auth.chat") + " →");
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
        } catch (e) { if (active()) { draw(e.message); } }
      });
      actions.appendChild(chat);
      var logout = el("button", "claude-auth-secondary", t("claude.logout"));
      logout.type = "button";
      logout.addEventListener("click", async function () {
        logout.disabled = true;
        try {
          await jpost("/api/claude/logout", {});
          data = {logged_in: false}; draw();
          if (typeof renderStats === "function") await renderStats();
        } catch (e) { draw(e.message); }
      });
      actions.appendChild(logout);
      content.appendChild(actions);
      if (typeof renderClaudeUsageDashboard === "function") content.appendChild(renderClaudeUsageDashboard(data));
    } else {
      var login = el("button", "claude-auth-primary", t(expired ? "claude.relogin" : "claude.login") + " ↗");
      login.type = "button"; login.disabled = !!waiting;
      login.addEventListener("click", async function () {
        draw(null, true);
        controller = new AbortController();
        try {
          var language = typeof ui !== "undefined" ? ui.lang : "en";
          var result = await j("/api/claude/login?lang=" + encodeURIComponent(language), {
            method: "POST", signal: controller.signal,
            headers: {"Content-Type": "application/json"}, body: "{}"
          });
          if (!active()) return;
          data = result;
          draw(result.setup_error || result.scan_error);
          toast(t("claude.auth.title"));
          await loadModels();
          if (typeof renderStats === "function") await renderStats();
        } catch (e) { if (active()) draw(e.message); }
        finally { controller = null; }
      });
      actions.appendChild(login);
      content.appendChild(actions);
    }
  }
  draw(null, "loading");
  try { data = await j("/api/claude/account"); if (active()) draw(); }
  catch (e) { draw(e.message); }
}

// Manual actions on the Claude usage section: "refresh usage", "refresh
// token" (renews the OAuth token now, then re-reads usage) and a new sign-in
// when the session expired. One delegated listener reads the section the
// button is in now, so an in-place patch never leaves a stale closure.
var claudeUsageBusy = false;
/* Claude sign-in, same flow as the ChatGPT accounts: "Sign in" starts the
   browser OAuth, the Claude row shows "logging in…" (with Cancel), and when
   it finishes the account simply appears: no separate screen, no model
   picker. Every view of the account (accounts, usage, statistics, cost
   dialog) is then refreshed in place, so an old "session expired" is gone. */
var claudeLogin = {busy: false, controller: null, add: false, account: ""};
function refreshClaudeAccountViews() {
  var open = typeof overlay === "object" && overlay && !overlay.hidden &&
    typeof currentSection === "string" && typeof sections === "object" && sections;
  if (open && currentSection === "accounts" && sections.accounts) sections.accounts();
  else if (open && currentSection === "usage" && sections.usage) sections.usage();
  if (typeof renderStats === "function") renderStats();
  if (typeof refreshCostDetails === "function") refreshCostDetails();
}
// startClaudeLogin(): sign in again into the active account; {add: true}
// adds one more account (never replacing a saved one); {account: label}
// signs in again into that account (e.g. its session expired).
async function startClaudeLogin(options) {
  if (claudeLogin.busy) return;
  options = options || {};
  claudeLogin.busy = true;
  claudeLogin.add = !!options.add;
  claudeLogin.account = options.add ? "" : String(options.account || "");
  claudeLogin.controller = typeof AbortController === "function" ? new AbortController() : null;
  refreshClaudeAccountViews();
  try {
    var language = typeof ui !== "undefined" && ui ? ui.lang : "en";
    var query = "?lang=" + encodeURIComponent(language);
    if (options.add) query += "&add=1";
    else if (options.account) query += "&account=" + encodeURIComponent(options.account);
    var result = await j("/api/claude/login" + query, {
      method: "POST", signal: claudeLogin.controller ? claudeLogin.controller.signal : undefined,
      headers: {"Content-Type": "application/json"}, body: "{}"
    });
    toast(t("claude.connected"));
    if (result && (result.setup_error || result.scan_error)) toast(result.setup_error || result.scan_error);
    if (typeof loadModels === "function") await loadModels();
  } catch (e) {
    if (!e || e.name !== "AbortError") toast(e && e.message || String(e));
  } finally {
    claudeLogin.busy = false;
    claudeLogin.add = false;
    claudeLogin.account = "";
    claudeLogin.controller = null;
    refreshClaudeAccountViews();
  }
}
function cancelClaudeLogin() {
  if (claudeLogin.controller) claudeLogin.controller.abort();
}
function openClaudeLogin() {
  if (typeof setAccountsTab === "function") setAccountsTab("claude");
  if (typeof overlay === "object" && overlay && overlay.hidden && typeof openPanel === "function") openPanel("accounts");
  startClaudeLogin();
}
async function runClaudeUsageAction(action, button) {
  if (action === "login") { openClaudeLogin(); return; }
  if (claudeUsageBusy) return;
  claudeUsageBusy = true;
  var root = button.closest(".claude-usage");
  var buttons = root ? Array.from(root.querySelectorAll("[data-claude-action]")) : [button];
  buttons.forEach(function (b) { b.disabled = true; });
  if (root) root.setAttribute("aria-busy", "true");
  try {
    // A dashboard of one saved account acts on that account; without one,
    // on the active account.
    var account = root && root.getAttribute("data-claude-account");
    var updated = await jpost(action === "token" ? "/api/claude/refresh" : "/api/claude/usage", account ? {account: account} : {});
    if (updated && updated.ok === false && updated.usage_error) toast(updated.usage_error);
    else if (action === "token") toast(t("common.ok"));
    if (root && root.isConnected) {
      if (root._onUpdated) await root._onUpdated();
      // Numbers, captions and button states are patched; nothing is cleared.
      else if (typeof patchDomInPlace === "function") patchDomInPlace(root, renderClaudeUsageDashboard(updated));
      else root.replaceWith(renderClaudeUsageDashboard(updated));
    }
    if (typeof renderStats === "function") await renderStats();
  } catch (e) {
    toast(e.message);
    buttons.forEach(function (b) { if (b.isConnected) b.disabled = false; });
  } finally {
    claudeUsageBusy = false;
    if (root) root.removeAttribute("aria-busy");
  }
}
if (typeof document === "object" && document && typeof document.addEventListener === "function") {
  document.addEventListener("click", function (event) {
    var button = event.target && event.target.closest && event.target.closest("[data-claude-action]");
    if (!button || button.disabled) return;
    runClaudeUsageAction(button.getAttribute("data-claude-action"), button);
  });
}
function claudeActionButton(action, label) {
  var button = el("button", "btn", t(label));
  button.type = "button";
  button.setAttribute("data-claude-action", action);
  button.setAttribute("data-patch-key", "claude-action|" + action);
  return button;
}

// heading (optional) replaces the section title: the Accounts panel shows one
// section per saved account, titled with that account.
function renderClaudeUsageDashboard(data, onUpdated, heading) {
  data = data || {};
  var root = el("section", "usage-section claude-usage");
  // Keyed: a refresh patches the shown bars in place instead of rebuilding.
  // One section per account (Accounts panel) carries the account's label.
  var account = heading && data.account ? String(data.account) : "";
  root.setAttribute("data-patch-key", "claude-usage" + (account ? "|" + account : ""));
  if (account) root.setAttribute("data-claude-account", account);
  if (onUpdated) root._onUpdated = onUpdated;
  var head = el("div", "usage-section-head");
  head.appendChild(el("h3", "usage-section-title", heading || t("claude.usage.title")));
  var expired = !data.logged_in && !!data.session_expired;
  var actions = el("span", "claude-usage-actions");
  if (data.logged_in) {
    actions.appendChild(claudeActionButton("token", "acct.refreshTok"));
    actions.appendChild(claudeActionButton("usage", "subscription.refresh"));
  } else if (!onUpdated) {
    // In the Accounts panel the account list above has the one sign-in
    // button; elsewhere the dashboard offers it itself.
    var login = claudeActionButton("login", claudeLogin.busy ? "acct.loggingIn" : expired ? "claude.relogin" : "claude.login");
    login.disabled = claudeLogin.busy;
    actions.appendChild(login);
  }
  head.appendChild(actions); root.appendChild(head);
  if (!data.logged_in && !expired) {
    root.appendChild(i18nEl("p", "usage-empty", "claude.usage.noAccount"));
    return root;
  }
  // Order is stable (caption, bars, extras, then messages) so a refresh that
  // adds or removes a message patches the bars in place instead of shifting them.
  var usage = data.usage || {};
  if (usage.captured_at) root.appendChild(el("p", "usage-caption", t("acct.usage.captured").replace("{time}", fmtDateTime(usage.captured_at))));
  if (!(usage.windows || []).length) root.appendChild(el("p", "usage-caption", t("acct.usage.noSnapshot")));
  else root.appendChild(renderSubscriptionSummary([{provider: "Claude", windows: usage.windows}]));
  if (usage.extra_usage && usage.extra_usage.enabled) {
    root.appendChild(el("p", "usage-caption", t("claude.usage.extra") + ": " + subscriptionPercentText(usage.extra_usage.used_percent)));
  }
  if (expired) {
    var notice = el("p", "codex-usage-error claude-session-expired", t("claude.sessionExpired"));
    notice.setAttribute("role", "alert");
    root.appendChild(notice);
  } else if (data.usage_error) root.appendChild(el("p", "codex-usage-error", data.usage_error));
  return root;
}
